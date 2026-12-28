// 使用和服务器相同版本的 sing-box 路由钩子按已认证用户计量，不开放统计端口。
package main

import (
	"context"
	"net"
	"sync/atomic"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	boxCert "github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/adapter/endpoint"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/adapter/outbound"
	boxService "github.com/sagernet/sing-box/adapter/service"
	"github.com/sagernet/sing-box/dns"
	"github.com/sagernet/sing-box/dns/transport/local"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/direct"
	"github.com/sagernet/sing-box/protocol/shadowsocks"
	"github.com/sagernet/sing-box/protocol/vless"
	tun "github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/json"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type guestBox struct {
	*box.Box
	cancel context.CancelFunc
	closed atomic.Bool
	ledger *ledger
}

// 仅注册两种访客入站、本机 DNS 和直连出站，不把用户密钥写入临时配置。
func newGuestBox(raw []byte, accounting *ledger) (*guestBox, error) {
	in, out, ns := inbound.NewRegistry(), outbound.NewRegistry(), dns.NewTransportRegistry()
	vless.RegisterInbound(in)
	shadowsocks.RegisterInbound(in)
	direct.RegisterOutbound(out)
	local.RegisterTransport(ns)
	base, cancel := context.WithCancel(context.Background())
	ctx := box.Context(base, in, out, endpoint.NewRegistry(), ns, boxService.NewRegistry(), boxCert.NewRegistry())
	opts, err := json.UnmarshalExtendedContext[option.Options](ctx, raw)
	if err != nil {
		cancel()
		return nil, err
	}
	instance, err := box.New(box.Options{Options: opts, Context: ctx})
	if err != nil {
		cancel()
		return nil, err
	}
	g := &guestBox{Box: instance, cancel: cancel, ledger: accounting}
	instance.Router().AppendTracker(g)
	return g, nil
}

// 先阻断旧连接，再释放套接字，避免重置凭据后复用旧会话。
func (g *guestBox) stop() {
	g.closed.Store(true)
	g.cancel()
	_ = g.Close()
}

// 套接字读入表示访客上传，写出表示访客下载。
func (g *guestBox) RoutedConnection(_ context.Context, c net.Conn, m adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) net.Conn {
	b := g.ledger.connect(m.User, &g.closed)
	if b == nil {
		_ = c.Close()
	}
	return &meterConn{Conn: c, b: b}
}

// SS2022 的 UDP 与 Reality 的分组流量计入相同的访客额度。
func (g *guestBox) RoutedPacketConnection(_ context.Context, c N.PacketConn, m adapter.InboundContext, _ adapter.Rule, _ adapter.Outbound) N.PacketConn {
	b := g.ledger.connect(m.User, &g.closed)
	if b == nil {
		_ = c.Close()
	}
	return &meterPacket{PacketConn: c, b: b}
}

// 当前没有配置 TUN 入站。
func (g *guestBox) RoutedFlow(context.Context, adapter.InboundContext, adapter.Rule, adapter.Outbound) tun.FlowTracker {
	return nil
}

type meterConn struct {
	net.Conn
	b *binding
}

// 读取时再次校验，连接建立后即使用户发生停用或额度变动也立即生效。
func (c *meterConn) Read(p []byte) (int, error) {
	if !c.b.allowed() {
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		if k := c.b.take(n, false, false); k != n {
			return k, net.ErrClosed
		}
	}
	return n, err
}

// 多设备同时写入时先预留额度，再按实际成功写出的字节结算。
func (c *meterConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	k := c.b.take(len(p), true, false)
	if k == 0 {
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Write(p[:k])
	c.b.paid(k, n)
	if err == nil && k < len(p) {
		err = net.ErrClosed
	}
	return n, err
}

type meterPacket struct {
	N.PacketConn
	b *binding
}

// 将协议要求的首尾缓冲空间传递给复制器，保留本层强制计量。
func (c *meterPacket) FrontHeadroom() int { return N.CalculateFrontHeadroom(c.PacketConn) }

// 为底层协议预留校验数据的空间。
func (c *meterPacket) RearHeadroom() int { return N.CalculateRearHeadroom(c.PacketConn) }

// 数据报必须完整接收，不能截断转发。
func (c *meterPacket) ReadPacket(p *buf.Buffer) (M.Socksaddr, error) {
	if !c.b.allowed() {
		return M.Socksaddr{}, net.ErrClosed
	}
	dst, err := c.PacketConn.ReadPacket(p)
	if err == nil && c.b.take(p.Len(), false, true) != p.Len() {
		return M.Socksaddr{}, net.ErrClosed
	}
	return dst, err
}

// 拒绝发送时回收缓冲区，失败的写入释放预留。
func (c *meterPacket) WritePacket(p *buf.Buffer, dst M.Socksaddr) error {
	n := p.Len()
	if c.b.take(n, true, true) != n {
		p.Release()
		return net.ErrClosed
	}
	err := c.PacketConn.WritePacket(p, dst)
	if err != nil {
		c.b.paid(n, 0)
	} else {
		c.b.paid(n, n)
	}
	return err
}
