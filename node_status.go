// 仅管理端读取本机已部署线路的监听状态和 TCP 时延，不使用访客凭据发起探测。
package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type nodeStat struct {
	Name        string   `json:"name"`
	Scope       string   `json:"scope"`
	Port        int      `json:"port"`
	Expected    bool     `json:"expected"`
	TCP         bool     `json:"tcp"`
	UDP         bool     `json:"udp"`
	Connections int      `json:"connections"`
	Backoff     int      `json:"backoff"`
	Samples     int      `json:"samples"`
	RTT         *float64 `json:"rttMs"`
	SampledAt   int64    `json:"sampledAt"`
}

type nodeReport struct {
	Host      string     `json:"host"`
	CheckedAt int64      `json:"checkedAt"`
	Items     []nodeStat `json:"items"`
}

type nodeMonitor struct {
	mu     sync.Mutex
	recent nodeReport
	read   func([]nodeStat, string) error
}

// 自用线路独立部署，仅识别已启用的指定单元，不把任意 HTTPS 服务当作 Reality。
func ownerNodeEnabled(instance string) bool {
	_, err := os.Stat("/etc/systemd/system/multi-user.target.wants/verge-xray@" + instance + ".service")
	return err == nil
}

// 按实际激活的授权区分按需待机与异常停监听，不查询任何令牌或节点密钥。
func (h *hub) deployedNodes() ([]nodeStat, error) {
	var reality, ss bool
	err := h.db.QueryRow(`SELECT COALESCE(MAX(g.mode!='ss'),0),COALESCE(MAX(g.mode!='reality'),0)
 FROM guest g JOIN plans p ON p.uid=g.id WHERE g.disabled=0 AND g.used>0 AND p.state='active'`).Scan(&reality, &ss)
	if err != nil {
		return nil, err
	}
	nodes := []nodeStat{
		{Name: "Reality", Scope: "guest", Port: realityPort, Expected: reality},
		{Name: "SS2022", Scope: "guest", Port: ssPort, Expected: ss},
	}
	if ownerNodeEnabled("reality") {
		nodes = append(nodes, nodeStat{Name: "Reality", Scope: "owner", Port: 443, Expected: true})
	}
	if ownerNodeEnabled("ss") {
		nodes = append(nodes, nodeStat{Name: "SS2022", Scope: "owner", Port: 8388, Expected: true})
	}
	return nodes, nil
}

// 内核使用毫秒报告平滑往返时间。排除回环、自连、长期无确认和重传退避的样本。
func tcpRTT(n *nodeStat, fields []string, host string) float64 {
	remote, err := netip.ParseAddrPort(fields[5])
	if err != nil || remote.Addr().IsLoopback() || remote.Addr().Unmap().String() == host {
		return 0
	}
	n.Connections++
	var rtt float64
	var stale, backoff bool
	for _, f := range fields[6:] {
		k, v, _ := strings.Cut(f, ":")
		switch k {
		case "rtt":
			value, _, _ := strings.Cut(v, "/")
			rtt, _ = strconv.ParseFloat(value, 64)
		case "lastack":
			ms, err := strconv.ParseUint(v, 10, 64)
			stale = err != nil || ms > 60000
		case "backoff":
			count, _ := strconv.Atoi(v)
			backoff = count > 0
		}
	}
	if backoff {
		n.Backoff++
	}
	if stale || backoff || math.IsInf(rtt, 0) || math.IsNaN(rtt) {
		return 0
	}
	return rtt
}

// 逐行聚合 ss 的单行输出，丢弃对端地址，只返回每个端口的计数与中位数。
func parseNodeSockets(r io.Reader, nodes []nodeStat, host string) error {
	ports := make(map[int]*nodeStat)
	samples := make(map[int][]float64)
	for i := range nodes {
		ports[nodes[i].Port] = &nodes[i]
	}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		f := strings.Fields(scanner.Text())
		if len(f) < 6 {
			continue
		}
		i := strings.LastIndexByte(f[4], ':')
		if i < 0 {
			continue
		}
		port, err := strconv.Atoi(f[4][i+1:])
		n := ports[port]
		if err != nil || n == nil {
			continue
		}
		if local, err := netip.ParseAddr(strings.Trim(f[4][:i], "[]")); err == nil && local.IsLoopback() {
			continue
		}
		switch {
		case f[0] == "tcp" && f[1] == "LISTEN":
			n.TCP = true
		case f[0] == "udp" && f[1] == "UNCONN" && n.Name == "SS2022":
			n.UDP = true
		case f[0] == "tcp" && f[1] == "ESTAB":
			if ms := tcpRTT(n, f, host); ms > 0 {
				samples[port] = append(samples[port], ms)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	for port, values := range samples {
		sort.Float64s(values)
		n := len(values)
		median := max(0.1, math.Round((values[(n-1)/2]+values[n/2])*5)/10)
		ports[port].Samples = n
		ports[port].RTT = &median
	}
	return nil
}

// 仅查询程序内的固定端口，不接受请求提供的主机、命令或端口，不产生网络流量。
func readNodeSockets(nodes []nodeStat, host string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	filters := make([]string, 0, len(nodes))
	for _, n := range nodes {
		filters = append(filters, "sport = :"+strconv.Itoa(n.Port))
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/ss", "-HnatuOi", "( "+strings.Join(filters, " or ")+" )")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	err = parseNodeSockets(out, nodes, host)
	if err != nil {
		cancel()
	}
	return errors.Join(err, cmd.Wait())
}

// 并发刷新复用短缓存。空闲时保留最近十分钟的实测值，并保留原采样时间。
func (h *hub) inspectNodes() (nodeReport, error) {
	m := &h.nodes
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().Unix()
	if now-m.recent.CheckedAt < 3 {
		return m.recent, nil
	}
	list, err := h.deployedNodes()
	if err != nil {
		return nodeReport{}, err
	}
	origin, err := url.Parse(h.origin)
	if err != nil {
		return nodeReport{}, err
	}
	read := m.read
	if read == nil {
		read = readNodeSockets
	}
	if err = read(list, origin.Hostname()); err != nil {
		return nodeReport{}, err
	}
	for i := range list {
		n := &list[i]
		if n.Samples > 0 {
			n.SampledAt = now
		} else if n.TCP {
			for _, old := range m.recent.Items {
				if old.Port == n.Port && old.RTT != nil && now-old.SampledAt < 600 {
					n.RTT = old.RTT
					n.SampledAt = old.SampledAt
				}
			}
		}
	}
	m.recent = nodeReport{Host: origin.Hostname(), CheckedAt: now, Items: list}
	return m.recent, nil
}

// 读取失败时单独提示，避免把采集异常显示成全部节点不可用。
func (h *hub) nodeStatus(w http.ResponseWriter) {
	report, err := h.inspectNodes()
	if err != nil {
		fail(w, 503, "暂时无法读取节点状态，请稍后重试")
		return
	}
	send(w, 200, report)
}
