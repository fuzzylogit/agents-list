//go:build linux

package cutoff

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/fuzzylogit/agents-list/internal/access"
)

// runProxy is a stand-in for the outbound proxy, for one job. It allows every
// destination. What it shares with the real one is how it ends access: through
// the same access.Table as the gateway.
func runProxy() error {
	job := os.Getenv("CUTOFF_JOB")
	t := access.NewTable(access.TableOptions{MaxPerJob: 100})
	l, err := net.Listen("tcp", os.Getenv("CUTOFF_LISTEN"))
	if err != nil {
		return err
	}
	cl, err := net.Listen("tcp", os.Getenv("CUTOFF_CONFIRM"))
	if err != nil {
		return err
	}
	ctx := context.Background()
	go t.Run(ctx, access.FileSource{Path: os.Getenv("CUTOFF_STATE")})
	go http.Serve(cl, access.ConfirmHandler(t))
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go proxyOne(ctx, t, job, c)
	}
}

func proxyOne(ctx context.Context, t *access.Table, job string, c net.Conn) {
	defer c.Close()
	if t.Gate(ctx) != nil {
		return
	}
	epoch, ok := t.Current(job)
	if !ok {
		return // refused before reading the request
	}
	sess, err := t.Admit(ctx, job, epoch)
	if err != nil {
		return
	}
	defer sess.End()
	if !sess.Own(c) {
		return
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	target, ok := strings.CutPrefix(strings.TrimSpace(line), "CONNECT ")
	if err != nil || !ok {
		return
	}
	c.SetReadDeadline(time.Time{})
	var d net.Dialer
	up, err := d.DialContext(sess.Context(), "tcp", target)
	if err != nil || !sess.Own(up) {
		return
	}
	defer sess.Disown(up)
	fmt.Fprintln(c, "ok")
	done := make(chan struct{}, 2)
	go func() { access.Pass(sess.Context(), t, up, io.Reader(r)); done <- struct{}{} }()
	go func() { access.Pass(sess.Context(), t, c, up); done <- struct{}{} }()
	<-done
}
