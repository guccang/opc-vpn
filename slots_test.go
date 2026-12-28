// 使用隔离的来源与临时数据库验证共享组按公网 IP 准入与授权升级。
package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 同组去重、不同组隔离、保留名额与重连，IPv4 映射地址归并到真实 IPv4。
func TestIPAdmission(t *testing.T) {
	var l ledger
	var stopped atomic.Bool
	rule := slotRule{Mode: "ip", MaxIPs: 1, PerIP: 2, Idle: 60}
	p := plan{State: "active", ConnectionLimit: 20, Slots: rule}
	l.publish([]rowPlan{{id: 1, plan: p}, {id: 2, plan: p}}, nil)
	// 按组和指定来源模拟已认证的连接。
	dial := func(group, addr string) *binding { return l.admit(group, &stopped, netip.MustParseAddr(addr), nil) }
	const first = "192.0.2.1"
	const second = "2001:db8::2"
	a, b := dial("guest-1", first), dial("guest-1", "::ffff:192.0.2.1")
	if a == nil || b == nil || a.peer != b.peer || dial("guest-1", first) != nil || dial("guest-1", second) != nil || dial("guest-2", second) == nil || l.connect("guest-1", &stopped) != nil {
		t.Fatal("来源合并、组隔离或上限错误")
	}
	a.take(10, false, false)
	b.take(12, true, true)
	b.paid(12, 8)
	a.release()
	a.release()
	if b.peer.Connections != 1 || b.peer.Up != 10 || b.peer.Down != 8 {
		t.Fatal("重复释放或流量归属异常")
	}
	b.release()
	if l.occupancy(1) != (slotCount{Held: 1}) || dial("guest-1", second) != nil {
		t.Fatal("空闲保留未生效")
	}
	c := dial("guest-1", first)
	if c == nil || c.peer != b.peer {
		t.Fatal("原地址不能恢复保留名额")
	}
	c.release()
	c.peer.idleSince -= 61
	if dial("guest-1", second) == nil || len(l.accounts[1].peers) != 1 {
		t.Fatal("超时未归还名额")
	}
}

// 并发申请不同名额，按组与单 IP 的上限必须一起生效。
func TestIPConcurrent(t *testing.T) {
	var l ledger
	var stopped atomic.Bool
	p := plan{State: "active", ConnectionLimit: 4, Slots: slotRule{Mode: "ip", MaxIPs: 10, PerIP: 5}}
	l.publish([]rowPlan{{id: 1, plan: p}}, nil)
	var wg sync.WaitGroup
	for i := 0; i < 1000; i++ {
		wg.Add(1)
		// 每个来源至少并发申请十个连接。
		go func() {
			defer wg.Done()
			l.admit("guest-1", &stopped, netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i%100+1)), nil)
		}()
	}
	wg.Wait()
	if got := l.occupancy(1); got != (slotCount{Connections: 50, Online: 10, Held: 10}) {
		t.Fatal(got)
	}
	p.Slots.PerIP = 0
	l.publish([]rowPlan{{id: 1, plan: p}}, nil)
	rows, _, _ := l.peerSnapshot(1, 0)
	if l.admit("guest-1", &stopped, rows[0].Addr, nil) == nil {
		t.Fatal("单 IP 不限未生效")
	}
	stopped.Store(true)
	if l.occupancy(1) != (slotCount{}) {
		t.Fatal("引擎重建残留名额")
	}
}

// 旧表升级不改变当前上限，管理员切换不重置流量、不重新签发订阅且持久化。
func TestIPMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ip.db")
	h := openHub(path, testOrigin, "")
	h.engine = &fakeEngine{}
	tok, _ := sharedInvite(t, h, "")
	data := obj{"token": tok, "platform": meta}
	var sub struct{ URL string }
	must(json.Unmarshal(planCall(h, "/api/redeem", data, false).Body.Bytes(), &sub))
	sub.URL = strings.TrimPrefix(sub.URL, testOrigin)
	config := planCall(h, sub.URL, nil, false).Body.String()
	_, err := h.db.Exec("UPDATE plans SET connection_limit=100 WHERE uid=1; ALTER TABLE plans DROP COLUMN slot_mode; ALTER TABLE plans DROP COLUMN ip_max; ALTER TABLE plans DROP COLUMN ip_cap; ALTER TABLE plans DROP COLUMN ip_idle")
	must(err)
	must(h.db.Close())
	// 按照生产启动流程初始化计量引擎和独立管理会话。
	reopen := func() *hub {
		h := openHub(path, testOrigin, "")
		h.engine = &fakeEngine{}
		h.sessions[digest("local")] = time.Now().Unix() + 600
		must(h.settle(time.Now().Unix(), true))
		return h
	}
	h = reopen()
	before := planFor(h, 1)
	if before.ConnectionLimit != 100 || before.Slots != (slotRule{"connections", 10, 500, 60}) {
		t.Fatal("升级修改了旧组")
	}
	var stop atomic.Bool
	ip := netip.MustParseAddr("192.0.2.19")
	first := h.meters.admit("guest-1", &stop, ip, nil)
	second := h.meters.admit("guest-1", &stop, ip, nil)
	first.take(45, false, false)
	// 使用管理页面同样的授权版本和策略保存限制。
	save := func(rule slotRule) int {
		p := planFor(h, 1)
		return planCall(h, "/api/manage", obj{"id": 1, "revision": p.Revision, "action": "save", "policy": p.terms, "slots": rule}, true).Code
	}
	for _, bad := range []slotRule{{"ip", 0, 0, 0}, {"ip", 1001, 0, 0}, {"ip", 1, -1, 0}, {"ip", 1, 0, 3601}, {"bad", 1, 1, 1}} {
		if save(bad) != 409 {
			t.Fatal("错误输入通过", bad)
		}
	}
	rule := slotRule{"ip", 1, 1, 0}
	if save(rule) != 200 || !first.allowed() || !second.allowed() || h.meters.admit("guest-1", &stop, ip, nil) != nil {
		t.Fatal("在线改限异常")
	}
	peers := obj{"id": 1, "action": "view"}
	if planCall(h, "/api/peers", peers, false).Code != 401 || !strings.Contains(planCall(h, "/api/peers", peers, true).Body.String(), ip.String()) || strings.Contains(planCall(h, "/api/list", nil, true).Body.String(), ip.String()) {
		t.Fatal("IP 明细访问范围错误")
	}
	kick := obj{"id": 1, "action": "kick", "peerID": first.peer.ID}
	if planCall(h, "/api/peers", kick, true).Code != 200 || first.allowed() || second.allowed() {
		t.Fatal("未断开全部会话")
	}
	replacement := h.meters.admit("guest-1", &stop, ip, nil)
	if replacement == nil || planCall(h, "/api/peers", kick, true).Code != 409 || !replacement.allowed() {
		t.Fatal("过期确认误断新连接")
	}
	must(h.db.Close())
	h = reopen()
	defer h.db.Close()
	after := planFor(h, 1)
	if after.Slots != rule || after.ConnectionLimit != 100 || after.Up != 45 || after.terms != before.terms || planCall(h, sub.URL, nil, false).Body.String() != config {
		t.Fatal("重启丢失策略或原设备配置变化")
	}
	for _, r := range []string{"/api/info", "/api/redeem", "/api/scan"} {
		data["id"] = 1
		result := planCall(h, r, data, r == "/api/scan")
		if result.Code != 200 || !strings.Contains(result.Body.String(), `"mode":"ip"`) {
			t.Fatal("领取页或补发未展示 IP 模式", r)
		}
	}
}
