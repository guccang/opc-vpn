//go:build integration && with_utls

// 本机回环验收使用临时凭据和本地回声服务，绝不读写生产用户。
package main

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 启动测试专用的转发客户端，把回环端口映射到本机测试服务。
func startLocalClient(t *testing.T, port, dst int, out obj) {
	t.Helper()
	config, err := json.Marshal(obj{"log": obj{"disabled": true}, "inbounds": []obj{{"type": "direct", "listen": "127.0.0.1", "listen_port": port, "override_address": "127.0.0.1", "override_port": dst}}, "outbounds": []obj{out}})
	must(err)
	file := filepath.Join(t.TempDir(), "test.json")
	must(os.WriteFile(file, config, 0600))
	cmd := exec.Command(binary, "run", "-c", file)
	must(cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
}

// 同一来源在线调整双线路的共享上限，验证新增准入、已有连接和 UDP 会话。
func TestSharedRoutes(t *testing.T) {
	host := "127.0.0.1"
	dest, err := net.Listen("tcp", host+":0")
	must(err)
	defer dest.Close()
	var accepts atomic.Int32
	// 本机回声服务器统计实际到达的连接数。
	go func() {
		for {
			c, err := dest.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	udp, err := net.ListenPacket("udp", dest.Addr().String())
	must(err)
	defer udp.Close()
	// UDP 回声服务器用于检查会话与 TCP 共享上限。
	go func() {
		packet := make([]byte, 2048)
		for {
			n, addr, err := udp.ReadFrom(packet)
			if err != nil {
				return
			}
			_, _ = udp.WriteTo(packet[:n], addr)
		}
	}()
	h := openHub(":memory:", testOrigin, "")
	defer h.db.Close()
	e := newEngine(h.db, host)
	uid, key := uuid.NewString(), newPSK()
	h.meters.publish([]rowPlan{{id: 1, shared: true, plan: plan{State: "active", ConnectionLimit: 10}}}, nil)
	ins := []obj{
		{"type": "vless", "listen": host, "listen_port": 33578, "users": []obj{{"name": "guest-1", "uuid": uid, "flow": "xtls-rprx-vision"}}, "tls": obj{"enabled": true, "server_name": sni, "reality": obj{"enabled": true, "handshake": obj{"server": sni, "server_port": 443}, "private_key": e.Private, "short_id": []string{e.Short}}}},
		{"type": "shadowsocks", "listen": host, "listen_port": 33579, "method": cipher, "password": e.SS, "users": []obj{{"name": "guest-1", "password": key}}}}
	raw, err := json.Marshal(obj{"log": obj{"disabled": true}, "inbounds": ins, "outbounds": []obj{{"type": "direct"}}})
	must(err)
	g, err := newGuestBox(raw, &h.meters)
	must(err)
	must(g.Start())
	defer g.stop()
	port := dest.Addr().(*net.TCPAddr).Port
	startLocalClient(t, 33582, port, obj{"type": "shadowsocks", "server": host, "server_port": 33579, "method": cipher, "password": e.SS + ":" + key})
	startLocalClient(t, 33583, port, obj{"type": "vless", "server": host, "server_port": 33578, "uuid": uid, "flow": "xtls-rprx-vision", "tls": obj{"enabled": true, "server_name": sni, "utls": obj{"enabled": true, "fingerprint": "chrome"}, "reality": obj{"enabled": true, "public_key": e.Public, "short_id": e.Short}}})
	// 只建立指定数量的会话，客户端启动前先短暂重试。
	dial := func(network, addr string) net.Conn {
		t.Helper()
		for i := 0; i < 50; i++ {
			c, err := net.DialTimeout(network, host+addr, time.Second)
			if err == nil {
				t.Cleanup(func() { _ = c.Close() })
				return c
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("回环客户端未启动")
		return nil
	}
	// 测量实际回声，而非仅检查本地 TCP 握手。
	echo := func(c net.Conn) bool {
		_ = c.SetDeadline(time.Now().Add(4 * time.Second))
		if _, err := c.Write([]byte("hello")); err != nil {
			return false
		}
		var bytes [5]byte
		_, err := io.ReadFull(c, bytes[:])
		return err == nil && string(bytes[:]) == "hello"
	}
	// 等待关闭回调异步回收名额。
	count := func(want int) {
		t.Helper()
		for i := 0; i < 80; i++ {
			if h.meters.connections(1) == want {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatalf("期望 %d 条，实测 %d 条", want, h.meters.connections(1))
	}
	var held []net.Conn
	for i := 0; i < 10; i++ {
		c := dial("tcp", []string{":33582", ":33583"}[i%2])
		if !echo(c) {
			t.Fatalf("第 %d 条连接失败", i+1)
		}
		held = append(held, c)
	}
	count(10)
	if echo(dial("tcp", ":33582")) || accepts.Load() != 10 {
		t.Fatal("超限拨号")
	}
	// 直接向已有引擎发布新上限，已持有的十条连接仍占名额。
	h.meters.publish([]rowPlan{{id: 1, shared: true, plan: plan{State: "active", ConnectionLimit: 20}}}, nil)
	for i := 10; i < 20; i++ {
		c := dial("tcp", []string{":33582", ":33583"}[i%2])
		if !echo(c) {
			t.Fatalf("调整后第 %d 条连接失败", i+1)
		}
		held = append(held, c)
	}
	count(20)
	if echo(dial("tcp", ":33582")) || accepts.Load() != 20 {
		t.Fatal("第 21 条连接未被拒绝")
	}
	for _, c := range held {
		if !echo(c) {
			t.Fatal("原有连接中断")
		}
	}
	_ = held[0].Close()
	count(19)
	c := dial("tcp", ":33583")
	if !echo(c) {
		t.Fatal("连接关闭后未归还名额")
	}
	count(20)
	_ = c.Close()
	count(19)
	u := dial("udp", ":33582")
	if !echo(u) || !echo(u) {
		t.Fatal("UDP 会话未复用")
	}
	count(20)
	if echo(dial("tcp", ":33583")) || accepts.Load() != 21 {
		t.Fatal("混合会话超限")
	}
	t.Log("双线路在线从 10 调到 20，分别拒绝第 11 和 21 条连接，关闭后可补位，19 TCP 加 1 UDP 也会满额")

	// 在原有的 19 条 TCP 与 1 条 UDP 会话上切换模式，两个协议均应识别同一来源。
	ipPlan := plan{State: "active", ConnectionLimit: 20, Slots: slotRule{Mode: "ip", MaxIPs: 1, PerIP: 22, Idle: 60}}
	h.meters.publish([]rowPlan{{id: 1, shared: true, plan: ipPlan}}, nil)
	if got := h.meters.occupancy(1); got != (slotCount{Connections: 20, Online: 1, Held: 1}) {
		t.Fatal("旧会话来源不一致", got)
	}
	ss, vl := dial("tcp", ":33582"), dial("tcp", ":33583")
	if !echo(ss) || !echo(vl) || !echo(u) || !echo(held[1]) {
		t.Fatal("切换 IP 模式导致连接中断")
	}
	count(22)
	if echo(dial("tcp", ":33582")) {
		t.Fatal("单 IP 连接上限失效")
	}
	ipPlan.Slots.Mode = "connections"
	h.meters.publish([]rowPlan{{id: 1, shared: true, plan: ipPlan}}, nil)
	if !echo(ss) || !echo(vl) || !echo(u) || echo(dial("tcp", ":33583")) {
		t.Fatal("切回连接模式时准入或保留错误")
	}
	rows, _, _ := h.meters.peerSnapshot(1, 0)
	if len(rows) != 1 || rows[0].Addr.String() != host || rows[0].Up == 0 || rows[0].Down == 0 {
		t.Fatal("双线路来源流量统计")
	}
	h.sessions[digest("local")] = time.Now().Unix() + 60
	if planCall(h, "/api/peers", obj{"id": 1, "action": "kick", "peerID": rows[0].ID}, true).Code != 200 {
		t.Fatal("断开来源失败")
	}
	count(0)
	if echo(ss) || echo(vl) || !echo(dial("tcp", ":33582")) {
		t.Fatal("断开或重新准入失败")
	}
	t.Log("双线路混合会话共用一个 IP 名额，两次热切换、单 IP 上限与断开重连均通过")
}
