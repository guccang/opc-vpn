// 授权期限、分设备流量、周期恢复和迁移的内存测试，不接触生产站点。
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testOrigin = "https://127.0.0.1:8443"

// 构造测试会话，明确区分管理接口和匿名订阅请求。
func planCall(h *hub, path string, data obj, admin bool) *httptest.ResponseRecorder {
	method := "POST"
	if strings.HasPrefix(path, "/sub/") || strings.HasPrefix(path, "/import/") {
		method = "GET"
	}
	b, _ := json.Marshal(data)
	r := httptest.NewRequest(method, testOrigin+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", testOrigin)
	if admin {
		r.AddCookie(&http.Cookie{Name: "__Host-nodehub", Value: "local"})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// 创建临时邀请和独立个人订阅，返回内部令牌供测试复用。
func newSubscriber(t *testing.T, h *hub, v terms) (string, string) {
	t.Helper()
	h.sessions[digest("local")] = time.Now().Unix() + 600
	a := planCall(h, "/api/create", obj{"name": "测试", "minutes": 5, "quota": 3, "platform": "auto", "mode": "both", "policy": v}, true)
	var result struct{ URL string }
	must(json.Unmarshal(a.Body.Bytes(), &result))
	token := strings.TrimPrefix(result.URL, testOrigin+"/s/#")
	b := planCall(h, "/api/redeem", obj{"token": token, "platform": "android"}, false)
	if a.Code != 200 || b.Code != 200 {
		t.Fatal(a.Code, b.Code)
	}
	must(json.Unmarshal(b.Body.Bytes(), &result))
	return token, strings.TrimPrefix(result.URL, testOrigin)
}

// 直接读取落盘的授权，不在断言中隐式触发时钟结算。
func planFor(h *hub, id int64) plan {
	var p plan
	must(h.db.QueryRow("SELECT "+planColumns+" FROM plans p WHERE uid=?", id).Scan(p.fields()...))
	return p
}

// 认证、计量、重置、过期、人工暂停及追加额度必须作用于同一用户的所有入口。
func TestPlanLifecycle(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	e := &fakeEngine{}
	h.engine = e
	token, path := newSubscriber(t, h, terms{Days: 7, Cap: 100, Reset: "30d"})
	_, other := newSubscriber(t, h, terms{})
	first := planFor(h, 1)
	if first.Until-first.Activated != 7*daySeconds || first.State != "active" || first.NextReset-first.Activated != 30*daySeconds || e.active != 2 {
		t.Fatal(first)
	}
	if planCall(h, "/api/manage", obj{}, false).Code != 401 || planCall(h, "/api/history", obj{}, false).Code != 401 {
		t.Fatal("管理鉴权")
	}
	// 每次编辑带版本，避免多个后台页面互相覆盖。
	edit := func(action string, amount int64, v *terms) {
		t.Helper()
		r := planCall(h, "/api/manage", obj{"action": action, "id": 1, "revision": planFor(h, 1).Revision, "amount": amount, "policy": v}, true)
		if r.Code != 200 {
			t.Fatal(action, r.Code, r.Body.String())
		}
	}
	var closed atomic.Bool
	a, b := h.meters.connect("guest-1", &closed), h.meters.connect("guest-1", &closed)
	if a == nil || b == nil || a.take(30, false, false) != 30 || b.take(60, true, false) != 60 {
		t.Fatal("多设备扣量")
	}
	b.paid(60, 50)
	must(h.settle(time.Now().Unix(), false))
	sub := planCall(h, path, nil, false)
	if sub.Code != 200 || !strings.Contains(sub.Header().Get("Subscription-Userinfo"), "upload=30; download=50; total=100; expire=") {
		t.Fatal("订阅用量")
	}
	if a.take(21, false, true) != 0 || b.take(21, false, false) != 20 || a.allowed() {
		t.Fatal("数据包边界或流量上限")
	}
	if planCall(h, importPath(token, meta), nil, false).Code != 403 || planCall(h, path, nil, false).Code != 403 {
		t.Fatal("尚未落盘的超额应立即拦截")
	}
	var used int
	must(h.db.QueryRow("SELECT used FROM guest WHERE id=1").Scan(&used))
	if used != 1 {
		t.Fatal("超额兑换消耗了邀请次数")
	}
	must(h.settle(time.Now().Unix(), false))
	p := planFor(h, 1)
	if p.State != "exhausted" || p.Up != 50 || p.Down != 50 || p.Last == 0 || e.active != 1 {
		t.Fatal(p)
	}
	if planCall(h, path, nil, false).Code != 403 || planCall(h, importPath(token, meta), nil, false).Code != 403 || planCall(h, other, nil, false).Code != 200 {
		t.Fatal("超额隔离")
	}
	edit("pause", 0, nil)
	edit("topup", 200, nil)
	if e.active != 1 || planFor(h, 1).State != "paused" {
		t.Fatal("充值不应解除手动暂停")
	}
	edit("resume", 0, nil)
	if e.active != 2 || planCall(h, path, nil, false).Code != 200 {
		t.Fatal("恢复后原订阅失效")
	}
	edit("save", 0, &terms{Until: time.Now().Unix() - 1, Cap: 90})
	if planFor(h, 1).State != "expired" || e.active != 1 {
		t.Fatal("到期")
	}
	edit("renew", 30, nil)
	if planFor(h, 1).State != "exhausted" || e.active != 1 {
		t.Fatal("续期不应重置额度")
	}
	edit("clear", 0, nil)
	p = planFor(h, 1)
	if p.Up+p.Down != 0 || p.State != "active" || p.Until < time.Now().Unix()+29*daySeconds || e.active != 2 {
		t.Fatal("清零", p)
	}
	history := planCall(h, "/api/history", obj{"id": 1}, true)
	if !strings.Contains(history.Body.String(), `"total":{"up":50,"down":50}`) {
		t.Fatal(history.Body.String())
	}
	if planCall(h, "/api/manage", obj{"id": 1, "action": "pause", "revision": 1}, true).Code != 409 {
		t.Fatal("过期版本")
	}
	a = h.meters.connect("guest-1", &closed)
	if a.take(20, false, false) != 20 {
		t.Fatal("重新使用")
	}
	r := planCall(h, "/api/replace", obj{"id": 1, "quota": 1, "minutes": 10}, true)
	if r.Code != 200 || planCall(h, path, nil, false).Code != 404 || a.allowed() {
		t.Fatal("旧凭据仍可用")
	}
	var inv struct{ DirectURL string }
	must(json.Unmarshal(r.Body.Bytes(), &inv))
	if planCall(h, strings.TrimPrefix(inv.DirectURL, testOrigin), nil, false).Code != 200 {
		t.Fatal("重发领取")
	}
	if x := planFor(h, 1); x.Up != 20 || x.Until != p.Until || x.Activated != p.Activated {
		t.Fatal("重发不应重置授权", x)
	}
	planCall(h, "/api/disable", obj{"id": 1}, true)
	if planCall(h, "/api/manage", obj{"id": 1, "action": "resume", "revision": p.Revision}, true).Code != 409 || e.active != 1 {
		t.Fatal("永久停用")
	}
}

// 演进虚拟时间，检查定时启用、补偿多个跨月周期和按 30 天恢复。
func TestPlanCalendar(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	e := &fakeEngine{}
	h.engine = e
	start := time.Now().Unix() + 3600
	newSubscriber(t, h, terms{Starts: start, Days: 100, Reset: "30d", Cap: 20})
	if planFor(h, 1).State != "scheduled" || e.active != 0 {
		t.Fatal("定时授权提前生效")
	}
	must(h.settle(start, false))
	if e.active != 1 {
		t.Fatal("定时启用")
	}
	var dead atomic.Bool
	h.meters.connect("guest-1", &dead).take(20, false, false)
	must(h.settle(start+100, false))
	if e.active != 0 {
		t.Fatal("超额未暂停")
	}
	must(h.settle(start+90*daySeconds, false))
	p := planFor(h, 1)
	if p.NextReset != start+120*daySeconds || p.Up != 0 || e.active != 1 {
		t.Fatal("周期重置", p)
	}
	must(h.settle(start+100*daySeconds, false))
	if e.active != 0 || planFor(h, 1).State != "expired" {
		t.Fatal("未自动到期")
	}
	date := time.Date(2028, 2, 29, 23, 59, 59, 0, china).Unix()
	monthly := plan{terms: terms{Reset: "monthly"}, Activated: date - 60}
	if monthly.next(date) != date+1 || monthly.next(date+1) != date+1+31*daySeconds {
		t.Fatal("北京时间月界")
	}
}

// 并发连接预扣总量不能越过上限，失败写入和采样窗口内的增量不能重复入账。
func TestTrafficConcurrent(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	newSubscriber(t, h, terms{Cap: 50000})
	var closed atomic.Bool
	if h.meters.connect("guest-9", &closed) != nil || h.meters.connect("", &closed) != nil {
		t.Fatal("未知用户")
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		c := h.meters.connect("guest-1", &closed)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				n := c.take(22, true, false)
				if n == 0 {
					return
				}
				c.paid(n, n)
			}
		}()
	}
	for i := 0; i < 4; i++ {
		must(h.settle(time.Now().Unix(), false))
	}
	wg.Wait()
	must(h.settle(time.Now().Unix(), false))
	p := planFor(h, 1)
	if p.Down != 50000 || p.State != "exhausted" {
		t.Fatal(p)
	}
	var sum int64
	must(h.db.QueryRow("SELECT SUM(down) FROM daily WHERE uid=1").Scan(&sum))
	if sum != 50000 {
		t.Fatal(sum)
	}
}

// 从旧版无计量表数据库升级，保留个人订阅并验证重启后不重复计费。
func TestPlanMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.db")
	h := openHub(file, testOrigin, "")
	h.engine = &fakeEngine{}
	_, sub := newSubscriber(t, h, terms{})
	_, err := h.db.Exec("DROP TABLE plans; DROP TABLE daily")
	must(err)
	must(h.db.Close())
	h = openHub(file, testOrigin, "")
	h.engine = &fakeEngine{}
	must(h.settle(time.Now().Unix(), true))
	if planCall(h, sub, nil, false).Code != 200 {
		t.Fatal("旧订阅失效")
	}
	var dead atomic.Bool
	h.meters.connect("guest-1", &dead).take(482, false, false)
	must(h.settle(time.Now().Unix(), false))
	must(h.db.Close())
	h = openHub(file, testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	must(h.settle(time.Now().Unix(), true))
	p := planFor(h, 1)
	if p.Up != 482 || p.Cap != 0 || p.Until != 0 || p.State != "active" {
		t.Fatal("迁移兼容", p)
	}
}
