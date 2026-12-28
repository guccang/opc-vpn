// 长期订阅管理。保留既有令牌的摘要校验路径，仅在管理员明确查看时解密选中的地址。
package main

import (
	"crypto/aes"
	stdcipher "crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
)

// 将订阅密钥与数据库分开保存。内存测试不写入磁盘，重启时复用原密钥。
func openSubscriptionStore(db *sql.DB, path string) stdcipher.AEAD {
	_, err := db.Exec(`
 CREATE INDEX IF NOT EXISTS grant_by_guest ON grant_token(uid,client);
 CREATE TABLE IF NOT EXISTS grant_detail (
 id INTEGER PRIMARY KEY AUTOINCREMENT, token TEXT NOT NULL UNIQUE,
 sealed BLOB NOT NULL, created INTEGER NOT NULL, source TEXT NOT NULL);
 CREATE TRIGGER IF NOT EXISTS clear_grant_detail AFTER DELETE ON grant_token
 BEGIN DELETE FROM grant_detail WHERE token=OLD.token; END;`)
	must(err)
	key := make([]byte, 32)
	if path == ":memory:" {
		_, err = rand.Read(key)
		must(err)
	} else {
		file := path + ".subkey"
		key, err = os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			// 已有密文时不静默替换丢失的密钥，避免混用两批密钥。
			var existing bool
			must(db.QueryRow("SELECT EXISTS(SELECT 1 FROM grant_detail) OR EXISTS(SELECT 1 FROM kv WHERE k='subscription-key-id')").Scan(&existing))
			if existing {
				return nil
			}
			key = make([]byte, 32)
			_, err = rand.Read(key)
			must(err)
			f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				// 密钥目录不可写时仍保留旧地址的校验与节点服务。
				return nil
			}
			_, err = f.Write(key)
			if err == nil {
				err = f.Sync()
			}
			if closeErr := f.Close(); err != nil || closeErr != nil {
				return nil
			}
		} else if err != nil || len(key) != 32 {
			return nil
		}
	}
	// 只保存随机密钥的指纹。恢复了错误密钥时保持原有下载路径可用，并暂停签发。
	fingerprint := digest(string(key))
	_, err = db.Exec("INSERT OR IGNORE INTO kv(k,v) VALUES('subscription-key-id',?)", fingerprint)
	must(err)
	var known string
	must(db.QueryRow("SELECT v FROM kv WHERE k='subscription-key-id'").Scan(&known))
	if !equal(known, fingerprint) {
		return nil
	}
	block, err := aes.NewCipher(key)
	must(err)
	aead, err := stdcipher.NewGCMWithRandomNonce(block)
	must(err)
	return aead
}

// 将密文绑定到具体授权、客户端及令牌摘要，禁止跨记录替换。
func grantContext(id int64, client, hash string) []byte {
	return []byte(fmt.Sprintf("nodehub/1/%d/%s/%s", id, client, hash))
}

// 在原有事务中写入摘要和加密的令牌。扫码与网页兑换生成的长期订阅也可再次查看。
func (h *hub) issueGrant(t *sql.Tx, id int64, client, source string) string {
	token := rand.Text() + rand.Text()
	hash := digest(token)
	sealed := h.vault.Seal(nil, nil, []byte(token), grantContext(id, client, hash))
	_, err := t.Exec("INSERT INTO grant_token(token,uid,client) VALUES(?,?,?)", hash, id, client)
	must(err)
	_, err = t.Exec("INSERT INTO grant_detail(token,sealed,created,source) VALUES(?,?,unixepoch(),?)", hash, sealed, source)
	must(err)
	return token
}

type grantSummary struct {
	ID      int64  `json:"id"`
	Created int64  `json:"created"`
	Source  string `json:"source"`
}

// 只查询当前授权、当前格式的选择列表，不把密文或摘要传给前端。
func grantOptions(t *sql.Tx, id int64, client string) ([]grantSummary, int) {
	rows, err := t.Query(`SELECT d.id,d.created,d.source FROM grant_token g JOIN grant_detail d ON d.token=g.token
 WHERE g.uid=? AND g.client=? ORDER BY d.id DESC`, id, client)
	must(err)
	options := []grantSummary{}
	defer rows.Close()
	for rows.Next() {
		var item grantSummary
		must(rows.Scan(&item.ID, &item.Created, &item.Source))
		options = append(options, item)
	}
	must(rows.Err())
	var total int
	must(t.QueryRow("SELECT count(*) FROM grant_token WHERE uid=? AND client=?", id, client).Scan(&total))
	return options, total - len(options)
}

// 仅通过已登录的管理接口访问。管理员新增地址不重新激活、不更新邀请次数、不重载访客引擎。
func (h *hub) subscriptions(w http.ResponseWriter, in input) {
	add := in.Action == "add"
	if in.ID <= 0 || (!add && in.Action != "view") || in.SubscriptionID < 0 || (add && (in.SubscriptionID != 0 || in.Platform == "")) {
		fail(w, 400, "订阅参数不正确")
		return
	}
	t, err := h.db.Begin()
	must(err)
	defer t.Rollback()
	var platform string
	var used int
	err = t.QueryRow("SELECT platform,used FROM guest WHERE id=? AND disabled=0", in.ID).Scan(&platform, &used)
	if err == sql.ErrNoRows {
		fail(w, 404, "授权不存在或已停用")
		return
	}
	must(err)
	if used == 0 {
		fail(w, 409, "尚未领取，请先用邀请完成首次领取")
		return
	}
	if h.vault == nil {
		fail(w, 503, "订阅密钥不可用，请恢复密钥备份。已签发的订阅不受影响")
		return
	}
	client := in.Platform
	if client == "" {
		client = platform
		if client == "auto" {
			// 多端授权优先打开最近签发的客户端，离线领取则沿用最近领取的格式。
			must(t.QueryRow(`SELECT COALESCE(
 (SELECT client FROM grant_token WHERE uid=?1 ORDER BY rowid DESC LIMIT 1),
 (SELECT client FROM events WHERE uid=?1 AND kind IN ('客户端直接导入','离线下载','领取节点码') ORDER BY id DESC LIMIT 1),'android')`, in.ID).Scan(&client))
		}
	}
	if !platforms[client] || client == "auto" || (platform != "auto" && client != platform) {
		fail(w, 400, "该授权未分配此客户端")
		return
	}
	policy, allowed := h.entitled(t, in.ID)
	allowed = allowed && (policy.State == "active" || policy.State == "scheduled")
	if add && !allowed {
		fail(w, 409, "请先恢复授权、续期或补充额度")
		return
	}
	options, legacy := grantOptions(t, in.ID, client)
	// 只有历史摘要可用时首次补签一条等效地址，旧地址仍可用。后续查看始终复用已保存的地址。
	if add || (in.SubscriptionID == 0 && len(options) == 0 && legacy > 0 && allowed) {
		kind := "新增订阅"
		if !add {
			kind = "旧授权补签"
		}
		h.issueGrant(t, in.ID, client, kind)
		record(t, in.ID, kind, client)
		options, legacy = grantOptions(t, in.ID, client)
	}
	selected := in.SubscriptionID
	if selected == 0 && len(options) > 0 {
		selected = options[0].ID
	}
	out := obj{"client": client, "items": options, "selected": selected, "legacy": legacy, "allowed": allowed}
	if selected != 0 {
		var hash string
		var sealed []byte
		err = t.QueryRow(`SELECT g.token,d.sealed FROM grant_detail d JOIN grant_token g ON g.token=d.token
 WHERE d.id=? AND g.uid=? AND g.client=?`, selected, in.ID, client).Scan(&hash, &sealed)
		if err == sql.ErrNoRows {
			fail(w, 404, "此订阅不属于当前授权或已失效")
			return
		}
		must(err)
		raw, err := h.vault.Open(nil, nil, sealed, grantContext(in.ID, client, hash))
		if err != nil || !equal(digest(string(raw)), hash) {
			fail(w, 500, "无法读取订阅，请检查密钥备份")
			return
		}
		out["link"] = delivery(client, h.origin+"/sub/"+string(raw))
	}
	must(t.Commit())
	send(w, 200, out)
}
