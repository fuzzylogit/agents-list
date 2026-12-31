//go:build linux

package cutoff

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/fuzzylogit/agents-list/internal/access"
)

// limit is the promise: connection and outbound traffic end within this time.
const limit = 10 * time.Second

// world is one job with everything around it, on one computer.
type world struct {
	t     *testing.T
	dir   string
	job   string
	state map[string]access.Update

	handlerCA, hostCA ssh.Signer
	key               ssh.Signer // the handler's key

	gateway, endpoint, proxy *program
	vm                       *machine
	gwAddr, epAddr, pxAddr   string
	gwConf, epConf, pxConf   string

	target   net.Listener
	lastCall atomic.Int64 // when the listener last heard from the machine
	calls    atomic.Int64

	mu      sync.Mutex
	alarms  []string
	stopped time.Duration // how long the machine stop took
	stopAt  time.Time
	closed  time.Time // when the last close was committed
}

type options struct {
	docker    bool
	endpoints map[string]string // more jobs that the gateway knows about
}

func newWorld(t *testing.T, opt options) *world {
	t.Helper()
	if cannotRun != "" {
		t.Skip(cannotRun)
	}
	w := &world{t: t, dir: t.TempDir(), job: "a1", state: map[string]access.Update{}}
	// The machine's user must reach its own folder.
	for d := w.dir; d != "/" && d != os.TempDir(); d = filepath.Dir(d) {
		os.Chmod(d, 0o755)
	}
	w.handlerCA, w.hostCA = newCA(t), newCA(t)
	w.key = newKey(t, "")
	vmCA := newKey(t, w.path("vm-ca"))
	vmHost := newKey(t, w.path("vm-host"))
	w.write("vm-host.pub", ssh.MarshalAuthorizedKey(vmHost.PublicKey()))
	w.write("vm-ca.pub", ssh.MarshalAuthorizedKey(vmCA.PublicKey()))
	w.write("handler-ca.pub", ssh.MarshalAuthorizedKey(w.handlerCA.PublicKey()))
	for file, name := range map[string]string{"gateway": "gw.example.com", "endpoint": access.EndpointName(w.job)} {
		k := newKey(t, w.path(file))
		c, err := access.IssueHost(w.hostCA, k.PublicKey(), name, time.Hour)
		w.must(err)
		w.write(file+"-cert.pub", ssh.MarshalAuthorizedKey(c))
	}
	w.set(access.Update{JobID: w.job, Epoch: 1, Active: true})

	var err error
	w.target, err = net.Listen("tcp", "127.0.0.1:0")
	w.must(err)
	t.Cleanup(func() { w.target.Close() })
	go w.listen()

	w.vm = startMachine(t, w.dir, opt.docker)
	w.epAddr, w.epConf, w.pxAddr, w.pxConf, w.gwAddr, w.gwConf = freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t)
	w.startEndpoint()
	w.proxy = startProgram(t, "proxy", os.Args[0], nil, w.env("proxy", w.pxAddr, w.pxConf))
	args := []string{"-listen", w.gwAddr, "-confirm", w.gwConf, "-host-key", w.path("gateway"), "-host-cert", w.path("gateway-cert.pub"),
		"-handler-ca", w.path("handler-ca.pub"), "-state", w.path("state.json"), "-endpoint", w.job + "=" + w.epAddr}
	for j, a := range opt.endpoints {
		args = append(args, "-endpoint", j+"="+a)
	}
	w.gateway = startProgram(t, "gateway", filepath.Join(binDir, "gateway"), args, nil)
	for _, a := range []string{w.epConf, w.pxConf, w.gwConf} {
		waitDial(t, a)
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, p := range []*program{w.gateway, w.endpoint, w.proxy} {
				t.Logf("%s log:\n%s", p.name, p.log.String())
			}
			b, _ := os.ReadFile(w.path("sshd.log"))
			t.Logf("machine log:\n%s", b)
		}
	})
	return w
}

func (w *world) startEndpoint() {
	w.endpoint = startProgram(w.t, "endpoint", os.Args[0], nil, w.env("endpoint", w.epAddr, w.epConf))
	waitDial(w.t, w.epConf)
}

func (w *world) env(role, listen, confirm string) []string {
	return []string{"CUTOFF_ROLE=" + role, "CUTOFF_DIR=" + w.dir, "CUTOFF_JOB=" + w.job, "CUTOFF_VM=" + w.vm.addr,
		"CUTOFF_LISTEN=" + listen, "CUTOFF_CONFIRM=" + confirm, "CUTOFF_STATE=" + w.path("state.json")}
}

func (w *world) path(n string) string { return filepath.Join(w.dir, n) }
func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}
func (w *world) write(n string, b []byte) { w.t.Helper(); w.must(os.WriteFile(w.path(n), b, 0o600)) }

// set commits a new state, as the control plane's database would.
func (w *world) set(u access.Update) {
	w.t.Helper()
	w.state[u.JobID] = u
	var us []access.Update
	for _, v := range w.state {
		us = append(us, v)
	}
	b, _ := json.Marshal(us)
	w.write("state.new", b)
	w.must(os.Rename(w.path("state.new"), w.path("state.json")))
}

// close commits the end of access and returns a running AccessControl.Update.
func (w *world) close(epoch int64) *update {
	w.t.Helper()
	w.set(access.Update{JobID: w.job, Epoch: epoch})
	w.closed = time.Now()
	return w.confirm(epoch)
}

type update struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	halted bool // the machine was stopped, as reported to the job flow
	at     time.Time
}

// confirm runs the control plane's side.
func (w *world) confirm(epoch int64) *update {
	c := &access.Controller{
		Parts: func(string) access.Parts {
			return access.Parts{
				Gateways: []access.Part{access.ConfirmClient{Addr: w.gwConf}},
				Endpoint: access.ConfirmClient{Addr: w.epConf},
				Proxies:  []access.Part{access.ConfirmClient{Addr: w.pxConf}},
			}
		},
		Machine: w,
		Alarm: func(_ string, _ int64, missing string) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.alarms = append(w.alarms, missing)
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	w.t.Cleanup(cancel)
	u := &update{cancel: cancel, done: make(chan struct{})}
	go func() {
		u.halted, u.err = c.Update(ctx, w.job, epoch, false)
		u.at = time.Now()
		close(u.done)
	}()
	return u
}

// Stop is the control plane's stop-only path. It touches none of the programs
// under test.
func (w *world) Stop(ctx context.Context, job string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if job != w.job {
		return errors.New("unknown job")
	}
	if w.stopAt.IsZero() {
		w.stopAt = time.Now()
	}
	began := time.Now()
	if err := w.vm.stop(); err != nil {
		return err
	}
	w.stopped = time.Since(began)
	return nil
}

func (w *world) stopOrdered() (time.Duration, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopAt.Sub(w.closed), !w.stopAt.IsZero()
}

// wantConfirmed waits for the confirmation, and checks the machine wasn't stopped.
func (u *update) wantConfirmed(w *world) {
	w.t.Helper()
	select {
	case <-u.done:
	case <-time.After(limit):
		w.t.Fatal("not confirmed in time")
	}
	if u.err != nil {
		w.t.Fatalf("not confirmed: %v", u.err)
	}
	if after, ok := w.stopOrdered(); ok {
		w.t.Errorf("the machine was stopped after %v, though every part should have confirmed", after)
	}
	if u.halted {
		w.t.Error("a stopped machine was reported, but none was stopped")
	}
	w.t.Logf("confirmed %v after the change", u.at.Sub(w.closed).Round(time.Millisecond))
}

// wantStopped checks a finished update that had to stop the machine: it must say
// so, or the job flow would go on as if the machine were running.
func (u *update) wantStopped(w *world) {
	w.t.Helper()
	if u.err != nil || !u.halted {
		w.t.Errorf("not confirmed as a stopped machine: machineStopped %v, err %v", u.halted, u.err)
	}
}

func (u *update) isDone() bool {
	select {
	case <-u.done:
		return true
	default:
		return false
	}
}

// listen hears whatever gets out of the machine through the proxy.
func (w *world) listen() {
	for {
		c, err := w.target.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			s := bufio.NewScanner(c)
			for s.Scan() {
				w.lastCall.Store(time.Now().UnixNano())
				w.calls.Add(1)
			}
		}()
	}
}

// cert signs the handler's key at a given number.
func (w *world) cert(epoch int64) ssh.Signer { return w.certFor(w.job, epoch, w.key) }

func (w *world) certFor(job string, epoch int64, key ssh.Signer) ssh.Signer {
	w.t.Helper()
	c, err := access.IssueHandler(w.handlerCA, key.PublicKey(), access.Update{JobID: job, Epoch: epoch, Active: true}, time.Hour)
	w.must(err)
	s, err := ssh.NewCertSigner(c, key)
	w.must(err)
	return s
}

func (w *world) config(user string, s ssh.Signer) *ssh.ClientConfig {
	chk := &ssh.CertChecker{IsHostAuthority: func(k ssh.PublicKey, _ string) bool {
		return bytes.Equal(k.Marshal(), w.hostCA.PublicKey().Marshal())
	}}
	return &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(s)}, HostKeyCallback: chk.CheckHostKey, Timeout: 5 * time.Second}
}

func sshClient(c net.Conn, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	c.SetDeadline(time.Now().Add(15 * time.Second))
	conn, ch, rq, err := ssh.NewClientConn(c, addr, cfg)
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return ssh.NewClient(conn, ch, rq), nil
}

func (w *world) dialGateway(s ssh.Signer) (*ssh.Client, error) {
	c, err := net.DialTimeout("tcp", w.gwAddr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return sshClient(c, "gw.example.com:22", w.config(access.EndpointName(w.job), s))
}

// through opens the inner connection inside an outer one.
func (w *world) through(gw *ssh.Client, s ssh.Signer) (*ssh.Client, error) {
	name := access.EndpointName(w.job) + ":22"
	c, err := gw.Dial("tcp", name)
	if err != nil {
		return nil, err
	}
	conn, ch, rq, err := ssh.NewClientConn(c, name, w.config("job", s))
	if err != nil {
		return nil, err
	}
	return ssh.NewClient(conn, ch, rq), nil
}

// connect is a normal handler's whole login.
func (w *world) connect(epoch int64) (*ssh.Client, error) {
	gw, err := w.dialGateway(w.cert(epoch))
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	w.t.Cleanup(func() { gw.Close() })
	in, err := w.through(gw, w.cert(epoch))
	if err != nil {
		return nil, fmt.Errorf("endpoint: %w", err)
	}
	return in, nil
}

func (w *world) mustConnect(epoch int64) *ssh.Client {
	w.t.Helper()
	c, err := w.connect(epoch)
	if err != nil {
		w.t.Fatalf("control: login at %d failed: %v", epoch, err)
	}
	return c
}

// directly skips the gateway, to show that the endpoint refuses on its own.
func (w *world) directly(s ssh.Signer) (*ssh.Client, error) {
	c, err := net.DialTimeout("tcp", w.epAddr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return sshClient(c, access.EndpointName(w.job)+":22", w.config("job", s))
}

func run(c *ssh.Client, cmd string) (string, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	b, err := s.CombinedOutput(cmd)
	return string(b), err
}

func (w *world) mustRun(c *ssh.Client, cmd string) string {
	w.t.Helper()
	out, err := run(c, cmd)
	if err != nil {
		w.t.Fatalf("control: %q failed: %v\n%s", cmd, err, out)
	}
	return out
}

// refused checks that old credentials work nowhere.
func (w *world) refused(epoch int64) {
	w.t.Helper()
	if c, err := w.dialGateway(w.cert(epoch)); err == nil {
		c.Close()
		w.t.Errorf("the gateway let number %d in", epoch)
	}
	if c, err := w.directly(w.cert(epoch)); err == nil {
		_, err := run(c, "true")
		c.Close()
		if err == nil {
			w.t.Errorf("the endpoint let number %d in", epoch)
		}
	}
}

// shell is an open session whose output is timed.
type shell struct {
	in   io.WriteCloser
	last atomic.Int64
	n    atomic.Int64
	gone chan struct{}
}

func (w *world) shell(c *ssh.Client) *shell {
	w.t.Helper()
	s, err := c.NewSession()
	w.must(err)
	w.must(s.RequestPty("xterm", 40, 80, nil))
	in, err := s.StdinPipe()
	w.must(err)
	out, err := s.StdoutPipe()
	w.must(err)
	w.must(s.Shell())
	sh := &shell{in: in, gone: make(chan struct{})}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := out.Read(buf)
			if n > 0 {
				sh.last.Store(time.Now().UnixNano())
				sh.n.Add(int64(n))
			}
			if err != nil {
				close(sh.gone)
				return
			}
		}
	}()
	// Keep output coming, so that the last byte shows when the session ended.
	fmt.Fprintf(in, "while :; do echo tick; sleep 0.05; done &\n")
	w.eventually("shell output", func() bool { return sh.n.Load() > 100 })
	return sh
}

// leaveBehind starts the program that must not outlive access.
func (w *world) leaveBehind(c *ssh.Client, how string) {
	w.t.Helper()
	beat := fmt.Sprintf("%s beat %s %s %s", filepath.Join(binDir, "probe"), w.path("job/beat"), w.pxAddr, w.target.Addr())
	w.mustRun(c, fmt.Sprintf(how, beat))
	before := w.calls.Load()
	w.eventually("the program to run and get out through the proxy", func() bool {
		return w.beats() > 3 && w.calls.Load() > before+5
	})
}

func (w *world) beats() int {
	b, _ := os.ReadFile(w.path("job/beat"))
	return bytes.Count(b, []byte("\n"))
}

func (w *world) lastBeat() time.Time {
	b, _ := os.ReadFile(w.path("job/beat"))
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return time.Time{}
	}
	n, _ := strconv.ParseInt(f[len(f)-1], 10, 64)
	return time.Unix(0, n)
}

// endedInTime checks the promise by its effects: the last byte that reached the
// handler and the last call that got out.
func (w *world) endedInTime(sh *shell) {
	w.t.Helper()
	time.Sleep(time.Until(w.closed.Add(limit)))
	check := func(what string, last int64) {
		took := time.Unix(0, last).Sub(w.closed)
		if time.Since(time.Unix(0, last)) < time.Second || took > limit {
			w.t.Errorf("%s still going %v after the change", what, took)
		}
		w.t.Logf("%s ended %v after the change", what, max(took, 0).Round(time.Millisecond))
	}
	check("output to the handler", sh.last.Load())
	check("outbound traffic", w.lastCall.Load())
}

// programsGone checks that nothing the handler started runs any more, both by
// looking and by its effect.
func (w *world) programsGone() {
	w.t.Helper()
	n := w.beats()
	if left := w.vm.programs(); left != "" {
		w.t.Errorf("still running in the machine:\n%s", left)
	}
	time.Sleep(500 * time.Millisecond)
	if m := w.beats(); m != n {
		w.t.Errorf("the program wrote %d more lines after it was confirmed stopped", m-n)
	}
	w.t.Logf("leftover program ended %v after the change", max(w.lastBeat().Sub(w.closed), 0).Round(time.Millisecond))
}

func (w *world) eventually(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	w.t.Fatalf("timed out waiting for %s", what)
}

// program is one of the parts, as a separate process.
type program struct {
	t    *testing.T
	name string
	cmd  *exec.Cmd
	log  lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func startProgram(t *testing.T, name, path string, args, env []string) *program {
	t.Helper()
	p := &program{t: t, name: name, cmd: exec.Command(path, args...)}
	p.cmd.Env = append(os.Environ(), env...)
	p.cmd.Stdout, p.cmd.Stderr = &p.log, &p.log
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.kill)
	return p
}

func (p *program) signal(s syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(s); err != nil {
		p.t.Fatal(err)
	}
}

// freeze returns once every thread has stopped, because the signal takes a moment.
func (p *program) freeze() {
	p.t.Helper()
	p.signal(syscall.SIGSTOP)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		running := 0
		threads, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/stat", p.cmd.Process.Pid))
		for _, th := range threads {
			b, _ := os.ReadFile(th)
			if i := bytes.LastIndexByte(b, ')'); i >= 0 && len(b) > i+2 && b[i+2] != 'T' {
				running++
			}
		}
		if len(threads) > 0 && running == 0 {
			return
		}
		if time.Now().After(end) {
			p.t.Fatalf("%s did not freeze", p.name)
		}
	}
}
func (p *program) resume() { p.t.Helper(); p.signal(syscall.SIGCONT) }
func (p *program) kill()   { p.cmd.Process.Kill(); p.cmd.Wait() }

// machine is the stand-in for the job's VM.
type machine struct {
	cmd  *exec.Cmd
	addr string
	init int // its first process, seen from outside
	mu   sync.Mutex
	down bool
}

const jobUID, subUID = 4321, 700000

func startMachine(t *testing.T, dir string, docker bool) *machine {
	t.Helper()
	m := &machine{addr: freeAddr(t)}
	_, port, _ := net.SplitHostPort(m.addr)
	job := filepath.Join(dir, "job")
	os.Mkdir(job, 0o755)
	os.Chown(job, jobUID, jobUID)
	passwd, _ := os.ReadFile("/etc/passwd")
	group, _ := os.ReadFile("/etc/group")
	os.WriteFile(filepath.Join(dir, "passwd"), append(passwd, fmt.Sprintf("job:x:%d:%d::%s:/bin/bash\n", jobUID, jobUID, job)...), 0o644)
	os.WriteFile(filepath.Join(dir, "group"), append(group, fmt.Sprintf("job:x:%d:\n", jobUID)...), 0o644)
	os.WriteFile(filepath.Join(dir, "subuid"), fmt.Appendf(nil, "job:%d:65536\n", subUID), 0o644)
	os.WriteFile(filepath.Join(dir, "sshd_config"), fmt.Appendf(nil, `
ListenAddress 127.0.0.1:%s
HostKey %[2]s/vm-host
TrustedUserCAKeys %[2]s/vm-ca.pub
AuthorizedKeysFile none
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
DisableForwarding yes
UsePAM no
PidFile none
MaxStartups 100
Subsystem sftp internal-sftp
`, port, dir), 0o644)
	script := fmt.Sprintf(`set -e
mount --make-rprivate /
mount --bind %[1]s/passwd /etc/passwd
mount --bind %[1]s/group /etc/group
[ ! -e /etc/subuid ] || mount --bind %[1]s/subuid /etc/subuid
mount -t tmpfs tmpfs /run
mkdir -p /run/sshd %[1]s/docker
if [ %[2]v = true ]; then
  chgrp job /run
  dockerd --group job --data-root %[1]s/docker --exec-root /run/dx --bridge=none --iptables=false --ip6tables=false --storage-driver=vfs >%[1]s/docker.log 2>&1 &
  for i in $(seq 100); do docker info >/dev/null 2>&1 && break; sleep 0.1; done
fi
/usr/sbin/sshd -D -e -f %[1]s/sshd_config 2>%[1]s/sshd.log &
while :; do wait -n || sleep 0.1; done
`, dir, docker)
	m.cmd = exec.Command("unshare", "--pid", "--mount", "--fork", "--kill-child", "--mount-proc", "bash", "-c", script)
	m.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setsid: true}
	if err := m.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.stop()
		if out, err := exec.Command("bash", "-c", "grep -o ' "+dir+"/[^ ]*' /proc/mounts | sort -r | xargs -r umount").CombinedOutput(); err != nil {
			t.Logf("clean up mounts: %v %s", err, out)
		}
	})
	waitDial(t, m.addr)
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%[1]d/children", m.cmd.Process.Pid))
	m.init, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	if m.init == 0 {
		t.Fatal("cannot find the machine's first process")
	}
	return m
}

// stop ends the machine from outside and returns once it is gone.
func (m *machine) stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil
	}
	// The kernel kills everything in a process namespace with its first process.
	if m.init != 0 {
		syscall.Kill(m.init, syscall.SIGKILL)
	}
	m.cmd.Process.Kill()
	m.cmd.Wait()
	for end := time.Now().Add(3 * time.Second); m.init != 0 && syscall.Kill(m.init, 0) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			return errors.New("still there")
		}
	}
	m.down = true
	return nil
}

// programs lists what the handler's user runs in the machine, by looking from
// outside it. It doesn't see into containers.
func (m *machine) programs() string {
	ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", m.init))
	if err != nil {
		return "" // the machine is gone
	}
	var found []string
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		stat, _ := os.ReadFile(d + "/stat")
		if i := bytes.LastIndexByte(stat, ')'); i < 0 || len(stat) < i+3 || stat[i+2] == 'Z' {
			continue
		}
		cmdline, _ := os.ReadFile(d + "/cmdline")
		line := strings.ReplaceAll(string(cmdline), "\x00", " ")
		link, _ := os.Readlink(d + "/ns/pid")
		st, _ := os.ReadFile(d + "/status")
		if link == ns && strings.Contains(string(st), fmt.Sprintf("Uid:\t%d", jobUID)) {
			found = append(found, filepath.Base(d)+" "+line)
		}
	}
	return strings.Join(found, "\n")
}

// sshd freezes or resumes the machine's SSH server.
func (m *machine) sshd(t *testing.T, s syscall.Signal) {
	t.Helper()
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%[1]d/children", m.init))
	for _, f := range strings.Fields(string(b)) {
		pid, _ := strconv.Atoi(f)
		if c, _ := os.ReadFile("/proc/" + f + "/cmdline"); strings.Contains(string(c), "sshd") {
			syscall.Kill(pid, s)
			return
		}
	}
	t.Fatal("no SSH server in the machine")
}

var nextPort atomic.Int32

// freeAddr stays below the ports that Linux gives to outgoing connections, or
// one of those could take the port before the program that needs it starts.
func freeAddr(t *testing.T) string {
	t.Helper()
	nextPort.CompareAndSwap(0, 20000+int32(os.Getpid()%8000))
	for range 1000 {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", nextPort.Add(1)))
		if err == nil {
			defer l.Close()
			return l.Addr().String()
		}
	}
	t.Fatal("no free port")
	return ""
}

func waitDial(t *testing.T, addr string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return
		}
	}
	t.Fatalf("nothing answered at %s", addr)
}

func newCA(t *testing.T) ssh.Signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newKey makes a key and, if file is not empty, saves it there.
func newKey(t *testing.T, file string) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if file != "" {
		b, err := ssh.MarshalPrivateKey(k, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
