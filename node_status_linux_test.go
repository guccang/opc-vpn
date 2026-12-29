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
