// 共享授权、并发连接与旧邀请兼容性测试。只使用模拟引擎和内存数据库。
package main

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 创建测试授权，检查未显式选共享时不能通过零配额开启无限领取。
func sharedInvite(t *testing.T, h *hub, pin string) (string, string) {
	t.Helper()
	h.sessions[digest("local")] = time.Now().Unix() + 600
	data := obj{"name": "共享组", "minutes": 10, "quota": 0, "platform": "auto", "mode": "both", "code": pin, "policy": terms{Days: 7, Cap: 1e9}}
	if planCall(h, "/api/create", data, true).Code != 400 {
		t.Fatal("旧版请求不可自动升级为共享授权")
	}
	data["shared"] = true
	r := planCall(h, "/api/create", data, true)
	if r.Code != 200 {
		t.Fatal("创建共享授权", r.Code)
	}
	var v struct{ URL, DirectURL string }
	must(json.Unmarshal(r.Body.Bytes(), &v))
	return strings.TrimPrefix(v.URL, testOrigin+"/s/#"), strings.TrimPrefix(v.DirectURL, testOrigin)
}

// 同一出口的一千次领取（含提取码）共享使用期限、真实节点凭据与计量，不预占连接数。
func TestSharedLargeInvite(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	tok, _ := sharedInvite(t, h, "123456")
	data := obj{"token": tok, "platform": "android", "code": "123456"}
	var first, last string
	for i := 0; i < 1000; i++ {
		if r := planCall(h, "/api/info", data, false); r.Code != 200 || !strings.Contains(r.Body.String(), `"shared":true`) {
			t.Fatal("领取预览", i, r.Code)
		}
		r := planCall(h, "/api/redeem", data, false)
		if r.Code != 200 {
			t.Fatal("共享兑换", i, r.Code)
		}
		var sub struct{ URL string }
		must(json.Unmarshal(r.Body.Bytes(), &sub))
		last = strings.TrimPrefix(sub.URL, testOrigin)
		if i == 0 {
			first = last
		}
	}
	if first == last || planCall(h, first, nil, false).Body.String() != planCall(h, last, nil, false).Body.String() {
		t.Fatal("未共用节点凭据")
	}
	var used int
	must(h.db.QueryRow("SELECT used FROM guest WHERE id=1").Scan(&used))
	if used != 1000 || h.meters.connections(1) != 0 {
		t.Fatal("领取预占了连接")
	}
	if len(h.meters.accounts) != 1 {
		t.Fatal("重复激活")
	}
	var dead atomic.Bool
	b := h.meters.connect("guest-1", &dead)
	if b == nil || !b.shared || b.take(10, false, false) != 10 {
		t.Fatal("共享模式未生效")
	}
	if planCall(h, "/api/connections", nil, false).Code != 401 || strings.TrimSpace(planCall(h, "/api/connections", nil, true).Body.String()) != `{"1":1}` {
		t.Fatal("共享计数或访问权限异常")
	}
	var listing struct{ Guests []guest }
	must(json.Unmarshal(planCall(h, "/api/list", nil, true).Body.Bytes(), &listing))
	g := listing.Guests[0]
	if g.ConnectionLimit != 10 || g.Connections != 1 || g.Plan.Up != 10 || g.Plan.Until-g.Plan.Activated != 7*daySeconds {
		t.Fatal("授权聚合", g)
	}
	if planCall(h, "/api/revoke", obj{"id": 1}, true).Code != 200 || planCall(h, "/api/redeem", data, false).Code != 410 || planCall(h, first, nil, false).Code != 200 {
		t.Fatal("撤销入口影响原订阅")
	}
}

// 直扫、网页、离线、补发和重置沿用同一份共享限制。
func TestSharedDirect(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	tok, path := sharedInvite(t, h, "")
	for i := 0; i < 15; i++ {
		if planCall(h, path, nil, false).Code != 200 {
			t.Fatal("超过十人无法继续直扫")
		}
	}
	if planCall(h, importPath(tok, "windows")+"?offline=1", nil, false).Code != 200 {
		t.Fatal("离线入口")
	}
	r := planCall(h, "/api/scan", obj{"id": 1}, true)
	var inv struct {
		DirectURL string
		Remaining int
	}
	must(json.Unmarshal(r.Body.Bytes(), &inv))
	if inv.Remaining != 0 || planCall(h, strings.TrimPrefix(inv.DirectURL, testOrigin), nil, false).Code != 200 {
		t.Fatal("补发")
	}
	if planCall(h, "/api/replace", obj{"id": 1, "minutes": 1, "quota": 1}, true).Code != 400 {
		t.Fatal("重置绕过共享模式")
	}
	rep := planCall(h, "/api/replace", obj{"id": 1, "minutes": 1, "shared": true}, true)
	must(json.Unmarshal(rep.Body.Bytes(), &inv))
	if rep.Code != 200 || planCall(h, path, nil, false).Code != 410 || planCall(h, strings.TrimPrefix(inv.DirectURL, testOrigin), nil, false).Code != 200 || !h.meters.accounts[1].shared {
		t.Fatal("重置异常")
	}
	_, err := h.db.Exec("UPDATE guest SET expires=0")
	must(err)
	if planCall(h, strings.TrimPrefix(inv.DirectURL, testOrigin), nil, false).Code != 410 {
		t.Fatal("分享超过有效期")
	}
}

// 同一授权的并发配额原子扣减，连接结束、重复回调及引擎重建都不能泄漏或多还名额。
func TestSharedConnectionPool(t *testing.T) {
	var l ledger
	active := plan{State: "active"}
	l.publish([]rowPlan{{id: 1, shared: true, plan: active}, {id: 2, shared: true, plan: active}, {id: 3, plan: active}}, nil)
	var old, next atomic.Bool
	var wg sync.WaitGroup
	start := make(chan struct{})
	wins := make(chan *binding, 1000)
	for i := 0; i < 1000; i++ {
		wg.Add(1)
		// 同时申请，全部申请结束前保持已成功的连接。
		go func() {
			defer wg.Done()
			<-start
			if b := l.connect("guest-1", &old); b != nil {
				wins <- b
			}
		}()
	}
	close(start)
	wg.Wait()
	close(wins)
	if len(wins) != 10 || l.connections(1) != 10 || l.connect("guest-1", &old) != nil {
		t.Fatal("并发上限失效", len(wins))
	}
	for i := 0; i < 30; i++ {
		if l.connect("guest-3", &old) == nil {
			t.Fatal("普通授权受限")
		}
	}
	if l.connect("guest-2", &old) == nil {
		t.Fatal("共享组相互干扰")
	}
	b := <-wins
	var notify int
	finish := b.onClose(func(error) { notify++ })
	finish(nil)
	finish(nil)
	if notify != 1 || l.connections(1) != 9 || b.take(3, false, false) != 0 {
		t.Fatal("结束处理异常")
	}
	if l.connect("guest-1", &old) == nil || l.connect("guest-1", &old) != nil {
		t.Fatal("补位失败")
	}
	old.Store(true)
	if l.connections(1) != 0 || l.connect("guest-1", &next) == nil {
		t.Fatal("重建时未清理旧连接")
	}
	for c := range wins {
		c.release()
	}
	if l.connections(1) != 1 {
		t.Fatal("旧回调释放了新的名额")
	}
}
