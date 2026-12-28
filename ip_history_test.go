// 仅使用测试授权、模拟地址和临时数据库验证公网 IP 历史，不访问线上服务。
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 建立已激活的共享组，两个并发模式共用相同的计量入口。
func historyGroup(t *testing.T, h *hub) {
	t.Helper()
	token, _ := sharedInvite(t, h, "")
	if r := planCall(h, "/api/redeem", obj{"token": token, "platform": "android"}, false); r.Code != 200 {
		t.Fatal("共享组激活失败", r.Code)
	}
}

// 生成与控制台实际请求相同的字段。
func historyRequest(in input) obj {
	return obj{"id": in.ID, "days": in.Days, "date": in.Date, "address": in.Address, "page": in.Page}
}

// 通过登录后的管理接口核对返回值，不直接调用底层报表查询。
func reportFor(t *testing.T, h *hub, in input) ipReport {
	t.Helper()
	r := planCall(h, "/api/ip-history", historyRequest(in), true)
	var v ipReport
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &v) != nil {
		t.Fatal("IP 报表失败", r.Code, r.Body.String())
	}
	return v
}

// 同 IP 多连接、双向计量、跨日、断开后的尾包和事务重试均须与全组账目一致。
func TestIPHistoryAccounting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "account.db")
	h := openHub(path, testOrigin, "")
	h.engine = &fakeEngine{}
	historyGroup(t, h)
	var stopped atomic.Bool
	a := h.meters.admit("guest-1", &stopped, netip.MustParseAddr("::ffff:192.0.2.12"), nil)
	b := h.meters.admit("guest-1", &stopped, netip.MustParseAddr("192.0.2.12"), nil)
	c := h.meters.admit("guest-1", &stopped, netip.MustParseAddr("2001:db8::1"), nil)
	now := time.Now().Unix()
	today := beijingDay(now)
	midnight := today*daySeconds - 8*3600
	if beijingDay(midnight-1) != today-1 || beijingDay(midnight) != today {
		t.Fatal("北京时间分日错误")
	}
	a.a.add(41, 0, midnight-1)
	a.track(41, 0, midnight-1)
	if a.take(50, false, false) != 50 || b.take(80, true, false) != 80 || c.take(100, false, true) != 100 {
		t.Fatal("计量连接失败")
	}
	a.release()
	b.release()
	b.paid(80, 70)
	c.release()
	if h.meters.occupancy(1).Held != 0 {
		t.Fatal("按连接模式不应保留空闲名额")
	}
	_, err := h.db.Exec("CREATE TRIGGER fail_ip BEFORE INSERT ON ip_daily BEGIN SELECT RAISE(ABORT,'retry'); END")
	must(err)
	if h.settle(now, false) == nil || planFor(h, 1).Up != 0 {
		t.Fatal("来源落盘失败后全组用量未回滚")
	}
	_, err = h.db.Exec("DROP TRIGGER fail_ip")
	must(err)
	must(h.settle(now, false))
	must(h.settle(now, false))
	r := reportFor(t, h, input{ID: 1, Days: 7})
	if r.Count != 2 || len(r.Items) != 2 || r.Items[0].Address != "192.0.2.12" || r.Items[0].traffic != (traffic{91, 70}) || r.Total != (traffic{191, 70}) || r.Sampled || planFor(h, 1).traffic != r.Total {
		t.Fatalf("双向累计或重试错误 %+v", r)
	}
	if r := reportFor(t, h, input{ID: 1, Days: 1}); r.Total != (traffic{150, 70}) {
		t.Fatal("今日用量含昨日数据", r)
	}
	r = reportFor(t, h, input{ID: 1, Days: 90, Address: "::ffff:192.0.2.12"})
	if len(r.Days) != 2 || r.Days[0].traffic != (traffic{50, 70}) || r.Days[1].Date != dayLabel(today-1) || r.Days[1].Up != 41 {
		t.Fatal("每日用量异常", r)
	}
	if r = reportFor(t, h, input{ID: 1, Date: dayLabel(today - 1)}); r.Total.Up != 41 || r.Count != 1 {
		t.Fatal("指定日期未过滤", r)
	}
	// 改限和清零不改历史，旧连接仍可转发。
	d := h.meters.admit("guest-1", &stopped, netip.MustParseAddr("192.0.2.12"), nil)
	p := planFor(h, 1)
	if planCall(h, "/api/manage", obj{"id": 1, "action": "save", "revision": p.Revision, "policy": p.terms, "slots": slotRule{"ip", 20, 500, 60}}, true).Code != 200 || d.take(9, false, false) != 9 {
		t.Fatal("切换模式影响原连接")
	}
	d.release()
	if planCall(h, "/api/manage", obj{"id": 1, "action": "clear", "revision": planFor(h, 1).Revision}, true).Code != 200 || planFor(h, 1).Up != 0 {
		t.Fatal("清零失败")
	}
	must(h.db.Close())
	h = openHub(path, testOrigin, "")
	defer h.db.Close()
	h.sessions[digest("local")] = now + 600
	if r = reportFor(t, h, input{ID: 1, Days: 30}); r.Total != (traffic{200, 70}) || r.Items[0].Up != 100 {
		t.Fatal("清零、重连或重启丢失历史", r)
	}
}

// 同一秒多次传输中夹有事务提交时，新字节必须留到下一次，且不能写入个人授权。
func TestIPHistorySnapshot(t *testing.T) {
	var l ledger
	var stop atomic.Bool
	plans := []rowPlan{{id: 1, plan: plan{State: "active", ConnectionLimit: 2}}, {id: 2, plan: plan{State: "active"}}}
	l.publish(plans, nil)
	ip := netip.MustParseAddr("192.0.2.8")
	b := l.admit("guest-1", &stop, ip, nil)
	u := l.admit("guest-2", &stop, ip, nil)
	b.take(123, false, false)
	u.take(10, false, false)
	snap := l.snapshot()
	b.take(14, false, false)
	l.publish(plans, snap)
	next := l.snapshot()
	if len(snap[2].Sources) != 0 || len(next[1].Sources) != 1 || next[1].Up != 14 {
		t.Fatal("快照隔离错误")
	}
	for _, v := range next[1].Sources {
		if v.Up != 14 {
			t.Fatal("快照后新增用量被核销", v)
		}
	}
}

// 验证组间隔离、排序分页、管理鉴权、过期清理及无效查询。
func TestIPHistoryAccessAndRetention(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	historyGroup(t, h)
	historyGroup(t, h)
	newSubscriber(t, h, terms{})
	now := time.Now().Unix()
	d := beijingDay(now)
	for i := 1; i <= 12; i++ {
		_, err := h.db.Exec("INSERT INTO ip_daily VALUES(1,?,?,?,0,0)", d, fmt.Sprintf("192.0.2.%02d", i+10), i)
		must(err)
	}
	_, err := h.db.Exec(`INSERT INTO ip_daily VALUES (2,?,'192.0.2.11',500,0,0),
 (1,?,'192.0.2.60',50,0,1),(1,?,'192.0.2.61',90,0,0);
 INSERT INTO daily VALUES(1,?,900,10)`, d, d-89, d-90, d-90)
	must(err)
	for _, v := range []input{{ID: 1, Days: 2}, {ID: 1, Date: dayLabel(d + 1)}, {ID: 1, Date: dayLabel(d - 90)}, {ID: 1, Date: "无效"}, {ID: 1, Days: 1, Page: -1}, {ID: 1, Days: 7, Address: "bad"}, {ID: 1, Days: 7, Address: "fe80::1%zz"}} {
		if planCall(h, "/api/ip-history", historyRequest(v), true).Code != 400 {
			t.Fatal("未拒绝无效条件", v)
		}
	}
	if planCall(h, "/api/ip-history", obj{"id": 1, "days": 7}, false).Code != 401 || planCall(h, "/api/ip-history", obj{"id": 3, "days": 7}, true).Code != 404 || strings.Contains(planCall(h, "/api/list", nil, true).Body.String(), "192.0.2.") {
		t.Fatal("来源泄露或权限异常")
	}
	r := reportFor(t, h, input{ID: 1, Days: 7})
	if r.Count != 12 || len(r.Items) != 10 || r.Items[0].Up != 12 || r.Total.Up != 78 || r.Sampled {
		t.Fatal("第一页结果错误", r)
	}
	r = reportFor(t, h, input{ID: 1, Days: 7, Page: 1})
	if len(r.Items) != 2 || r.Items[0].Up != 2 || r.Total.Up != 78 {
		t.Fatal("后续页结果错误", r)
	}
	var cleaned int64
	pruneIPHistory(h.db, now, &cleaned)
	var old, all int
	must(h.db.QueryRow("SELECT (SELECT COUNT(*) FROM ip_daily WHERE day<?),(SELECT COUNT(*) FROM daily)", d-89).Scan(&old, &all))
	if r = reportFor(t, h, input{ID: 1, Days: 90}); r.Total.Up != 128 || !r.Sampled || old != 0 || all != 1 {
		t.Fatal("保留期或全组历史异常", r)
	}
}

// 使用独立进程的控制协议模拟旧版快照、Web 重启、新代理接管与短连接归账。
func TestIPHistoryBridge(t *testing.T) {
	dir, err := os.MkdirTemp(".", "ip-test-")
	must(err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "data.db")
	sock := filepath.Join(dir, "local.sock")
	node := &hub{db: openDatabase(path), engine: &fakeEngine{}}
	defer node.db.Close()
	_, err = node.db.Exec(`INSERT INTO kv VALUES('guest','{"Public":"test","Short":"test","SS":"test"}')`)
	must(err)
	ln, err := net.Listen("unix", sock)
	must(err)
	var native atomic.Bool
	// 旧版控制接口没有自动计量的能力标记，报文格式保持不变。
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := httptest.NewRecorder()
		controlHandler{node}.ServeHTTP(out, r)
		if native.Load() {
			w.Header().Set("X-NodeHub-IP-History", out.Header().Get("X-NodeHub-IP-History"))
		}
		w.WriteHeader(out.Code)
		_, _ = w.Write(out.Body.Bytes())
	})}
	// 隔离环境内启动控制套接字。
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	web, err := openWeb(path, "127.0.0.1", digest("test"), sock)
	must(err)
	historyGroup(t, web)
	var closed atomic.Bool
	addr := netip.MustParseAddr("192.0.2.14")
	a := node.meters.admit("guest-1", &closed, addr, nil)
	// 每次采样都经由真实套接字，检查是否进入正确的兼容状态。
	sample := func(wantNative bool) {
		t.Helper()
		if got, err := web.sampleLegacy(sock); err != nil || got != wantNative {
			t.Fatal("兼容采集状态错误", got, err)
		}
	}
	a.take(800, false, false)
	sample(false)
	a.take(51, false, false)
	sample(false)
	sample(false)
	if r := reportFor(t, web, input{ID: 1, Days: 1}); r.Total.Up != 51 || !r.Sampled || !a.allowed() {
		t.Fatal("初始基线或重复采样异常", r)
	}
	web.remote.http.CloseIdleConnections()
	must(web.db.Close())
	a.take(25, false, false)
	web, err = openWeb(path, "127.0.0.1", digest("test"), sock)
	must(err)
	defer web.db.Close()
	defer web.remote.http.CloseIdleConnections()
	web.sessions[digest("local")] = time.Now().Unix() + 600
	sample(false)
	a.release()
	b := node.meters.admit("guest-1", &closed, addr, nil)
	b.take(20, true, false)
	b.paid(20, 19)
	sample(false)
	if r := reportFor(t, web, input{ID: 1, Days: 7}); r.Total != (traffic{76, 19}) || planFor(web, 1).Up != 0 {
		t.Fatal("重启或重连导致漏记、重复或错误扣量", r)
	}
	// 旧代理只写全组数据，模拟其退出并交接给新版。
	node.meters.accounts[1].Sources = nil
	must(node.settle(time.Now().Unix(), false))
	native.Store(true)
	b.take(17, false, false)
	sample(true)
	b.release()
	must(node.settle(time.Now().Unix(), false))
	if r := reportFor(t, web, input{ID: 1, Days: 7}); r.Total != (traffic{93, 19}) || planFor(web, 1).Up != 893 || !r.Sampled {
		t.Fatal("原生接管重复记账或漏记", r)
	}
}
