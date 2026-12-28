//go:build !web

// 使用和服务器相同版本的 sing-box 出站处理器按已认证用户计量，不开放统计端口。
package main

import (
	"context"
	"net"
	"sync/atomic"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	boxCert "github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/adapter/endpoint"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/adapter/outbound"
	boxService "github.com/sagernet/sing-box/adapter/service"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/dns"
	"github.com/sagernet/sing-box/dns/transport/local"
	boxlog "github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/direct"
	"github.com/sagernet/sing-box/protocol/shadowsocks"
	"github.com/sagernet/sing-box/protocol/vless"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/json"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	singService "github.com/sagernet/sing/service"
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
	g := &guestBox{ledger: accounting}
	outbound.Register[option.DirectOutboundOptions](out, C.TypeDirect, g.newOutbound)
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
	g.Box, g.cancel = instance, cancel
	return g, nil
}

// 先阻断旧连接，再释放套接字，避免重置凭据后复用旧会话。
func (g *guestBox) stop() {
	g.closed.Store(true)
	g.cancel()
	_ = g.Close()
}

// 在向目标发起连接之前执行准入，避免已拒绝的访客仍然触发对外拨号。
type guestOutbound struct {
	*direct.Outbound
	owner   *guestBox
	manager adapter.ConnectionManager
}

var _ adapter.ConnectionHandler = (*guestOutbound)(nil)
var _ adapter.PacketConnectionHandler = (*guestOutbound)(nil)

// 保留引擎的原生直连和连接管理，仅在代理转发入口增加检查。
func (g *guestBox) newOutbound(ctx context.Context, r adapter.Router, logger boxlog.ContextLogger, tag string, opts option.DirectOutboundOptions) (adapter.Outbound, error) {
	raw, err := direct.NewOutbound(ctx, r, logger, tag, opts)
	if err != nil {
		return nil, err
	}
	return &guestOutbound{raw.(*direct.Outbound), g, singService.FromContext[adapter.ConnectionManager](ctx)}, nil
}

// 每个已认证的 TCP 代理流按组策略准入，在双向转发结束或拨号失败时释放。
func (o *guestOutbound) NewConnection(ctx context.Context, c net.Conn, m adapter.InboundContext, done N.CloseHandlerFunc) {
	b := o.owner.ledger.admit(m.User, &o.owner.closed, m.Source.Addr, c)
	if b == nil {
		N.CloseOnHandshakeFailure(c, done, net.ErrClosed)
		return
	}
	o.manager.NewConnection(ctx, o.Outbound, &meterConn{Conn: c, b: b}, m, b.onClose(done))
}

// UDP 会话与 TCP 共用按组设置的计数规则。共享授权下默认最多空闲一分钟，保留 DNS 等更短的超时。
func (o *guestOutbound) NewPacketConnection(ctx context.Context, c N.PacketConn, m adapter.InboundContext, done N.CloseHandlerFunc) {
	b := o.owner.ledger.admit(m.User, &o.owner.closed, m.Source.Addr, c)
	if b == nil {
		N.CloseOnHandshakeFailure(c, done, net.ErrClosed)
		return
	}
	if b.shared {
		if m.UDPTimeout == 0 {
			proto := m.Protocol
			if proto == "" {
				proto = C.PortProtocols[m.Destination.Port]
			}
			m.UDPTimeout = C.ProtocolTimeouts[proto]
		}
		if m.UDPTimeout <= 0 || m.UDPTimeout > time.Minute {
			m.UDPTimeout = time.Minute
		}
	}
	o.manager.NewPacketConnection(ctx, o.Outbound, &meterPacket{PacketConn: c, b: b}, m, b.onClose(done))
}

// 同一会话的多个结束信号只释放一次，不影响其余连接。
func (b *binding) onClose(done N.CloseHandlerFunc) N.CloseHandlerFunc {
	if !b.shared {
		return done
	}
	return N.OnceClose(N.AppendClose(done, func(_ error) { b.release() }))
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
