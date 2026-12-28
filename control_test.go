// 两个独立数据库连接与真实本机套接字模拟 Web 和常驻代理，不接触生产数据。
package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type countedProxy struct {
	fakeEngine
	starts atomic.Int32
}

// 记录授权变动触发的引擎同步，保证普通页面读取和切换限制不会重建代理。
func (p *countedProxy) sync(db reader) error {
	p.starts.Add(1)
	return p.fakeEngine.sync(db)
}

// 关闭并重新打开 Web，共享会话、流量、配额和订阅必须连续。
func TestSplitLifecycle(t *testing.T) {
	base, err := os.Getwd()
	must(err)
	dir, err := os.MkdirTemp(base, "nh-")
	must(err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "node.db")
	sock := filepath.Join(dir, "local.sock")
	proxy := &countedProxy{}
	node := &hub{db: openDatabase(path), engine: proxy}
	defer node.db.Close()
	_, err = node.db.Exec("INSERT INTO kv(k,v) VALUES('guest',?)", []byte(`{"Public":"test","Short":"test","SS":"test","Private":"hidden"}`))
	must(err)
	must(node.settle(time.Now().Unix(), true))
	ln, err := net.Listen("unix", sock)
	must(err)
	srv := &http.Server{Handler: controlHandler{node}}
	// 代理和主站使用不同的数据库连接，独立生命周期。
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	// 每次重新打开都使用独立的管理会话。
	start := func() *hub {
		web, err := openWeb(path, "127.0.0.1", digest("test"), sock)
		must(err)
		web.sessions[digest("local")] = time.Now().Unix() + 600
		if web.remote.Private != "" {
			t.Fatal("Web 无需载入 Reality 私钥")
		}
		return web
	}
	web := start()
	if err := web.remote.sync(web.db); err != nil {
		t.Fatal("首次进程同步", err)
	}
	token, _ := sharedInvite(t, web, "")
	var sub struct{ URL string }
	data := obj{"token": token, "platform": "android"}
	r := planCall(web, "/api/redeem", data, false)
	if r.Code != 200 {
		t.Fatal("跨进程领取失败", r.Code)
	}
	must(json.Unmarshal(r.Body.Bytes(), &sub))
	pathSub := strings.TrimPrefix(sub.URL, testOrigin)
	config := planCall(web, pathSub, nil, false)
	if config.Code != 200 {
		t.Fatal("订阅读取失败")
	}
	var closed atomic.Bool
	addr := netip.MustParseAddr("192.0.2.5")
	b := node.meters.admit("guest-1", &closed, addr, nil)
	if b == nil || b.take(100, false, false) != 100 {
		t.Fatal("代理未加载激活的用户")
	}
	version := proxy.starts.Load()
	web.remote.http.CloseIdleConnections()
	must(web.db.Close())
	if b.take(50, false, false) != 50 {
		t.Fatal("Web 停止后无法转发")
	}
	must(node.settle(time.Now().Unix(), false))
	if planFor(node, 1).Up != 150 {
		t.Fatal("Web 停止后未结算")
	}
	web = start()
	defer web.db.Close()
	defer web.remote.http.CloseIdleConnections()
	if planCall(web, pathSub, nil, false).Body.String() != config.Body.String() {
		t.Fatal("Web 重启影响订阅")
	}
	if planCall(web, "/api/peers", obj{"id": 1, "action": "view"}, false).Code != 401 || !strings.Contains(planCall(web, "/api/peers", obj{"id": 1, "action": "view"}, true).Body.String(), addr.String()) {
		t.Fatal("来源接口权限或数据错误")
	}
	p := planFor(web, 1)
	rule := slotRule{Mode: "ip", MaxIPs: 1, PerIP: 5, Idle: 0}
	edit := obj{"id": 1, "action": "save", "policy": p.terms, "revision": p.Revision, "slots": rule}
	if planCall(web, "/api/manage", edit, true).Code != 200 || !b.allowed() || node.meters.admit("guest-1", &closed, netip.MustParseAddr("192.0.2.6"), nil) != nil {
		t.Fatal("跨进程热更新失效")
	}
	if planCall(web, "/api/list", nil, true).Code != 200 || proxy.starts.Load() != version || planFor(web, 1).Up != 150 {
		t.Fatal("引擎被重复重载或重复计费")
	}
	// 模拟提交后 Web 崩溃，下一次定时结算必须发现授权集合变化。
	_, err = web.db.Exec("UPDATE plans SET paused=1,state='paused' WHERE uid=1")
	must(err)
	must(node.settle(time.Now().Unix(), false))
	if b.allowed() || proxy.starts.Load() != version+1 {
		t.Fatal("丢失通知后未自动收敛")
	}
	must(srv.Close())
	if planCall(web, "/api/connections", nil, true).Code != 503 || planCall(web, "/api/redeem", data, false).Code != 503 {
		t.Fatal("控制接口断开时应阻止错误兑换和伪造空计数")
	}
	var used int
	must(web.db.QueryRow("SELECT used FROM guest WHERE id=1").Scan(&used))
	if used != 1 {
		t.Fatal("断线时消耗了邀请次数")
	}
}
