// 代理和 Web 间使用本机专用 Unix 套接字，仅允许同步、检查配额和读取或断开会话。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"time"
)

type controlClient struct {
	*service
	http *http.Client
}

type controlHandler struct{ node *hub }

type controlInput struct {
	ID     int64
	Action string
	PeerID uint64
	Cap    int64
	Used   int64
}

// Web 使用已有的节点配置生成订阅，不负责创建或恢复代理密钥。
func openWeb(path, host, admin, socket string) (*hub, error) {
	h := openHub(path, "https://"+host+":8443", admin)
	profile := &service{host: host}
	err := h.db.QueryRow("SELECT json_extract(v,'$.Public'),json_extract(v,'$.Short'),json_extract(v,'$.SS') FROM kv WHERE k='guest'").Scan(&profile.Public, &profile.Short, &profile.SS)
	if err != nil {
		h.db.Close()
		return nil, err
	}
	// 固定连接目标，不接受 HTTP 头或请求参数指定的地址。
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", socket)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: dial, IdleConnTimeout: 20 * time.Second}, Timeout: 7 * time.Second}
	h.remote = &controlClient{profile, client}
	h.engine = h.remote
	return h, nil
}

// 不传递外部请求、Cookie、管理员密码或订阅令牌，只传本次所需的参数。
func (c *controlClient) request(action string, in controlInput) (*http.Response, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return c.http.Post("http://nodehub/v1/"+action, "application/json", bytes.NewReader(body))
}

// 将控制面失败视为不可用，不用本地空数据伪装为无人在线。
func (c *controlClient) call(action string, in controlInput, out any) error {
	r, err := c.request(action, in)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return errors.New("代理服务暂不可用")
	}
	return json.NewDecoder(r.Body).Decode(out)
}

// 通知代理读取已提交数据，只有实际授权集合变化才重建转发引擎。
func (c *controlClient) sync(_ reader) error {
	var ok bool
	return c.call("sync", controlInput{}, &ok)
}

// 已鉴权的控制台可请求当前名额或指定组的来源信息。
func (c *controlClient) forward(w http.ResponseWriter, action string, in input) {
	r, err := c.request(action, controlInput{ID: in.ID, Action: in.Action, PeerID: in.PeerID})
	if err != nil {
		runtimeUnavailable(w)
		return
	}
	defer r.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.StatusCode)
	_, _ = io.Copy(w, r.Body)
}

// 代理离线时保留登录与静态页面，阻止需要实时状态的变更。
func runtimeUnavailable(w http.ResponseWriter) {
	fail(w, 503, "代理服务暂不可用，请稍后重试")
}

// 进入 Web 写事务前先结清现有流量，清零、调整和兑换均基于最新状态。
func (h *hub) flushRuntime(w http.ResponseWriter) bool {
	if h.remote != nil && h.remote.sync(h.db) != nil {
		runtimeUnavailable(w)
		return false
	}
	return true
}

// 只在有限额度时请求内存增量。此路径不在代理端获取数据库锁。
func (h *hub) exhausted(id int64, p plan) bool {
	if h.remote == nil {
		return h.meters.exhausted(id, p)
	}
	if p.Cap == 0 {
		return false
	}
	var exhausted bool
	err := h.remote.call("exhausted", controlInput{ID: id, Cap: p.Cap, Used: p.Up + p.Down}, &exhausted)
	return err != nil || exhausted
}

// 仅本机控制套接字使用该处理器。同步之外的接口不获取数据库锁，防止跨进程互相等待。
func (c controlHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.Host != "nodehub" {
		http.NotFound(w, r)
		return
	}
	var in controlInput
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&in) != nil {
		fail(w, 400, "控制参数不正确")
		return
	}
	h := c.node
	// 新版代理自行写入来源日用量，旧版 Web 忽略此内网响应头。
	w.Header().Set("X-NodeHub-IP-History", "native")
	switch r.URL.Path {
	case "/v1/sync":
		h.mu.Lock()
		defer h.mu.Unlock()
		if err := h.settle(time.Now().Unix(), false); err != nil {
			log.Print("授权同步失败，稍后重试")
			runtimeUnavailable(w)
			return
		}
		send(w, 200, true)
	case "/v1/exhausted":
		send(w, 200, h.meters.exhausted(in.ID, plan{terms: terms{Cap: in.Cap}, traffic: traffic{Up: in.Used}}))
	case "/v1/counts":
		if in.Action == "summary" {
			send(w, 200, h.meters.summary())
		} else {
			send(w, 200, h.meters.sharedCounts())
		}
	case "/v1/peers":
		h.peers(w, input{ID: in.ID, PeerID: in.PeerID, Action: in.Action})
	default:
		http.NotFound(w, r)
	}
}
