// 验证旧订阅兼容、重复查看、密钥恢复、权限隔离与共享组的兑换行为。
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const subscriptionAPI = "/api/subscriptions"

type subscriptionReply struct {
	Client   string
	Selected int64
	Items    []grantSummary
	Legacy   int
	Allowed  bool
	Link     struct{ URL, QR string }
}

// 从管理端读取一条订阅，确保返回值既不能被缓存，也不包含内部令牌摘要。
func readSubscription(t *testing.T, h *hub, data obj) subscriptionReply {
	t.Helper()
	r := planCall(h, subscriptionAPI, data, true)
	if r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("读取订阅失败", r.Code)
	}
	var result subscriptionReply
	must(json.Unmarshal(r.Body.Bytes(), &result))
	token := strings.TrimPrefix(result.Link.URL, testOrigin+"/sub/")
	if token != "" && (token == result.Link.URL || strings.Contains(r.Body.String(), digest(token))) {
		t.Fatal("地址格式或摘要暴露")
	}
	return result
}

// 用旧表和已用尽、已过期的邀请模拟真实升级。并发查看只能补签一个地址，两个地址应始终指向同一组节点。
func TestSubscriptionLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old := openHub(path, testOrigin, "")
	old.engine = &fakeEngine{}
	_, original := newSubscriber(t, old, terms{Days: 7, Cap: 1000})
	profile := planCall(old, original, nil, false).Body.String()
	_, err := old.db.Exec("DROP TRIGGER clear_grant_detail; DROP TABLE grant_detail; DELETE FROM kv WHERE k='subscription-key-id'; UPDATE guest SET expires=0,quota=1,platform='android' WHERE id=1; UPDATE plans SET up=22,down=65 WHERE uid=1")
	must(err)
	must(old.db.Close())
	must(os.Remove(path + ".subkey"))

	// 模拟进程重启后从同一份数据库和独立密钥恢复服务。
	reopen := func() *hub {
		h := openHub(path, testOrigin, "")
		h.engine = &fakeEngine{}
		h.sessions[digest("local")] = time.Now().Unix() + 600
		must(h.settle(time.Now().Unix(), true))
		return h
	}
	h := reopen()
	before := planFor(h, 1)
	view := obj{"id": 1, "action": "view"}
	if planCall(h, subscriptionAPI, view, false).Code != 401 || planCall(h, subscriptionAPI, obj{"id": 1, "action": "view", "platform": "ios"}, true).Code != 400 {
		t.Fatal("管理员校验或固定客户端约束失效")
	}
	replies := make(chan subscriptionReply, 8)
	for i := 0; i < cap(replies); i++ {
		// 并发请求经过同一个 HTTP 路由，避免跳过互斥锁和登录校验。
		go func() {
			r := planCall(h, subscriptionAPI, view, true)
			var v subscriptionReply
			if r.Code == 200 {
				_ = json.Unmarshal(r.Body.Bytes(), &v)
			}
			replies <- v
		}()
	}
	var url string
	for i := 0; i < cap(replies); i++ {
		v := <-replies
		if v.Client != "android" || v.Legacy != 1 || len(v.Items) != 1 || v.Items[0].Source != "旧授权补签" || v.Link.URL == "" || url != "" && url != v.Link.URL {
			t.Fatal("并发补签没有复用相同地址")
		}
		url = v.Link.URL
	}
	suffix := strings.TrimPrefix(url, testOrigin)
	if suffix == original || !strings.HasPrefix(suffix, "/sub/") || before != planFor(h, 1) {
		t.Fatal("意外覆盖旧地址、授权期限或流量")
	}
	var used, grants int
	must(h.db.QueryRow("SELECT used,(SELECT count(*) FROM grant_token) FROM guest WHERE id=1").Scan(&used, &grants))
	if used != 1 || grants != 2 {
		t.Fatal("领取次数或补签次数有误")
	}
	var sealed []byte
	must(h.db.QueryRow("SELECT sealed FROM grant_detail").Scan(&sealed))
	if bytes.Contains(sealed, []byte(strings.TrimPrefix(suffix, "/sub/"))) {
		t.Fatal("令牌未加密")
	}
	must(h.db.Close())

	h = reopen()
	v := readSubscription(t, h, view)
	if v.Link.URL != url || v.Link.QR != qrData(url) {
		t.Fatal("重启后链接或二维码不一致")
	}
	for _, address := range []string{original, suffix} {
		r := planCall(h, address, nil, false)
		if r.Code != 200 || r.Body.String() != profile {
			t.Fatal("新旧地址无法同步刷新原节点")
		}
	}
	must(h.db.Close())
	key, err := os.ReadFile(path + ".subkey")
	must(err)
	must(os.Remove(path + ".subkey"))
	h = reopen()
	if planCall(h, subscriptionAPI, view, true).Code != 503 || planCall(h, original, nil, false).Code != 200 || planCall(h, suffix, nil, false).Code != 200 {
		t.Fatal("缺失密钥时应保护旧地址和下载")
	}
	must(h.db.Close())
	must(os.WriteFile(path+".subkey", key, 0600))
	h = reopen()
	defer h.db.Close()
	if readSubscription(t, h, view).Link.URL != url {
		t.Fatal("恢复备份密钥后未能读取原地址")
	}
}

// 网页兑换后能原样复看，不同地址相互独立，管理权限与数据库中的授权边界保持一致。
func TestSubscriptionLifecycle(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	_, original := newSubscriber(t, h, terms{})
	_, second := newSubscriber(t, h, terms{})
	view := obj{"id": 1, "action": "view"}
	add := obj{"id": 1, "platform": "android", "action": "add"}
	one := readSubscription(t, h, view)
	if len(one.Items) != 1 || one.Link.URL != testOrigin+original || one.Legacy != 0 {
		t.Fatal("未原样返回网页兑换的长期地址")
	}
	if planCall(h, subscriptionAPI, add, false).Code != 401 || planCall(h, subscriptionAPI, obj{"id": 2, "action": "view", "subscriptionID": one.Selected}, true).Code != 404 {
		t.Fatal("跨授权访问未阻止")
	}
	if planCall(h, "/api/revoke", obj{"id": 1}, true).Code != 200 {
		t.Fatal("撤销邀请")
	}
	two := readSubscription(t, h, add)
	if len(two.Items) != 2 || two.Link.URL == one.Link.URL || two.Selected == one.Selected {
		t.Fatal("新增地址未独立保存")
	}
	view["subscriptionID"] = one.Selected
	again := readSubscription(t, h, view)
	if again.Link.URL != one.Link.URL || again.Link.QR != qrData(one.Link.URL) {
		t.Fatal("选择早期地址失败")
	}
	listing := planCall(h, "/api/list", nil, true).Body.String()
	for _, addr := range []string{one.Link.URL, two.Link.URL} {
		token := strings.TrimPrefix(addr, testOrigin+"/sub/")
		if strings.Contains(listing, token) || strings.Contains(listing, digest(token)) {
			t.Fatal("列表暴露了订阅")
		}
	}
	// 分别验证暂停与恢复在管理页和客户端的效果。
	setState := func(action string) {
		t.Helper()
		if planCall(h, "/api/manage", obj{"id": 1, "action": action, "revision": planFor(h, 1).Revision}, true).Code != 200 {
			t.Fatal("更改授权状态失败")
		}
	}
	setState("pause")
	if v := readSubscription(t, h, view); v.Allowed || v.Link.URL != one.Link.URL || planCall(h, subscriptionAPI, add, true).Code != 409 || planCall(h, original, nil, false).Code != 403 {
		t.Fatal("暂停状态可被绕过")
	}
	setState("resume")
	newPath := strings.TrimPrefix(two.Link.URL, testOrigin)
	if planCall(h, original, nil, false).Code != 200 || planCall(h, newPath, nil, false).Code != 200 {
		t.Fatal("恢复后订阅不可用")
	}
	if planCall(h, "/api/replace", obj{"id": 1, "minutes": 5, "quota": 1}, true).Code != 200 || planCall(h, original, nil, false).Code != 404 || planCall(h, newPath, nil, false).Code != 404 || planCall(h, subscriptionAPI, add, true).Code != 409 {
		t.Fatal("重置未同时撤销历史记录或能跳过首次领取")
	}
	if planCall(h, second, nil, false).Code != 200 || planCall(h, "/api/disable", obj{"id": 2}, true).Code != 200 || planCall(h, subscriptionAPI, obj{"action": "view", "id": 2}, true).Code != 404 {
		t.Fatal("永久停用或独立授权异常")
	}
	var count int
	must(h.db.QueryRow("SELECT count(*) FROM grant_detail").Scan(&count))
	if count != 0 {
		t.Fatal("重置或停用后仍有密文")
	}
}

// 直扫的代理集须可原样找回。按需增加其他客户端，不能消耗共享邀请次数或改变连接上限。
func TestSubscriptionSharedDirect(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	_, direct := sharedInvite(t, h, "")
	view := obj{"id": 1, "action": "view"}
	if planCall(h, subscriptionAPI, view, true).Code != 409 {
		t.Fatal("未激活就签发了订阅")
	}
	r := planCall(h, direct, nil, false)
	before := planFor(h, 1)
	var stopped atomic.Bool
	active := h.meters.connect("guest-1", &stopped)
	if active == nil || active.take(100, false, false) != 100 {
		t.Fatal("未建立原设备的测试连接")
	}
	defer active.release()
	first := readSubscription(t, h, view)
	if r.Code != 200 || first.Client != "android" || first.Link.URL == "" || !strings.Contains(r.Body.String(), first.Link.URL) {
		t.Fatal("原始扫码配置中的长期地址无法读取")
	}
	view["platform"] = "ios"
	if empty := readSubscription(t, h, view); empty.Link.URL != "" || len(empty.Items) != 0 {
		t.Fatal("切换客户端不应自动增发")
	}
	other := readSubscription(t, h, obj{"id": 1, "action": "add", "platform": "ios"})
	if other.Link.URL == first.Link.URL || other.Link.URL == "" || readSubscription(t, h, view).Link.URL != other.Link.URL || planFor(h, 1) != before {
		t.Fatal("共享授权跨端签发异常")
	}
	var used int
	must(h.db.QueryRow("SELECT used FROM guest WHERE id=1").Scan(&used))
	if !active.allowed() || active.take(10, false, false) != 10 || h.meters.connections(1) != 1 {
		t.Fatal("查看和新增订阅影响了原有连接")
	}
	if used != 1 || before.ConnectionLimit != 20 {
		t.Fatal("共享邀请计数或上限发生变化")
	}
}

// 只有离线配置的旧用户可按需签发。密钥不可用时网页兑换不能消耗次数，恢复后仍能领取。
func TestSubscriptionOfflineAndUnavailableKey(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	token, _ := sharedInvite(t, h, "")
	vault := h.vault
	h.vault = nil
	claim := obj{"token": token, "platform": "android"}
	if planCall(h, "/api/redeem", claim, false).Code != 503 || planFor(h, 1).Activated != 0 {
		t.Fatal("签发失败时错误激活")
	}
	if planCall(h, importPath(token, "windows")+"?offline=1", nil, false).Code != 200 {
		t.Fatal("离线领取失败")
	}
	h.vault = vault
	view := obj{"action": "view", "id": 1}
	v := readSubscription(t, h, view)
	if v.Client != "windows" || len(v.Items) != 0 || v.Link.URL != "" || !v.Allowed {
		t.Fatal("应显示最近的离线客户端，不能擅自增发")
	}
	added := readSubscription(t, h, obj{"action": "add", "id": 1, "platform": "windows"})
	if added.Link.URL == "" || readSubscription(t, h, view).Link.URL != added.Link.URL {
		t.Fatal("离线设备新增后无法复看")
	}
	if planCall(h, "/api/redeem", claim, false).Code != 200 {
		t.Fatal("密钥恢复后无法兑换")
	}
	var used int
	must(h.db.QueryRow("SELECT used FROM guest WHERE id=1").Scan(&used))
	if used != 2 {
		t.Fatal("签发失败或主动新增消耗了邀请次数")
	}
}
