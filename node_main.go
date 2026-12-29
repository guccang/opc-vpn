//go:build !web

// 代理进程独占转发端口、实时会话、流量增量和定时结算，Web 退出不影响其生命周期。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// 停止旧引擎，解除监听并使未结束的连接失效。
func (e *service) stop() {
	if e.live != nil {
		e.live.stop()
		e.live = nil
	}
}

// 按有效授权构造独立访客引擎，生产环境沿用原端口。
func (e *service) sync(r reader) error {
	rows, err := r.Query("SELECT g.id,mode,uuid,psk FROM guest g JOIN plans p ON g.id=p.uid WHERE g.disabled=0 AND g.used>0 AND p.state='active' ORDER BY g.id")
	if err != nil {
		return err
	}
	defer rows.Close()
	var v, s, ins []obj
	listen, rp, sp := e.listen, e.realityPort, e.ssPort
	if listen == "" {
		listen = "0.0.0.0"
	}
	if rp == 0 {
		rp = realityPort
	}
	if sp == 0 {
		sp = ssPort
	}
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
		ins = append(ins, obj{"type": "vless", "tag": "guest-vless", "listen": listen, "listen_port": rp, "users": v,
			"tls": obj{"enabled": true, "server_name": sni, "reality": obj{"enabled": true, "handshake": obj{"server": sni, "server_port": 443}, "private_key": e.Private, "short_id": []string{e.Short}}}})
	}
	if len(s) > 0 {
		ins = append(ins, obj{"type": "shadowsocks", "tag": "guest-ss", "listen": listen, "listen_port": sp, "method": cipher, "password": e.SS, "users": s})
	}
	if len(ins) == 0 {
		e.stop()
		return nil
	}
	config := obj{"log": obj{"disabled": true}, "inbounds": ins, "outbounds": []obj{{"type": "direct"}}, "route": obj{"rules": []obj{
		{"ip_is_private": true, "action": "reject"}, {"ip_cidr": []string{e.host + "/32", "169.254.0.0/16", "100.64.0.0/10", "0.0.0.0/8", "224.0.0.0/4"}, "action": "reject"},
	}}}
	b, err := json.Marshal(config)
	if err != nil {
		return err
	}
	next, err := newGuestBox(b, e.meters)
	if err != nil {
		return err
	}
	e.stop()
	if err = next.Start(); err != nil {
		next.stop()
		return err
	}
	e.live = next
	return nil
}

// 向 systemd 报告监听与首次授权同步均已就绪，避免 Web 首次启动时读到空密钥。
func notifyReady() error {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return nil
	}
	c, err := net.Dial("unixgram", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte("READY=1"))
	return err
}

// 数据面进程不依赖管理员密码、证书或前端文件。
func main() {
	if len(os.Args) == 2 && os.Args[1] == "hash" {
		p, err := io.ReadAll(io.LimitReader(os.Stdin, 256))
		must(err)
		fmt.Print(digest(strings.TrimSpace(string(p))))
		return
	}

	host := os.Getenv("NODE_IP")
	if net.ParseIP(host).To4() == nil {
		log.Fatal("节点地址不正确")
	}
	h := &hub{db: openDatabase(databasePath)}
	defer h.db.Close()
	e := newEngine(h.db, host)
	e.meters = &h.meters
	h.engine = e
	must(h.settle(time.Now().Unix(), true))
	ln, err := net.Listen("unix", controlPath)
	must(err)
	defer ln.Close()
	must(os.Chmod(controlPath, 0600))
	s := &http.Server{Handler: controlHandler{h}, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096, ErrorLog: log.New(io.Discard, "", 0)}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	// 控制接口只在本机私有套接字上监听。
	go func() {
		if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	must(notifyReady())
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var cleaned int64
	for {
		select {
		case <-ctx.Done():
			stop, release := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.Shutdown(stop)
			release()
			h.mu.Lock()
			e.stop()
			must(h.settle(time.Now().Unix(), false))
			e.stop()
			h.mu.Unlock()

			return
		case <-ticker.C:
			pruneIPHistory(h.db, time.Now().Unix(), &cleaned)
			h.mu.Lock()
			err := h.settle(time.Now().Unix(), false)
			h.mu.Unlock()
			if err != nil {
				log.Print("授权结算失败，保留增量并重试")
			}
		}
	}
}
