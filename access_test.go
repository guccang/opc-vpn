// 使用内存数据库和模拟访客进程验证授权生命周期，测试不需要真实服务器。
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeEngine struct {
	service
	active int
}

// 统计有效授权以验证停用效果。
func (f *fakeEngine) sync(r reader) error {
	rows, e := r.Query("SELECT COUNT(*) FROM guest g JOIN plans p ON p.uid=g.id WHERE used>0 AND disabled=0 AND p.state='active'")
	if e != nil {
		return e
	}
	defer rows.Close()
	rows.Next()
	return rows.Scan(&f.active)
}

// 校验并发兑换限额、临时入口失效、重复下载、停用和鉴权。
func TestInviteLifecycle(t *testing.T) {
	const base = "https://127.0.0.1:8443"
	h := openHub(":memory:", base, digest("test-password"))
	defer h.db.Close()
	e := &fakeEngine{}
	h.engine = e
	var cookie *http.Cookie
	// 发送同源请求，不接触线上数据。
	call := func(method, path string, data obj) *httptest.ResponseRecorder {
		b, _ := json.Marshal(data)
		r := httptest.NewRequest(method, base+path, bytes.NewReader(b))
		r.Header.Set("Origin", base)
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if call("POST", "/api/list", nil).Code != 401 {
		t.Fatal("后台未鉴权")
	}
	cookie = call("POST", "/api/login", obj{"password": "test-password"}).Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly {
		t.Fatal("会话保护")
	}
	data := obj{"name": "测试", "minutes": 10, "quota": 1, "mode": "both", "platform": "auto", "code": "123456"}
	rec := call("POST", "/api/create", data)
	var invite struct{ URL string }
	must(json.Unmarshal(rec.Body.Bytes(), &invite))
	tok := strings.TrimPrefix(invite.URL, base+"/s/#")
	claim := obj{"token": tok, "platform": "android", "code": "222222"}
	if call("POST", "/api/info", claim).Code != 200 || call("POST", "/api/redeem", claim).Code != 403 {
		t.Fatal("预览和提取码")
	}
	claim["code"] = "123456"
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- call("POST", "/api/redeem", claim) }()
	}
	wg.Wait()
	close(results)
	success := 0
	var sub struct{ URL string }
	for r := range results {
		if r.Code == 200 {
			success++
			must(json.Unmarshal(r.Body.Bytes(), &sub))
		} else if r.Code != 410 {
			t.Fatal(r.Code)
		}
	}
	if success != 1 || e.active != 1 {
		t.Fatal("重复兑换")
	}
	path := strings.TrimPrefix(sub.URL, base)
	if call("HEAD", path+"?download=1", nil).Code != 200 || call("GET", path+"?download=1", nil).Code != 200 || call("GET", path+"?download=1", nil).Code != 410 {
		t.Fatal("单次文件限额错误")
	}
	call("POST", "/api/revoke", obj{"id": 1})
	for i := 0; i < 2; i++ {
		w := call("GET", path, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "SS2022") {
			t.Fatal("订阅无法刷新")
		}
	}
	if strings.Contains(call("POST", "/api/list", nil).Body.String(), tok) {
		t.Fatal("后台泄露令牌")
	}
	if call("POST", "/api/disable", obj{"id": 1}).Code != 200 || call("GET", path, nil).Code != 404 || e.active != 0 {
		t.Fatal("禁用未生效")
	}
	data["id"] = 2
	call("POST", "/api/create", data)
	resp := call("POST", "/api/replace", data)
	must(json.Unmarshal(resp.Body.Bytes(), &invite))
	claim["token"] = strings.TrimPrefix(invite.URL, base+"/s/#")
	_, err := h.db.Exec("UPDATE guest SET expires=0 WHERE id=2")
	must(err)
	if call("POST", "/api/redeem", claim).Code != 410 {
		t.Fatal("已过期邀请仍可用")
	}
}
