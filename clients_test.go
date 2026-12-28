// 多客户端分发测试，使用独立的内存数据库和无网络模拟引擎。
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// 验证客户端格式、跨平台限制、补发和有提取码的网页领取。
func TestClientShare(t *testing.T) {
	const base = "https://127.0.0.1:8443"
	h := openHub(":memory:", base, "")
	defer h.db.Close()
	h.engine = &fakeEngine{service: service{host: "192.0.2.1"}}
	h.sessions[digest("session")] = time.Now().Unix() + 60
	// 测试请求按用途区分管理操作和匿名领取。
	call := func(method, path string, data obj) *httptest.ResponseRecorder {
		b, _ := json.Marshal(data)
		r := httptest.NewRequest(method, base+strings.TrimPrefix(path, base), bytes.NewReader(b))
		if method == "POST" {
			r.Header.Set("Origin", base)
			r.Header.Set("Content-Type", "application/json")
			if path != "/api/redeem" {
				r.AddCookie(&http.Cookie{Name: "__Host-nodehub", Value: "session"})
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	type link struct{ URL, QR, Install string }
	type invite struct {
		URL, DirectURL string
		Formats        map[string]link
	}
	// 创建邀请后检查是否仅返回允许的格式。
	create := func(client, pin string, quota int) invite {
		r := call("POST", "/api/create", obj{"name": "测试", "platform": client, "minutes": 5, "quota": quota, "mode": "both", "code": pin})
		var v invite
		must(json.Unmarshal(r.Body.Bytes(), &v))
		return v
	}
	formats := []string{"android", "windows", "mac", "v2rayng", "stash", "ios", "generic"}
	a := create("auto", "", 7)
	if len(a.Formats) != 7 {
		t.Fatal("缺少自动识别选项")
	}
	for i, c := range formats {
		d := a.Formats[c]
		if !strings.HasPrefix(d.URL, base+"/import/") || d.QR == "" {
			t.Fatal(c)
		}
		if c == rocket {
			s := "sub://" + base64.StdEncoding.EncodeToString([]byte(d.URL))
			if d.QR != qrData(s) || d.Install != "shadowrocket://add/"+s {
				t.Fatal(c)
			}
		} else if c != generic {
			u, err := url.Parse(d.Install)
			must(err)
			expected := "clash"
			if c == ng {
				expected = "v2rayng"
			} else if c == stash {
				expected = "stash"
			}
			if u.Scheme != expected || u.Query().Get("url") != d.URL || u.Host != "install-config" {
				t.Fatal(c)
			}
		}
		w := call("GET", d.URL, nil)
		if w.Code != 200 {
			t.Fatalf("%s %d", c, w.Code)
		}
		body := w.Body.String()
		if c == rocket || c == ng {
			b, e := base64.StdEncoding.DecodeString(body)
			must(e)
			body = string(b)
		}
		if extension(c) == ".txt" {
			if !strings.HasPrefix(body, "vless://") || !strings.Contains(body, "\nss://") || !strings.Contains(body, ":9443?") || !strings.Contains(body, ":8389#") {
				t.Fatal(c)
			}
		} else if c == stash {
			if !strings.Contains(body, "\"sni\":") || strings.Contains(body, "GEOSITE") || strings.Contains(body, "proxy-providers:") {
				t.Fatal(c)
			}
		} else if !strings.Contains(body, "proxy-providers:") || !strings.Contains(body, "/sub/") {
			t.Fatal(c)
		}
		v := create(c, "", 1)
		if len(v.Formats) != 1 || v.Formats[c].URL != v.DirectURL {
			t.Fatal(c)
		}
		key := strings.TrimPrefix(v.URL, base+"/s/#")
		wrong := "generic"
		if c == "generic" {
			wrong = "android"
		}
		if call("GET", importPath(key, wrong), nil).Code != 403 {
			t.Fatal("越权", c)
		}
		re := call("POST", "/api/scan", obj{"id": 2 + 2*i})
		var newInvite invite
		must(json.Unmarshal(re.Body.Bytes(), &newInvite))
		if len(newInvite.Formats) != 1 || newInvite.Formats[c].URL == "" {
			t.Fatal("补发", c)
		}
		if c == generic {
			cards := call("GET", newInvite.DirectURL+"?cards=1", nil)
			if strings.Count(cards.Body.String(), "data:image/png") != 2 {
				t.Fatal("节点码数量")
			}
		} else {
			download := call("GET", newInvite.DirectURL+"?offline=1", nil)
			if download.Code != 200 || !strings.HasSuffix(download.Header().Get("Content-Disposition"), extension(c)) || strings.Contains(download.Body.String(), "/sub/") {
				t.Fatal("离线", c)
			}
		}
		p := create(c, "123456", 1)
		tok := strings.TrimPrefix(p.URL, base+"/s/#")
		if len(p.Formats) != 0 || call("GET", importPath(tok, c), nil).Code != 403 {
			t.Fatal("提取码", c)
		}
		ok := call("POST", "/api/redeem", obj{"token": tok, "code": "123456", "platform": c})
		var sub link
		must(json.Unmarshal(ok.Body.Bytes(), &sub))
		if !strings.HasPrefix(sub.URL, base+"/sub/") || call("GET", sub.URL, nil).Code != 200 || call("GET", sub.URL, nil).Code != 200 {
			t.Fatal("订阅", c)
		}
	}
	if call("GET", a.DirectURL, nil).Code != 410 {
		t.Fatal("所有客户端应共享限额")
	}
	for _, p := range []string{"/import/auto/x.yaml", "/import/ios/x.yaml", "/import/bad/x.txt", "/import/win/d/x.yaml"} {
		if call("GET", p, nil).Code != 404 {
			t.Fatal(p)
		}
	}
}

// 生成单线路时，不能把没有分配的节点暴露给用户。
func TestClientSingleMode(t *testing.T) {
	e := &service{host: "192.0.2.1"}
	for _, client := range []string{ng, rocket, generic, stash, meta, "windows", "mac"} {
		for _, mode := range []string{"reality", "ss"} {
			b, _ := e.profile(client, mode, "id", "key", true, "")
			if strings.Contains(b, "9443") != (mode == "reality") || strings.Contains(b, "8389") != (mode == "ss") {
				t.Fatal(client, mode)
			}
		}
	}
}
