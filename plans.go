// 授权时间与邀请码寿命相互独立。账期统一按北京时间计算。
package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"strings"
	"time"
)

var china = time.FixedZone("UTC+8", 8*3600)

// 升级不改变已有共享组的上限。新建组和管理页面使用同一套默认值与校验范围。
const legacySharedLimit = 10
const defaultSharedLimit = 20
const maxSharedLimit = 1000

const daySeconds int64 = 86400
const latestTime int64 = 4102444800
const maxCap int64 = 1000000 * 1000000000

type terms struct {
	Days   int64  `json:"days"`
	Starts int64  `json:"starts"`
	Until  int64  `json:"until"`
	Cap    int64  `json:"cap"`
	Reset  string `json:"reset"`
}

type plan struct {
	Slots slotRule `json:"slots"`
	terms
	ConnectionLimit int `json:"-"`
	traffic
	Activated int64  `json:"activated"`
	NextReset int64  `json:"nextReset"`
	Last      int64  `json:"last"`
	Paused    bool   `json:"paused"`
	State     string `json:"state"`
	Revision  int64  `json:"revision"`
}

type rowPlan struct {
	uuid string
	plan
	shared   bool
	id       int64
	used     int
	disabled bool
}

type policyError string

// 返回可以直接展示给管理员的参数错误。
func (e policyError) Error() string { return string(e) }

// 独立的授权表避免修改旧的订阅令牌、凭据和邀请。旧用户不追溯流量。
func migratePlans(db *sql.DB) {
	t, err := db.Begin()
	must(err)
	defer t.Rollback()
	_, err = t.Exec(`
 CREATE TABLE IF NOT EXISTS plans(
 uid INTEGER PRIMARY KEY, days INTEGER NOT NULL DEFAULT 0, starts INTEGER NOT NULL DEFAULT 0,
 until_at INTEGER NOT NULL DEFAULT 0, cap INTEGER NOT NULL DEFAULT 0, cycle TEXT NOT NULL DEFAULT 'none',
 activated INTEGER NOT NULL DEFAULT 0, next_reset INTEGER NOT NULL DEFAULT 0,
 up INTEGER NOT NULL DEFAULT 0, down INTEGER NOT NULL DEFAULT 0, last_seen INTEGER NOT NULL DEFAULT 0,
 paused INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'pending', revision INTEGER NOT NULL DEFAULT 1);
 CREATE TABLE IF NOT EXISTS daily(
 uid INTEGER NOT NULL, day INTEGER NOT NULL, up INTEGER NOT NULL,down INTEGER NOT NULL,
 PRIMARY KEY(uid,day));
 INSERT OR IGNORE INTO plans(uid,activated,state)
 SELECT id, CASE WHEN used>0 THEN COALESCE((SELECT MIN(at) FROM events WHERE uid=guest.id AND kind IN
 ('兑换订阅','安卓扫码导入','客户端直接导入','领取节点码','离线下载')),created) ELSE 0 END,
 CASE WHEN disabled THEN 'disabled' WHEN used>0 THEN 'active' ELSE 'pending' END FROM guest;`)
	must(err)
	// 在同一事务里增加并发字段并给升级前的共享组补上原上限。普通授权保留零值。
	var exists bool
	must(t.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('plans') WHERE name='connection_limit')").Scan(&exists))
	if !exists {
		_, err = t.Exec("ALTER TABLE plans ADD COLUMN connection_limit INTEGER NOT NULL DEFAULT 0")
		must(err)
	}
	// 增量迁移保留原连接数，IP 上限独立存储，旧组保持原计数方式。
	for _, column := range []string{"slot_mode TEXT NOT NULL DEFAULT 'connections'", "ip_max INTEGER NOT NULL DEFAULT 10", "ip_cap INTEGER NOT NULL DEFAULT 500", "ip_idle INTEGER NOT NULL DEFAULT 60"} {
		name, _, _ := strings.Cut(column, " ")
		must(t.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('plans') WHERE name=?)", name).Scan(&exists))
		if !exists {
			_, err = t.Exec("ALTER TABLE plans ADD COLUMN " + column)
			must(err)
		}
	}
	_, err = t.Exec("UPDATE plans SET connection_limit=? WHERE connection_limit=0 AND uid IN (SELECT id FROM guest WHERE quota=0)", legacySharedLimit)
	must(err)
	must(t.Commit())
}

// 旧版表单不传并发字段时保留已存的上限，禁止把普通授权改为共享或以零解除限制。
func groupLimit(shared bool, current int, requested *int) (int, error) {
	if !shared {
		if requested != nil {
			return 0, policyError("只有共享授权可设置并发连接上限")
		}
		return 0, nil
	}
	if requested != nil {
		current = *requested
	}
	if current < 1 || current > maxSharedLimit {
		return 0, policyError(fmt.Sprintf("并发连接上限须为 1 到 %d 的整数", maxSharedLimit))
	}
	return current, nil
}

// 将固定日期与相对天数归一化。已激活用户变更期限应使用绝对时间或续期。
func (p *terms) validate(activated, now int64, initial bool) error {
	if p.Reset == "" {
		p.Reset = "none"
	}
	if p.Reset != "none" && p.Reset != "monthly" && p.Reset != "30d" {
		return policyError("请选择有效的重置周期")
	}
	if p.Cap < 0 || p.Cap > maxCap {
		return policyError("请输入有效的流量额度")
	}
	if p.Starts < 0 || p.Starts >= latestTime || p.Until < 0 || p.Until >= latestTime || p.Days < 0 || p.Days > 3650 {
		return policyError("请检查授权日期或天数")
	}
	if p.Days > 0 && (p.Until != 0 || activated != 0) {
		return policyError("已生效的期限请使用指定日期或续期")
	}
	if p.Days > 0 && p.Starts != 0 {
		p.Until = p.Starts + p.Days*daySeconds
		p.Days = 0
	}
	if p.Until != 0 && (p.Until <= p.Starts || p.Until >= latestTime || initial && p.Until <= now) {
		return policyError("结束时间须晚于起算时间，且新授权不能已过期")
	}
	return nil
}

// 每月一日零点或按实际起算时刻每 30 天滚动，跨停机周期也只重置一次。
func (p plan) next(now int64) int64 {
	if p.Activated == 0 || p.Reset == "none" {
		return 0
	}
	base := p.Activated
	if p.Starts != 0 {
		base = p.Starts
	}
	now = max(now, base)
	if p.Reset == "monthly" {
		t := time.Unix(now, 0).In(china)
		return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, china).Unix()
	}
	const interval = 30 * daySeconds
	return base + ((now-base)/interval+1)*interval
}

// 多项限制同时存在时，解除其中一项不会绕过其余限制。
func (p rowPlan) status(now int64) string {
	switch {
	case p.disabled:
		return "disabled"
	case p.Paused:
		return "paused"
	case p.Until > 0 && p.Until <= now:
		return "expired"
	case p.Cap > 0 && p.Up+p.Down >= p.Cap:
		return "exhausted"
	case p.used == 0:
		return "pending"
	case p.Starts > now:
		return "scheduled"
	default:
		return "active"
	}
}

// 管理员修改限制时不轮换凭据，额度变更和手动清零保留历史统计。
func (p *rowPlan) edit(in input, now int64) (string, error) {
	if p.disabled {
		return "", policyError("该用户已永久停用")
	}
	if in.Revision != p.Revision {
		return "", policyError("授权已变化，请刷新后重新操作")
	}
	p.Revision++
	switch in.Action {
	case "save":
		if in.Policy == nil {
			return "", policyError("授权参数不完整")
		}
		limit, err := groupLimit(p.shared, p.ConnectionLimit, in.ConnectionLimit)
		if err != nil {
			return "", err
		}
		v := *in.Policy
		if err := v.validate(p.Activated, now, false); err != nil {
			return "", err
		}
		if v.Reset != p.Reset || v.Starts != p.Starts {
			p.NextReset = 0
		}
		p.terms = v
		if in.Slots != nil {
			if err := in.Slots.check(p.shared); err != nil {
				return "", err
			}
			if *in.Slots != p.Slots {
				p.Slots = *in.Slots
				p.ConnectionLimit = limit
				if p.Slots.Mode == "ip" {
					return fmt.Sprintf("按公网 IP 限制 · 最多 %d 个", p.Slots.MaxIPs), nil
				}
				return fmt.Sprintf("按实际连接限制 · 最多 %d 条", limit), nil
			}
		}
		if limit != p.ConnectionLimit {
			kind := fmt.Sprintf("调整并发上限 %d → %d 条", p.ConnectionLimit, limit)
			p.ConnectionLimit = limit
			return kind, nil
		}
		return "调整授权", nil
	case "renew":
		if in.Amount < 1 || in.Amount > 3650 {
			return "", policyError("续期天数应在 1 到 3650 之间")
		}
		if p.Days > 0 {
			if p.Days+in.Amount > 3650 {
				return "", policyError("总天数超过上限")
			}
			p.Days += in.Amount
		} else {
			if p.Until == 0 {
				return "", policyError("永久授权无需续期")
			}
			p.Until = max(now, p.Until) + in.Amount*daySeconds
			if p.Until >= latestTime {
				return "", policyError("续期超出日期范围")
			}
		}
		return fmt.Sprintf("续期 %d 天", in.Amount), nil
	case "topup":
		if p.Cap == 0 || in.Amount <= 0 || in.Amount > maxCap-p.Cap {
			return "", policyError("请检查追加额度，无限流量无需追加")
		}
		p.Cap += in.Amount
		return fmt.Sprintf("增加 %g GB", float64(in.Amount)/1e9), nil
	case "clear":
		p.Up, p.Down = 0, 0
		return "清零本期流量", nil
	case "pause":
		p.Paused = true
		return "暂停授权", nil
	case "resume":
		p.Paused = false
		return "解除手动暂停", nil
	default:
		return "", policyError("未知操作")
	}
}

const planColumns = "p.days,p.starts,p.until_at,p.cap,p.cycle,p.activated,p.next_reset,p.up,p.down,p.last_seen,p.paused,p.state,p.revision,p.connection_limit,p.slot_mode,p.ip_max,p.ip_cap,p.ip_idle"

// 列表、结算和查询使用同一列顺序。
func (p *plan) fields() []any {
	return []any{&p.Days, &p.Starts, &p.Until, &p.Cap, &p.Reset, &p.Activated, &p.NextReset, &p.Up, &p.Down, &p.Last, &p.Paused, &p.State, &p.Revision, &p.ConnectionLimit, &p.Slots.Mode, &p.Slots.MaxIPs, &p.Slots.PerIP, &p.Slots.Idle}
}

// 在事务中读取授权快照，不持有游标执行更新。
func loadPlans(t *sql.Tx) ([]rowPlan, error) {
	rows, err := t.Query("SELECT g.id,g.used,g.disabled,g.quota=0,g.uuid," + planColumns + " FROM guest g JOIN plans p ON p.uid=g.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []rowPlan
	for rows.Next() {
		var p rowPlan
		if err = rows.Scan(append([]any{&p.id, &p.used, &p.disabled, &p.shared, &p.uuid}, p.fields()...)...); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

// 保存本期汇总以及按日历史。重置本期不删除历史。
func (p rowPlan) save(t *sql.Tx, d delta) error {
	_, err := t.Exec(`UPDATE plans SET days=?,starts=?,until_at=?,cap=?,cycle=?,activated=?,next_reset=?,up=?,down=?,last_seen=?,paused=?,state=?,revision=?,connection_limit=?,slot_mode=?,ip_max=?,ip_cap=?,ip_idle=? WHERE uid=?`,
		p.Days, p.Starts, p.Until, p.Cap, p.Reset, p.Activated, p.NextReset, p.Up, p.Down, p.Last, p.Paused, p.State, p.Revision, p.ConnectionLimit, p.Slots.Mode, p.Slots.MaxIPs, p.Slots.PerIP, p.Slots.Idle, p.id)
	if err != nil {
		return err
	}
	for day, v := range d.Days {
		_, err = t.Exec(`INSERT INTO daily VALUES(?,?,?,?) ON CONFLICT(uid,day) DO UPDATE SET up=up+excluded.up,down=down+excluded.down`, p.id, day, v.Up, v.Down)
		if err != nil {
			return err
		}
	}
	// 来源与全组流量由同一事务提交，重试不会重复扣减额度。
	for key, v := range d.Sources {
		if err = saveSource(t, p.id, key, v, false); err != nil {
			return err
		}
	}
	return nil
}

// 首次领取才启动相对期限。重发凭据不会重新计时或赠送额度。
func (p *rowPlan) advance(t *sql.Tx, d delta, now int64) {
	p.Up += d.Up
	p.Down += d.Down
	p.Last = max(p.Last, d.Last)
	if p.used > 0 && p.Activated == 0 {
		p.Activated = now
		p.Revision++
		if p.Days > 0 {
			p.Until = now + p.Days*daySeconds
			p.Days = 0
		}
	}
	if !p.disabled && p.NextReset > 0 && now >= p.NextReset {
		p.Up, p.Down = 0, 0
		p.NextReset = p.next(now)
		record(t, p.id, "周期流量重置", "")
	}
}

// 管理操作和定时结算都没有待签发的领取记录。
func (h *hub) reconcile(t *sql.Tx, now int64, force bool, change *input) error {
	return h.commitPlans(t, now, force, change, 0)
}

// 结算、策略变更和代理授权集合在同一事务中收敛。同步失败时保留待写入流量。
func (h *hub) commitPlans(t *sql.Tx, now int64, force bool, change *input, claimID int64) error {
	plans, err := loadPlans(t)
	if err != nil {
		return err
	}
	// Web 不接管计量。只有代理进程读取并核销内存中的未落盘流量。
	var pending map[int64]delta
	if h.remote == nil {
		pending = h.meters.snapshot()
	}
	changed, found := force, false
	for i := range plans {
		p := &plans[i]
		before := p.plan
		d := pending[p.id]
		p.advance(t, d, now)
		if change != nil && p.id == change.ID {
			found = true
			kind, err := p.edit(*change, now)
			if err != nil {
				return err
			}
			record(t, p.id, kind, "")
		}
		if p.NextReset == 0 && !p.disabled {
			p.NextReset = p.next(now)
		}
		p.State = p.status(now)
		// 在扣减邀请次数之前核实最新流量，避免最后一秒的并发兑换浪费次数。
		if p.id == claimID && p.State != "active" && p.State != "scheduled" {
			return policyError("授权暂停、到期或流量用尽")
		}
		if before.State != p.State {
			if p.State == "active" || before.State == "active" {
				changed = true
			}
			if p.State == "expired" {
				record(t, p.id, "授权到期", "")
			}
			if p.State == "exhausted" {
				record(t, p.id, "流量耗尽", "")
			}
			if p.State == "active" && before.State == "scheduled" {
				record(t, p.id, "定时生效", "")
			}
		}
		if before != p.plan || len(d.Days) > 0 {
			if err = p.save(t, d); err != nil {
				return err
			}
		}
	}
	if change != nil && !found {
		return policyError("用户不存在")
	}
	if h.remote != nil {
		// 先提交再通知，避免持有 SQLite 写锁等待另一个写事务。若通知丢失，代理每秒仍会读取已提交状态。
		if err = t.Commit(); err != nil {
			return err
		}
		if err = h.remote.sync(h.db); err != nil {
			log.Print("策略已提交，等待代理进程定时同步")
		}
		return nil
	}
	// Web 重启或只改限制时，不触碰现有监听器。即便 Web 在提交后退出，也能识别新的有效凭据集合。
	current := make(map[int64]string)
	for _, p := range plans {
		if p.State == "active" && p.used > 0 && !p.disabled {
			current[p.id] = p.uuid
		}
	}
	changed = changed || !maps.Equal(h.activeUsers, current)
	if changed {
		if err = h.engine.sync(t); err != nil {
			_ = t.Rollback()
			if !force {
				must(h.engine.sync(h.db))
			}
			return err
		}
	}
	if err = t.Commit(); err != nil {
		if changed && !force {
			must(h.engine.sync(h.db))
		}
		return err
	}
	h.activeUsers = current
	h.meters.publish(plans, pending)
	return nil
}

// 由调用方持有管理锁，每秒触发，到期、清零和恢复不依赖网页刷新。
func (h *hub) settle(now int64, force bool) error {
	t, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer t.Rollback()
	return h.reconcile(t, now, force, nil)
}

// 后台独立的授权管理动作，禁止通过旧版重置邀请绕过额度。
func (h *hub) manage(w http.ResponseWriter, in input) {
	if !h.flushRuntime(w) {
		return
	}
	t, err := h.db.Begin()
	must(err)
	defer t.Rollback()
	err = h.reconcile(t, time.Now().Unix(), false, &in)
	var invalid policyError
	if errors.As(err, &invalid) {
		fail(w, 409, string(invalid))
		return
	}
	must(err)
	send(w, 200, true)
}

// 历史记录只包含日期和字节，不保存访问地址。累计值覆盖全部已记录日期。
func (h *hub) history(w http.ResponseWriter, id int64) {
	var total traffic
	must(h.db.QueryRow("SELECT COALESCE(SUM(up),0),COALESCE(SUM(down),0) FROM daily WHERE uid=?", id).Scan(&total.Up, &total.Down))
	rows, err := h.db.Query("SELECT day,up,down FROM daily WHERE uid=? ORDER BY day DESC LIMIT 90", id)
	must(err)
	defer rows.Close()
	list := []obj{}
	for rows.Next() {
		var day, up, down int64
		must(rows.Scan(&day, &up, &down))
		list = append(list, obj{"date": time.Unix(day*daySeconds, 0).UTC().Format("2006-01-02"), "up": up, "down": down})
	}
	must(rows.Err())
	send(w, 200, obj{"total": total, "days": list})
}

// 邀请可提前领取定时授权，下载的节点只在有效期内提供服务。
func (h *hub) entitled(t *sql.Tx, id int64) (plan, bool) {
	var p plan
	must(t.QueryRow("SELECT "+planColumns+" FROM plans p WHERE uid=?", id).Scan(p.fields()...))
	now := time.Now().Unix()
	return p, !p.Paused && p.State != "disabled" && (p.Until == 0 || p.Until > now) && !h.exhausted(id, p)
}

// 订阅客户端可按标准响应头展示上行、下行和限制。
func (p plan) headers(w http.ResponseWriter) {
	data := fmt.Sprintf("upload=%d; download=%d", p.Up, p.Down)
	if p.Cap > 0 {
		data += fmt.Sprintf("; total=%d", p.Cap)
	}
	if p.Until > 0 {
		data += fmt.Sprintf("; expire=%d", p.Until)
	}
	w.Header().Set("Subscription-Userinfo", data)
}
