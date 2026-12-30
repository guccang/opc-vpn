// 管理员只读的节点历史接口。时间范围、分桶和分页均受限，查询不触发网络探测。
package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

const incidentsPerPage = 8

type healthBucket struct {
	At       int64    `json:"at"`
	RTT      *float64 `json:"rttMs"`
	Peak     *float64 `json:"peakMs"`
	Samples  int      `json:"samples"`
	Checks   int      `json:"checks"`
	Failed   int      `json:"failed"`
	Warnings int      `json:"warnings"`
	Unknown  int      `json:"unknown"`
}

type healthSeries struct {
	Port     int            `json:"port"`
	Latest   *healthSample  `json:"latest"`
	Checks   int            `json:"checks"`
	Failed   int            `json:"failed"`
	Warnings int            `json:"warnings"`
	Unknown  int            `json:"unknown"`
	Points   []healthBucket `json:"points,omitempty"`
}

type nodeIncident struct {
	Port   int    `json:"port"`
	Code   string `json:"code"`
	Start  int64  `json:"start"`
	Last   int64  `json:"last"`
	End    int64  `json:"end"`
	Result string `json:"result"`
	Checks int    `json:"checks"`
}

type healthReport struct {
	From      int64          `json:"from"`
	To        int64          `json:"to"`
	Step      int64          `json:"step"`
	Stale     int64          `json:"stale"`
	Series    []healthSeries `json:"series"`
	Incidents []nodeIncident `json:"incidents"`
	Total     int            `json:"total"`
	PageSize  int            `json:"pageSize"`
}

// 仅统计有明确结果的检查。分桶内取各次 RTT 中位数的均值与峰值，缺测保持为空。
func (out *healthReport) loadSeries(ctx context.Context, tx *sql.Tx, port int, chart bool) error {
	series := healthSeries{Port: port}
	latest := healthSample{Port: port}
	err := tx.QueryRowContext(ctx, "SELECT at,code,rtt,n,connections,backoff FROM samples WHERE port=? AND at<=? ORDER BY at DESC LIMIT 1", port, out.To).
		Scan(&latest.At, &latest.Code, &latest.RTT, &latest.Samples, &latest.Connections, &latest.Backoff)
	if err == nil {
		series.Latest = &latest
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// 摘要只返回统计总数。曲线最多约 360 个点，刷新不会向浏览器发送原始明细。
	step := out.Step
	if !chart {
		step = 1 << 40
	}
	rows, err := tx.QueryContext(ctx, `SELECT at/?*?, ROUND(AVG(rtt),1), MAX(rtt), SUM(n),
 SUM(level IN ('ok','warning','down')), SUM(level='down'), SUM(level='warning'), SUM(level='unknown')
 FROM samples WHERE port=? AND at>? AND at<=? GROUP BY 1 ORDER BY 1`, step, step, port, out.From, out.To)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v healthBucket
		if err = rows.Scan(&v.At, &v.RTT, &v.Peak, &v.Samples, &v.Checks, &v.Failed, &v.Warnings, &v.Unknown); err != nil {
			return err
		}
		series.Checks += v.Checks
		series.Failed += v.Failed
		series.Warnings += v.Warnings
		series.Unknown += v.Unknown
		if chart {
			series.Points = append(series.Points, v)
		}
	}
	out.Series = append(out.Series, series)
	return rows.Err()
}

// 按区间相交筛选，跨越查询起点的故障仍显示实际开始时间。进行中的故障优先。
func (out *healthReport) loadIncidents(ctx context.Context, tx *sql.Tx, port, page int) error {
	const filter = ` FROM incidents WHERE start<=? AND (end=0 OR end>?) AND (?=-1 OR port=?)`
	args := []any{out.To, out.From, port, port}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*)"+filter, args...).Scan(&out.Total); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT port,start,code,last,checks,end,result"+filter+
		" ORDER BY (end=0) DESC,start DESC,port LIMIT ? OFFSET ?", append(args, incidentsPerPage, page*incidentsPerPage)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v nodeIncident
		if err = rows.Scan(&v.Port, &v.Start, &v.Code, &v.Last, &v.Checks, &v.End, &v.Result); err != nil {
			return err
		}
		out.Incidents = append(out.Incidents, v)
	}
	return rows.Err()
}

// 使用同一只读快照生成所选时段的统计，避免跨轮刷新时故障与成功率不同步。
func readHealth(ctx context.Context, db *sql.DB, now, hours, step int64, action string, port, page int) (healthReport, error) {
	out := healthReport{From: now - hours*3600, To: now, Step: step, Stale: checkStale, PageSize: incidentsPerPage, Incidents: []nodeIncident{}}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if action != "incidents" {
		for _, p := range healthPorts {
			if err = out.loadSeries(ctx, tx, p, action == "chart"); err != nil {
				return out, err
			}
		}
	}
	if action != "chart" {
		if err = out.loadIncidents(ctx, tx, port, page); err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
}

// 调用方已验证管理员会话。不接受客户端传入的网络目标或任意时间跨度。
func (h *hub) nodeHistory(w http.ResponseWriter, r *http.Request, in input) {
	if in.Hours == 0 {
		in.Hours = 24
	}
	if in.Action == "" {
		in.Action = "summary"
	}
	step := map[int]int64{1: 30, 24: 300, 168: 1800, 720: 7200}[in.Hours]
	port, ok := map[string]int{"": -1, "reality": realityPort, "ss": ssPort, "egress": egressPort}[in.Mode]
	if step == 0 || !ok || in.Page < 0 || in.Page > 50000 || (in.Action != "chart" && in.Action != "incidents" && in.Action != "summary") {
		fail(w, 400, "请检查节点和时间范围")
		return
	}
	if h.health == nil {
		fail(w, 503, "监控存储暂不可用")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := readHealth(ctx, h.health, time.Now().Unix(), int64(in.Hours), step, in.Action, port, in.Page)
	if err != nil {
		fail(w, 503, "暂时无法读取节点监控记录")
		return
	}
	send(w, 200, out)
}
