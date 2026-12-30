//go:build integration && with_utls

// 在部署主机上以 Web 账户验证真实 ss 格式和权限，使用独立内存数据库，不加载生产授权。
package main

import (
	"encoding/json"
	"testing"
	"time"
)

// 只查询本机既有端口并输出汇总值，不打开访客连接或打印客户端地址。
func TestNodeStatusLinux(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.sessions[digest("local")] = time.Now().Unix() + 60
	r := planCall(h, "/api/nodes", nil, true)
	if r.Code != 200 {
		t.Fatal("读取线路失败", r.Code)
	}
	var report nodeReport
	must(json.Unmarshal(r.Body.Bytes(), &report))
	if len(report.Items) != 2 || report.Items[0].Port != realityPort || report.Items[1].Port != ssPort || report.CheckedAt <= 0 {
		t.Fatal("节点列表与订阅端口不一致")
	}
	for _, n := range report.Items {
		var median any = "暂无样本"
		if n.RTT != nil {
			median = *n.RTT
		}
		t.Logf("%s %d TCP=%t UDP=%t 连接=%d 退避=%d 样本=%d RTT(ms)=%v", n.Name, n.Port, n.TCP, n.UDP, n.Connections, n.Backoff, n.Samples, median)
		if n.Samples > n.Connections || n.Backoff+n.Samples > n.Connections || (n.Samples == 0) != (n.RTT == nil) {
			t.Fatal("采样数据不一致")
		}
	}
}

// 显式部署验收使用临时授权和独立监控库，只在已有双节点主机上检查监听和出口。
func TestNodeHealthLinux(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	newSubscriber(t, h, terms{})
	var err error
	h.health, err = openHealth(":memory:")
	must(err)
	defer h.health.Close()
	must(h.sampleHealth(t.Context()))
	r := planCall(h, "/api/node-history", obj{"action": "chart", "hours": 1}, true)
	var report healthReport
	must(json.Unmarshal(r.Body.Bytes(), &report))
	if r.Code != 200 || len(report.Series) != 3 {
		t.Fatal("监控读取失败", r.Code)
	}
	for _, s := range report.Series {
		if s.Checks != 1 || s.Failed != 0 || s.Latest == nil || len(s.Points) != 1 {
			t.Fatal("实机检查失败", s)
		}
		t.Logf("port=%d result=%s clientSamples=%d", s.Port, s.Latest.Code, s.Latest.Samples)
	}
}
