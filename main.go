// NodeHub 通过 HTTPS 分发节点配置并管理邀请和授权。
package main

import (
	stdcipher "crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log"
	_ "modernc.org/sqlite"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const databasePath = "/var/lib/nodehub/nodehub.db"
const controlPath = "/run/nodehub-engine/control.sock"
const adminCookie = "__Host-nodehub"

type hub struct {
	nodes         nodeMonitor
	health        *sql.DB
	remote        *controlClient
	activeUsers   map[int64]string
	vault         stdcipher.AEAD
	db            *sql.DB
	origin, admin string
	mu            sync.Mutex
	sessions      map[string]int64
	tries         map[string]int
	window        int64
	engine        engine
	meters        ledger
}
type guest struct {
	Occupancy       slotCount `json:"occupancy"`
	Connections     int       `json:"connections"`
	ConnectionLimit int       `json:"connectionLimit"`
	Plan            plan      `json:"plan"`
	ID              int64     `json:"id"`
	Name            string    `json:"name"`
	Platform        string    `json:"platform"`
	Mode            string    `json:"mode"`
	Expires         int64     `json:"expires"`
	Quota           int       `json:"quota"`
	Used            int       `json:"used"`
	Disabled        bool      `json:"disabled"`
	Revoked         bool      `json:"revoked"`
	Created         int64     `json:"created"`
	CanScan         bool      `json:"canScan"`
}
type event struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Client string `json:"client"`
	At     int64  `json:"at"`
}
type input struct {
	Hours                                       int
	Address, Date                               string
	Days, Page                                  int
	Slots                                       *slotRule
	PeerID                                      uint64
	NewPassword, ConfirmPassword                string
	SubscriptionID                              int64
	ConnectionLimit                             *int
	Shared                                      bool
	Policy                                      *terms
	Action                                      string
	Amount, Revision                            int64
	Name, Password, Code, Platform, Mode, Token string
	Minutes, Quota                              int
	ID                                          int64
}

// 邀请只存摘要。长期订阅使用摘要校验，并单独加密保存供管理员再次查看。
func openHub(path, origin, admin string) *hub {
	db := openDatabase(path)
	return &hub{vault: openSubscriptionStore(db, path), db: db, origin: origin, admin: loadAdminPassword(db, admin), sessions: map[string]int64{}, tries: map[string]int{}}
}

// 两个进程通过 SQLite 串行提交，先取得写权限再读取，避免等待期间丢失另一进程提交的增量。
func openDatabase(path string) *sql.DB {
	dsn := path
	if path != ":memory:" {
		dsn += "?_txlock=immediate&_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open("sqlite", dsn)
	must(err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 PRAGMA journal_mode=WAL;
 PRAGMA busy_timeout=3000;
 CREATE TABLE IF NOT EXISTS guest(
 id INTEGER PRIMARY KEY,name TEXT NOT NULL,platform TEXT NOT NULL,mode TEXT NOT NULL,
 token TEXT UNIQUE NOT NULL,pin TEXT NOT NULL,expires INTEGER NOT NULL,quota INTEGER NOT NULL,
 used INTEGER DEFAULT 0,disabled INTEGER DEFAULT 0,revoked INTEGER DEFAULT 0,created INTEGER NOT NULL,
 uuid TEXT NOT NULL,psk TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS grant_token(token TEXT PRIMARY KEY,uid INTEGER NOT NULL,client TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS file_claim(token TEXT PRIMARY KEY,uid INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS scan_alias(token TEXT PRIMARY KEY,invitation TEXT UNIQUE NOT NULL);
 CREATE TABLE IF NOT EXISTS events(id INTEGER PRIMARY KEY,uid INTEGER,kind TEXT,client TEXT,at INTEGER);
 CREATE TABLE IF NOT EXISTS kv(k TEXT PRIMARY KEY,v TEXT);
 `)
	must(err)
	migratePlans(db)
	migrateIPHistory(db)
	return db
}

// 启动或事务异常交给上层统一处理，不向访问者返回内部细节。
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// 为不可预测的长令牌生成索引。
func digest(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }

// 使用标准库进行固定时间比较。
func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// 统一输出接口结果。
func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// 前端只接收简短可读的错误。
func fail(w http.ResponseWriter, status int, msg string) {
	send(w, status, map[string]string{"error": msg})
}

// 调用方持锁，按地址和分享令牌分别限制尝试次数。
func (h *hub) limited(key string, max int) bool {
	now := time.Now().Unix() / 600
	if h.window != now {
		h.tries = map[string]int{}
		h.window = now
	}
	if len(h.tries) > 20000 {
		return true
	}
	h.tries[key]++
	return h.tries[key] > max
}

// 只允许站点同源表单，禁止第三方嵌套页面和缓存敏感响应。
func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
	defer func() {
		if recover() != nil {
			log.Print("接口处理异常")
			fail(w, 500, "操作未完成，请稍后再试")
		}
	}()
	if "https://"+r.Host != h.origin {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch {
		case r.URL.Path == "/" || r.URL.Path == "/s/" || r.URL.Path == "/admin":
			http.ServeFile(w, r, "dist/index.html")
		case strings.HasPrefix(r.URL.Path, "/assets/") && filepath.Base(r.URL.Path) == strings.TrimPrefix(r.URL.Path, "/assets/"):
			http.ServeFile(w, r, "dist/assets/"+filepath.Base(r.URL.Path))
		case strings.HasPrefix(r.URL.Path, "/sub/"):
			h.mu.Lock()
			defer h.mu.Unlock()
			h.download(w, r)
		case strings.HasPrefix(r.URL.Path, "/import/"):
			h.mu.Lock()
			defer h.mu.Unlock()
			h.direct(w, r)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method != "POST" || r.Header.Get("Origin") != h.origin || r.Header.Get("Content-Type") != "application/json" {
		fail(w, 403, "请从站内操作")
		return
	}
	var in input
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		fail(w, 400, "请求格式错误")
		return
	}
	h.mu.Lock()
	// 节点采样只在鉴权时持有管理锁，读取系统状态时不阻塞订阅、领取和管理操作。
	if r.URL.Path == "/api/nodes" || r.URL.Path == "/api/node-history" {
		_, ok := h.session(r, time.Now().Unix())
		h.mu.Unlock()
		if !ok {
			fail(w, 401, "请登录管理后台")
			return
		}
		if r.URL.Path == "/api/node-history" {
			h.nodeHistory(w, r, in)
		} else {
			h.nodeStatus(w)
		}
		return
	}
	defer h.mu.Unlock()
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	now := time.Now().Unix()
	p := r.URL.Path
	switch p {
	case "/api/login":
		if h.limited("login"+ip, 10) {
			fail(w, 429, "尝试过多，请十分钟后再试")
			return
		}
		if !h.validPassword(in.Password) {
			fail(w, 401, "管理密码不正确")
			return
		}
		for k, v := range h.sessions {
			if v <= now {
				delete(h.sessions, k)
			}
		}
		key := rand.Text() + rand.Text()
		h.sessions[digest(key)] = now + 28800
		http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: key, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: 28800})
		send(w, 200, true)
		return
	case "/api/info", "/api/redeem":
		if h.limited("public"+ip, 100) && !h.bulkAllowed(ip, in.Token) {
			fail(w, 429, "访问频繁，请稍后再试")
			return
		}
		h.claim(w, in, p == "/api/redeem", "")
		return
	}
	key, ok := h.session(r, now)
	if !ok {
		fail(w, 401, "请登录管理后台")
		return
	}
	switch p {
	case "/api/password":
		h.changePassword(w, in, ip)
	case "/api/logout":
		delete(h.sessions, key)
		http.SetCookie(w, &http.Cookie{Name: adminCookie, Path: "/", Secure: true, HttpOnly: true, MaxAge: -1})
		send(w, 200, true)
	case "/api/list":
		if !h.flushRuntime(w) {
			return
		}
		if h.remote == nil {
			must(h.settle(time.Now().Unix(), false))
		}
		h.list(w)
	case "/api/manage":
		h.manage(w, in)
	case "/api/peers":
		if h.remote != nil {
			h.remote.forward(w, "peers", input{ID: in.ID, PeerID: in.PeerID, Action: in.Action})
			return
		}
		h.peers(w, in)
	case "/api/connections":
		if h.remote != nil {
			h.remote.forward(w, "counts", input{Action: in.Action})
			return
		}
		if in.Action == "summary" {
			send(w, 200, h.meters.summary())
			return
		}
		send(w, 200, h.meters.sharedCounts())
	case "/api/subscriptions":
		h.subscriptions(w, in)
	case "/api/history":
		h.history(w, in.ID)
	case "/api/ip-history":
		h.ipHistory(w, in)
	case "/api/create":
		h.create(w, in)
	case "/api/scan":
		h.resendScan(w, in.ID)
	case "/api/revoke", "/api/disable", "/api/replace":
		h.change(w, p, in)
	default:
		http.NotFound(w, r)
	}
}

// 调用方持有管理锁。过期或缺失的 Cookie 不允许读取后台状态。
func (h *hub) session(r *http.Request, now int64) (string, bool) {
	c, err := r.Cookie(adminCookie)
	if err != nil {
		return "", false
	}
	key := digest(c.Value)
	return key, h.sessions[key] > now
}
