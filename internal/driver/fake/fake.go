// Package fake is a driver that keeps its sandboxes in memory. It isolates
// nothing and is for tests only.
package fake

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"golang.org/x/crypto/ssh"

	"github.com/fuzzylogit/agents-list/internal/driver"
)

// Driver is an in-memory driver.Driver.
type Driver struct {
	// FailCreates makes the next calls to Create fail.
	FailCreates int

	mu   sync.Mutex
	have map[driver.Ref]driver.Observed
}

var _ driver.Driver = (*Driver)(nil)

var errGone = errors.New("no such sandbox")

// Create adds a sandbox, or returns the one that this ID and attempt made.
func (d *Driver) Create(_ context.Context, s driver.Spec) (driver.Ref, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.FailCreates > 0 {
		d.FailCreates--
		return "", errors.New("no capacity")
	}
	ref := driver.Ref(fmt.Sprintf("fake-%s-%d", s.ID, s.Attempt))
	if _, ok := d.have[ref]; !ok {
		if d.have == nil {
			d.have = map[driver.Ref]driver.Observed{}
		}
		d.have[ref] = driver.Observed{ID: s.ID, Ref: ref}
	}
	return ref, nil
}

// Dial always fails, because there is no machine to reach.
func (d *Driver) Dial(context.Context, driver.Ref) (*ssh.Client, error) {
	return nil, errors.ErrUnsupported
}

// OpenStopped always fails too, but says so differently for a running sandbox.
func (d *Driver) OpenStopped(_ context.Context, ref driver.Ref) (*ssh.Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if o, ok := d.have[ref]; !ok {
		return nil, errGone
	} else if !o.Frozen {
		return nil, errors.New("the sandbox is running")
	}
	return nil, errors.ErrUnsupported
}

// SetEgress checks that the sandbox exists.
func (d *Driver) SetEgress(_ context.Context, ref driver.Ref, _ driver.EgressPolicy) error {
	return d.update(ref, func(*driver.Observed) {})
}

// Freeze marks the sandbox as stopped.
func (d *Driver) Freeze(_ context.Context, ref driver.Ref) error {
	return d.update(ref, func(o *driver.Observed) { o.Frozen = true })
}

// Resume marks the sandbox as running.
func (d *Driver) Resume(_ context.Context, ref driver.Ref) error {
	return d.update(ref, func(o *driver.Observed) { o.Frozen = false })
}

func (d *Driver) update(ref driver.Ref, f func(*driver.Observed)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	o, ok := d.have[ref]
	if !ok {
		return errGone
	}
	f(&o)
	d.have[ref] = o
	return nil
}

// Destroy removes the sandbox.
func (d *Driver) Destroy(_ context.Context, ref driver.Ref) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.have, ref)
	return nil
}

// List returns every sandbox that has not been destroyed.
func (d *Driver) List(context.Context) ([]driver.Observed, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var all []driver.Observed
	for _, o := range d.have {
		all = append(all, o)
	}
	return all, nil
}
