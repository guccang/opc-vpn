// 管理邀请、个人订阅、凭据更新及不含密钥的审计记录。
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"github.com/google/uuid"
	"github.com/skip2/go-qrcode"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var codePattern = regexp.MustCompile("^[0-9]{6}$")

// 口令与邀请令牌关联，令牌本身不写入数据库。
func pinHash(token, code string) string {
	if code == "" {
		return ""
	}
	return digest(token + "|" + code)
}

// 随机生成独立的 256 位 SS2022 密钥。
func newPSK() string {
	var b [32]byte
	_, err := rand.Read(b[:])
	must(err)
	return base64.StdEncoding.EncodeToString(b[:])
}

// 在服务端本地生成二维码，不使用外部二维码服务。
func qrData(url string) string {
	img, err := qrcode.Encode(url, qrcode.Medium, 360)
	must(err)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(img)
}

// 设置提取码的邀请仅允许网页验证。
func allowDirect(platform, pin string) bool {
	return pin == "" && platforms[platform]
}

// 直扫和网页共用同一份邀请的次数、过期时间和撤销状态。
func (h *hub) invitation(token, platform, pin string, expires int64, limit int, slots slotRule) obj {
	page := h.origin + "/s/#" + token
	out := obj{"url": page, "webQR": qrData(page), "expires": expires, "connectionLimit": limit, "slots": slots}
	out["qr"] = out["webQR"]
	h.directOptions(out, token, platform, pin)
	return out
}

// 补发令牌只保存摘要，网页、直导和集中领取检查均按同一原邀请查找。
const invitationKeySQL = "COALESCE((SELECT invitation FROM scan_alias WHERE token=?1),?1)"

// 大型共享邀请允许同一出口的玩家集中领取，保留对普通邀请和异常高频访问的保护。
func (h *hub) bulkAllowed(ip, token string) bool {
	if h.limited("shared"+ip, 3000) {
		return false
	}
	var shared bool
	must(h.db.QueryRow("SELECT EXISTS(SELECT 1 FROM guest WHERE token="+invitationKeySQL+" AND quota=0)", digest(token)).Scan(&shared))
	return shared
}

// 只有显式选择共享模式才允许用零表示领取不限次。旧版遗漏次数的请求仍会拒绝。
func valid(in input) bool {
	return in.Minutes >= 1 && in.Minutes <= 10080 && (in.Shared && in.Quota == 0 || !in.Shared && in.Quota >= 1 && in.Quota <= 10) && (in.Code == "" || codePattern.MatchString(in.Code))
}

// 列表中不返回可用于连接或兑换的令牌。
func (h *hub) list(w http.ResponseWriter) {
	guests := []guest{}
	var current map[int64]slotCount
	if h.remote != nil {
		if err := h.remote.call("counts", controlInput{Action: "summary"}, &current); err != nil {
			runtimeUnavailable(w)
			return
		}
	}
	events := []event{}
	rows, err := h.db.Query("SELECT g.id,g.name,g.platform,g.mode,g.expires,g.quota,g.used,g.disabled,g.revoked,g.created,g.pin=''," + planColumns + " FROM guest g JOIN plans p ON g.id=p.uid ORDER BY g.id DESC")
	must(err)
	defer rows.Close()
	for rows.Next() {
		var g guest
		must(rows.Scan(append([]any{&g.ID, &g.Name, &g.Platform, &g.Mode, &g.Expires, &g.Quota, &g.Used, &g.Disabled, &g.Revoked, &g.Created, &g.CanScan}, g.Plan.fields()...)...))
		if g.Quota == 0 {
			g.ConnectionLimit = g.Plan.ConnectionLimit
			if h.remote != nil {
				g.Occupancy = current[g.ID]
			} else {
				g.Occupancy = h.meters.occupancy(g.ID)
			}
			g.Connections = g.Occupancy.Connections
		}
		guests = append(guests, g)
	}
	must(rows.Err())
	rows, err = h.db.Query("SELECT guest.name,kind,client,at FROM events JOIN guest ON events.uid=guest.id ORDER BY events.id DESC LIMIT 200")
	must(err)
	defer rows.Close()
	for rows.Next() {
		var e event
		must(rows.Scan(&e.Name, &e.Kind, &e.Client, &e.At))
		events = append(events, e)
	}
	must(rows.Err())
	send(w, 200, map[string]any{"guests": guests, "events": events, "now": time.Now().Unix(), "defaultConnectionLimit": defaultSharedLimit, "maxConnectionLimit": maxSharedLimit})
}

// 在当前事务中写入操作事件，排除网络地址、口令和订阅内容。
func record(t *sql.Tx, id int64, kind, client string) {
	_, err := t.Exec("INSERT INTO events(uid,kind,client,at) VALUES(?,?,?,unixepoch())", id, kind, client)
	must(err)
}

// 同一邀请的所有领取共用节点凭据、授权周期和流量配额。
func (h *hub) create(w http.ResponseWriter, in input) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 48 || !platforms[in.Platform] || !valid(in) || (in.Mode != "both" && in.Mode != "reality" && in.Mode != "ss") {
		fail(w, 400, "请检查备注、节点和有效期")
		return
	}
	token := rand.Text() + rand.Text()
	now := time.Now().Unix()
	v := terms{}
	if in.Policy != nil {
		v = *in.Policy
	}
	if err := v.validate(0, now, true); err != nil {
		fail(w, 400, err.Error())
		return
	}
	slots := slotRule{Mode: "connections", MaxIPs: 10, PerIP: 500, Idle: 60}
	if in.Slots != nil {
		if err := in.Slots.check(in.Shared); err != nil {
			fail(w, 400, err.Error())
			return
		}
		slots = *in.Slots
	}
	limit, err := groupLimit(in.Shared, defaultSharedLimit, in.ConnectionLimit)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	expires := now + int64(in.Minutes)*60
	t, err := h.db.Begin()
	must(err)
	defer t.Rollback()
	r, err := t.Exec("INSERT INTO guest(name,platform,mode,token,pin,expires,quota,created,uuid,psk) VALUES(?,?,?,?,?,?,?,?,?,?)", in.Name, in.Platform, in.Mode, digest(token), pinHash(token, in.Code), expires, in.Quota, now, uuid.NewString(), newPSK())
	must(err)
	id, err := r.LastInsertId()
	must(err)
	_, err = t.Exec("INSERT INTO plans(uid,days,starts,until_at,cap,cycle,connection_limit,slot_mode,ip_max,ip_cap,ip_idle) VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, v.Days, v.Starts, v.Until, v.Cap, v.Reset, limit, slots.Mode, slots.MaxIPs, slots.PerIP, slots.Idle)
	must(err)
	kind := "创建分享"
	if in.Shared {
		kind = "创建共享授权"
	}
	record(t, id, kind, in.Platform)
	must(t.Commit())
	send(w, 200, h.invitation(token, in.Platform, in.Code, expires, limit, slots))
}

// 撤销邀请不影响旧订阅，停用与重置则立即撤销订阅和已下载的节点凭据。
func (h *hub) change(w http.ResponseWriter, p string, in input) {
	if !h.flushRuntime(w) {
		return
	}
	t, err := h.db.Begin()
	must(err)
	defer t.Rollback()
	var shared, disabled bool
	var platform string
	var limit int
	var slots slotRule
	err = t.QueryRow("SELECT g.quota=0,g.disabled,g.platform,p.connection_limit,p.slot_mode,p.ip_max,p.ip_cap,p.ip_idle FROM guest g JOIN plans p ON p.uid=g.id WHERE g.id=?", in.ID).Scan(&shared, &disabled, &platform, &limit, &slots.Mode, &slots.MaxIPs, &slots.PerIP, &slots.Idle)
	if err == sql.ErrNoRows || disabled {
		fail(w, 409, "用户不存在或已停用")
		return
	}
	must(err)
	var token, kind string
	_, err = t.Exec("DELETE FROM scan_alias WHERE invitation=(SELECT token FROM guest WHERE id=?)", in.ID)
	must(err)
	var exp int64
	switch p {
	case "/api/revoke":
		kind = "撤销分享"
		_, err = t.Exec("UPDATE guest SET revoked=1 WHERE id=?", in.ID)
	case "/api/disable":
		kind = "停用授权"
		_, err = t.Exec("UPDATE guest SET disabled=1,revoked=1,uuid='',psk='' WHERE id=?", in.ID)
	case "/api/replace":
		if in.Shared != shared || !valid(in) {
			fail(w, 400, "链接参数不正确")
			return
		}
		kind = "重置授权"
		token = rand.Text() + rand.Text()
		exp = time.Now().Unix() + int64(in.Minutes)*60
		_, err = t.Exec("UPDATE guest SET token=?,pin=?,expires=?,quota=?,used=0,revoked=0,uuid=?,psk=? WHERE id=?", digest(token), pinHash(token, in.Code), exp, in.Quota, uuid.NewString(), newPSK(), in.ID)
	}
	must(err)
	if p != "/api/revoke" {
		_, err = t.Exec("DELETE FROM grant_token WHERE uid=?", in.ID)
		must(err)
		_, err = t.Exec("DELETE FROM file_claim WHERE uid=?", in.ID)
		must(err)
	}
	record(t, in.ID, kind, "")
	must(h.reconcile(t, time.Now().Unix(), false, nil))
	if token != "" {
		send(w, 200, h.invitation(token, platform, in.Code, exp, limit, slots))
		return
	}
	send(w, 200, true)
}

// 一次补发同时生成网页和直导入口，替换旧补发令牌，保留原始邀请和已兑换的订阅。
func (h *hub) resendScan(w http.ResponseWriter, id int64) {
	t, err := h.db.Begin()
	must(err)
	defer t.Rollback()
	var original, pin, platform string
	var exp int64
	var remaining int
	err = t.QueryRow("SELECT token,pin,platform,expires,CASE WHEN quota=0 THEN 0 ELSE quota-used END FROM guest WHERE id=? AND (quota=0 OR used<quota) AND revoked=0 AND disabled=0 AND expires>unixepoch()", id).Scan(&original, &pin, &platform, &exp, &remaining)
	if err == sql.ErrNoRows {
		fail(w, 410, "邀请已失效或已领完")
		return
	}
	must(err)
	if !allowDirect(platform, pin) {
		fail(w, 403, "此邀请需从网页领取")
		return
	}
	policy, ok := h.entitled(t, id)
	if !ok {
		fail(w, 403, "请先恢复授权或补充额度")
		return
	}
	token := rand.Text() + rand.Text()
	_, err = t.Exec("INSERT INTO scan_alias(token,invitation) VALUES(?,?) ON CONFLICT(invitation) DO UPDATE SET token=excluded.token", digest(token), original)
	must(err)
	record(t, id, "补发分享链接", platform)
	must(t.Commit())
	out := h.invitation(token, platform, pin, exp, policy.ConnectionLimit, policy.Slots)
	out["remaining"] = remaining
	out["resent"] = true
	send(w, 200, out)
}

// 直扫地址仅接受完整路径，忽略预取、预览与探测请求，避免误扣次数。
func (h *hub) direct(w http.ResponseWriter, r *http.Request) {
	client, token, ok := parseImport(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	purpose := strings.ToLower(r.Header.Get("Purpose") + " " + r.Header.Get("Sec-Purpose") + " " + r.Header.Get("X-Purpose"))
	if strings.Contains(purpose, "prefetch") || strings.Contains(purpose, "preview") || r.Header.Get("Sec-Fetch-Dest") == "document" || strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Error(w, "请将此地址导入对应的代理客户端。", http.StatusBadRequest)
		return
	}
	mode := "scan"
	if r.URL.Query().Get("offline") == "1" {
		mode = "offline"
	}
	if client == generic && r.URL.Query().Get("cards") == "1" {
		mode = "cards"
	}
	h.claim(w, input{Token: token, Platform: client}, r.Method == http.MethodGet, mode)
}

// 网页和直扫共用原子兑换事务；HEAD 只验证可用性。
func (h *hub) claim(w http.ResponseWriter, in input, redeem bool, direct string) {
	if redeem && !h.flushRuntime(w) {
		return
	}
	t, err := h.db.Begin()
	must(err)
	defer t.Rollback()
	var id, exp int64
	var used, quota int
	var pin, platform, mode, uid, psk, key string
	err = t.QueryRow("SELECT id,expires,used,quota,pin,platform,mode,uuid,psk,token FROM guest WHERE token="+invitationKeySQL+" AND revoked=0 AND disabled=0 AND expires>unixepoch() AND (quota=0 OR used<quota)", digest(in.Token)).Scan(&id, &exp, &used, &quota, &pin, &platform, &mode, &uid, &psk, &key)
	if err == sql.ErrNoRows {
		fail(w, 410, "链接已过期、被撤销或兑换次数已用完")
		return
	}
	must(err)
	policy, allowed := h.entitled(t, id)
	if !allowed {
		fail(w, 403, "授权暂停、已到期或流量已用完，请联系分享人")
		return
	}
	if direct != "" {
		if !allowDirect(platform, pin) || (platform != "auto" && platform != in.Platform) {
			fail(w, 403, "请检查指定客户端或使用网页领取")
			return
		}
		if !redeem {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(200)
			return
		}
	}
	if !redeem {
		send(w, 200, map[string]any{"expires": exp, "remaining": max(0, quota-used), "shared": quota == 0, "connectionLimit": policy.ConnectionLimit, "slots": policy.Slots, "protected": pin != "", "platform": platform, "mode": mode, "now": time.Now().Unix(), "policy": policy.terms})
		return
	}
	if !platforms[in.Platform] || in.Platform == "auto" || (platform != "auto" && platform != in.Platform) {
		fail(w, 400, "请选择指定的客户端")
		return
	}
	if pin != "" {
		// 合法提取不消耗输错次数，避免第九位玩家无法验证。
		if h.tries["pin"+key] >= 8 && h.window == time.Now().Unix()/600 {
			fail(w, 429, "提取码尝试过多，请稍后再试")
			return
		}
		if !equal(pin, pinHash(in.Token, in.Code)) {
			h.limited("pin"+key, 8)
			fail(w, 403, "提取码错误")
			return
		}
	}
	var token string
	result, err := t.Exec("UPDATE guest SET used=used+1 WHERE id=? AND (quota=0 OR used<quota) AND expires>unixepoch() AND disabled=0 AND revoked=0", id)
	must(err)
	if n, _ := result.RowsAffected(); n != 1 {
		fail(w, 410, "邀请已失效")
		return
	}
	kind := "兑换订阅"
	if direct == "scan" {
		kind = "客户端直接导入"
	}
	if direct == "offline" {
		kind = "离线下载"
	} else if direct == "cards" {
		kind = "领取节点码"
	}
	// 临时直连中仅为可独立更新的代理集分配长期订阅。
	persistent := direct == "" || direct == "scan" && usesProvider(in.Platform)
	if persistent {
		if h.vault == nil {
			fail(w, 503, "订阅签发暂不可用，请联系管理员")
			return
		}
		token = h.issueGrant(t, id, in.Platform, kind)
	}
	record(t, id, kind, in.Platform)
	err = h.commitPlans(t, time.Now().Unix(), false, nil, id)
	var invalid policyError
	if errors.As(err, &invalid) {
		fail(w, 403, string(invalid))
		return
	}
	must(err)
	must(h.db.QueryRow("SELECT "+planColumns+" FROM plans p WHERE uid=?", id).Scan(policy.fields()...))
	policy.headers(w)
	url := h.origin + "/sub/" + token
	if direct != "" {
		if !persistent {
			url = ""
		}
		data, name := h.engine.profile(in.Platform, mode, uid, psk, direct != "scan", url)
		if direct == "cards" {
			send(w, 200, obj{"nodes": nodeCards(data)})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename="+name)
		_, _ = w.Write([]byte(data))
		return
	}
	out := delivery(in.Platform, url)
	out["expires"] = policy.Until
	out["policy"] = policy.terms
	out["shared"] = quota == 0
	out["connectionLimit"] = policy.ConnectionLimit
	out["slots"] = policy.Slots
	if in.Platform == generic {
		data, _ := h.engine.profile(generic, mode, uid, psk, true, "")
		out["nodes"] = nodeCards(data)
	}
	send(w, 200, out)
}

// 订阅可以反复刷新，不消耗邀请次数，禁用立即生效。
func (h *hub) download(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/sub/")
	var id int64
	var client, mode, uid, key string
	err := h.db.QueryRow("SELECT g.id,a.client,g.mode,g.uuid,g.psk FROM grant_token a JOIN guest g ON g.id=a.uid WHERE a.token=? AND g.disabled=0", digest(token)).Scan(&id, &client, &mode, &uid, &key)
	if err == sql.ErrNoRows {
		http.NotFound(w, r)
		return
	}
	must(err)
	var p plan
	must(h.db.QueryRow("SELECT "+planColumns+" FROM plans p WHERE uid=?", id).Scan(p.fields()...))
	if p.State != "active" && p.State != "scheduled" || p.Until > 0 && p.Until <= time.Now().Unix() || h.exhausted(id, p) {
		fail(w, 403, "授权暂停、到期或流量用尽")
		return
	}
	p.headers(w)
	data, name := h.engine.profile(client, mode, uid, key, r.URL.Query().Has("download"), "")
	// 每次兑换可从领取页下载一份文件，后续客户端订阅刷新不受此限制。
	if r.Method == "GET" && r.URL.Query().Has("download") {
		res, e := h.db.Exec("INSERT OR IGNORE INTO file_claim VALUES(?,?)", digest(token), id)
		must(e)
		if n, _ := res.RowsAffected(); n != 1 {
			fail(w, 410, "本次兑换已下载过文件，请使用个人订阅地址")
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	w.Header().Set("Profile-Update-Interval", "12")
	if r.Method == "HEAD" {
		return
	}
	kind := "订阅请求"
	if r.URL.Query().Has("download") {
		kind = "下载配置"
	}
	_, err = h.db.Exec("INSERT INTO events(uid,kind,client,at) VALUES(?,?,?,unixepoch())", id, kind, client)
	must(err)
	_, _ = w.Write([]byte(data))
}
