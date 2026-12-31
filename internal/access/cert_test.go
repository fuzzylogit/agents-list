package access

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newCA(t *testing.T) ssh.Signer { // P-256, as KMS will be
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

func newKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// C8: every certificate that isn't exactly right is refused.
func TestHandlerCertificate(t *testing.T) {
	ca, other, key := newCA(t), newCA(t), newKey(t)
	base := func() *ssh.Certificate {
		c, err := IssueHandler(ca, key.PublicKey(), Update{JobID: "a1", Epoch: 7, Active: true}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	job, epoch, err := checkHandlerCert(ca.PublicKey(), base())
	if err != nil || job != "a1" || epoch != 7 {
		t.Fatalf("control: got %q %d %v", job, epoch, err)
	}

	now := uint64(time.Now().Unix())
	bad := map[string]func(*ssh.Certificate) ssh.Signer{
		"wrong signer":     func(c *ssh.Certificate) ssh.Signer { return other },
		"host certificate": func(c *ssh.Certificate) ssh.Signer { c.CertType = ssh.HostCert; return ca },
		"no number":        func(c *ssh.Certificate) ssh.Signer { c.CriticalOptions = nil; return ca },
		"number as extra": func(c *ssh.Certificate) ssh.Signer {
			c.Extensions, c.CriticalOptions = c.CriticalOptions, nil
			return ca
		},
		"two names":          func(c *ssh.Certificate) ssh.Signer { c.ValidPrincipals = []string{"j-a1", "j-b2"}; return ca },
		"name of an account": func(c *ssh.Certificate) ssh.Signer { c.ValidPrincipals = []string{"job"}; return ca },
		"capital letters":    func(c *ssh.Certificate) ssh.Signer { c.ValidPrincipals = []string{"j-A1"}; return ca },
		"unknown option":     func(c *ssh.Certificate) ssh.Signer { c.CriticalOptions["force-command"] = "x"; return ca },
		"expired":            func(c *ssh.Certificate) ssh.Signer { c.ValidAfter, c.ValidBefore = now-3600, now-1; return ca },
		"not valid yet":      func(c *ssh.Certificate) ssh.Signer { c.ValidAfter, c.ValidBefore = now+60, now+120; return ca },
		"too long":           func(c *ssh.Certificate) ssh.Signer { c.ValidBefore = c.ValidAfter + 3601; return ca },
		"never expires":      func(c *ssh.Certificate) ssh.Signer { c.ValidBefore = ssh.CertTimeInfinity; return ca },
		"wraps around":       func(c *ssh.Certificate) ssh.Signer { c.ValidAfter, c.ValidBefore = now, now-1; return ca },
	}
	for _, n := range []string{"", "0", "-7", "+7", "07", " 7", "7 ", "7.0", "x", "9223372036854775808"} {
		bad["number "+n] = func(c *ssh.Certificate) ssh.Signer { c.CriticalOptions[epochOption] = n; return ca }
	}
	for name, change := range bad {
		c := base()
		if err := c.SignCert(rand.Reader, change(c)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := checkHandlerCert(ca.PublicKey(), c); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}

	c := base()
	c.CriticalOptions[epochOption] = "8" // changed after signing
	if _, _, err := checkHandlerCert(ca.PublicKey(), c); err == nil {
		t.Error("accepted: altered after signing")
	}
	if _, _, err := checkHandlerCert(ca.PublicKey(), key.PublicKey()); err == nil {
		t.Error("accepted: a plain key")
	}
	if _, _, err := checkHandlerCert(ca.PublicKey(), ca.PublicKey()); err == nil {
		t.Error("accepted: the signer's own key")
	}
}

// C7: no usable certificate is ever made for an inactive job.
func TestIssueHandlerRefuses(t *testing.T) {
	ca, key := newCA(t), newKey(t).PublicKey()
	cert, err := IssueHandler(ca, key, Update{JobID: "a", Epoch: 1, Active: true}, MaxCertLife)
	if err != nil {
		t.Fatalf("control: %v", err)
	}
	for name, try := range map[string]func() error{
		"inactive": func() error { _, err := IssueHandler(ca, key, Update{JobID: "a", Epoch: 1}, time.Hour); return err },
		"no number": func() error {
			_, err := IssueHandler(ca, key, Update{JobID: "a", Active: true}, time.Hour)
			return err
		},
		"bad job": func() error {
			_, err := IssueHandler(ca, key, Update{JobID: "a.b", Epoch: 1, Active: true}, time.Hour)
			return err
		},
		"too long": func() error {
			_, err := IssueHandler(ca, key, Update{JobID: "a", Epoch: 1, Active: true}, time.Hour+time.Second)
			return err
		},
		"a certificate as key": func() error {
			_, err := IssueHandler(ca, cert, Update{JobID: "a", Epoch: 1, Active: true}, time.Hour)
			return err
		},
	} {
		if try() == nil {
			t.Errorf("signed: %s", name)
		}
	}
}

func TestValidJobID(t *testing.T) {
	for id, want := range map[string]bool{
		"7f3k2": true, "0b9c1a52-7c1e-4d0f-9a51-2f6f0c8f7b11": true,
		"": false, "0B9C1A52-7c1e-4d0f-9a51-2f6f0c8f7b11": false, "a.": false, "-a": false, "a-": false,
		"a b": false, "a/b": false, "a\n": false, "\u0430": false, "a123456789012345678901234567890123456789012": false,
	} {
		if ValidJobID(id) != want {
			t.Errorf("ValidJobID(%q) is %v", id, !want)
		}
	}
}
