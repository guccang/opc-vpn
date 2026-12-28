// 管理员可自行更换登录密码。数据库记录优先于部署时的初始密码。
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// 只在首次改密前接受环境变量中的初始凭据，已有记录损坏时禁止回退。
func loadAdminPassword(db *sql.DB, initial string) string {
	var saved string
	err := db.QueryRow("SELECT v FROM kv WHERE k='admin-password'").Scan(&saved)
	if err == sql.ErrNoRows {
		return initial
	}
	must(err)
	if !strings.HasPrefix(saved, "argon2id-v1:") {
		return ""
	}
	return saved
}

// 版本号绑定派生参数，每次修改使用新的随机盐。
func adminHash(password, salt string) string {
	key := argon2.IDKey([]byte(password), []byte(salt), 3, 32*1024, 2, 32)
	return "argon2id-v1:" + salt + ":" + hex.EncodeToString(key)
}

// 兼容部署时的初始摘要，改密后只校验新记录。
func (h *hub) validPassword(password string) bool {
	if len(h.admin) == 64 && !strings.Contains(h.admin, ":") {
		return equal(digest(password), h.admin)
	}
	parts := strings.Split(h.admin, ":")
	return len(parts) == 3 && parts[0] == "argon2id-v1" && len(parts[1]) >= 16 && equal(adminHash(password, parts[1]), h.admin)
}

// 由已登录管理员提交，持有请求互斥锁。写入成功才替换登录凭据并注销全部会话。
func (h *hub) changePassword(w http.ResponseWriter, in input, ip string) {
	if h.limited("change-password"+ip, 10) {
		fail(w, 429, "尝试过多，请十分钟后再试")
		return
	}
	if !h.validPassword(in.Password) {
		fail(w, 403, "当前密码不正确")
		return
	}
	next := in.NewPassword
	if next != in.ConfirmPassword {
		fail(w, 400, "两次输入的新密码不一致")
		return
	}
	if utf8.RuneCountInString(next) < 15 || utf8.RuneCountInString(next) > 128 || strings.TrimSpace(next) != next {
		fail(w, 400, "新密码需为 15 至 128 个字符，首尾不能有空白")
		return
	}
	if next == in.Password {
		fail(w, 400, "新密码不能与当前密码相同")
		return
	}
	saved := adminHash(next, rand.Text())
	if _, err := h.db.Exec("INSERT INTO kv(k,v) VALUES('admin-password',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", saved); err != nil {
		fail(w, 500, "保存失败，原密码仍然有效")
		return
	}
	h.admin = saved
	clear(h.sessions)
	http.SetCookie(w, &http.Cookie{Name: "__Host-nodehub", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	send(w, 200, true)
}
