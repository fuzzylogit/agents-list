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

const loginLimit = 10 * time.Second

// server is what the gateway and the endpoint share: accept a connection, give
// it a limited time to log in, admit it, and hand it over.
type server struct {
	log    *slog.Logger
	table  *Table
	config *ssh.ServerConfig
	login  time.Duration
	// Limits on logins in progress, so half-open ones can't pile up.
	maxLogins, maxLoginsPerIP int

	mu     sync.Mutex
	logins map[string]int
	total  int
}

func newServer(log *slog.Logger, table *Table, host ssh.Signer, auth func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error)) *server {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cfg := &ssh.ServerConfig{
		ServerVersion:     "SSH-2.0-AgentsList",
		MaxAuthTries:      6,
		PublicKeyCallback: auth, // the only way in: no passwords
	}
	cfg.AddHostKey(host)
	return &server{log: log, table: table, config: cfg, login: loginLimit,
		maxLogins: 500, maxLoginsPerIP: 50, logins: map[string]int{}}
}

func (s *server) serve(ctx context.Context, l net.Listener, handle func(*Session, string, int64, *ssh.ServerConn, <-chan ssh.NewChannel)) error {
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return ctx.Err()
			}
			select { // for example, out of file descriptors
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		ip := hostOf(c.RemoteAddr())
		if !s.enter(ip) {
			_ = c.Close()
			continue
		}
		go func() {
			defer c.Close()
			s.one(ctx, hardConn{c}, sync.OnceFunc(func() { s.exit(ip) }), handle)
		}()
	}
}

func (s *server) one(ctx context.Context, c net.Conn, loggedIn func(), handle func(*Session, string, int64, *ssh.ServerConn, <-chan ssh.NewChannel)) {
	defer loggedIn()
	if c.SetDeadline(time.Now().Add(s.login)) != nil {
		return // without a limit, a login could hang for good
	}
	conn, chans, reqs, err := ssh.NewServerConn(c, s.config)
	if err != nil {
		s.log.Info("login refused", "err", err)
		return
	}
	loggedIn()
	jobID, epoch, err := grantOf(conn)
	if err != nil {
		return
	}
	// The library can remember an answer from before the access number changed.
	// This check, made as the session is registered, is the one that counts.
	sess, err := s.table.Admit(ctx, jobID, epoch)
	if err != nil {
		s.log.Info("session refused", "job", jobID, "err", err)
		return
	}
	defer sess.End()
	if !sess.Own(c) {
		return
	}
	if c.SetDeadline(time.Time{}) != nil {
		return
	}
	go ssh.DiscardRequests(reqs) // refuses remote forwarding, among others
	s.log.Info("session started", "job", jobID)
	handle(sess, jobID, epoch, conn, chans)
	s.log.Info("session ended", "job", jobID)
}

func (s *server) enter(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= s.maxLogins || s.logins[ip] >= s.maxLoginsPerIP {
		return false
	}
	s.total++
	s.logins[ip]++
	return true
}

func (s *server) exit(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if s.logins[ip]--; s.logins[ip] == 0 {
		delete(s.logins, ip)
	}
}

func hostOf(a net.Addr) string {
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return h
}

// hardConn drops unsent data when closed, so a peer that has stopped reading
// receives nothing more and can't hold the socket open.
type hardConn struct{ net.Conn }

func (c hardConn) Close() error {
	if t, ok := c.Conn.(*net.TCPConn); ok {
		_ = t.SetLinger(0) // closing is what counts
	}
	return c.Conn.Close()
}

// Pass copies until either side ends, checking before every write that this
// process hasn't been frozen and that the session still stands.
func Pass(ctx context.Context, t *Table, dst io.Writer, src io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if gerr := t.Gate(ctx); gerr != nil {
				return gerr
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err != nil {
			return err
		}
	}
}
