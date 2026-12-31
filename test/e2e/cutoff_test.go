package e2e

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/fuzzylogit/agents-list/internal/access"
	"github.com/fuzzylogit/agents-list/internal/driver"
	"github.com/fuzzylogit/agents-list/internal/jobs"
)

// cutoff joins the real Controller and access tables to the job flow. Only the
// endpoint and the machine are stand-ins. The endpoint is frozen: it never confirms.
type cutoff struct {
	sys     *system
	control jobs.AccessControl
	gateway *access.Table

	mu     sync.Mutex
	alarms []string
	stops  int
}

type frozen struct{}

func (frozen) Confirm(ctx context.Context, _ string, _ int64) error {
	<-ctx.Done()
	return ctx.Err()
}

// Stop is the control plane's own way to stop a machine, past the host.
func (c *cutoff) Stop(ctx context.Context, job string) error {
	snap, err := c.sys.store.Get(ctx, c.sys.seed.User, uuid.MustParse(job))
	if err != nil {
		return err
	}
	if snap.Sandbox == nil {
		return errors.New("no sandbox")
	}
	c.mu.Lock()
	c.stops++
	c.mu.Unlock()
	return c.sys.driver.Freeze(ctx, driver.Ref(snap.Sandbox.DriverRef))
}

func (c *cutoff) Update(ctx context.Context, job uuid.UUID, epoch int64, open bool) (bool, error) {
	stopped, err := c.control.Update(ctx, job, epoch, open)
	if err == nil {
		_, err = c.sys.outside.Update(ctx, job, epoch, open) // it checks the order of export and cut-off
	}
	return stopped, err
}

// The endpoint freezes. The gateway still ends the handler's session, the
// machine is stopped after 4 seconds, and the job flow hears that it was.
func TestFrozenEndpointStopsTheMachine(t *testing.T) {
	t.Parallel()
	c := &cutoff{}
	s := startWith(t, nil, func(s *system) jobs.AccessControl {
		source := jobs.AccessSource{Store: s.store}
		c.sys, c.gateway = s, access.NewTable(access.TableOptions{})
		proxy := access.NewTable(access.TableOptions{})
		go c.gateway.Run(s.t.Context(), source)
		go proxy.Run(s.t.Context(), source)
		c.control = jobs.NewAccessControl(&access.Controller{
			Parts: func(string) access.Parts {
				return access.Parts{Gateways: []access.Part{c.gateway}, Endpoint: frozen{}, Proxies: []access.Part{proxy}}
			},
			Machine: c,
			Current: source.Current,
			Alarm: func(_ string, _ int64, missing string) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.alarms = append(c.alarms, missing)
			},
		})
		return c
	})
	job := s.hire()
	s.wait(job, "inputs to confirm", func(s jobs.Snapshot) bool { return s.Inputs != nil })
	s.user(job, jobs.ConfirmInputs{RootHash: "inputs"})
	s.wait(job, "a submission", reviewable(1))

	var stopped bool
	var took time.Duration
	err := s.pool.QueryRow(t.Context(), `
		SELECT (cut.data->>'machine_stopped')::bool, cut.at - sub.at
		FROM job_events cut JOIN job_events sub ON sub.job_id = cut.job_id AND sub.type = 'submitted'
		WHERE cut.job_id = $1 AND cut.type = 'access_cut' AND cut.seq > sub.seq`, job).Scan(&stopped, &took)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !stopped || took < access.StopAfter || took > 10*time.Second {
		t.Errorf("the job heard machineStopped %v, %v after the submission", stopped, took)
	}
	if c.stops == 0 || len(c.alarms) != 1 || c.alarms[0] != "endpoint" {
		t.Errorf("%d stop orders, alarms %q", c.stops, c.alarms)
	}
	if _, open := c.gateway.Current(job.String()); open {
		t.Error("the gateway still has the job open")
	}
}
