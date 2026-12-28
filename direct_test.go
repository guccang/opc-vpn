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

// 同一批补发链接可从浏览器和客户端两种入口领取，替换只影响先前补发的入口。
func TestResendWebAndDirect(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	original, direct := sharedInvite(t, h, "")
	type reply struct {
		URL, WebQR, DirectURL, QR string
		Resent                    bool
		Expires                   int64
		ConnectionLimit           int
	}
	// 只用管理员会话补发，并验证两种二维码都使用同一个新令牌。
	resend := func() reply {
		t.Helper()
		r := planCall(h, "/api/scan", obj{"id": 1}, true)
		var x reply
		must(json.Unmarshal(r.Body.Bytes(), &x))
		alias := strings.TrimPrefix(x.URL, testOrigin+"/s/#")
		if r.Code != 200 || !x.Resent || x.ConnectionLimit != 20 || alias == original || alias == "" || x.WebQR != qrData(x.URL) || x.QR != qrData(x.DirectURL) || x.DirectURL != testOrigin+importPath(alias, meta) {
			t.Fatal("补发的直扫和网页入口不匹配")
		}
		return x
	}
	a := resend()
	request := obj{"token": strings.TrimPrefix(a.URL, testOrigin+"/s/#"), "platform": "windows"}
	// 同一网络下超过普通网页频率的共享预览也应正常，预览不可启动授权。
	for i := 0; i < 110; i++ {
		if r := planCall(h, "/api/info", request, false); r.Code != 200 || !strings.Contains(r.Body.String(), `"shared":true`) {
			t.Fatal("补发网页预览", i, r.Code)
		}
	}
	if planFor(h, 1).Activated != 0 {
		t.Fatal("预览启动了授权")
	}
	r := planCall(h, "/api/redeem", request, false)
	var sub struct{ URL string }
	must(json.Unmarshal(r.Body.Bytes(), &sub))
	if r.Code != 200 || !strings.HasPrefix(sub.URL, testOrigin+"/sub/") || planCall(h, strings.TrimPrefix(a.DirectURL, testOrigin), nil, false).Code != 200 {
		t.Fatal("补发入口兑换失败")
	}
	b := resend()
	if a.Expires != b.Expires || a.URL == b.URL || planCall(h, "/api/redeem", request, false).Code == 200 || planCall(h, strings.TrimPrefix(a.DirectURL, testOrigin), nil, false).Code != 410 {
		t.Fatal("旧补发仍有效或有效期变化")
	}
	request["token"] = strings.TrimPrefix(b.URL, testOrigin+"/s/#")
	if planCall(h, "/api/info", request, false).Code != 200 || planCall(h, "/api/info", obj{"token": original}, false).Code != 200 || planCall(h, direct, nil, false).Code != 200 {
		t.Fatal("新补发或原始邀请受损")
	}
	if planCall(h, "/api/revoke", obj{"id": 1}, true).Code != 200 || planCall(h, "/api/redeem", request, false).Code == 200 || planCall(h, strings.TrimPrefix(sub.URL, testOrigin), nil, false).Code != 200 {
		t.Fatal("撤销入口时未正确保留已兑换订阅")
	}
}

// 指定应用和兑换次数对补发网页同样有效，访问网页不能绕过原始邀请的限制。
func TestResendRestrictedWeb(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	h.sessions[digest("local")] = time.Now().Unix() + 120
	r := planCall(h, "/api/create", obj{"name": "指定安卓", "minutes": 5, "platform": meta, "quota": 1, "mode": "both"}, true)
	var original, alias struct{ URL, DirectURL string }
	must(json.Unmarshal(r.Body.Bytes(), &original))
	r = planCall(h, "/api/scan", obj{"id": 1}, true)
	must(json.Unmarshal(r.Body.Bytes(), &alias))
	in := obj{"token": strings.TrimPrefix(alias.URL, testOrigin+"/s/#"), "platform": "mac"}
	if planCall(h, "/api/redeem", in, false).Code != 400 {
		t.Fatal("补发网页绕过客户端限制")
	}
	in["platform"] = meta
	if planCall(h, "/api/redeem", in, false).Code != 200 || planCall(h, strings.TrimPrefix(original.DirectURL, testOrigin), nil, false).Code != 410 || planCall(h, strings.TrimPrefix(alias.DirectURL, testOrigin), nil, false).Code != 410 {
		t.Fatal("补发和原邀请未共用领取次数")
	}
}
