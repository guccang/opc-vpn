// 仅使用合成的本机套接字输出和内存授权测试节点面板，不读取真实客户数据。
package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// 回环、其他端口的监听和连接都不应影响空闲节点的统计。
func TestNodeSocketIsolation(t *testing.T) {
	nodes := []nodeStat{{Name: "Reality", Port: realityPort}, {Name: "SS2022", Port: ssPort}}
	idle := `tcp LISTEN 0 4096 *:8389 *:*
tcp LISTEN 0 4096 127.0.0.1:9443 0.0.0.0:*
tcp LISTEN 0 4096 *:443 *:*
udp UNCONN 0 0 *:8388 *:*
tcp ESTAB 0 0 192.0.2.1:443 192.0.2.8:7004 rtt:1/1
tcp ESTAB 0 0 192.0.2.1:8388 192.0.2.8:7005 rtt:2/1`
	must(parseNodeSockets(strings.NewReader(idle), nodes, "192.0.2.1"))
	if nodes[0].TCP || !nodes[1].TCP || nodes[1].UDP || nodes[0].Connections != 0 || nodes[1].Connections != 0 || nodes[0].RTT != nil || nodes[1].RTT != nil {
		t.Fatal("空闲节点混入了回环或其他端口的状态", nodes)
	}
}

// 按端口分别汇总，排除回环、自连、已关闭和重传退避连接的 RTT。
func TestNodeSocketStats(t *testing.T) {
	nodes := []nodeStat{{Name: "Reality", Port: realityPort}, {Name: "SS2022", Port: ssPort}}
	raw := `udp UNCONN 0 0 0.0.0.0:8389 0.0.0.0:*
tcp LISTEN 0 4096 0.0.0.0:9443 0.0.0.0:* bbr cwnd:10
tcp LISTEN 0 4096 0.0.0.0:8389 0.0.0.0:*
tcp ESTAB 0 0 192.0.2.1:9443 192.0.2.10:7000 bbr rto:400 rtt:170.100/7.803 lastack:100
tcp ESTAB 0 0 192.0.2.1:9443 192.0.2.10:7001 bbr rtt:174.300/1.42 lastack:100
tcp ESTAB 0 0 192.0.2.1:9443 192.0.2.12:7002 backoff:4 rtt:90/6 lastack:5000
tcp ESTAB 0 0 192.0.2.1:9443 192.0.2.13:7003 rtt:700/6 lastack:61000
tcp ESTAB 0 0 192.0.2.1:9443 192.0.2.14:7004 rtt:NaN/6 lastack:13
tcp ESTAB 0 0 192.0.2.1:9443 127.0.0.1:7100 rtt:0.01/1
tcp ESTAB 0 0 192.0.2.1:9443 192.0.2.1:7101 rtt:0.01/1
tcp TIME-WAIT 0 0 192.0.2.1:9443 192.0.2.8:7004 rtt:800/6
tcp ESTAB 0 0 [::ffff:192.0.2.1]:8389 [::ffff:192.0.2.8]:7100 cubic rtt:12.352/0.1 lastack:3000
tcp ESTAB 0 0 192.0.2.1:8389 192.0.2.8:7710 rtt:19.2/18 lastack:60000
tcp ESTAB 0 0 192.0.2.1:8389 192.0.2.9:7741 rtt:980/69 lastack:60
tcp ESTAB 0 0 192.0.2.1:6543 192.0.2.9:7771 rtt:2/1`
	must(parseNodeSockets(strings.NewReader(raw), nodes, "192.0.2.1"))
	a, b := nodes[0], nodes[1]
	if !a.TCP || a.UDP || a.Connections != 5 || a.Samples != 2 || a.Backoff != 1 || a.RTT == nil || *a.RTT != 172.2 {
		t.Fatal("Reality 统计错误", a)
	}
	if !b.TCP || !b.UDP || b.Connections != 3 || b.Samples != 3 || b.RTT == nil || *b.RTT != 19.2 {
		t.Fatal("SS 统计错误", b)
	}
}

// 仅管理员可访问，短缓存可复用，采集失败不假装离线，不把对端地址带入响应。
func TestNodeStatus(t *testing.T) {
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	h.engine = &fakeEngine{}
	const api = "/api/nodes"
	calls := 0
	// 只允许查询固定部署的线路，并检查采集期间没有持有全局请求锁。
	h.nodes.read = func(nodes []nodeStat, host string) error {
		calls++
		if !h.mu.TryLock() {
			t.Fatal("节点采样阻塞了管理锁")
		}
		h.mu.Unlock()
		if host != "127.0.0.1" || len(nodes) != 2 || nodes[0].Name != "Reality" || nodes[0].Port != 9443 || nodes[1].Name != "SS2022" || nodes[1].Port != 8389 {
			t.Fatal("应只采集当前站点分发的两个节点", host, nodes)
		}
		if calls == 4 {
			return errors.New("private probe error")
		}
		raw := "tcp LISTEN 0 100 *:9443 *:*\n"
		if calls == 1 {
			raw += "tcp ESTAB 0 0 192.0.2.1:9443 203.0.113.6:7766 rtt:125/2 lastack:123"
		}
		return parseNodeSockets(strings.NewReader(raw), nodes, host)
	}
	if planCall(h, api, nil, false).Code != 401 || calls != 0 {
		t.Fatal("匿名用户可读取状态")
	}
	h.sessions[digest("local")] = time.Now().Unix() - 1
	if planCall(h, api, nil, true).Code != 401 || calls != 0 {
		t.Fatal("过期会话可读取状态")
	}
	h.sessions[digest("local")] = time.Now().Unix() + 600
	// 通过与前端相同的路径提取报告，并验证传入的地址不会用于采样。
	report := func() nodeReport {
		t.Helper()
		r := planCall(h, api, obj{"address": "203.0.113.1", "port": 22}, true)
		if r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" || strings.Contains(r.Body.String(), "203.0.113.") {
			t.Fatal("状态接口异常", r.Code)
		}
		if strings.Contains(r.Body.String(), `"scope"`) {
			t.Fatal("节点列表仍按用途分组")
		}
		var v nodeReport
		must(json.Unmarshal(r.Body.Bytes(), &v))
		return v
	}
	a := report()
	if len(a.Items) != 2 || a.Items[0].Expected || a.Items[1].Expected || a.Items[0].RTT == nil || *a.Items[0].RTT != 125 || a.Items[0].SampledAt != a.CheckedAt {
		t.Fatal("待机或首次时延错误", a)
	}
	report()
	if calls != 1 {
		t.Fatal("未复用缓存")
	}
	newSubscriber(t, h, terms{})
	h.nodes.recent.CheckedAt -= 5
	b := report()
	if !b.Items[0].Expected || !b.Items[1].Expected || b.Items[0].RTT == nil || b.Items[0].Samples != 0 || b.Items[0].SampledAt != a.CheckedAt {
		t.Fatal("未标明上次采样", b)
	}
	h.nodes.recent.Items[0].SampledAt -= 610
	h.nodes.recent.CheckedAt -= 5
	if report().Items[0].RTT != nil {
		t.Fatal("过期样本仍在显示")
	}
	h.nodes.recent.CheckedAt -= 5
	if r := planCall(h, api, nil, true); r.Code != 503 || strings.Contains(r.Body.String(), "private") {
		t.Fatal("错误处理异常", r.Code)
	}
	if planCall(h, "/api/logout", nil, true).Code != 200 || planCall(h, api, nil, true).Code != 401 {
		t.Fatal("注销未生效")
	}
}
