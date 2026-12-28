// 共享组的公网来源按北京时间分日保存，仅登录后的管理端可按组查询。
package main

import (
	"database/sql"
	"log"
	"net/http"
	"net/netip"
	"time"
)

const ipRetention = 90
const rankPageSize = 10

type sourceDay struct {
	Day  int64
	Addr netip.Addr
}

// 与授权每日用量使用同一个北京时间零点。
func beijingDay(now int64) int64 { return (now + 8*3600) / daySeconds }

// 日期序号已包含时区偏移，格式化时不再增加八小时。
func dayLabel(day int64) string {
	return time.Unix(day*daySeconds, 0).UTC().Format(time.DateOnly)
}

// 只增加独立汇总表，不从全组历史猜测来源，也不修改任何授权。
func migrateIPHistory(db *sql.DB) {
	_, err := db.Exec(`
 CREATE TABLE IF NOT EXISTS ip_daily(
 uid INTEGER NOT NULL, day INTEGER NOT NULL, addr TEXT NOT NULL,
 up INTEGER NOT NULL, down INTEGER NOT NULL, sampled INTEGER NOT NULL,
 PRIMARY KEY(uid,day,addr)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS ip_daily_expiry ON ip_daily(day);
 INSERT OR IGNORE INTO kv(k,v) VALUES('ip-history-since',unixepoch());`)
	must(err)
}

// 每个自然日清理一次过期来源，失败时下次重试，不改变授权或全组日用量。
func pruneIPHistory(db *sql.DB, now int64, cleaned *int64) {
	today := beijingDay(now)
	if *cleaned == today {
		return
	}
	if _, err := db.Exec("DELETE FROM ip_daily WHERE day < ?", today-ipRetention+1); err != nil {
		log.Print("清理过期来源统计失败")
		return
	}
	*cleaned = today
}

// 上传和下载只写入 IP 汇总表。兼容采样和原生计量交接当天保留采样标记。
func saveSource(t *sql.Tx, id int64, key sourceDay, v traffic, sampled bool) error {
	if v.Up+v.Down == 0 {
		return nil
	}
	_, err := t.Exec(`INSERT INTO ip_daily(uid,day,addr,up,down,sampled) VALUES(?,?,?,?,?,?)
 ON CONFLICT(uid,day,addr) DO UPDATE SET up=up+excluded.up,down=down+excluded.down,
 sampled=MAX(sampled,excluded.sampled)`, id, key.Day, key.Addr.String(), v.Up, v.Down, sampled)
	return err
}

type ipRank struct {
	Address string `json:"address"`
	traffic
}

type ipDay struct {
	Date string `json:"date"`
	traffic
}

type ipReport struct {
	Since    string   `json:"since"`
	Today    string   `json:"today"`
	Earliest string   `json:"earliest"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Address  string   `json:"address"`
	Total    traffic  `json:"total"`
	Count    int      `json:"count"`
	PageSize int      `json:"pageSize"`
	Sampled  bool     `json:"sampled"`
	Items    []ipRank `json:"items"`
	Days     []ipDay  `json:"days"`
}

// 只接受固定周期或保留期内的单个自然日，限制查询范围和返回大小。
func ipRange(in input, today int64) (int64, int64, bool) {
	if in.Date != "" {
		d, err := time.Parse(time.DateOnly, in.Date)
		day := d.Unix() / daySeconds
		return day, day, err == nil && in.Days == 0 && day <= today && day > today-ipRetention
	}
	switch in.Days {
	case 1, 7, 30, ipRetention:
		return today - int64(in.Days) + 1, today, true
	}
	return 0, 0, false
}

// 按上传加下载降序排列，流量相同时以地址保证稳定顺序。窗口汇总与本页来自同一快照。
func (r *ipReport) rank(db *sql.DB, id, start, end int64, page int) {
	rows, err := db.Query(`WITH ranking AS (
 SELECT addr, SUM(up) AS u, SUM(down) AS d, MAX(sampled) AS sampled FROM ip_daily
 WHERE uid=? AND day BETWEEN ? AND ? GROUP BY addr)
 SELECT addr,u,d,SUM(u) OVER(),SUM(d) OVER(),COUNT(*) OVER(),MAX(sampled) OVER()
 FROM ranking ORDER BY u+d DESC,addr LIMIT ? OFFSET ?`, id, start, end, rankPageSize, page*rankPageSize)
	must(err)
	defer rows.Close()
	for rows.Next() {
		var v ipRank
		must(rows.Scan(&v.Address, &v.Up, &v.Down, &r.Total.Up, &r.Total.Down, &r.Count, &r.Sampled))
		r.Items = append(r.Items, v)
	}
	must(rows.Err())
}

// 固定查询当前组的单个规范化来源，已离线、已暂停的来源仍可查阅。
func (r *ipReport) daily(db *sql.DB, id, start, end int64) {
	rows, err := db.Query(`SELECT day,up,down,sampled FROM ip_daily
 WHERE uid=? AND addr=? AND day BETWEEN ? AND ? ORDER BY day DESC`, id, r.Address, start, end)
	must(err)
	defer rows.Close()
	for rows.Next() {
		var day int64
		var v ipDay
		var sampled bool
		must(rows.Scan(&day, &v.Up, &v.Down, &sampled))
		v.Date = dayLabel(day)
		r.Days = append(r.Days, v)
		r.Total.Up += v.Up
		r.Total.Down += v.Down
		r.Sampled = r.Sampled || sampled
	}
	must(rows.Err())
}

// 只有共享组支持来源统计。独立接口避免向普通列表、领取页或订阅泄露地址。
func (h *hub) ipHistory(w http.ResponseWriter, in input) {
	today := beijingDay(time.Now().Unix())
	start, end, ok := ipRange(in, today)
	if !ok || in.ID <= 0 || in.Page < 0 || in.Page > 1000000 {
		fail(w, 400, "请选择最近 90 天内的日期和有效页码")
		return
	}
	var since int64
	var shared, sampling bool
	must(h.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM guest WHERE id=? AND quota=0),
 (SELECT v FROM kv WHERE k='ip-history-since'),EXISTS(SELECT 1 FROM kv WHERE k='ip-sample')`, in.ID).Scan(&shared, &since, &sampling))
	if !shared {
		fail(w, 404, "未找到共享组")
		return
	}
	r := ipReport{Since: time.Unix(since, 0).In(china).Format("2006-01-02 15:04"),
		Today: dayLabel(today), Earliest: dayLabel(today - ipRetention + 1),
		From: dayLabel(start), To: dayLabel(end), PageSize: rankPageSize, Items: []ipRank{}, Days: []ipDay{}}
	if in.Address == "" {
		r.rank(h.db, in.ID, start, end, in.Page)
	} else {
		addr, err := netip.ParseAddr(in.Address)
		if err != nil || addr.Zone() != "" || in.Page != 0 {
			fail(w, 400, "请填写完整的 IPv4 或 IPv6 地址")
			return
		}
		r.Address = addr.Unmap().String()
		r.daily(h.db, in.ID, start, end)
	}
	r.Sampled = r.Sampled || (sampling && end == today)
	send(w, 200, r)
}
