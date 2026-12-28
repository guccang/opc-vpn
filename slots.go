// 共享授权的并发规则与实时来源统计。每日用量独立汇总，不保存目的地址。
package main

import (
	"io"
	"net/http"
	"net/netip"
	"sort"
	"time"
)

type slotRule struct {
	Mode   string `json:"mode"`
	MaxIPs int    `json:"maxIPs"`
	PerIP  int    `json:"perIP"`
	Idle   int    `json:"idle"`
}

// 两种模式的上限各自保存，切换不会把连接数误当成 IP 数。
func (r slotRule) check(shared bool) error {
	if !shared {
		return policyError("只有共享授权可设置并发模式")
	}
	if r.Mode != "connections" && r.Mode != "ip" {
		return policyError("无效的并发模式")
	}
	if r.MaxIPs < 1 || r.MaxIPs > maxSharedLimit {
		return policyError("公网 IP 上限应为 1 至 1000")
	}
	if r.PerIP < 0 || r.PerIP > 10000 {
		return policyError("单 IP 连接上限应为 0 至 10000，0 表示不限")
	}
	if r.Idle < 0 || r.Idle > 3600 {
		return policyError("空闲释放时间应为 0 至 3600 秒")
	}
	return nil
}

type peer struct {
	ID          uint64     `json:"id"`
	Addr        netip.Addr `json:"addr"`
	Connections int        `json:"connections"`
	Last        int64      `json:"last"`
	traffic
	idleSince int64
}
type slotCount struct {
	Connections int `json:"connections"`
	Online      int `json:"online"`
	Held        int `json:"held"`
}

// 仅最后一条会话关闭后计时，空闲保留的名额供原地址重连。
func (a *account) expire(now int64) {
	for key, p := range a.peers {
		if p.Connections == 0 && (a.rule.Mode != "ip" || p.idleSince+int64(a.rule.Idle) <= now) {
			delete(a.peers, key)
		}
	}
}

// 在计量锁内完成登记。连接模式也记录活动来源，便于在线切换时复用。
func (a *account) register(l *ledger, b *binding, addr netip.Addr, c io.Closer, now int64) bool {
	p := a.peers[addr]
	if a.rule.Mode == "ip" {
		if !addr.IsValid() || addr.IsUnspecified() {
			return false
		}
		if p == nil || p.Connections == 0 {
			a.expire(now)
			p = a.peers[addr]
		}
		if p == nil && len(a.peers) >= a.rule.MaxIPs || p != nil && a.rule.PerIP > 0 && p.Connections >= a.rule.PerIP {
			return false
		}
	} else if len(a.sessions) >= a.limit {
		return false
	}
	if !addr.IsValid() {
		return true
	}
	if p == nil {
		if a.peers == nil {
			a.peers = make(map[netip.Addr]*peer)
		}
		l.sequence++
		p = &peer{ID: l.sequence, Addr: addr}
		a.peers[addr] = p
	}
	p.Connections++
	p.Last = now
	p.idleSince = 0
	b.peer = p
	b.socket = c
	return true
}

// 流量按实际传输量更新，迟到的写回不会算到同地址下一次上线。
func (b *binding) track(up, down, now int64) {
	if b.peer != nil && up+down > 0 {
		b.peer.Up += up
		b.peer.Down += down
		b.peer.Last = now
		// 会话释放后仍需结清最后一次传输，历史增量独立于在线名额的生命周期。
		if b.a.Sources == nil {
			b.a.Sources = make(map[sourceDay]traffic)
		}
		key := sourceDay{beijingDay(now), b.peer.Addr}
		v := b.a.Sources[key]
		v.Up += up
		v.Down += down
		b.a.Sources[key] = v
	}
}

// 关闭通知可能重复到达，只有首次移除才归还名额。调用者持有计量锁。
func (b *binding) detach(now int64) {
	if b.released {
		return
	}
	b.released = true
	delete(b.a.sessions, b)
	p := b.peer
	if p == nil {
		return
	}
	p.Connections--
	if p.Connections == 0 {
		p.idleSince = now
		if b.a.rule.Mode != "ip" || b.a.rule.Idle == 0 || b.closed.Load() {
			delete(b.a.peers, p.Addr)
		}
	}
}

// 分开统计活动地址、含空闲保留的名额和真实连接。
func (a *account) count() slotCount {
	var result slotCount
	if a == nil || !a.enabled {
		return result
	}
	result.Connections = a.liveCount()
	a.expire(time.Now().Unix())
	result.Held = len(a.peers)
	for _, p := range a.peers {
		if p.Connections > 0 {
			result.Online++
		}
	}
	return result
}

// 主列表只取数字，避免把来源地址附带给不需要明细的界面。
func (l *ledger) occupancy(id int64) slotCount {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accounts[id].count()
}

// 批量汇总共享组，轮询不访问数据库或引擎。
func (l *ledger) summary() map[int64]slotCount {
	l.mu.Lock()
	defer l.mu.Unlock()
	result := map[int64]slotCount{}
	for id, a := range l.accounts {
		if a.enabled && a.limit > 0 {
			result[id] = a.count()
		}
	}
	return result
}

// 管理员按本次上线的编号断开，避免误踢同一 IP 后来建立的新会话。
func (l *ledger) peerSnapshot(id int64, kick uint64) ([]peer, []io.Closer, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.accounts[id]
	rows := []peer{}
	var sockets []io.Closer
	found := kick == 0
	if a == nil || !a.enabled || a.limit == 0 {
		return rows, nil, found
	}
	a.count()
	for addr, p := range a.peers {
		if p.ID != kick {
			rows = append(rows, *p)
			continue
		}
		found = true
		for b := range a.sessions {
			if b.peer == p {
				if b.socket != nil {
					sockets = append(sockets, b.socket)
				}
				b.detach(time.Now().Unix())
			}
		}
		delete(a.peers, addr)
	}
	return rows, sockets, found
}

// 只有登录后的管理端可查看和断开。锁外关闭套接字，避免关闭回调与计量锁相互等待。
func (h *hub) peers(w http.ResponseWriter, in input) {
	if in.ID <= 0 || !(in.Action == "view" && in.PeerID == 0 || in.Action == "kick" && in.PeerID > 0) {
		fail(w, 400, "请选择共享授权与操作")
		return
	}
	rows, sockets, ok := h.meters.peerSnapshot(in.ID, in.PeerID)
	if !ok {
		fail(w, 409, "该地址已离线，请刷新")
		return
	}
	for _, c := range sockets {
		_ = c.Close()
	}
	// 按加入顺序展示，轮询时保持行位置稳定。
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	send(w, 200, obj{"items": rows})
}
