// 独立访客进程只接收已兑换且未停用的用户，不读取所有者节点文件。
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

const binary = "/usr/local/bin/verge-sing-box"
const cfg = "/run/nodehub/guest.json"
const sni = "www.apple.com"
const cipher = "2022-blake3-aes-256-gcm"

type obj = map[string]any
type reader interface {
	Query(string, ...any) (*sql.Rows, error)
}
type engine interface {
	sync(reader) error
	profile(string, string, string, string, bool, string) (string, string)
}
type keys struct{ Private, Public, Short, SS string }
type service struct {
	keys
	host     string
	child    *exec.Cmd
	expected chan struct{}
	done     chan struct{}
}

// 首次启动调用官方工具生成服务端密钥，后续重启保持不变。
func newEngine(db *sql.DB, host string) *service {
	e := &service{host: host}
	var b []byte
	err := db.QueryRow("SELECT v FROM kv WHERE k='guest'").Scan(&b)
	if err == nil {
		must(json.Unmarshal(b, &e.keys))
		return e
	}
	if err != sql.ErrNoRows {
		panic(err)
	}
	out, err := exec.Command(binary, "generate", "reality-keypair").Output()
	must(err)
	parts := strings.Fields(string(out))
	if len(parts) != 4 || parts[0] != "PrivateKey:" || parts[2] != "PublicKey:" {
		panic("密钥生成失败")
	}
	var short [8]byte
	_, err = rand.Read(short[:])
	must(err)
	e.keys = keys{parts[1], parts[3], hex.EncodeToString(short[:]), newPSK()}
	b, err = json.Marshal(e.keys)
	must(err)
	_, err = db.Exec("INSERT INTO kv VALUES('guest',?)", b)
	must(err)
	return e
}

// 服务重建前等候旧进程结束，保证停用后旧连接不会残留。
func (e *service) stop() {
	if e.child != nil {
		close(e.expected)
		_ = e.child.Process.Kill()
		<-e.done
		e.child = nil
	}
}

// 意外退出由 systemd 统一重启，避免后台错误显示已授权。
func (e *service) watch(cmd *exec.Cmd, expected, done chan struct{}) {
	_ = cmd.Wait()
	close(done)
	select {
	case <-expected:
		return
	default:
		os.Exit(2)
	}
}

// 访客与所有者端口隔离；无已兑换用户时不开放访客端口。
func (e *service) sync(r reader) error {
	rows, err := r.Query("SELECT id,mode,uuid,psk FROM guest WHERE disabled=0 AND used>0 ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	var v, s, ins []obj
	var ports []string
	for rows.Next() {
		var id int64
		var mode, uid, key string
		if err = rows.Scan(&id, &mode, &uid, &key); err != nil {
			return err
		}
		name := fmt.Sprintf("guest-%d", id)
		if mode != "ss" {
			v = append(v, obj{"name": name, "uuid": uid, "flow": "xtls-rprx-vision"})
		}
		if mode != "reality" {
			s = append(s, obj{"name": name, "password": key})
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(v) > 0 {
		ports = append(ports, "9443")
		ins = append(ins, obj{"type": "vless", "tag": "guest-vless", "listen": "0.0.0.0", "listen_port": 9443, "users": v,
			"tls": obj{"enabled": true, "server_name": sni, "reality": obj{"enabled": true, "handshake": obj{"server": sni, "server_port": 443}, "private_key": e.Private, "short_id": []string{e.Short}}}})
	}
	if len(s) > 0 {
		ports = append(ports, "8389")
		ins = append(ins, obj{"type": "shadowsocks", "tag": "guest-ss", "listen": "0.0.0.0", "listen_port": 8389, "method": cipher, "password": e.SS, "users": s})
	}
	if len(ins) == 0 {
		e.stop()
		_ = os.Remove(cfg)
		return nil
	}
	config := obj{"log": obj{"disabled": true}, "inbounds": ins, "outbounds": []obj{{"type": "direct"}}, "route": obj{"rules": []obj{
		{"ip_is_private": true, "action": "reject"}, {"ip_cidr": []string{e.host + "/32", "169.254.0.0/16", "100.64.0.0/10", "0.0.0.0/8", "224.0.0.0/4"}, "action": "reject"},
	}}}
	b, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err = os.WriteFile(cfg, b, 0600); err != nil {
		return err
	}
	if err = exec.Command(binary, "check", "-c", cfg).Run(); err != nil {
		return errors.New("访客配置未通过检查")
	}
	e.stop()
	cmd := exec.Command(binary, "run", "-c", cfg)
	if err = cmd.Start(); err != nil {
		return err
	}
	e.child = cmd
	e.expected = make(chan struct{})
	e.done = make(chan struct{})
	go e.watch(cmd, e.expected, e.done)
	for i := 0; i < 35; i++ {
		time.Sleep(60 * time.Millisecond)
		ok := true
		for _, port := range ports {
			conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 100*time.Millisecond)
			if err != nil {
				ok = false
				break
			}
			conn.Close()
		}
		if ok {
			return nil
		}
	}
	e.stop()
	return errors.New("访客服务启动超时")
}

// 为不同客户端输出订阅或本地文件；只下发该用户选择的线路。
func (e *service) profile(client, mode, uid, key string, download bool, refreshURL string) (string, string) {
	var names, links []string
	var nodes []obj
	if mode != "ss" {
		names = append(names, "Reality")
		nodes = append(nodes, obj{"name": "Reality", "type": "vless", "server": e.host, "port": 9443, "uuid": uid, "network": "tcp", "tls": true, "udp": true, "flow": "xtls-rprx-vision", "packet-encoding": "xudp", "servername": sni, "client-fingerprint": "chrome", "reality-opts": obj{"public-key": e.Public, "short-id": e.Short}})
		q := url.Values{"encryption": {"none"}, "security": {"reality"}, "type": {"tcp"}, "sni": {sni}, "pbk": {e.Public}, "sid": {e.Short}, "fp": {"chrome"}, "flow": {"xtls-rprx-vision"}}
		links = append(links, "vless://"+uid+"@"+e.host+":9443?"+q.Encode()+"#Reality")
	}
	if mode != "reality" {
		names = append(names, "SS2022")
		psk := e.SS + ":" + key
		nodes = append(nodes, obj{"name": "SS2022", "type": "ss", "server": e.host, "port": 8389, "cipher": cipher, "password": psk, "udp": true})
		links = append(links, "ss://"+cipher+":"+url.QueryEscape(psk)+"@"+e.host+":8389#SS2022")
	}
	if client == rocket || client == ng || client == generic {
		content := strings.Join(links, "\n")
		if !download && client != generic {
			content = base64.StdEncoding.EncodeToString([]byte(content))
		}
		return content, "NodeHub.txt"
	}
	// Stash 以 sni 指定 Reality 服务名，Vision 默认使用 XUDP。
	if client == stash && mode != "ss" {
		nodes[0]["sni"] = sni
		delete(nodes[0], "servername")
		delete(nodes[0], "packet-encoding")
	}
	// YAML 支持行内 JSON 语法；逐行输出便于人工核对。
	var b strings.Builder
	b.WriteString("# NodeHub 私人订阅，请勿转发\nmode: rule\nallow-lan: false\nipv6: false\nlog-level: warning\n")
	if refreshURL != "" {
		// 扫码地址只用于首装；代理集单独持有个人订阅地址，内置初始节点以备断网。
		payload, err := json.Marshal(nodes)
		must(err)
		fmt.Fprintf(&b, "proxy-providers:\n  NodeHub:\n    type: http\n    url: %q\n    interval: 43200\n    proxy: DIRECT\n    payload: %s\n", refreshURL, payload)
		b.WriteString("proxy-groups:\n  - name: 线路选择\n    type: select\n    proxies: [自动切换, DIRECT]\n    use: [NodeHub]\n  - name: 自动切换\n    type: fallback\n    use: [NodeHub]\n    url: https://www.gstatic.com/generate_204\n    interval: 60\n    timeout: 5000\n    lazy: false\n")
	} else {
		b.WriteString("proxies:\n")
		for _, n := range nodes {
			j, _ := json.Marshal(n)
			fmt.Fprintf(&b, "  - %s\n", j)
		}
		fmt.Fprintf(&b, "proxy-groups:\n  - name: 线路选择\n    type: select\n    proxies: [自动切换, %s, DIRECT]\n  - name: 自动切换\n    type: fallback\n    proxies: [%s]\n    url: https://www.gstatic.com/generate_204\n    interval: 60\n    timeout: 5000\n    lazy: false\n", strings.Join(names, ", "), strings.Join(names, ", "))
	}
	fmt.Fprintf(&b, "rules:\n  - IP-CIDR,%s/32,DIRECT,no-resolve\n  - DOMAIN,localhost,DIRECT\n  - DOMAIN-SUFFIX,local,DIRECT\n  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve\n  - IP-CIDR,172.16.0.0/12,DIRECT,no-resolve\n  - IP-CIDR,192.168.0.0/16,DIRECT,no-resolve\n  - IP-CIDR,127.0.0.0/8,DIRECT,no-resolve\n  - IP-CIDR,169.254.0.0/16,DIRECT,no-resolve\n  - IP-CIDR6,::1/128,DIRECT,no-resolve\n  - IP-CIDR6,fc00::/7,DIRECT,no-resolve\n  - IP-CIDR6,fe80::/10,DIRECT,no-resolve\n  - DOMAIN-SUFFIX,cn,DIRECT\n  - GEOSITE,cn,DIRECT\n  - GEOIP,CN,DIRECT,no-resolve\n  - MATCH,线路选择\n", e.host)
	output := b.String()
	if client == stash {
		output = strings.ReplaceAll(output, "  - GEOSITE,cn,DIRECT\n", "")
	}
	return output, "NodeHub.yaml"
}
