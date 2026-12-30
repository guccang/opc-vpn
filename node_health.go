// Web 在没有管理页连接时也定时检查两个本机入口及独立的 HTTPS 出口。
// 不使用任何订阅，不要求用户在线，也不把本机连接耗时冒充客户端延迟。
package main

import (
	"context"
	"errors"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	checkEvery      int64 = 30
	checkStale      int64 = 75
	healthRetention int64 = 30 * 86400
	egressPort            = 0
)

var healthPorts = [...]int{realityPort, ssPort, egressPort}

type healthSample struct {
	Port        int      `json:"port"`
	At          int64    `json:"at"`
	Code        string   `json:"code"`
	RTT         *float64 `json:"rttMs"`
	Samples     int      `json:"samples"`
	Connections int      `json:"connections"`
	Backoff     int      `json:"backoff"`
}

// 仅明确的端口和 HTTPS 检查失败计为不可用。网络质量提醒仍计为检查成功。
func healthLevel(code string) string {
	switch code {
	case "ok", "idle", "unknown":
		return code
	case "slow", "loss":
		return "warning"
	default:
		return "down"
	}
}

// 固定连接本机两个已部署端口。成功建连即关闭，不发送协议数据或占用授权名额。
func probeLocal(ctx context.Context, port int) error {
	if port != realityPort && port != ssPort {
		return errors.New("未知监听端口")
	}
	conn, err := (&net.Dialer{Timeout: 1500 * time.Millisecond}).DialContext(ctx, "tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err == nil {
		conn.Close()
	}
	return err
}

// 只记录当前有效的外部 RTT。无样本时页面复用的旧数值不得写入历史。
func checkEntry(ctx context.Context, n nodeStat, dial func(context.Context, int) error) healthSample {
	v := healthSample{Port: n.Port, Code: "ok", Connections: n.Connections, Backoff: n.Backoff}
	if n.Samples > 0 && n.RTT != nil {
		v.Samples, v.RTT = n.Samples, n.RTT
	}
	switch {
	case !n.Expected:
		v.Code = "idle"
		v.RTT, v.Samples = nil, 0
	case !n.TCP:
		v.Code = "tcp_missing"
	case n.Port == ssPort && !n.UDP:
		v.Code = "udp_missing"
	default:
		if err := dial(ctx, n.Port); err != nil {
			v.Code = "tcp_failed"
			if errors.Is(err, context.DeadlineExceeded) {
				v.Code = "tcp_timeout"
			}
		} else if n.Backoff >= 3 && n.Backoff*2 >= n.Connections {
			v.Code = "loss"
		} else if v.RTT != nil && *v.RTT >= 500 {
			v.Code = "slow"
		}
	}
	return v
}

// 每轮直接请求与订阅测速相同的固定地址，不跟随跳转，不经用户代理，不发送用户信息。
var healthHTTP = &http.Client{
	Timeout:   5 * time.Second,
	Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16384},
	// 任何重定向按非 204 响应处理，避免测试目标改变。
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// 测量单独的出口 HTTPS 往返。失败只说明该测试请求不成功，不改变两条入口的可用率。
func checkEgress(ctx context.Context, client *http.Client) healthSample {
	v := healthSample{Port: egressPort, Code: "https_failed"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.gstatic.com/generate_204", nil)
	if err != nil {
		v.Code = "unknown"
		return v
	}
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			v.Code = "https_timeout"
		}
		return v
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		v.Code = "https_status"
		return v
	}
	ms := math.Max(0.1, math.Round(float64(time.Since(start).Microseconds())/100)/10)
	v.Code, v.RTT, v.Samples = "ok", &ms, 1
	return v
}

// 采集失败以未知单独入库。探测在事务外完成，关闭 Web 时取消未完成的采样。
func (h *hub) sampleHealth(ctx context.Context) error {
	now := time.Now().Unix()
	report, err := h.inspectNodes()
	batch := make([]healthSample, 0, len(healthPorts))
	if err != nil {
		for _, port := range healthPorts {
			batch = append(batch, healthSample{Port: port, Code: "unknown"})
		}
	} else {
		active := false
		for _, n := range report.Items {
			active = active || n.Expected
			batch = append(batch, checkEntry(ctx, n, probeLocal))
		}
		out := healthSample{Port: egressPort, Code: "idle"}
		if active {
			out = checkEgress(ctx, healthHTTP)
		}
		batch = append(batch, out)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return saveHealth(h.health, now, batch)
}

// 单个定时任务串行采样，监控页面的打开、刷新和关闭均不触发额外探测。
func (h *hub) monitorNodes(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(checkEvery) * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := h.sampleHealth(ctx); err != nil && ctx.Err() == nil {
			log.Print("节点监控采样保存失败，将在下一轮重试")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
