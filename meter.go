// 访客流量按用户汇总。计量锁不跨越网络读写或数据库操作。
package main

import (
	"io"
	"maps"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type traffic struct {
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

type delta struct {
	traffic
	Last    int64
	Days    map[int64]traffic
	Sources map[sourceDay]traffic
}

type account struct {
	rule  slotRule
	peers map[netip.Addr]*peer
	epoch *atomic.Bool
	delta
	limit                             int
	sessions                          map[*binding]struct{}
	enabled                           bool
	cap, used, until, reset, reserved int64
}

type ledger struct {
	sequence uint64
	mu       sync.Mutex
	accounts map[int64]*account
}

type binding struct {
	peer     *peer
	socket   io.Closer
	ledger   *ledger
	a        *account
	closed   *atomic.Bool
	shared   bool
	released bool
}

// 将认证后的用户标签解析为内部编号，未知来源一律不转发。
func (l *ledger) connect(user string, closed *atomic.Bool) *binding {
	return l.admit(user, closed, netip.Addr{}, nil)
}

// TCP 和 UDP 只使用认证入站携带的实际来源，准入、去重和登记共用一把锁。
func (l *ledger) admit(user string, closed *atomic.Bool, addr netip.Addr, socket io.Closer) *binding {
	raw, ok := strings.CutPrefix(user, "guest-")
	if !ok {
		return nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.accounts[id]
	now := time.Now().Unix()
	if a == nil || closed.Load() || a.left(now) <= 0 {
		return nil
	}
	b := &binding{ledger: l, a: a, closed: closed, shared: a.limit > 0}
	if b.shared {
		if a.epoch != closed {
			a.liveCount()
			a.epoch = closed
		}
		if !a.register(l, b, addr.Unmap().WithZone(""), socket, now) {
			return nil
		}
		if a.sessions == nil {
			a.sessions = make(map[*binding]struct{})
		}
		a.sessions[b] = struct{}{}
	}
	a.Last = now
	return b
}

// 调用方持有计量锁。访客引擎重建后旧连接失效，迟到的关闭通知不影响新连接。
func (a *account) liveCount() int {
	for b := range a.sessions {
		if b.closed.Load() {
			b.detach(time.Now().Unix())
		}
	}
	return len(a.sessions)
}

// 只从原授权的集合删除当前会话，避免重复关闭多还名额。
func (b *binding) release() {
	b.ledger.mu.Lock()
	defer b.ledger.mu.Unlock()
	b.detach(time.Now().Unix())
}

// 后台短轮询只取共享组当前占用，不触发计量落盘或引擎重载。
func (l *ledger) sharedCounts() map[int64]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	counts := make(map[int64]int)
	for id, a := range l.accounts {
		if a.enabled && a.limit > 0 {
			counts[id] = a.liveCount()
		}
	}
	return counts
}

// 返回当前真实的 TCP 流与 UDP 会话总数。
func (l *ledger) connections(id int64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.accounts[id]; a != nil {
		return a.liveCount()
	}
	return 0
}

// 返回本次可传输的最大字节数。重置边界先暂停，数据库切换周期后继续。
func (a *account) left(now int64) int64 {
	if !a.enabled || a.until > 0 && now >= a.until || a.reset > 0 && now >= a.reset {
		return 0
	}
	if a.cap == 0 {
		return 1 << 62
	}
	return max(0, a.cap-a.used-a.Up-a.Down-a.reserved)
}

// 连接在阻塞读取前先检查是否已被暂停。
func (b *binding) allowed() bool {
	if b == nil || b.closed.Load() {
		return false
	}
	b.ledger.mu.Lock()
	defer b.ledger.mu.Unlock()
	return !b.released && b.a.left(time.Now().Unix()) > 0
}

// 按北京时间分日累计，最近连接时间只在认证并建立连接时更新。
func (a *account) add(up, down, now int64) {
	if up+down == 0 {
		return
	}
	day := beijingDay(now)
	if a.Days == nil {
		a.Days = make(map[int64]traffic)
	}
	d := a.Days[day]
	d.Up += up
	d.Down += down
	a.Days[day] = d
	a.Up += up
	a.Down += down
}

// 上传在数据交给出站前计量。下载先预留，数据报不允许部分转发。
func (b *binding) take(size int, download, packet bool) int {
	if b == nil || b.closed.Load() {
		return 0
	}
	b.ledger.mu.Lock()
	defer b.ledger.mu.Unlock()
	now := time.Now().Unix()
	if b.released || b.closed.Load() {
		return 0
	}
	n := min(int64(size), b.a.left(now))
	if packet && n < int64(size) {
		return 0
	}
	if download {
		b.a.reserved += n
	} else {
		b.a.add(n, 0, now)
		b.track(n, 0, now)
	}
	return int(n)
}

// 下载按写入结果扣费，失败的部分归还额度。
func (b *binding) paid(held, sent int) {
	if b == nil {
		return
	}
	b.ledger.mu.Lock()
	defer b.ledger.mu.Unlock()
	b.a.reserved -= int64(held)
	now := time.Now().Unix()
	b.a.add(0, int64(sent), now)
	b.track(0, int64(sent), now)
}

// 复制待入账增量，事务失败后仍可重试。网络收发不必等待磁盘写入。
func (l *ledger) snapshot() map[int64]delta {
	l.mu.Lock()
	defer l.mu.Unlock()
	result := map[int64]delta{}
	for id, a := range l.accounts {
		if a.Last == 0 && a.Up+a.Down == 0 {
			continue
		}
		d := a.delta
		d.Days = maps.Clone(a.Days)
		d.Sources = maps.Clone(a.Sources)
		result[id] = d
	}
	return result
}

// 只核销本次已提交的增量，保留快照后产生的字节和仍在发送的数据。
func (l *ledger) publish(plans []rowPlan, paid map[int64]delta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.accounts == nil {
		l.accounts = make(map[int64]*account)
	}
	for _, p := range plans {
		a := l.accounts[p.id]
		if a == nil {
			if p.State != "active" {
				continue
			}
			a = &account{}
			l.accounts[p.id] = a
		}
		if d, ok := paid[p.id]; ok {
			a.Up -= d.Up
			a.Down -= d.Down
			deductPaid(a.Days, d.Days)
			deductPaid(a.Sources, d.Sources)
			if a.Last == d.Last && a.Up+a.Down == 0 {
				a.Last = 0
			}
		}
		a.enabled = p.State == "active"
		// 在线改限只影响后续准入，保留同组全部在途会话和流量。降额后等占用降至上限以下再放行。
		a.limit = p.ConnectionLimit
		a.rule = p.Slots
		a.expire(time.Now().Unix())
		a.cap = p.Cap
		a.used = p.Up + p.Down
		a.until = p.Until
		a.reset = p.NextReset
		if !a.enabled && a.Last == 0 && a.Up+a.Down == 0 && a.reserved == 0 {
			delete(l.accounts, p.id)
		}
	}
}

// 仅核销已提交的流量，快照之后同一日期和来源的新流量留在下批处理。
func deductPaid[K comparable](pending, paid map[K]traffic) {
	for key, v := range paid {
		rest := pending[key]
		rest.Up -= v.Up
		rest.Down -= v.Down
		if rest.Up == 0 && rest.Down == 0 {
			delete(pending, key)
		} else {
			pending[key] = rest
		}
	}
}

// 订阅和补发入口同时检查尚未落盘的增量，避免在结算间隔内继续领取。
func (l *ledger) exhausted(id int64, p plan) bool {
	if p.Cap == 0 {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	used := p.Up + p.Down
	if a := l.accounts[id]; a != nil {
		used += a.Up + a.Down
	}
	return used >= p.Cap
}
