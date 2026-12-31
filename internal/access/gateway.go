package access

import (
	"context"
	"log/slog"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// GatewayConfig configures a Gateway.
type GatewayConfig struct {
	HandlerCA ssh.PublicKey // signs handler certificates
	HostKey   ssh.Signer    // the gateway's certified host key
	Resolve   func(jobID string) (addr string, ok bool)
	Table     TableOptions
	Channels  int // channels per connection; default 10
	Log       *slog.Logger
}

// Gateway ends the outer SSH login and forwards bytes to one endpoint. The
// inner SSH session is encrypted end to end, so it sees only times and sizes.
type Gateway struct {
	cfg   GatewayConfig
	table *Table
	srv   *server
}

func NewGateway(cfg GatewayConfig) *Gateway {
	if cfg.Channels <= 0 {
		cfg.Channels = 10
	}
	g := &Gateway{cfg: cfg}
	g.table = NewTable(cfg.Table)
	g.srv = newServer(cfg.Log, g.table, cfg.HostKey, handlerAuth(cfg.HandlerCA, func(user, jobID string, epoch int64) error {
		if user != EndpointName(jobID) {
			return ErrRefused
		}
		return g.table.Check(jobID, epoch)
	}))
	return g
}

// Serve accepts handlers on l until ctx ends.
func (g *Gateway) Serve(ctx context.Context, l net.Listener, src Source) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go g.table.Run(ctx, src)
	return g.srv.serve(ctx, l, g.handle)
}

// Confirm returns once the job's connections through this gateway are closed.
func (g *Gateway) Confirm(ctx context.Context, jobID string, epoch int64) error {
	return g.table.Confirm(ctx, jobID, epoch)
}

func (g *Gateway) handle(sess *Session, jobID string, _ int64, _ *ssh.ServerConn, chans <-chan ssh.NewChannel) {
	slots := make(chan struct{}, g.cfg.Channels)
	for nc := range chans {
		if !g.wanted(nc, jobID) {
			_ = nc.Reject(ssh.Prohibited, "not allowed")
			continue
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				g.forward(sess, jobID, nc)
			}()
		default:
			_ = nc.Reject(ssh.ResourceShortage, "too many channels")
		}
	}
}

// wanted allows one destination, spelled one way.
func (g *Gateway) wanted(nc ssh.NewChannel, jobID string) bool {
	var d struct {
		Host     string
		Port     uint32
		FromHost string
		FromPort uint32
	}
	return nc.ChannelType() == "direct-tcpip" &&
		ssh.Unmarshal(nc.ExtraData(), &d) == nil &&
		d.Host == EndpointName(jobID) && d.Port == endpointPort
}

func (g *Gateway) forward(sess *Session, jobID string, nc ssh.NewChannel) {
	ctx := sess.Context()
	addr, ok := g.cfg.Resolve(jobID)
	if !ok || g.table.Gate(ctx) != nil {
		_ = nc.Reject(ssh.ConnectionFailed, "endpoint not available")
		return
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, "endpoint not available")
		return
	}
	up := hardConn{raw}
	if !sess.Own(up) {
		return
	}
	defer sess.Disown(up)
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	done := make(chan struct{}, 2)
	go func() { _ = Pass(ctx, g.table, up, ch); done <- struct{}{} }()
	go func() { _ = Pass(ctx, g.table, ch, up); done <- struct{}{} }()
	<-done
}
