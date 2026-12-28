// 共享授权、并发连接与旧邀请兼容性测试。只使用模拟引擎和内存数据库。
package main

import (
	"encoding/json"
	"path/filepath"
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
	if g.ConnectionLimit != 20 || g.Connections != 1 || g.Plan.Up != 10 || g.Plan.Until-g.Plan.Activated != 7*daySeconds {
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
	if rep.Code != 200 || planCall(h, path, nil, false).Code != 410 || planCall(h, strings.TrimPrefix(inv.DirectURL, testOrigin), nil, false).Code != 200 || h.meters.accounts[1].limit != defaultSharedLimit {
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
	active := plan{State: "active", ConnectionLimit: 10}
	l.publish([]rowPlan{{id: 1, shared: true, plan: active}, {id: 2, shared: true, plan: active}, {id: 3, plan: plan{State: "active"}}}, nil)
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

// 验证老库升级只给共享组补原上限，调高、调低和重启均保留凭据及用量。
func TestSharedLimitMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "limits.db")
	h := openHub(file, testOrigin, "")
	h.engine = &fakeEngine{}
	token, _ := sharedInvite(t, h, "")
	data := obj{"token": token, "platform": meta}
	var delivery struct {
		URL             string
		ConnectionLimit int
	}
	must(json.Unmarshal(planCall(h, "/api/redeem", data, false).Body.Bytes(), &delivery))
	if delivery.ConnectionLimit != 20 {
		t.Fatal("新建默认上限错误")
	}
	sub := strings.TrimPrefix(delivery.URL, testOrigin)
	_, ordinary := newSubscriber(t, h, terms{})
	before := planFor(h, 1)
	original := planCall(h, sub, nil, false).Body.String()
	_, err := h.db.Exec("ALTER TABLE plans DROP COLUMN connection_limit")
	must(err)
	must(h.db.Close())

	h = openHub(file, testOrigin, "")
	h.engine = &fakeEngine{}
	h.sessions[digest("local")] = time.Now().Unix() + 300
	must(h.settle(time.Now().Unix(), true))
	if planFor(h, 1).ConnectionLimit != 10 || planFor(h, 2).ConnectionLimit != 0 {
		t.Fatal("旧授权迁移异常")
	}
	// 使用管理页面相同的版本号与限制提交方式。
	save := func(id int64, limit int) int {
		t.Helper()
		p := planFor(h, id)
		return planCall(h, "/api/manage", obj{"id": id, "action": "save", "revision": p.Revision, "policy": p.terms, "connectionLimit": limit}, true).Code
	}
	if save(2, 20) != 409 || save(1, 0) != 409 || save(1, -1) != 409 || save(1, maxSharedLimit+1) != 409 {
		t.Fatal("错误上限或普通授权未被拒绝")
	}
	var closed atomic.Bool
	var held []*binding
	// 同一个组在调整前后都要保留已占用的连接。
	fill := func(total int) {
		t.Helper()
		for len(held) < total {
			b := h.meters.connect("guest-1", &closed)
			if b == nil {
				t.Fatalf("第 %d 条连接提前被拒", len(held)+1)
			}
			held = append(held, b)
		}
		if h.meters.connect("guest-1", &closed) != nil {
			t.Fatal("允许超限连接")
		}
	}
	fill(10)
	if held[0].take(100, false, false) != 100 || save(1, 20) != 200 {
		t.Fatal("上调上限失败")
	}
	fill(20)
	if save(1, 3) != 200 || h.meters.connections(1) != 20 || !held[0].allowed() || h.meters.connect("guest-1", &closed) != nil {
		t.Fatal("降额时未保留旧连接或放入新连接")
	}
	for _, b := range held[3:] {
		b.release()
	}
	if h.meters.connect("guest-1", &closed) != nil {
		t.Fatal("达到上限时不能提前补位")
	}
	held[2].release()
	held = held[:2]
	fill(3)
	p := planFor(h, 1)
	if planCall(h, "/api/manage", obj{"id": 1, "action": "save", "revision": p.Revision, "policy": p.terms}, true).Code != 200 || planFor(h, 1).ConnectionLimit != 3 {
		t.Fatal("旧版编辑覆盖了并发上限")
	}
	if planCall(h, "/api/manage", obj{"id": 1, "action": "save", "revision": p.Revision, "policy": p.terms, "connectionLimit": 55}, true).Code != 409 {
		t.Fatal("过期版本覆盖了并发上限")
	}
	must(h.db.Close())
	h = openHub(file, testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	must(h.settle(time.Now().Unix(), true))
	p = planFor(h, 1)
	if p.ConnectionLimit != 3 || p.Up != 100 || p.terms != before.terms || p.Activated != before.Activated || planCall(h, sub, nil, false).Body.String() != original || planCall(h, ordinary, nil, false).Code != 200 {
		t.Fatal("重启后上限、用量、期限或原订阅错误")
	}
	var info struct{ ConnectionLimit int }
	must(json.Unmarshal(planCall(h, "/api/info", data, false).Body.Bytes(), &info))
	if info.ConnectionLimit != 3 {
		t.Fatal("领取页未更新")
	}
}

// 共享组的创建、补发、重置和网页兑换均应使用相同的自定义限制。
func TestSharedCustomLimit(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	h.sessions[digest("local")] = time.Now().Unix() + 300
	in := obj{"name": "小组", "platform": "auto", "mode": "both", "minutes": 5, "shared": true}
	for _, bad := range []any{0, -1, maxSharedLimit + 1, 1.5} {
		in["connectionLimit"] = bad
		if planCall(h, "/api/create", in, true).Code != 400 {
			t.Fatal("错误上限", bad)
		}
	}
	in["connectionLimit"] = 7
	for _, path := range []string{"/api/create", "/api/scan", "/api/replace"} {
		var result struct {
			URL             string
			ConnectionLimit int
		}
		r := planCall(h, path, in, true)
		must(json.Unmarshal(r.Body.Bytes(), &result))
		if r.Code != 200 || result.ConnectionLimit != 7 {
			t.Fatal(path, r.Code, result.ConnectionLimit)
		}
		in["id"] = 1
		delete(in, "connectionLimit")
		if path == "/api/replace" {
			tok := strings.TrimPrefix(result.URL, testOrigin+"/s/#")
			r = planCall(h, "/api/redeem", obj{"token": tok, "platform": meta}, false)
			var claim struct{ ConnectionLimit int }
			must(json.Unmarshal(r.Body.Bytes(), &claim))
			if r.Code != 200 || claim.ConnectionLimit != 7 {
				t.Fatal("重置后未沿用自定义限制")
			}
		}
	}
}
