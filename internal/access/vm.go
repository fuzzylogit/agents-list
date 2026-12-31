package access

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/crypto/ssh"
)

// SSHVM reaches a VM over private SSH, with a new five-minute certificate for
// each connection.
type SSHVM struct {
	Addr    string
	HostKey ssh.PublicKey // pinned
	CA      ssh.Signer    // signs only for VMs, never for handlers
	Admin   string        // account that may kill the handler's programs
}

func (v *SSHVM) dial(ctx context.Context, account string) (net.Conn, ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	cert, err := IssueVM(v.CA, key.PublicKey(), account)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	signer, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", v.Addr)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	raw := hardConn{c}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() }) // the login has no other limit
	conn, chans, reqs, err := ssh.NewClientConn(raw, v.Addr, &ssh.ClientConfig{
		User:            account,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(v.HostKey),
	})
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = raw.Close()
		return nil, nil, nil, nil, err
	}
	return raw, conn, chans, reqs, nil
}

func (v *SSHVM) Dial(ctx context.Context) (net.Conn, ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	return v.dial(ctx, endpointUser)
}

// killScript runs as root on the VM. `kill -1` sent as the handler's own user
// reaches all of that user's processes in one step, so a program that keeps
// forking can't outrun it. What runs under another ID is killed one by one: a
// setuid program the handler started, or one in the handler's /etc/subuid range.
// Containers come next, because they belong to Docker and not to that user. It
// then looks again, and repeats until several looks in a row find nothing, in
// case Docker was still starting something.
//
// The kill comes before every look, whether or not the last one found anything. A
// program that keeps handing over to a new process can end each one before ps has
// read it, and so stay off every list. An exit code above 1 means that the kill
// didn't run. 1 means that there was nothing to kill.
//
// A zombie counts as gone only once its last thread has ended. A program can end
// its first thread and carry on in the others, and ps then calls it a zombie.
//
// Only a full list that holds this script itself counts as a look. A list that
// failed is no proof that nothing is left.
//
// It doesn't reach other programs that a handler with root started, and such a
// handler could forge its answer. Only stopping the machine covers that.
const killScript = `PATH=/usr/sbin:/usr/bin:/sbin:/bin; clean=0
uid=$(id -u job) || exit 1
programs() {
  { grep -Es "^(job|$uid):" /etc/subuid; ps -eo pid=,ruid=,euid=,suid=,stat=,nlwp=; } | awk -v uid="$uid" -v self=$$ '
    /:/ { split($0, r, ":"); n++; from[n] = r[2]; to[n] = r[2] + r[3]; next }
    function theirs(id, i) {
      if (id == uid) return 1
      for (i = 1; i <= n; i++) if (id + 0 >= from[i] + 0 && id + 0 < to[i]) return 1
      return 0
    }
    $1 == self { whole = 1 }
    ($5 !~ /^Z/ || $6 > 1) && (theirs($2) || theirs($3) || theirs($4)) { print $1 }
    END { if (whole) print "whole" }'
}
containers() { [ ! -S /var/run/docker.sock ] || timeout 2 docker ps -q; }
while [ $clean -lt 5 ]; do
  busy=0
  setpriv --reuid=job --regid=job --clear-groups kill -KILL -- -1 2>/dev/null
  [ $? -le 1 ] || busy=1
  found=$(programs)
  if [ "$found" != whole ]; then
    busy=1
    for pid in $found; do [ "$pid" = whole ] || kill -KILL "$pid" 2>/dev/null; done
  fi
  if ids=$(containers); then
    [ -z "$ids" ] || { busy=1; timeout 2 docker kill $ids >/dev/null 2>&1; }
  else
    busy=1
  fi
  if [ $busy = 0 ]; then clean=$((clean+1)); else clean=0; fi
  sleep 0.05
done
echo none-left`

func (v *SSHVM) KillAll(ctx context.Context) error {
	raw, conn, chans, reqs, err := v.dial(ctx, v.Admin)
	if err != nil {
		return fmt.Errorf("sign in to stop programs: %w", err)
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	client := ssh.NewClient(conn, chans, reqs)
	s, err := client.NewSession()
	if err != nil {
		return err
	}
	out, err := s.Output(killScript)
	if err != nil {
		return errors.Join(fmt.Errorf("stop programs: %w", err), ctx.Err())
	}
	if strings.TrimSpace(string(out)) != "none-left" {
		return errors.New("stop programs: unexpected answer")
	}
	return nil
}
