package access

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// VM is how an endpoint reaches the job's machine.
type VM interface {
	// Dial opens a connection for the handler's sessions, signed in as `job`.
	// It must give up when ctx ends.
	Dial(ctx context.Context) (net.Conn, ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error)
	// KillAll ends every program the handler left running, and returns nil only
	// once none is left.
	KillAll(ctx context.Context) error
}

// EndpointConfig configures the endpoint of one job.
type EndpointConfig struct {
	JobID     string
	HandlerCA ssh.PublicKey
	HostKey   ssh.Signer
	VM        VM
	// Served is the access number this VM last served, or 0. When the endpoint
	// starts under a different number, it clears out leftover programs first.
	Served int64
	// OnServe must record the number durably before anyone is let in under it.
	OnServe     func(epoch int64) error
	Table       TableOptions // OnChange and OnCut are set by the endpoint
	Channels    int          // sessions per connection; default 10
	KillTimeout time.Duration
	Log         *slog.Logger
}

// Endpoint ends the handler's inner SSH login, outside the VM, and joins it to
// a session inside. It enforces the access number without help from the gateway.
type Endpoint struct {
	cfg   EndpointConfig
	table *Table
	srv   *server
	wake  chan struct{}

	mu     sync.Mutex
	first  bool          // no update seen yet
	want   Update        // latest state
	cut    bool          // the sessions from before want are closed
	clean  chan struct{} // closed while no program from an earlier number can be running
	served int64
}

func NewEndpoint(cfg EndpointConfig) *Endpoint {
	if cfg.Channels <= 0 {
		cfg.Channels = 10
	}
	if cfg.KillTimeout <= 0 {
		cfg.KillTimeout = 3 * time.Second
	}
	e := &Endpoint{cfg: cfg, first: true, served: cfg.Served, wake: make(chan struct{}, 1), clean: make(chan struct{})}
	opt := cfg.Table
	opt.OnChange, opt.OnCut = e.onChange, e.onCut
	e.table = NewTable(opt)
	e.srv = newServer(cfg.Log, e.table, cfg.HostKey, handlerAuth(cfg.HandlerCA, func(user, jobID string, epoch int64) error {
		if user != endpointUser || jobID != cfg.JobID {
			return ErrRefused
		}
		return e.table.Check(jobID, epoch)
	}))
	return e
}

// Serve accepts connections from the gateway on l until ctx ends.
func (e *Endpoint) Serve(ctx context.Context, l net.Listener, src Source) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go e.killLoop(ctx)
	go e.table.Run(ctx, src)
	return e.srv.serve(ctx, l, e.handle)
}

// onChange runs with the table locked, before anyone can be admitted under the
// new number.
func (e *Endpoint) onChange(u Update) {
	if u.JobID != e.cfg.JobID {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.want, e.cut = u, false
	if e.first && u.Active && u.Epoch == e.cfg.Served {
		e.first = false
		close(e.clean) // a restart under the same number: leave work running
		return
	}
	e.first = false
	select {
	case <-e.clean:
		e.clean = make(chan struct{})
	default:
	}
}

// onCut runs once the job's connections are closed. Killing comes after, so
// nothing can start a program behind it.
func (e *Endpoint) onCut(u Update) {
	if u.JobID != e.cfg.JobID {
		return
	}
	e.mu.Lock()
	if u == e.want {
		e.cut = true
	}
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Endpoint) killLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		}
		for ctx.Err() == nil && !e.killOnce(ctx) {
			select {
			case <-ctx.Done():
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
}

// killOnce returns true when there is nothing more to do for now.
func (e *Endpoint) killOnce(ctx context.Context) (done bool) {
	e.mu.Lock()
	u := e.want
	select {
	case <-e.clean:
		e.mu.Unlock()
		return true
	default:
	}
	cut := e.cut
	e.mu.Unlock()
	if !cut {
		return true // onCut wakes us again: an open session could still start a program
	}

	kctx, cancel := context.WithTimeout(ctx, e.cfg.KillTimeout)
	err := e.cfg.VM.KillAll(kctx)
	cancel()
	if err != nil {
		e.srv.log.Warn("cannot stop leftover programs", "job", u.JobID, "err", err)
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.want != u {
		return false // the state changed meanwhile, so go round again
	}
	close(e.clean)
	return true
}

// Confirm returns once the job's sessions are closed and the handler's programs
// are gone.
func (e *Endpoint) Confirm(ctx context.Context, jobID string, epoch int64) error {
	if jobID != e.cfg.JobID {
		return ErrRefused
	}
	if err := e.table.Confirm(ctx, jobID, epoch); err != nil {
		return err
	}
	e.mu.Lock()
	clean := e.clean
	e.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-clean:
		return nil
	}
}

// ready waits until earlier programs are gone, then records the number.
func (e *Endpoint) ready(ctx context.Context, epoch int64) error {
	e.mu.Lock()
	clean := e.clean
	e.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-clean:
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.want.Epoch != epoch || !e.want.Active {
		return ErrRefused
	}
	if e.served != epoch {
		if e.cfg.OnServe != nil {
			if err := e.cfg.OnServe(epoch); err != nil {
				return err
			}
		}
		e.served = epoch
	}
	return nil
}

func (e *Endpoint) handle(sess *Session, _ string, epoch int64, _ *ssh.ServerConn, chans <-chan ssh.NewChannel) {
	ctx := sess.Context()
	if err := e.ready(ctx, epoch); err != nil {
		return
	}
	raw, vm, vmChans, vmReqs, err := e.cfg.VM.Dial(ctx)
	if err != nil {
		e.srv.log.Warn("cannot reach the VM", "job", e.cfg.JobID, "err", err)
		return
	}
	// If the cut came while we were dialling, this closes the new connection.
	if !sess.Own(raw) {
		return
	}
	defer sess.Disown(raw)
	go ssh.DiscardRequests(vmReqs)
	go func() { // the VM is untrusted and may open nothing towards us
		for nc := range vmChans {
			_ = nc.Reject(ssh.Prohibited, "not allowed")
		}
	}()
	gone := make(chan struct{})
	go func() { _ = vm.Wait(); close(gone) }()

	slots := make(chan struct{}, e.cfg.Channels)
	for {
		select {
		case <-ctx.Done():
			return
		case <-gone:
			return
		case nc, ok := <-chans:
			switch {
			case !ok:
				return
			case nc.ChannelType() != "session":
				_ = nc.Reject(ssh.Prohibited, "not allowed")
			default:
				select {
				case slots <- struct{}{}:
					go func() {
						defer func() { <-slots }()
						e.join(ctx, nc, vm)
					}()
				default:
					_ = nc.Reject(ssh.ResourceShortage, "too many sessions")
				}
			}
		}
	}
}

// join connects one handler session to one session on the VM.
func (e *Endpoint) join(ctx context.Context, nc ssh.NewChannel, vm ssh.Conn) {
	if e.table.Gate(ctx) != nil {
		return
	}
	in, inReqs, err := vm.OpenChannel("session", nil)
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, "cannot open a session")
		return
	}
	defer in.Close()
	out, outReqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer out.Close()

	var toHandler sync.WaitGroup
	toHandler.Go(func() { _ = Pass(ctx, e.table, out, in) })
	toHandler.Go(func() { _ = Pass(ctx, e.table, out.Stderr(), in.Stderr()) })
	toHandler.Go(func() { // exit status and similar
		for r := range inReqs {
			switch r.Type {
			case "exit-status", "exit-signal", "eow@openssh.com":
				_, _ = out.SendRequest(r.Type, false, r.Payload)
			}
			if r.WantReply {
				_ = r.Reply(false, nil)
			}
		}
	})
	go func() {
		if errors.Is(Pass(ctx, e.table, in, out), io.EOF) {
			_ = in.CloseWrite()
		}
	}()
	var answering sync.Mutex
	go func() {
		for r := range outReqs {
			answering.Lock()
			ok := false
			if allowedRequest(r) && e.table.Gate(ctx) == nil {
				ok, _ = in.SendRequest(r.Type, r.WantReply, r.Payload)
			}
			if r.WantReply {
				_ = r.Reply(ok, nil)
			}
			answering.Unlock()
		}
		_ = in.Close() // the handler closed the session
	}()
	toHandler.Wait()
	// A quick command can end before its own request has been answered.
	answering.Lock()
	defer answering.Unlock()
	_ = out.Close()
}

// allowedRequest is the closed list of what a handler may ask of a session.
// Agent and X11 forwarding are refused by not being on it.
func allowedRequest(r *ssh.Request) bool {
	switch r.Type {
	case "shell", "exec", "pty-req", "window-change", "signal":
		return true
	case "subsystem":
		var p struct{ Name string }
		return ssh.Unmarshal(r.Payload, &p) == nil && p.Name == "sftp"
	}
	return false
}
