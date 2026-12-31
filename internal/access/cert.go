package access

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// MaxCertLife is the longest a handler's certificate may last.
	MaxCertLife = time.Hour
	// VMCertLife is how long the endpoint's own certificate for a VM lasts.
	VMCertLife = 5 * time.Minute

	// The access number travels as a critical option, so any SSH server that
	// doesn't understand it must refuse the certificate.
	epochOption = "access-epoch@agents-list"

	endpointPrefix = "j-"
	endpointUser   = "job"
	endpointPort   = 22

	permJob   = "job"
	permEpoch = "epoch"
)

// EndpointName is the name a handler uses for a job's endpoint.
func EndpointName(jobID string) string { return endpointPrefix + jobID }

// ValidJobID accepts a UUID or a short name, in one spelling only, so no two
// strings mean one job.
func ValidJobID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	if id[0] == '-' || id[len(id)-1] == '-' {
		return false
	}
	for _, c := range []byte(id) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// IssueHandler signs a handler's key for one job. It takes the state and the
// number as one value, so they can't come from two different moments.
func IssueHandler(ca ssh.Signer, key ssh.PublicKey, u Update, life time.Duration) (*ssh.Certificate, error) {
	switch {
	case !u.Active:
		return nil, errors.New("job is not active")
	case !ValidJobID(u.JobID) || u.Epoch < 1:
		return nil, errors.New("bad job ID or access number")
	case life <= 0 || life > MaxCertLife:
		return nil, errors.New("certificate life must be at most one hour")
	}
	name := EndpointName(u.JobID)
	return sign(ca, key, ssh.UserCert, name, []string{name}, life, ssh.Permissions{
		CriticalOptions: map[string]string{epochOption: strconv.FormatInt(u.Epoch, 10)},
	})
}

// IssueHost signs a host key for a gateway or an endpoint.
func IssueHost(ca ssh.Signer, key ssh.PublicKey, name string, life time.Duration) (*ssh.Certificate, error) {
	return sign(ca, key, ssh.HostCert, name, []string{name}, life, ssh.Permissions{})
}

// IssueVM signs the endpoint's key for one account on a VM.
func IssueVM(ca ssh.Signer, key ssh.PublicKey, account string) (*ssh.Certificate, error) {
	return sign(ca, key, ssh.UserCert, "endpoint", []string{account}, VMCertLife, ssh.Permissions{
		Extensions: map[string]string{"permit-pty": ""},
	})
}

func sign(ca ssh.Signer, key ssh.PublicKey, typ uint32, id string, principals []string, life time.Duration, p ssh.Permissions) (*ssh.Certificate, error) {
	if _, isCert := key.(*ssh.Certificate); isCert {
		return nil, errors.New("cannot sign a certificate")
	}
	from := time.Now().Add(-min(time.Minute, life/4)) // allow for clocks that differ
	c := &ssh.Certificate{
		Key: key, CertType: typ, KeyId: id, ValidPrincipals: principals, Permissions: p,
		ValidAfter: uint64(from.Unix()), ValidBefore: uint64(from.Add(life).Unix()), // #nosec G115 -- the clock is past 1970
	}
	if err := c.SignCert(rand.Reader, ca); err != nil {
		return nil, err
	}
	return c, nil
}

// checkHandlerCert is the whole test a handler's certificate must pass, apart
// from comparing the access number, which Table does.
func checkHandlerCert(ca, key ssh.PublicKey) (jobID string, epoch int64, err error) {
	c, ok := key.(*ssh.Certificate)
	if !ok {
		return "", 0, errors.New("a certificate is required")
	}
	if c.CertType != ssh.UserCert {
		return "", 0, errors.New("not a user certificate")
	}
	// CheckCert verifies the signature, but not who made it.
	if !bytes.Equal(c.SignatureKey.Marshal(), ca.Marshal()) {
		return "", 0, errors.New("unknown signer")
	}
	if len(c.ValidPrincipals) != 1 {
		return "", 0, errors.New("certificate must name one endpoint")
	}
	name := c.ValidPrincipals[0]
	jobID, ok = strings.CutPrefix(name, endpointPrefix)
	if !ok || !ValidJobID(jobID) {
		return "", 0, errors.New("bad endpoint name")
	}
	if c.ValidBefore <= c.ValidAfter || c.ValidBefore-c.ValidAfter > uint64(MaxCertLife/time.Second) {
		return "", 0, errors.New("certificate lasts too long")
	}
	chk := ssh.CertChecker{SupportedCriticalOptions: []string{epochOption}}
	if err := chk.CheckCert(name, c); err != nil {
		return "", 0, err
	}
	s, ok := c.CriticalOptions[epochOption]
	epoch, perr := strconv.ParseInt(s, 10, 64)
	if !ok || perr != nil || epoch < 1 || strconv.FormatInt(epoch, 10) != s {
		return "", 0, errors.New("missing or malformed access number")
	}
	return jobID, epoch, nil
}

// handlerAuth builds the login check shared by the gateway and the endpoint.
// allowed sees the login name, the job and the access number.
func handlerAuth(ca ssh.PublicKey, allowed func(user, jobID string, epoch int64) error) func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
	return func(m ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		jobID, epoch, err := checkHandlerCert(ca, key)
		if err != nil {
			return nil, err
		}
		if err := allowed(m.User(), jobID, epoch); err != nil {
			return nil, err
		}
		return &ssh.Permissions{Extensions: map[string]string{
			permJob: jobID, permEpoch: strconv.FormatInt(epoch, 10),
		}}, nil
	}
}

func grantOf(c *ssh.ServerConn) (jobID string, epoch int64, err error) {
	if c.Permissions == nil {
		return "", 0, ErrRefused
	}
	jobID = c.Permissions.Extensions[permJob]
	epoch, err = strconv.ParseInt(c.Permissions.Extensions[permEpoch], 10, 64)
	if err != nil || jobID == "" {
		return "", 0, fmt.Errorf("%w: incomplete grant", ErrRefused)
	}
	return jobID, epoch, nil
}
