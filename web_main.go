//go:build web

// Web 进程单独处理 HTTPS、登录、管理和订阅，绝不启动或关闭代理监听。
package main

import (
	"context"
	"crypto/tls"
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

// 读取证书部署钩子原子替换的文件；续期无需重启节点。
func certificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	b, e := os.ReadFile("/etc/nodehub/site.pem")
	if e != nil {
		return nil, e
	}
	cert, e := tls.X509KeyPair(b, b)
	return &cert, e
}

// 由系统服务启动；不提供明文 HTTP 入口。
func main() {
	if len(os.Args) == 2 && os.Args[1] == "hash" {
		p, err := io.ReadAll(io.LimitReader(os.Stdin, 256))
		must(err)
		fmt.Print(digest(strings.TrimSpace(string(p))))
		return
	}
	host := os.Getenv("NODE_IP")
	admin := os.Getenv("ADMIN_HASH")
	if net.ParseIP(host).To4() == nil || len(admin) != 64 {
		log.Fatal("启动参数不完整")
	}
	h, err := openWeb(databasePath, host, admin, controlPath)
	must(err)
	defer h.db.Close()
	defer h.remote.http.CloseIdleConnections()
	if _, err := certificate(nil); err != nil {
		log.Fatal("无法读取 HTTPS 证书")
	}
	s := &http.Server{Addr: "0.0.0.0:8443", Handler: h, ReadHeaderTimeout: 6 * time.Second, ReadTimeout: 12 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 40 * time.Second, MaxHeaderBytes: 16384,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certificate}, ErrorLog: log.New(io.Discard, "", 0)}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	// 热升级期间旧代理继续转发。首次发现支持原生来源计量的代理即结束兼容采集。
	go h.bridgeIPHistory(ctx, controlPath)
	// 监控独立存储。初始化异常只影响历史面板，继续提供登录、订阅和授权管理。
	h.health, err = openHealth("/var/lib/nodehub/node-health.db")
	if err != nil {
		log.Print("无法打开节点监控库，历史采集暂停")
	} else {
		done := make(chan struct{})
		// 退出时先等待采样结束，再关闭监控库。
		go func() {
			defer close(done)
			h.monitorNodes(ctx)
		}()
		defer func() {
			<-done
			h.health.Close()
		}()
	}
	go func() {
		if err := s.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	stop, release := context.WithTimeout(context.Background(), 10*time.Second)
	defer release()
	_ = s.Shutdown(stop)
}
