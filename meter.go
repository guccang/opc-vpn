// 访客流量按用户汇总。计量锁不跨越网络读写或数据库操作。
package main

import (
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
	Last int64
	Days map[int64]traffic
}

type account struct {
	delta
	enabled                           bool
	cap, used, until, reset, reserved int64
}

type ledger struct {
	mu       sync.Mutex
	accounts map[int64]*account
}

type binding struct {
	ledger *ledger
	a      *account
	closed *atomic.Bool
}

// 将认证后的用户标签解析为内部编号，未知来源一律不转发。
func (l *ledger) connect(user string, closed *atomic.Bool) *binding {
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
	a.Last = now
	return &binding{l, a, closed}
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
	return b.a.left(time.Now().Unix()) > 0
}

// 按北京时间分日累计，最近连接时间只在认证并建立连接时更新。
func (a *account) add(up, down, now int64) {
	if up+down == 0 {
		return
	}
	day := (now + 8*3600) / 86400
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
	n := min(int64(size), b.a.left(now))
	if packet && n < int64(size) {
		return 0
	}
	if download {
		b.a.reserved += n
	} else {
		b.a.add(n, 0, now)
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
	b.a.add(0, int64(sent), time.Now().Unix())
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
		d.Days = make(map[int64]traffic, len(a.Days))
		for k, v := range a.Days {
			d.Days[k] = v
		}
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
			for k, v := range d.Days {
				day := a.Days[k]
				day.Up -= v.Up
				day.Down -= v.Down
				if day.Up+day.Down == 0 {
					delete(a.Days, k)
				} else {
					a.Days[k] = day
				}
			}
			if a.Last == d.Last && a.Up+a.Down == 0 {
				a.Last = 0
			}
		}
		a.enabled = p.State == "active"
		a.cap = p.Cap
		a.used = p.Up + p.Down
		a.until = p.Until
		a.reset = p.NextReset
		if !a.enabled && a.Last == 0 && a.Up+a.Down == 0 && a.reserved == 0 {
			delete(l.accounts, p.id)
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
