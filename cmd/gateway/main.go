// Command gateway is where handlers connect.
//
// This first version is for local tests only. It reads access state from a file
// instead of the control plane, and its keys from disk instead of KMS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/fuzzylogit/agents-list/internal/access"
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:2222", "loopback address to listen on")
	hostKey := flag.String("host-key", "", "private host key file")
	hostCert := flag.String("host-cert", "", "host certificate file")
	handlerCA := flag.String("handler-ca", "", "public key that signs handler certificates")
	state := flag.String("state", "", "JSON file with the access state (local tests only)")
	confirm := flag.String("confirm", "", "loopback address that answers confirmation requests")
	endpoints := map[string]string{}
	flag.Func("endpoint", "job=address, repeatable", func(s string) error {
		id, addr, ok := strings.Cut(s, "=")
		if !ok || !access.ValidJobID(id) {
			return errors.New("want job=address")
		}
		endpoints[id] = addr
		return nil
	})
	flag.Parse()

	host, err := loadHost(*hostKey, *hostCert)
	if err != nil {
		return err
	}
	caBytes, err := os.ReadFile(*handlerCA)
	if err != nil {
		return err
	}
	ca, _, _, _, err := ssh.ParseAuthorizedKey(caBytes)
	if err != nil {
		return err
	}
	l, err := listenLoopback(*listen)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)

	g := access.NewGateway(access.GatewayConfig{
		HandlerCA: ca,
		HostKey:   host,
		Resolve:   func(id string) (string, bool) { a, ok := endpoints[id]; return a, ok },
		Log:       slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	if *confirm != "" {
		cl, err := listenLoopback(*confirm)
		if err != nil {
			return err
		}
		defer cl.Close()
		srv := &http.Server{Handler: access.ConfirmHandler(g), ReadHeaderTimeout: 5 * time.Second}
		go func() { fail(fmt.Errorf("confirmations: %w", srv.Serve(cl))) }()
	}
	fmt.Fprintln(os.Stderr, "listening on", l.Addr())
	if err := g.Serve(ctx, l, access.FileSource{Path: *state}); ctx.Err() == nil {
		return err
	}
	return context.Cause(ctx)
}

// listenLoopback refuses any other address. State from a file is no protection,
// so this version must never face a network.
func listenLoopback(addr string) (net.Listener, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if a, ok := l.Addr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
		_ = l.Close()
		return nil, errors.New("this version listens on loopback addresses only")
	}
	return l, nil
}

func loadHost(keyFile, certFile string) (ssh.Signer, error) {
	b, err := os.ReadFile(keyFile) // #nosec G304 -- the operator names the file
	if err != nil {
		return nil, err
	}
	key, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil, err
	}
	b, err = os.ReadFile(certFile) // #nosec G304 -- the operator names the file
	if err != nil {
		return nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		return nil, err
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		return nil, errors.New("host certificate file holds no certificate")
	}
	return ssh.NewCertSigner(cert, key)
}
