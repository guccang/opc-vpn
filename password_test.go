// 使用独立测试数据库验证密码变更与旧会话失效，绝不修改服务器密码。
package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 验证首次改密、重启后登录、二次改密和订阅兼容性。
func TestAdminPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login.db")
	const old = "test-initial-password"
	const next = "本地验证用的长密码-2026-secret"
	h := openHub(path, testOrigin, digest(old))
	h.engine = &fakeEngine{}
	_, address := newSubscriber(t, h, terms{})
	h.sessions[digest("other")] = time.Now().Unix() + 60
	// 构造独立的改密请求。
	change := func(current, newPass, repeat string, admin bool) int {
		return planCall(h, "/api/password", obj{"password": current, "newPassword": newPass, "confirmPassword": repeat}, admin).Code
	}
	if change(old, next, next, false) != 401 || change("wrong", next, next, true) != 403 || change(old, next, old, true) != 400 || change(old, "a", "a", true) != 400 || change(old, old, old, true) != 400 {
		t.Fatal("验证失败")
	}
	if len(h.sessions) != 2 || !h.validPassword(old) {
		t.Fatal("错误输入影响登录")
	}
	if change(old, next, next, true) != 200 || len(h.sessions) != 0 || planCall(h, "/api/list", nil, true).Code != 401 {
		t.Fatal("未注销会话")
	}
	if strings.Contains(h.admin, next) || planCall(h, address, nil, false).Code != 200 {
		t.Fatal("储存或订阅错误")
	}
	must(h.db.Close())
	h = openHub(path, testOrigin, digest(old))
	defer h.db.Close()
	if planCall(h, "/api/login", obj{"password": old}, false).Code != 401 || planCall(h, "/api/login", obj{"password": next}, false).Code != 200 {
		t.Fatal("重启后密码不符合预期")
	}
	h.sessions[digest("local")] = time.Now().Unix() + 60
	if change(next, old, old, true) != 200 || !h.validPassword(old) || h.validPassword(next) {
		t.Fatal("再次改密失败")
	}
}

// 模拟只读数据库，保存失败时继续使用当前密码和登录会话。
func TestAdminPasswordFailure(t *testing.T) {
	h := openHub(":memory:", testOrigin, digest("original"))
	defer h.db.Close()
	h.sessions[digest("local")] = time.Now().Unix() + 60
	_, err := h.db.Exec("PRAGMA query_only=ON")
	must(err)
	const p = "only-in-local-test"
	data := obj{"password": "original", "newPassword": p, "confirmPassword": p}
	if planCall(h, "/api/password", data, true).Code != 500 || !h.validPassword("original") || len(h.sessions) != 1 {
		t.Fatal("写入失败没有保留原状态")
	}
}
