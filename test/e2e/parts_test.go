package e2e

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/fuzzylogit/agents-list/internal/driver"
	"github.com/fuzzylogit/agents-list/internal/driver/fake"
	"github.com/fuzzylogit/agents-list/internal/jobs"
)

// This file holds small stand-ins for the parts that later build steps add.

const tick = 20 * time.Millisecond

// every calls f until the test ends. An error fails the test.
func every(ctx context.Context, t *testing.T, wg *sync.WaitGroup, name string, f func(context.Context) error) {
	wg.Go(func() {
		for ctx.Err() == nil {
			if err := f(ctx); err != nil && ctx.Err() == nil {
				t.Errorf("%s: %v", name, err)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(tick):
			}
		}
	})
}

// host stands in for hostd: it moves each sandbox towards its desired state.
type host struct {
	id     uuid.UUID
	store  *jobs.Store
	driver *fake.Driver
}

func (h *host) step(ctx context.Context) error {
	if _, err := h.store.TakeNext(ctx, h.id); err != nil {
		return err
	}
	sandboxes, err := h.store.HostSandboxes(ctx, h.id)
	if err != nil {
		return err
	}
	for _, sb := range sandboxes {
		if err := h.reconcile(ctx, sb); err != nil {
			return err
		}
	}
	return nil
}

func (h *host) reconcile(ctx context.Context, sb jobs.Sandbox) error {
	ref := driver.Ref(sb.DriverRef)
	switch {
	case sb.Desired == jobs.WantDestroyed && sb.Observed == jobs.Destroying:
		if err := h.driver.Destroy(ctx, ref); err != nil {
			return err
		}
		return h.report(ctx, sb, jobs.Destroyed, "")
	case sb.Desired == jobs.WantDestroyed:
		return h.report(ctx, sb, jobs.Destroying, "")
	case sb.Observed == jobs.Requested:
		return h.report(ctx, sb, jobs.Creating, "")
	case sb.Observed == jobs.Creating:
		ref, err := h.driver.Create(ctx, driver.Spec{
			ID: sb.ID, Attempt: sb.Attempt, ImageDigest: sb.ImageDigest, Egress: sb.EgressPolicy,
		})
		if err != nil {
			return h.send(ctx, sb, jobs.ReportCreateFailed{Sandbox: sb.ID, Generation: sb.HostGeneration, Attempt: sb.Attempt})
		}
		return h.report(ctx, sb, jobs.AwaitingInputs, ref)
	case sb.Observed == jobs.AwaitingInputs:
		return h.report(ctx, sb, jobs.Ready, ref)
	case sb.Desired == jobs.WantFrozen && sb.Observed == jobs.Ready:
		if err := h.driver.Freeze(ctx, ref); err != nil {
			return err
		}
		return h.report(ctx, sb, jobs.Frozen, ref)
	case sb.Desired == jobs.WantReady && sb.Observed == jobs.Frozen:
		if err := h.driver.Resume(ctx, ref); err != nil {
			return err
		}
		return h.report(ctx, sb, jobs.Ready, ref)
	case sb.Desired == jobs.WantFrozen && sb.Observed == jobs.Frozen:
		// Its last start may have been refused because the job moved on.
		return h.driver.Freeze(ctx, ref)
	}
	return nil
}

func (h *host) report(ctx context.Context, sb jobs.Sandbox, o jobs.Observed, ref driver.Ref) error {
	return h.send(ctx, sb, jobs.ReportSandbox{
		Sandbox: sb.ID, Generation: sb.HostGeneration, Observed: o, DriverRef: string(ref),
		Inputs: &jobs.Manifest{FileCount: 3, SizeBytes: 1200, RootHash: "inputs"},
	})
}

func (h *host) send(ctx context.Context, sb jobs.Sandbox, cmd jobs.Command) error {
	_, err := h.store.Transition(ctx, sb.JobID, jobs.AnyVersion, jobs.Actor{Role: jobs.RoleHost, ID: h.id}, cmd)
	if errors.Is(err, jobs.ErrNotAllowed) {
		return nil // the job moved on; the next step sees the new wish
	}
	return err
}

// connector stands in for the handler's program. It learns about jobs only from
// the feed, and it finishes them with nobody involved.
type connector struct {
	handler  uuid.UUID
	store    *jobs.Store
	accepts  bool
	position int64
}

func (c *connector) step(ctx context.Context) error {
	events, err := c.store.ReadFeed(ctx, c.handler, c.position, 10, time.Second)
	if err != nil {
		return err
	}
	for _, e := range events {
		switch e.Type {
		case "job.offered":
			err = c.send(ctx, e.JobID, jobs.AnswerOffer{Accept: c.accepts})
		case "job.ready":
			for _, cmd := range []jobs.Command{jobs.ClaimJob{Worker: "w1"}, jobs.Heartbeat{Worker: "w1"}, jobs.Submit{Worker: "w1"}} {
				if err = c.send(ctx, e.JobID, cmd); err != nil {
					break
				}
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", e.Type, err)
		}
		c.position = e.Seq // only now, so a crash would repeat the event
	}
	return nil
}

func (c *connector) send(ctx context.Context, job uuid.UUID, cmd jobs.Command) error {
	_, err := c.store.Transition(ctx, job, jobs.AnyVersion, jobs.Actor{Role: jobs.RoleHandler, ID: c.handler}, cmd)
	return err
}

// outside stands in for the gateway, the exporter, the checks and settlement. It
// refuses to export while the handler could still be connected.
type outside struct {
	driver *fake.Driver

	mu      sync.Mutex
	open    map[uuid.UUID]bool
	settled map[uuid.UUID]jobs.Outcome
	fail    int // how many more cut-offs go unconfirmed
}

func (o *outside) Authorize(context.Context, uuid.UUID, uuid.UUID) (string, error) {
	return "always approved", nil
}

func (o *outside) failCloses(n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fail = n
}

func (o *outside) Update(_ context.Context, job uuid.UUID, _ int64, open bool) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !open && o.fail > 0 {
		o.fail--
		return false, errors.New("no confirmation")
	}
	o.open[job] = open
	return false, nil
}

func (o *outside) Export(ctx context.Context, sb jobs.Sandbox, round int) (jobs.Manifest, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.open[sb.JobID] {
		return jobs.Manifest{}, errors.New("export started while access was open")
	}
	all, err := o.driver.List(ctx)
	if err != nil {
		return jobs.Manifest{}, err
	}
	for _, have := range all {
		if have.ID == sb.ID && have.Frozen {
			return jobs.Manifest{FileCount: 1, SizeBytes: 80, RootHash: fmt.Sprint("artifact-", round)}, nil
		}
	}
	return jobs.Manifest{}, errors.New("no stopped sandbox to export from")
}

func (o *outside) Check(context.Context, uuid.UUID, int, jobs.Manifest) (bool, error) {
	return true, nil
}

func (o *outside) Closed(_ context.Context, job uuid.UUID, outcome jobs.Outcome, _ jobs.Party) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.settled[job] = outcome
	return nil
}
