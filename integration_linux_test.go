//go:build integration && with_utls

// 显式启用的访客线路验收，仅在回环接口使用测试凭据，不接入生产数据库。
package main

import (
	"encoding/hex"
	"encoding/json"
	"github.com/google/uuid"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// 在同一授权上分别请求两条线路，检查实际分流、超额断开与原凭据恢复。
func TestMeteredGuestRoutes(t *testing.T) {
	h := openHub(":memory:", "https://127.0.0.1:8443", "")
	defer h.db.Close()
	e := newEngine(h.db, "192.0.2.1")
	e.listen = "127.0.0.1"
	e.realityPort = 33578
	e.ssPort = 33579
	e.meters = &h.meters
	h.engine = e
	defer e.stop()
	uid, key := uuid.NewString(), newPSK()
	_, err := h.db.Exec("INSERT INTO guest(name,platform,mode,token,pin,expires,quota,created,uuid,psk,used) VALUES('local','auto','both','local','',0,1,unixepoch(),?,?,1)", uid, key)
	must(err)
	_, err = h.db.Exec("INSERT INTO plans(uid,cap) VALUES(1,10000000)")
	must(err)
	now := time.Now().Unix()
	must(h.settle(now, false))
	// 获取已提交的上行及下行数据。
	usage := func() traffic {
		must(h.settle(time.Now().Unix(), false))
		var v traffic
		must(h.db.QueryRow("SELECT up,down FROM plans WHERE uid=1").Scan(&v.Up, &v.Down))
		return v
	}
	// 用官方客户端经回环 socks 入口发起一条不带身份数据的 HTTPS 探测。
	probe := func(out obj, udp bool) error {
		cfg := obj{"log": obj{"disabled": true}, "inbounds": []obj{{"type": "socks", "listen": "127.0.0.1", "listen_port": 33580}, {"type": "direct", "network": "udp", "listen": "127.0.0.1", "listen_port": 33581, "override_address": "1.1.1.1", "override_port": 53}}, "outbounds": []obj{out}}
		config, err := json.Marshal(cfg)
		must(err)
		file := filepath.Join(t.TempDir(), "local.json")
		must(os.WriteFile(file, config, 0600))
		cmd := exec.Command(binary, "run", "-c", file)
		must(cmd.Start())
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		for i := 0; i < 100; i++ {
			c, err := net.DialTimeout("tcp", "127.0.0.1:33580", 50*time.Millisecond)
			if err == nil {
				_ = c.Close()
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if udp {
			// 用公开域名的普通 DNS 查询验证小数据报能计入双向流量。
			c, err := net.DialTimeout("udp", "127.0.0.1:33581", time.Second)
			if err != nil {
				return err
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(6 * time.Second))
			query, err := hex.DecodeString("04d201000001000000000000076578616d706c6503636f6d0000010001")
			must(err)
			if _, err = c.Write(query); err != nil {
				return err
			}
			n, err := c.Read(make([]byte, 2048))
			if err == nil && n <= len(query) {
				t.Fatal("UDP 响应异常")
			}
			return err
		}
		return exec.Command("curl", "--noproxy", "", "--socks5-hostname", "127.0.0.1:33580", "--max-time", "10", "-fsS", "-o", "/dev/null", "https://www.gstatic.com/generate_204").Run()
	}
	ss := obj{"type": "shadowsocks", "server": "127.0.0.1", "server_port": 33579, "method": cipher, "password": e.SS + ":" + key}
	vless := obj{"type": "vless", "server": "127.0.0.1", "server_port": 33578, "uuid": uid, "flow": "xtls-rprx-vision", "tls": obj{"enabled": true, "server_name": sni, "utls": obj{"enabled": true, "fingerprint": "chrome"}, "reality": obj{"enabled": true, "public_key": e.Public, "short_id": e.Short}}}
	for _, out := range []obj{ss, vless} {
		for _, udp := range []bool{false, true} {
			before := usage()
			if err := probe(out, udp); err != nil {
				t.Fatalf("%s udp=%v 探测失败 %v", out["type"], udp, err)
			}
			after := usage()
			t.Logf("%s udp=%v up=%d down=%d", out["type"], udp, after.Up-before.Up, after.Down-before.Down)
			if after.Up <= before.Up || after.Down <= before.Down {
				t.Fatal("双向统计为空")
			}
		}
	}
	// 先收紧额度，再用原凭据验证请求失败和恢复。
	change := func(in input) {
		in.ID = 1
		must(h.db.QueryRow("SELECT revision FROM plans WHERE uid=1").Scan(&in.Revision))
		tx, err := h.db.Begin()
		must(err)
		defer tx.Rollback()
		must(h.reconcile(tx, time.Now().Unix(), false, &in))
	}
	v := usage()
	change(input{Action: "save", Policy: &terms{Cap: v.Up + v.Down + 100}})
	if probe(ss, false) == nil {
		t.Fatal("超额仍能完成请求")
	}
	after := usage()
	if after.Up+after.Down != v.Up+v.Down+100 || e.live != nil {
		t.Fatal("超额处理异常", after)
	}
	change(input{Action: "topup", Amount: 1000000})
	if err := probe(ss, false); err != nil {
		t.Fatal("追加额度后原凭据失效", err)
	}
	change(input{Action: "pause"})
	if e.live != nil {
		t.Fatal("暂停未移除访客")
	}
	change(input{Action: "resume"})
	if err := probe(vless, false); err != nil {
		t.Fatal("恢复后原授权不可用", err)
	}
	change(input{Action: "save", Policy: &terms{Until: now - 1}})
	if e.live != nil {
		t.Fatal("到期仍在监听")
	}
	change(input{Action: "renew", Amount: 1})
	if err := probe(ss, false); err != nil {
		t.Fatal("续期后原配置不可用", err)
	}
	t.Log("超额、暂停、到期和原凭据恢复通过")
}
