//go:build linux

// Package cutoff shows that a handler's access ends on time. The cases and
// their numbers come from REVIEW.md in this folder.
//
// Each test starts real, separate programs: a gateway, a job endpoint, a
// stand-in proxy and a stand-in machine. The machine is an OpenSSH server in
// its own process namespace, so stopping it ends everything inside, as stopping
// a VM would. It needs root for that. Results are "shown locally", not proven.
package cutoff

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/fuzzylogit/agents-list/internal/access"
)

var binDir string

func TestMain(m *testing.M) {
	switch os.Getenv("CUTOFF_ROLE") {
	case "endpoint":
		fatal(runEndpoint())
	case "proxy":
		fatal(runProxy())
	}
	os.Exit(setUp(m))
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// cannotRun says why this computer can't run the suite, or is empty.
var cannotRun string

func setUp(m *testing.M) int {
	switch _, err := exec.LookPath("sshd"); {
	case os.Geteuid() != 0 && os.Getenv("CUTOFF_SUDO") == "1":
		// Run the whole suite again as root. Only where someone asked for it.
		args := append([]string{"-n", "-E", "env", "PATH=" + os.Getenv("PATH")}, os.Args...)
		cmd := exec.Command("sudo", args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "as root:", err)
			return 1
		}
		return 0
	case os.Geteuid() != 0:
		cannotRun = "needs root: use CUTOFF_SUDO=1, or run it in a container as root"
	case err != nil && os.Getenv("PATH") != "" && !exists("/usr/sbin/sshd"):
		cannotRun = "needs an OpenSSH server (sshd)"
	}
	if cannotRun != "" {
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "cutoff")
	if err != nil {
		fatal(err)
	}
	defer os.RemoveAll(dir)
	os.Chmod(dir, 0o755)
	binDir = dir
	for out, pkg := range map[string]string{"gateway": "../../cmd/gateway", "probe": "./probe"} {
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(dir, out), pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build %s: %v\n%s", pkg, err, b)
			return 1
		}
	}
	return m.Run()
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// The endpoint as its own program, so that a test can freeze or crash it. The
// real one will live in hostd.
func runEndpoint() error {
	dir := os.Getenv("CUTOFF_DIR")
	ca, err := readPublic(filepath.Join(dir, "handler-ca.pub"))
	if err != nil {
		return err
	}
	host, err := readSigner(filepath.Join(dir, "endpoint"))
	if err != nil {
		return err
	}
	hostCert, err := readPublic(filepath.Join(dir, "endpoint-cert.pub"))
	if err != nil {
		return err
	}
	host, err = ssh.NewCertSigner(hostCert.(*ssh.Certificate), host)
	if err != nil {
		return err
	}
	vmCA, err := readSigner(filepath.Join(dir, "vm-ca"))
	if err != nil {
		return err
	}
	vmHost, err := readPublic(filepath.Join(dir, "vm-host.pub"))
	if err != nil {
		return err
	}
	servedFile := filepath.Join(dir, "served")
	b, _ := os.ReadFile(servedFile)
	served, _ := strconv.ParseInt(string(b), 10, 64)
	e := access.NewEndpoint(access.EndpointConfig{
		JobID: os.Getenv("CUTOFF_JOB"), HandlerCA: ca, HostKey: host,
		VM:     &access.SSHVM{Addr: os.Getenv("CUTOFF_VM"), HostKey: vmHost, CA: vmCA, Admin: "root"},
		Served: served,
		OnServe: func(n int64) error {
			return os.WriteFile(servedFile, []byte(strconv.FormatInt(n, 10)), 0o600)
		},
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	l, err := net.Listen("tcp", os.Getenv("CUTOFF_LISTEN"))
	if err != nil {
		return err
	}
	cl, err := net.Listen("tcp", os.Getenv("CUTOFF_CONFIRM"))
	if err != nil {
		return err
	}
	go http.Serve(cl, access.ConfirmHandler(e))
	return e.Serve(context.Background(), l, access.FileSource{Path: os.Getenv("CUTOFF_STATE")})
}

func readPublic(file string) (ssh.PublicKey, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	return k, err
}

func readSigner(file string) (ssh.Signer, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(b)
}
