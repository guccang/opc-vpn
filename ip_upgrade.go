// 兼容仍在运行的旧代理。Web 从只读快照取增量，新代理上线后自动退出兼容采集。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"time"
)

// 同一代理内上线编号全局递增。检查点只需编号和字节数，不另存来源地址。
type ipCursor struct {
	Instance int64
	Offsets  map[uint64]traffic
}

// 第一次读取仅建立基线，不能把升级前多天累计的在线用量计入今天。
// 同一实例中新出现的编号从零计，断线重连、同一地址再次上线均独立核算。
func recordSamples(db *sql.DB, instance, now int64, groups map[int64][]peer) error {
	var raw []byte
	var prev ipCursor
	err := db.QueryRow("SELECT v FROM kv WHERE k='ip-sample'").Scan(&raw)
	if err == nil {
		if err = json.Unmarshal(raw, &prev); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	next := ipCursor{Instance: instance, Offsets: make(map[uint64]traffic)}
	continuing := prev.Instance == instance && prev.Offsets != nil
	for _, rows := range groups {
		for _, p := range rows {
			next.Offsets[p.ID] = p.traffic
		}
	}
	if continuing && maps.Equal(prev.Offsets, next.Offsets) {
		return nil
	}
	raw, err = json.Marshal(next)
	if err != nil {
		return err
	}
	// 检查点与增量同一事务落库，Web 重启不会重复入账。此时已完成全部套接字请求。
	t, err := db.Begin()
	if err != nil {
		return err
	}
	defer t.Rollback()
	if continuing {
		for id, rows := range groups {
			for _, p := range rows {
				old := prev.Offsets[p.ID]
				if !p.Addr.IsValid() || p.Up < old.Up || p.Down < old.Down {
					continue
				}
				v := traffic{Up: p.Up - old.Up, Down: p.Down - old.Down}
				day := beijingDay(min(now, p.Last))
				if day <= beijingDay(now)-ipRetention {
					continue
				}
				if err = saveSource(t, id, sourceDay{day, p.Addr.Unmap().WithZone("")}, v, true); err != nil {
					return err
				}
			}
		}
	}
	_, err = t.Exec("INSERT INTO kv(k,v) VALUES('ip-sample',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", raw)
	if err != nil {
		return err
	}
	return t.Commit()
}

// 只请求当前有名额的共享组。空闲保留期间也能读取最后一笔传输。
func (h *hub) sampleLegacy(socket string) (native bool, err error) {
	info, err := os.Stat(socket)
	if err != nil {
		return false, err
	}
	resp, err := h.remote.request("counts", controlInput{Action: "summary"})
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, errors.New("无法读取共享组")
	}
	if resp.Header.Get("X-NodeHub-IP-History") == "native" {
		_, err = h.db.Exec("DELETE FROM kv WHERE k='ip-sample'")
		return err == nil, err
	}
	var counts map[int64]slotCount
	if err = json.NewDecoder(resp.Body).Decode(&counts); err != nil {
		return false, err
	}
	groups := make(map[int64][]peer)
	for id, c := range counts {
		if c.Held == 0 {
			continue
		}
		var reply struct{ Items []peer }
		if err = h.remote.call("peers", controlInput{ID: id, Action: "view"}, &reply); err != nil {
			return false, err
		}
		groups[id] = reply.Items
	}
	// 代理若在两次读取之间切换，整批放弃，避免和新代理的原生计量叠加。
	after, err := os.Stat(socket)
	if err != nil || !os.SameFile(info, after) || info.ModTime() != after.ModTime() {
		return false, err
	}
	return false, recordSamples(h.db, info.ModTime().UnixNano(), time.Now().Unix(), groups)
}

// 兼容期后台每秒运行，无需管理员打开页面。采集错误不会阻断登录、转发或核销流量。
func (h *hub) bridgeIPHistory(ctx context.Context, socket string) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var cleaned int64
	var failed bool
	for ctx.Err() == nil {
		native, err := h.sampleLegacy(socket)
		if native {
			return
		}
		if err != nil && !failed {
			log.Print("来源统计暂时不可用，正在重试")
		}
		failed = err != nil
		pruneIPHistory(h.db, time.Now().Unix(), &cleaned)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
