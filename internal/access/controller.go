package access

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Parts lists what must confirm for one job. Every gateway and every proxy
// counts, because the handler may be using any of them.
type Parts struct {
	Gateways []Part
	Endpoint Part
	Proxies  []Part
	// MustStop is for a job whose handler can use Docker or become root. Such a
	// handler can fake the endpoint's "programs stopped" from inside, so only a
	// stopped machine counts, and it is ordered at once.
	MustStop bool
}

// Machine is the control plane's own way to stop a job's machine. It can stop
// and nothing else. It must not go through the program that runs the endpoint,
// which may be the part that is stalled. Stop returns nil only once the machine
// is confirmed stopped, and can be called again safely.
type Machine interface {
	Stop(ctx context.Context, jobID string) error
}

// Controller collects the confirmations for the control plane. It is the
// AccessControl of internal/jobs, through jobs.NewAccessControl. Use one for the
// whole process, because it remembers which machines it has stopped.
type Controller struct {
	Parts   func(jobID string) Parts
	Machine Machine
	// Current reads the job's committed state. It keeps a late repeat of an old
	// request from stopping a machine that has been opened again.
	Current func(ctx context.Context, jobID string) (Update, error)
	// Alarm must reach a person. It is raised when a confirmation is missing,
	// after the stop is ordered, and again each time Update is called and one is
	// still missing after StopAfter. It is also raised, as "machine stop", when an
	// ordered stop is still not confirmed after StopOverdue. It must not block,
	// and can be called from two goroutines at once.
	Alarm func(jobID string, epoch int64, missing string)

	mu sync.Mutex
	// ordered holds the access number at which each job's machine was last told
	// to stop, and when, so that a later call for that number knows it must wait for the
	// stop and report it. It is lost if the control plane restarts.
	ordered map[string]order

	after time.Duration // tests only; zero means StopAfter
}

type order struct {
	epoch   int64
	at      time.Time
	stopped bool // confirmed, and no later call has failed to confirm it again
}

// ErrSuperseded means the job has moved on to a higher access number.
var ErrSuperseded = errors.New("a newer access number is current")

// Update tells the parts about a change. With open=false it returns nil only
// when access has ended by the rules in policy.go. If ctx ends first, call it
// again. machineStopped is true if this call, or an earlier one for the same
// number, ordered the machine to stop. Once a stop is ordered, Update waits for
// it even if every part confirms after all, because the order can't be taken
// back. With open=true there is nothing to wait for: the parts follow the
// Source, and the endpoint lets nobody in until earlier programs are gone.
func (c *Controller) Update(ctx context.Context, jobID string, epoch int64, open bool) (machineStopped bool, err error) {
	if !ValidJobID(jobID) || epoch < 1 {
		return false, errors.New("bad job ID or access number")
	}
	if open {
		return false, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu    sync.Mutex
		state confirmed
	)
	changed := make(chan struct{}, 1)
	set := func(f func(*confirmed)) {
		mu.Lock()
		f(&state)
		mu.Unlock()
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	get := func() confirmed {
		mu.Lock()
		defer mu.Unlock()
		return state
	}

	parts := c.Parts(jobID)
	go func() {
		if askAll(ctx, parts.Gateways, jobID, epoch) {
			set(func(s *confirmed) { s.gateways = true })
		}
	}()
	go func() {
		if askAll(ctx, []Part{parts.Endpoint}, jobID, epoch) {
			set(func(s *confirmed) { s.endpoint = true })
		}
	}()
	go func() {
		if askAll(ctx, parts.Proxies, jobID, epoch) {
			set(func(s *confirmed) { s.proxies = true })
		}
	}()

	after := c.after
	if after == 0 {
		after = StopAfter
	}
	late := time.NewTimer(after)
	defer late.Stop()
	fail := make(chan error, 1)
	stop := func() {
		if get().ordered {
			return
		}
		set(func(s *confirmed) { s.ordered = true })
		go func() {
			if err := c.stop(ctx, jobID, epoch); err != nil {
				fail <- err
				return
			}
			set(func(s *confirmed) { s.stopped = true })
		}()
	}
	if parts.MustStop || c.wasOrdered(jobID, epoch) {
		stop()
	}
	for {
		if s := get(); s.ended() {
			return s.stopped, nil
		}
		select {
		case <-ctx.Done():
			return false, fmt.Errorf("not confirmed (missing: %s): %w", missing(get()), ctx.Err())
		case err := <-fail:
			return false, err
		case <-changed:
		case <-late.C:
			if s := get(); !s.everyone() {
				stop() // first, so that a slow alarm can't delay it
				if c.Alarm != nil {
					c.Alarm(jobID, epoch, missing(s))
				}
			}
		}
	}
}

func (c *Controller) wasOrdered(jobID string, epoch int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ordered[jobID].epoch == epoch
}

// stop keeps ordering the stop until it is confirmed.
func (c *Controller) stop(ctx context.Context, jobID string, epoch int64) error {
	if c.Current != nil {
		cctx, cancel := context.WithTimeout(ctx, time.Second)
		u, err := c.Current(cctx, jobID)
		cancel()
		// If the state can't be read, stop anyway: that is the safe mistake.
		if err == nil && u.Epoch > epoch {
			return ErrSuperseded
		}
	}
	c.mu.Lock()
	if c.ordered == nil {
		c.ordered = map[string]order{}
	}
	if c.ordered[jobID].epoch < epoch {
		c.ordered[jobID] = order{epoch: epoch, at: time.Now()}
	}
	o := c.ordered[jobID]
	c.mu.Unlock()
	var overdue *time.Timer
	watch := func(since time.Time) {
		if c.Alarm != nil {
			overdue = time.AfterFunc(StopOverdue-elapsed(since), func() { c.Alarm(jobID, epoch, "machine stop") })
		}
	}
	defer func() {
		if overdue != nil {
			overdue.Stop()
		}
	}()
	if !o.stopped {
		watch(o.at)
	}
	for {
		err := c.Machine.Stop(ctx, jobID)
		if err == nil {
			c.mu.Lock()
			if o := c.ordered[jobID]; o.epoch == epoch {
				o.stopped = true
				c.ordered[jobID] = o
			}
			c.mu.Unlock()
			return nil
		}
		// The machine was confirmed stopped before, and now it isn't. The job waits
		// for this, so someone must hear if it lasts. The two minutes start now.
		if o.stopped {
			o.stopped, o.at = false, time.Now()
			c.mu.Lock()
			if c.ordered[jobID].epoch == epoch {
				c.ordered[jobID] = o
			}
			c.mu.Unlock()
			watch(o.at)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("machine stop not confirmed: %w", errors.Join(err, ctx.Err()))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func missing(s confirmed) string {
	out := ""
	for _, p := range []struct {
		ok   bool
		name string
	}{{s.gateways, "gateway"}, {s.endpoint, "endpoint"}, {s.proxies, "proxy"}} {
		if !p.ok {
			if out != "" {
				out += ", "
			}
			out += p.name
		}
	}
	return out
}

// askAll asks every part until each has confirmed. An empty list never
// confirms, so a job whose parts are unknown can't pass as closed.
func askAll(ctx context.Context, parts []Part, jobID string, epoch int64) bool {
	if len(parts) == 0 {
		return false
	}
	var wg sync.WaitGroup
	for _, p := range parts {
		if p == nil {
			return false
		}
		wg.Go(func() {
			for ctx.Err() == nil {
				actx, cancel := context.WithTimeout(ctx, time.Second)
				err := p.Confirm(actx, jobID, epoch)
				cancel()
				if err == nil {
					return
				}
				select {
				case <-ctx.Done():
				case <-time.After(50 * time.Millisecond):
				}
			}
		})
	}
	wg.Wait()
	return ctx.Err() == nil
}
