//go:build linux

package cutoff

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/fuzzylogit/agents-list/internal/access"
)

// background is how a handler would leave a program running.
const background = "nohup setsid %s >/dev/null 2>&1 </dev/null & disown"

// S1, S2, P1, P3, P8, P9, C1: every part healthy.
func TestAllHealthy(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	first, second := w.mustConnect(1), w.mustConnect(1)
	sh := w.shell(first)
	others := []*shell{w.shell(first), w.shell(second)}
	idle, err := second.NewSession()
	w.must(err)
	idleIn, err := idle.StdinPipe()
	w.must(err)
	w.must(idle.Shell())
	w.leaveBehind(first, background)
	w.leaveBehind(first, "( ( %s >/dev/null 2>&1 </dev/null & ) & )")

	u := w.close(2)
	u.wantConfirmed(w)
	w.programsGone()
	export, _ := os.ReadFile(w.path("job/beat")) // export may start now
	fmt.Fprintf(idleIn, "echo late >%s\n", w.path("job/late"))
	w.endedInTime(sh)
	for i, o := range others {
		select {
		case <-o.gone:
		default:
			t.Errorf("session %d is still open", i+2)
		}
	}
	if exists(w.path("job/late")) {
		t.Error("an idle shell still took a command after the cut")
	}
	if again, _ := os.ReadFile(w.path("job/beat")); len(again) != len(export) {
		t.Error("the files changed after export could start")
	}
	w.refused(1)
	w.refused(2)
}

// P2: programs that keep replacing themselves.
func TestForkingPrograms(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	w.mustRun(c, fmt.Sprintf("for i in $(seq 20); do setsid %s fork %s >/dev/null 2>&1 </dev/null & done", filepath.Join(binDir, "probe"), w.path("job/beat")))
	w.eventually("forks", func() bool { return w.beats() > 200 })
	w.close(2).wantConfirmed(w)
	w.programsGone()
}

// P1: a program that runs under another user ID than the handler's. The handler
// gets one from a setuid program, or from the range in /etc/subuid that many
// systems give every user for containers without root.
func TestProgramsUnderOtherIDs(t *testing.T) {
	t.Parallel()
	t.Run("setuid", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, options{})
		b, err := os.ReadFile(filepath.Join(binDir, "probe"))
		w.must(err)
		w.write("job/probe", b)
		w.must(os.Chmod(w.path("job/probe"), 0o755|os.ModeSetuid))
		c := w.mustConnect(1)
		w.mustRun(c, fmt.Sprintf(background, w.path("job/probe")+" beat "+w.path("job/beat")+" "+w.pxAddr+" "+w.target.Addr().String()))
		w.eventually("the program to run", func() bool { return w.beats() > 3 })
		w.close(2).wantConfirmed(w)
		w.programsGone()
	})
	t.Run("subuid", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, options{})
		w.mustRun(w.mustConnect(1), "true")    // the endpoint has made its first look
		w.must(os.Chmod(w.path("job"), 0o777)) // #nosec G302 -- a test folder
		// Started from outside, because some systems don't let a user make
		// the namespace that this takes.
		id := fmt.Sprint(subUID + 5)
		cmd := exec.Command("nsenter", "-t", fmt.Sprint(w.vm.init), "-p", "-m", "setpriv", "--reuid="+id, "--regid="+id, "--clear-groups",
			filepath.Join(binDir, "probe"), "beat", w.path("job/beat"), w.pxAddr, w.target.Addr().String())
		w.must(cmd.Start())
		go cmd.Wait()
		w.eventually("the program to run", func() bool { return w.beats() > 3 })
		w.close(2).wantConfirmed(w)
		w.programsGone()
	})
}

// P1: a program whose first thread has ended. ps shows it as a zombie, although
// its other threads still run.
func TestProgramsThatLookDead(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	w.mustRun(c, fmt.Sprintf(background, filepath.Join(binDir, "probe")+" headless "+w.path("job/beat")+" "+w.pxAddr+" "+w.target.Addr().String()))
	w.eventually("the program to run", func() bool { return w.beats() > 3 })
	// Sign out first, so that nothing else of the handler's is there to be found.
	c.Close()
	w.eventually("the handler's other programs to end", func() bool { return w.vm.programs() == "" })
	w.close(2).wantConfirmed(w)
	w.programsGone()
}

// P1: a program that is never the same process for long. Each process ends before
// a list that names it has been read, so the list alone can miss it every time.
func TestProgramsThatOutrunTheList(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	w.mustRun(c, fmt.Sprintf(background, filepath.Join(binDir, "probe")+" relay "+w.path("job/beat")))
	w.eventually("the program to run", func() bool { return w.beats() > 100 })
	c.Close()
	w.close(2).wantConfirmed(w)
	w.programsGone()
}

// If the machine can't list its programs, nothing is known to be gone.
func TestProgramsCannotBeListed(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	w.leaveBehind(c, background)
	if out, err := exec.Command("nsenter", "-t", fmt.Sprint(w.vm.init), "-m", "mount", "--bind", "/bin/false", "/usr/bin/ps").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	u := w.close(2)
	<-u.done
	u.wantStopped(w)
	w.programsGone()
}

// P5: a container that restarts itself.
func TestContainers(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("dockerd"); err != nil {
		t.Skip("needs Docker Engine")
	}
	w := newWorld(t, options{docker: true})
	c := w.mustConnect(1)
	w.mustRun(c, fmt.Sprintf("mkdir img && cp %s img/ && tar -C img -c . | docker import - probe", filepath.Join(binDir, "probe")))
	w.mustRun(c, fmt.Sprintf("docker run -d --restart=always --network host -v %s:/out probe /probe beat /out/beat %s %s", w.path("job"), w.pxAddr, w.target.Addr()))
	w.eventually("the container to run and get out", func() bool { return w.beats() > 3 && w.calls.Load() > 5 })
	u := w.close(2)
	u.wantConfirmed(w)
	n := w.beats()
	time.Sleep(2 * time.Second) // Docker waits a little before a restart
	if m := w.beats(); m != n {
		t.Errorf("the container wrote %d more lines after it was confirmed stopped", m-n)
	}
}

// S3, S4: a client that stops reading and never answers.
func TestClientThatStopsReading(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	raw, err := net.Dial("tcp", w.gwAddr)
	w.must(err)
	stuck := &stuckConn{Conn: raw, stop: make(chan struct{})}
	gw, err := sshClient(stuck, "gw.example.com:22", w.config(access.EndpointName(w.job), w.cert(1)))
	w.must(err)
	in, err := w.through(gw, w.cert(1))
	w.must(err)
	s, err := in.NewSession()
	w.must(err)
	out, err := s.StdoutPipe()
	w.must(err)
	w.must(s.Start("cat /dev/zero"))
	io.CopyN(io.Discard, out, 1<<20)
	close(stuck.stop)
	time.Sleep(time.Second) // let every buffer fill
	w.close(2).wantConfirmed(w)
	w.programsGone()
}

type stuckConn struct {
	net.Conn
	stop chan struct{}
}

func (c *stuckConn) Read(p []byte) (int, error) {
	select {
	case <-c.stop:
		select {}
	default:
		return c.Conn.Read(p)
	}
}

// Another job keeps its session through all of this.
func TestOtherJobsAreLeftAlone(t *testing.T) {
	t.Parallel()
	other := newWorld(t, options{})
	w := newWorld(t, options{endpoints: map[string]string{"b2": other.epAddr}})
	sh := other.shell(other.mustConnect(1))
	other.leaveBehind(other.mustConnect(1), background)
	w.mustConnect(1)
	w.close(2).wantConfirmed(w)
	n, b := sh.n.Load(), other.beats()
	other.eventually("the other job to carry on", func() bool { return sh.n.Load() > n+50 && other.beats() > b+5 })
}

// openSSH writes the client configuration from the software design.
func (w *world) openSSH(epoch int64) string {
	w.t.Helper()
	_, port, _ := net.SplitHostPort(w.gwAddr)
	key := newKey(w.t, w.path("id"))
	w.write("id-cert.pub", ssh.MarshalAuthorizedKey(w.certFor(w.job, epoch, key).PublicKey()))
	w.write("known_hosts", []byte("@cert-authority * "+string(ssh.MarshalAuthorizedKey(w.hostCA.PublicKey()))))
	w.write("ssh_config", fmt.Appendf(nil, `
Host *
  IdentityFile %[1]s/id
  CertificateFile %[1]s/id-cert.pub
  UserKnownHostsFile %[1]s/known_hosts
  GlobalKnownHostsFile none
  IdentitiesOnly yes
  BatchMode yes
Host gw.example.com
  User %[2]s
  HostName 127.0.0.1
  HostKeyAlias gw.example.com
  Port %[3]s
Host %[2]s
  User job
  ProxyJump gw.example.com
`, w.dir, access.EndpointName(w.job), port))
	return w.path("ssh_config")
}

// S5, and plain OpenSSH working as the design describes.
func TestOpenSSHAndUpload(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("scp"); err != nil {
		t.Skip("needs the OpenSSH client")
	}
	w := newWorld(t, options{})
	cfg, name := w.openSSH(1), access.EndpointName(w.job)
	out, err := exec.Command("ssh", "-F", cfg, name, "whoami; echo err >&2; exit 7").CombinedOutput()
	if code := exitCode(err); code != 7 || !strings.Contains(string(out), "job\n") || !strings.Contains(string(out), "err\n") {
		t.Fatalf("control: ssh gave %d and %q", code, out)
	}
	cmd := exec.Command("ssh", "-F", cfg, name, "wc -c")
	cmd.Stdin = strings.NewReader(strings.Repeat("x", 3<<20))
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "3145728" {
		t.Fatalf("control: input was cut: %q %v", out, err)
	}
	w.write("big", make([]byte, 40<<20))
	small := exec.Command("scp", "-F", cfg, w.path("ssh_config"), name+":small")
	if out, err := small.CombinedOutput(); err != nil {
		t.Fatalf("control: scp: %v %s", err, out)
	}
	up := exec.Command("scp", "-l", "16000", "-F", cfg, w.path("big"), name+":big") // 2 MB a second
	w.must(up.Start())
	size := func() int64 {
		fi, err := os.Stat(w.path("job/big"))
		if err != nil {
			return 0
		}
		return fi.Size()
	}
	w.eventually("the upload to start", func() bool { return size() > 1<<20 })
	w.close(2).wantConfirmed(w)
	n := size()
	if err := up.Wait(); err == nil {
		t.Error("the upload finished")
	}
	time.Sleep(time.Second)
	if size() != n || n >= 40<<20 {
		t.Errorf("the file went from %d to %d bytes after the cut", n, size())
	}
}

func exitCode(err error) int {
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		return e.ExitCode()
	}
	return 0
}

// A command that ends at once must still get its answer and its exit status.
func TestQuickCommands(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	for i := range 300 {
		if out, err := run(c, "echo x"); err != nil || out != "x\n" {
			t.Fatalf("command %d gave %q, %v", i, out, err)
		}
	}
}

// S6: every kind of forwarding, at both parts.
func TestForwardingIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	gw, err := w.dialGateway(w.cert(1))
	w.must(err)
	defer gw.Close()
	in, err := w.through(gw, w.cert(1))
	w.must(err)
	for name, c := range map[string]*ssh.Client{"gateway": gw, "endpoint": in} {
		if x, err := c.Dial("tcp", w.target.Addr().String()); err == nil {
			x.Close()
			t.Errorf("%s forwards out", name)
		}
		if x, err := c.Dial("unix", "/run/docker.sock"); err == nil {
			x.Close()
			t.Errorf("%s forwards to a socket", name)
		}
		if l, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
			l.Close()
			t.Errorf("%s listens for the handler", name)
		}
		if l, err := c.ListenUnix("/tmp/cutoff-refused"); err == nil {
			l.Close()
			t.Errorf("%s listens on a socket", name)
		}
		for _, kind := range []string{"tun@openssh.com", "x11", "auth-agent@openssh.com", "made-up"} {
			if ch, _, err := c.OpenChannel(kind, nil); err == nil {
				ch.Close()
				t.Errorf("%s opens a %q channel", name, kind)
			}
		}
	}
	if s, err := gw.NewSession(); err == nil {
		s.Close()
		t.Error("the gateway opens a session")
	}
	s, err := in.NewSession()
	w.must(err)
	defer s.Close()
	x11 := ssh.Marshal(struct {
		One           bool
		Proto, Cookie string
		Screen        uint32
	}{false, "MIT-MAGIC-COOKIE-1", "00", 0})
	for kind, payload := range map[string][]byte{
		"auth-agent-req@openssh.com": nil, "x11-req": x11,
		"env":       ssh.Marshal(struct{ K, V string }{"LD_PRELOAD", "x"}),
		"subsystem": ssh.Marshal(struct{ N string }{"netconf"}),
	} {
		if ok, _ := s.SendRequest(kind, true, payload); ok {
			t.Errorf("the endpoint accepts %q", kind)
		}
	}
	w.mustRun(in, "true") // control: the connection still works
}

// C8, C9: wrong certificates and wrong destinations. The full list of bad
// certificates is in internal/access.
func TestWrongCredentialsAndDestinations(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{endpoints: map[string]string{"b2": "127.0.0.1:1"}})
	w.set(access.Update{JobID: "b2", Epoch: 1, Active: true})
	w.mustConnect(1)
	other := w.certFor("b2", 1, w.key)
	real := w.handlerCA
	w.handlerCA = newCA(t)
	forged := w.cert(1)
	w.handlerCA = real
	for name, s := range map[string]ssh.Signer{
		"plain key": w.key, "higher number": w.cert(2), "another job": other, "wrong signer": forged,
	} {
		if c, err := w.dialGateway(s); err == nil {
			c.Close()
			t.Errorf("the gateway accepts: %s", name)
		}
		if c, err := w.directly(s); err == nil {
			c.Close()
			t.Errorf("the endpoint accepts: %s", name)
		}
	}
	c, err := net.Dial("tcp", w.gwAddr)
	w.must(err)
	cfg := w.config(access.EndpointName(w.job), w.key)
	cfg.Auth = []ssh.AuthMethod{ssh.Password("x"), ssh.KeyboardInteractive(func(string, string, []string, []bool) ([]string, error) { return nil, nil })}
	if x, err := sshClient(c, "gw.example.com:22", cfg); err == nil {
		x.Close()
		t.Error("the gateway accepts a password")
	}
	gw, err := w.dialGateway(w.cert(1))
	w.must(err)
	defer gw.Close()
	for _, d := range []string{"j-b2:22", "J-A1:22", "j-a1.:22", "j-a1:2222", "j-a1:0", w.epAddr, "localhost:22", "a1:22", " j-a1:22"} {
		if x, err := gw.Dial("tcp", d); err == nil {
			x.Close()
			t.Errorf("the gateway reaches %q", d)
		}
	}
}

// C2: the change lands at any moment of a login.
func TestLoginRacesWithTheCut(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	began := time.Now()
	w.mustRun(w.mustConnect(1), "true")
	login := time.Since(began)
	for i := range 40 {
		open, shut := int64(2*i+3), int64(2*i+4)
		w.set(access.Update{JobID: w.job, Epoch: open, Active: true})
		w.eventually("the new number", func() bool {
			c, err := w.dialGateway(w.cert(open))
			if err == nil {
				c.Close()
			}
			return err == nil
		})
		got := make(chan *ssh.Client, 1)
		go func() {
			c, _ := w.connect(open)
			got <- c
		}()
		time.Sleep(rand.N(login * 3 / 2))
		u := w.close(shut)
		u.wantConfirmed(w)
		select {
		case c := <-got:
			if c == nil {
				continue
			}
			if _, err := run(c, "touch "+w.path("job/raced")); err == nil {
				t.Fatalf("round %d: a login that raced with the cut kept working", i)
			}
		case <-time.After(limit):
			t.Fatalf("round %d: a login that raced with the cut is still waiting", i)
		}
	}
	if exists(w.path("job/raced")) {
		t.Error("a command ran after the cut")
	}
}

// slowSigner holds back the signature, as a client may.
type slowSigner struct {
	ssh.Signer
	asked, release chan struct{}
}

func (s *slowSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	close(s.asked)
	<-s.release
	return s.Signer.Sign(r, data)
}

// C3: ask whether the key is accepted, wait for the cut, then sign.
func TestSignatureAfterTheCut(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	// In this order, because the numbers may only go up.
	for i, name := range []string{"gateway", "endpoint"} {
		dial, epoch := w.dialGateway, int64(1+10*i)
		if name == "endpoint" {
			dial = w.directly
		}
		w.set(access.Update{JobID: w.job, Epoch: epoch, Active: true})
		w.eventually("the number", func() bool {
			c, err := dial(w.cert(epoch))
			if err == nil {
				c.Close()
			}
			return err == nil
		})
		cert := w.cert(epoch).PublicKey().(*ssh.Certificate)
		slow := &slowSigner{w.key, make(chan struct{}), make(chan struct{})}
		s, err := ssh.NewCertSigner(cert, slow)
		w.must(err)
		got := make(chan error, 1)
		go func() {
			c, err := dial(s)
			if err == nil {
				defer c.Close()
				if name == "gateway" {
					_, err = w.through(c, w.cert(epoch+2))
				} else {
					_, err = run(c, "true")
				}
			}
			got <- err
		}()
		<-slow.asked // the server has already said yes to the key
		u := w.close(epoch + 1)
		u.wantConfirmed(w)
		// The job is open again, so only the number tells the two apart.
		w.set(access.Update{JobID: w.job, Epoch: epoch + 2, Active: true})
		// Both parts must know the next number, or the endpoint's refusal could
		// hide a gateway that let the old one in.
		w.eventually("the next number", func() bool {
			c, err := w.connect(epoch + 2)
			if err == nil {
				c.Close()
			}
			return err == nil
		})
		close(slow.release)
		if err := <-got; err == nil {
			t.Errorf("%s: a signature sent after the cut got in", name)
		}
	}
}

// C4: log in before the cut and open the first channel after it.
func TestFirstChannelAfterTheCut(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	gw, err := w.dialGateway(w.cert(1))
	w.must(err)
	defer gw.Close()
	direct, err := w.directly(w.cert(1))
	w.must(err)
	defer direct.Close()
	w.close(2).wantConfirmed(w)
	if _, err := w.through(gw, w.cert(1)); err == nil {
		t.Error("the gateway opened a channel after the cut")
	}
	if _, err := run(direct, "true"); err == nil {
		t.Error("the endpoint opened a session after the cut")
	}
}

// C5: the endpoint is still signing in to the machine when the cut comes.
func TestCutWhileDiallingTheMachine(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	w.mustRun(w.mustConnect(1), "true")
	for i := range 5 {
		open, shut := int64(2*i+3), int64(2*i+4)
		w.set(access.Update{JobID: w.job, Epoch: open, Active: true})
		var c *ssh.Client
		w.eventually("the new number", func() (ok bool) {
			x, err := w.dialGateway(w.cert(open))
			if err != nil {
				return false
			}
			x.Close()
			return true
		})
		w.vm.sshd(t, 19) // freeze: the machine accepts connections and says nothing
		w.eventually("a login that waits for the machine", func() (ok bool) {
			var err error
			c, err = w.connect(open)
			return err == nil
		})
		got := make(chan error, 1)
		go func() { _, err := run(c, "touch "+w.path("job/late")); got <- err }()
		time.Sleep(200 * time.Millisecond)
		u := w.close(shut)
		time.Sleep(500 * time.Millisecond)
		if u.isDone() {
			t.Fatal("confirmed although the machine could not be reached")
		}
		w.vm.sshd(t, 18) // resume
		u.wantConfirmed(w)
		if err := <-got; err == nil {
			t.Fatal("a connection that finished after the cut was used")
		}
	}
	if exists(w.path("job/late")) {
		t.Error("a command ran after the cut")
	}
	w.programsGone()
}

// C6: many logins that never finish.
func TestHalfOpenLogins(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}}
	began := time.Now()
	var stuck []net.Conn
	for range 200 {
		c, err := d.Dial("tcp", w.gwAddr)
		w.must(err)
		defer c.Close()
		fmt.Fprint(c, "SSH-2.0-stuck\r\n")
		stuck = append(stuck, c)
	}
	w.mustRun(w.mustConnect(1), "true") // others can still log in
	for _, c := range stuck {
		c.SetReadDeadline(began.Add(13 * time.Second))
		if _, err := io.Copy(io.Discard, c); err != nil && strings.Contains(err.Error(), "timeout") {
			t.Fatal("a login that never finishes was left open")
		}
	}
	w.close(2).wantConfirmed(w)
}

// C10, C11: a new number lets in only the new holder, once the old programs are
// gone. The second round skips the inactive step, to show the endpoint holds
// that rule by itself.
func TestNewNumberAfterTheOld(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	for _, skip := range []bool{false, true} {
		base := w.state[w.job].Epoch
		old := w.mustConnect(base)
		sh := w.shell(old)
		w.leaveBehind(old, background)
		next := base + 1
		if !skip {
			w.close(next).wantConfirmed(w)
			next++
		}
		w.set(access.Update{JobID: w.job, Epoch: next, Active: true})
		var c *ssh.Client
		w.eventually("the new holder to get in", func() bool {
			var err error
			c, err = w.connect(next)
			return err == nil
		})
		if out := w.mustRun(c, "pgrep -u job probe || echo none"); out != "none\n" {
			t.Errorf("skip %v: the new holder found old programs: %s", skip, out)
		}
		select {
		case <-sh.gone:
		case <-time.After(5 * time.Second):
			t.Errorf("skip %v: the old session is still open", skip)
		}
		w.refused(base)
		w.leaveBehind(c, background)
		time.Sleep(time.Second)
		if n := w.beats(); n == 0 || w.vm.programs() == "" {
			t.Errorf("skip %v: the new holder's own program was killed", skip)
		}
	}
}

// F1: the gateway is frozen when the change comes.
func TestFrozenGateway(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	sh := w.shell(c)
	w.leaveBehind(c, background)
	w.gateway.freeze()
	fmt.Fprintf(sh.in, "echo late >%s\n", w.path("job/late")) // waits in the gateway's buffer
	time.Sleep(100 * time.Millisecond)
	u := w.close(2)
	w.endedInTime(sh)
	<-u.done
	u.wantStopped(w)
	w.programsGone()
	w.stoppedInTime("gateway")
	n := sh.n.Load()
	w.gateway.resume()
	select {
	case <-sh.gone:
	case <-time.After(5 * time.Second):
		t.Error("the gateway kept the connection after it resumed")
	}
	if sh.n.Load() > n {
		t.Logf("%d bytes that had already left the gateway reached the handler", sh.n.Load()-n)
	}
	if exists(w.path("job/late")) {
		t.Error("a buffered command ran")
	}
	w.refused(1)
}

// stoppedInTime checks the alarm and the four-second machine stop.
func (w *world) stoppedInTime(missing string) {
	w.t.Helper()
	after, ok := w.stopOrdered()
	if !ok || after < 3900*time.Millisecond || after > 5*time.Second {
		w.t.Errorf("machine stop ordered: %v, after %v", ok, after)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.alarms) != 1 || w.alarms[0] != missing {
		w.t.Errorf("alarms %q, want %q", w.alarms, missing)
	}
	w.t.Logf("machine stop ordered after %v, and took %v", after.Round(time.Millisecond), w.stopped.Round(time.Millisecond))
}

// F2: the endpoint is frozen when the change comes.
func TestFrozenEndpoint(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	sh := w.shell(c)
	w.leaveBehind(c, background)
	w.endpoint.freeze()
	fmt.Fprintf(sh.in, "echo late >%s\n", w.path("job/late"))
	time.Sleep(100 * time.Millisecond)
	u := w.close(2)
	time.Sleep(3 * time.Second)
	if u.isDone() {
		t.Error("confirmed while the endpoint was frozen and the machine still ran")
	}
	select {
	case <-sh.gone:
	default:
		t.Error("the gateway kept the connection open while the endpoint was frozen")
	}
	n := w.beats()
	time.Sleep(200 * time.Millisecond)
	if w.beats() == n {
		t.Error("control: the program should still be running here")
	}
	<-u.done
	u.wantStopped(w)
	w.programsGone()
	w.stoppedInTime("endpoint")
	w.endedInTime(sh)
	w.endpoint.resume()
	time.Sleep(time.Second)
	if exists(w.path("job/late")) {
		t.Error("a buffered command ran")
	}
	w.refused(1)
}

// F2, second half: if nobody stops the machine, an endpoint that resumes must
// still not pass on what it had buffered, and must end the leftover program.
func TestEndpointResumesOnItsOwn(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	sh := w.shell(c)
	w.leaveBehind(c, background)
	w.endpoint.freeze()
	fmt.Fprintf(sh.in, "echo late >%s\n", w.path("job/late"))
	time.Sleep(3 * time.Second)
	w.set(access.Update{JobID: w.job, Epoch: 2}) // no Update call, so no stop
	w.closed = time.Now()
	time.Sleep(time.Second)
	w.endpoint.resume()
	w.eventually("the leftover program to end", func() bool { return w.vm.programs() == "" })
	w.programsGone()
	if exists(w.path("job/late")) {
		t.Error("a buffered command ran")
	}
	w.refused(1)
}

// F3: both are frozen.
func TestFrozenGatewayAndEndpoint(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	sh := w.shell(c)
	w.leaveBehind(c, background)
	w.gateway.freeze()
	w.endpoint.freeze()
	u := w.close(2)
	w.endedInTime(sh)
	w.stoppedInTime("gateway, endpoint")
	w.programsGone()
	if u.isDone() {
		t.Error("confirmed although no part could say the sessions were closed")
	}
	w.gateway.resume()
	select {
	case <-u.done:
		u.wantStopped(w)
	case <-time.After(limit):
		t.Error("not confirmed after the gateway resumed")
	}
}

// F13: the proxy is frozen.
func TestFrozenProxy(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	sh := w.shell(c)
	w.leaveBehind(c, background)
	w.proxy.freeze()
	time.Sleep(500 * time.Millisecond) // the program fills the proxy's buffers
	u := w.close(2)
	w.endedInTime(sh)
	w.stoppedInTime("proxy")
	if u.isDone() {
		t.Error("confirmed while the proxy was frozen")
	}
	n := w.calls.Load()
	w.proxy.resume()
	select {
	case <-u.done:
		u.wantStopped(w)
	case <-time.After(limit):
		t.Error("not confirmed after the proxy resumed")
	}
	time.Sleep(time.Second)
	if m := w.calls.Load(); m != n {
		t.Errorf("%d buffered messages got out after the proxy resumed", m-n)
	}
}

// F4: the endpoint crashes, the job changes hands, and it starts again.
func TestEndpointCrash(t *testing.T) {
	t.Parallel()
	w := newWorld(t, options{})
	c := w.mustConnect(1)
	w.leaveBehind(c, background)
	w.endpoint.kill()

	// Same number: the work must survive a restart.
	w.startEndpoint()
	c = w.mustConnect(1)
	if out := w.mustRun(c, "pgrep -u job probe | wc -l"); out != "1\n" {
		t.Errorf("a restart under the same number left %s programs, want 1", out)
	}

	w.endpoint.kill()
	w.set(access.Update{JobID: w.job, Epoch: 2})
	w.set(access.Update{JobID: w.job, Epoch: 3, Active: true})
	w.startEndpoint()
	w.eventually("the new holder to get in", func() bool {
		var err error
		c, err = w.connect(3)
		return err == nil
	})
	if out := w.mustRun(c, "pgrep -u job probe || echo none"); out != "none\n" {
		t.Errorf("the new holder found old programs: %s", out)
	}
	w.refused(1)
}
