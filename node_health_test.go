// 监控专项测试只使用合成套接字、临时数据库和内存 HTTP 传输，不改变线上监听。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 验证无授权、部分监听、超时与真实延迟告警的边界，缓存值不参与新一轮统计。
func TestHealthClassification(t *testing.T) {
	ms := 500.0
	for _, tc := range []struct {
		node nodeStat
		fail error
		code string
		dial bool
	}{
		{nodeStat{Port: ssPort}, nil, "idle", false},
		{nodeStat{Expected: true, Port: realityPort}, nil, "tcp_missing", false},
		{nodeStat{Expected: true, Port: ssPort, TCP: true}, nil, "udp_missing", false},
		{nodeStat{Expected: true, Port: realityPort, TCP: true, RTT: &ms}, nil, "ok", true},
		{nodeStat{Expected: true, Port: ssPort, TCP: true, UDP: true}, context.DeadlineExceeded, "tcp_timeout", true},
		{nodeStat{Expected: true, Port: realityPort, TCP: true}, errors.New("private detail"), "tcp_failed", true},
		{nodeStat{Expected: true, Port: realityPort, TCP: true, Connections: 6, Backoff: 3}, nil, "loss", true},
		{nodeStat{Expected: true, Port: realityPort, TCP: true, Connections: 7, Backoff: 3}, nil, "ok", true},
		{nodeStat{Expected: true, Port: realityPort, TCP: true, RTT: &ms, Samples: 3}, nil, "slow", true},
	} {
		called := false
		// 只允许探测当前节点，不触发真实连接。
		v := checkEntry(t.Context(), tc.node, func(_ context.Context, p int) error {
			called = true
			if p != tc.node.Port {
				t.Fatal("端口错位")
			}
			return tc.fail
		})
		if v.Code != tc.code || called != tc.dial || v.Samples == 0 && v.RTT != nil {
			t.Fatal("判定不符", tc, v)
		}
	}
	if probeLocal(t.Context(), 22) == nil {
		t.Fatal("不应允许其他探测端口")
	}
}

type testHealthTransport int

// 断言出口检测的目标固定，无任何用户凭据。
func (status testHealthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != "https://www.gstatic.com/generate_204" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
		panic("检测目标或凭据错误")
	}
	if status == 0 {
		return nil, context.DeadlineExceeded
	}
	return &http.Response{StatusCode: int(status), Body: http.NoBody, Header: http.Header{"Location": {"https://example.invalid/"}}}, nil
}

// 出口故障不会记到任一代理入口。
func TestHealthEgress(t *testing.T) {
	for status, code := range map[int]string{204: "ok", 302: "https_status", 500: "https_status", 0: "https_timeout"} {
		c := *healthHTTP
		c.Transport = testHealthTransport(status)
		r := checkEgress(t.Context(), &c)
		if r.Code != code || r.Port != egressPort || (status == 204) != (r.RTT != nil) {
			t.Fatal(status, r)
		}
	}
}

// 多轮连续故障跨进程重启仍为同一段。缺采、待机不算停机，恢复和原因变化各自标记。
func TestHealthHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health.db")
	db, err := openHealth(path)
	must(err)
	base := int64(1800000000)
	// 为同一节点写入给定时刻的诊断结果。
	put := func(offset int64, code string, ms float64) {
		v := healthSample{Port: realityPort, Code: code}
		if ms > 0 {
			v.RTT = &ms
			v.Samples = 2
		}
		must(saveHealth(db, base+offset, []healthSample{v}))
	}
	put(0, "idle", 0)
	put(30, "ok", 100)
	put(60, "tcp_missing", 0)
	put(60, "ok", 0)
	must(db.Close())
	db, err = openHealth(path)
	must(err)
	defer db.Close()
	put(90, "tcp_missing", 0)
	ongoing, err := readHealth(t.Context(), db, base+92, 1, 30, "incidents", realityPort, 0)
	must(err)
	if ongoing.Total != 1 || ongoing.Incidents[0].Checks != 2 || ongoing.Incidents[0].End != 0 {
		t.Fatal(ongoing)
	}
	put(120, "ok", 200)
	put(150, "slow", 600)
	put(180, "unknown", 0)
	put(210, "idle", 0)
	put(240, "tcp_failed", 0)
	put(390, "ok", 0)
	out, err := readHealth(t.Context(), db, base+391, 24, 300, "chart", -1, 0)
	must(err)
	s := out.Series[0]
	if s.Checks != 7 || s.Failed != 3 || s.Warnings != 1 || s.Unknown != 1 || len(s.Points) != 2 || *s.Points[0].RTT != 300 || *s.Points[0].Peak != 600 || s.Points[1].RTT != nil {
		t.Fatal(s)
	}
	list, err := readHealth(t.Context(), db, base+391, 24, 300, "incidents", -1, 0)
	must(err)
	if list.Total != 5 || list.Incidents[0].Code != "gap" || list.Incidents[1].Result != "interrupted" || list.Incidents[2].Result != "idle" || list.Incidents[4].Result != "recovered" || list.Incidents[4].End != base+120 {
		t.Fatal(list)
	}
	put(healthRetention+400, "ok", 300)
	var n int
	must(db.QueryRow("SELECT COUNT(*) FROM samples").Scan(&n))
	if n != 1 {
		t.Fatal("过期采样未清理", n)
	}
	must(db.QueryRow("SELECT COUNT(*) FROM incidents WHERE code!='gap'").Scan(&n))
	if n != 0 {
		t.Fatal("过期事件未清理", n)
	}
}

// 历史接口只允许站内管理员访问。采集错误和实时汇总失败时仍可读取已保存记录。
func TestHealthAPI(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	const api = "/api/node-history"
	now := time.Now().Unix()
	if planCall(h, api, nil, false).Code != 401 {
		t.Fatal("匿名会话不应通过")
	}
	h.sessions[digest("local")] = now + 100
	if planCall(h, api, nil, true).Code != 503 {
		t.Fatal("监控库异常未单独上报")
	}
	var err error
	h.health, err = openHealth(":memory:")
	must(err)
	defer h.health.Close()
	for _, bad := range []obj{{"hours": 999}, {"page": -1}, {"mode": "external"}, {"action": "delete"}} {
		if planCall(h, api, bad, true).Code != 400 {
			t.Fatal("接受了非法查询", bad)
		}
	}
	// 用合成数据检查分页、权限和固定投影。
	for i := 0; i < 20; i++ {
		v := healthSample{Port: ssPort, Code: "ok"}
		if i%2 == 0 {
			v.Code = "udp_missing"
		}
		must(saveHealth(h.health, now-630+int64(i)*30, []healthSample{v}))
	}
	// 旧记录的读取不得依赖 ss 可用，或向管理员转发内部错误内容。
	h.nodes.read = func([]nodeStat, string) error { return errors.New("private probe error") }
	must(h.sampleHealth(t.Context()))
	r := planCall(h, api, obj{"action": "incidents", "mode": "ss", "page": 1, "hours": 1}, true)
	var out healthReport
	must(json.Unmarshal(r.Body.Bytes(), &out))
	if r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" || out.Total != 11 || len(out.Incidents) != 3 || strings.Contains(r.Body.String(), "private") {
		t.Fatal(r.Body.String())
	}
	r = planCall(h, api, nil, true)
	var summary healthReport
	must(json.Unmarshal(r.Body.Bytes(), &summary))
	if len(summary.Series) != 3 || summary.Series[1].Checks != 20 || summary.Series[1].Latest.Code != "unknown" || summary.Series[1].Points != nil {
		t.Fatal(summary)
	}
	h.sessions[digest("local")] = now - 1
	if planCall(h, api, nil, true).Code != 401 {
		t.Fatal("过期会话可用")
	}
	// 常规 GET 不得返回任何监控内容。
	req := httptest.NewRequest("GET", testOrigin+api, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
