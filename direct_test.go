// 只验证二维码与网页兑换的交互，不连接生产站点。
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// 直扫必须直接返回配置，受限邀请不能改写路径绕过提取码。
func TestAndroidDirect(t *testing.T) {
	const base = "https://127.0.0.1:8443"
	h := openHub(":memory:", base, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	h.sessions[digest("test")] = time.Now().Unix() + 200
	// 构造管理员或匿名请求，临时码的获取不能依赖浏览器会话。
	call := func(method, path string, data obj, preview bool) *httptest.ResponseRecorder {
		b, _ := json.Marshal(data)
		req := httptest.NewRequest(method, base+path, bytes.NewReader(b))
		if method == "POST" {
			req.Header.Set("Origin", base)
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "__Host-nodehub", Value: "test"})
		}
		if preview {
			req.Header.Set("Purpose", "prefetch")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	// 返回两个入口并检查二维码内容和链接一致。
	create := func(platform, pin string, limit int) (string, string) {
		w := call("POST", "/api/create", obj{"name": "示例", "mode": "both", "platform": platform, "minutes": 5, "quota": limit, "code": pin}, false)
		var res struct{ URL, QR, WebQR, DirectURL string }
		must(json.Unmarshal(w.Body.Bytes(), &res))
		token := strings.TrimPrefix(res.URL, base+"/s/#")
		path := "/import/" + token + ".yaml"
		if res.WebQR != qrData(res.URL) {
			t.Fatal("网页码异常")
		}
		if pin == "" {
			want := platform
			if want == "auto" {
				want = meta
			}
			correct := base + importPath(token, want)
			if res.DirectURL != correct || res.QR != delivery(want, correct)["qr"] {
				t.Fatal("二维码未编码直扫地址")
			}
		} else if res.DirectURL != "" || res.QR != res.WebQR {
			t.Fatal("受限邀请签发了直扫地址")
		}
		return path, token
	}
	path, token := create("android", "", 1)
	// 补发时保留原入口，旧补发码失效，所有入口只消耗同一份额度。
	resend := func() string {
		var result struct {
			DirectURL, QR string
			Remaining     int
		}
		r := call("POST", "/api/scan", obj{"id": 1}, false)
		must(json.Unmarshal(r.Body.Bytes(), &result))
		if r.Code != 200 || result.Remaining != 1 || result.QR != qrData(result.DirectURL) {
			t.Fatal("无法补发")
		}
		return strings.TrimPrefix(result.DirectURL, base)
	}
	old := resend()
	newPath := resend()
	if call("GET", old, nil, false).Code != 410 || call("HEAD", newPath, nil, false).Code != 200 {
		t.Fatal("补发码失效策略不正确")
	}
	if call("HEAD", path, nil, false).Code != 200 || call("GET", path, nil, true).Code != 400 {
		t.Fatal("预检异常")
	}
	w := call("GET", newPath, nil, false)
	if call("POST", "/api/scan", obj{"id": 1}, false).Code != 410 {
		t.Fatal("已用完的链接仍可补发")
	}
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || !strings.Contains(w.Body.String(), "proxy-providers:") || !strings.Contains(w.Body.String(), "payload:") || strings.Contains(w.Body.String(), token) {
		t.Fatal("未返回独立配置")
	}
	sub := regexp.MustCompile("/sub/[A-Z2-7]+").FindString(w.Body.String())
	if sub == "" || call("GET", path, nil, false).Code != 410 || call("POST", "/api/redeem", obj{"token": token, "platform": "android"}, false).Code != 410 {
		t.Fatal("未共享兑换次数")
	}
	call("POST", "/api/revoke", obj{"id": 1}, false)
	for i := 0; i < 2; i++ {
		if call("GET", sub, nil, false).Code != 200 {
			t.Fatal("订阅刷新失败")
		}
	}
	call("POST", "/api/disable", obj{"id": 1}, false)
	if call("GET", sub, nil, false).Code != 404 {
		t.Fatal("停用未生效")
	}
	for _, item := range [][2]string{{"android", "123456"}, {"auto", "111111"}, {"ios", ""}, {"windows", ""}, {"mac", ""}} {
		other, _ := create(item[0], item[1], 1)
		if call("GET", other, nil, false).Code != 403 || call("GET", other+"?offline=1", nil, false).Code != 403 {
			t.Fatal("受限链接可直扫")
		}
	}
	auto, _ := create("auto", "", 1)
	if call("POST", "/api/scan", obj{"id": 2}, false).Code != 403 {
		t.Fatal("带密码的邀请不应签发直扫码")
	}
	data := call("GET", auto+"?offline=1", nil, false)
	if data.Code != 200 || strings.Contains(data.Body.String(), "/sub/") || !strings.Contains(data.Body.String(), "proxies:") {
		t.Fatal("离线文件错误")
	}
	expired, _ := create("android", "", 1)
	_, err := h.db.Exec("UPDATE guest SET expires=0")
	must(err)
	if call("GET", expired, nil, false).Code != 410 {
		t.Fatal("允许过期兑换")
	}
	concurrent, tok := create("auto", "", 1)
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				codes <- call("GET", concurrent, nil, false).Code
			} else {
				codes <- call("POST", "/api/redeem", obj{"token": tok, "platform": "android"}, false).Code
			}
		}(i)
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		if c == 200 {
			ok++
		} else if c != 410 {
			t.Fatal(c)
		}
	}
	if ok != 1 {
		t.Fatal("跨入口并发重复领取")
	}
}
