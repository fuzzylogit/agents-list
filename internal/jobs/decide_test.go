package jobs

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"
)

// sim runs the rules with no database. Tasks wait in a list and, like the real
// queue, may run late or twice.
type sim struct {
	now   time.Time
	s     Snapshot
	cast  cast
	id    func() uuid.UUID
	tasks []task
	log   []Command // every command that changed something
}

func newSim() *sim {
	id := ids()
	c := cast{id(), id(), id(), id(), id(), []uuid.UUID{id(), id(), id()}, []uuid.UUID{id(), id(), id()}}
	return &sim{
		now:  time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		cast: c,
		id:   id,
		s:    Snapshot{Job: Job{ID: id(), UserAccountID: c.user, Location: "platform", State: Draft, Round: 1}},
	}
}

func (m *sim) do(t rapid.TB, a Actor, cmd Command) error {
	d, err := decide(m.s, a, cmd, env{now: m.now, policy: testPolicy, newID: m.id,
		host: &Host{ID: a.ID, Location: m.s.Job.Location}, listings: m.cast.catalog()})
	if err != nil {
		return err
	}
	if !d.changed {
		if len(d.tasks)+len(d.feed) > 0 {
			t.Fatalf("%T changed nothing but queued work", cmd)
		}
		m.s.Claim = d.Claim
		return nil
	}
	if err := checkStep(m.s, d.Snapshot); err != nil {
		t.Fatalf("%T by %s in %s: %v", cmd, a.Role, m.s.Job.State, err)
	}
	m.s = d.Snapshot
	m.log = append(m.log, cmd)
	m.tasks = append(m.tasks, d.tasks...)
	return nil
}

// command stands in for the work a task does, and returns what it reports back.
func (m *sim) command(tk task, good bool) Command {
	switch a := tk.args.(type) {
	case UpdateAccess:
		if a.Epoch == m.s.Job.AccessEpoch && !m.s.Job.AccessOpen {
			return accessCut{a.Epoch, !good}
		}
	case ExportArtifact:
		if m.s.Sandbox.Observed == Destroyed {
			return nil // the real exporter would fail and try again
		}
		if !good {
			return exportRejected{a.Round}
		}
		return exported{a.Round, Manifest{1, 1, "out"}}
	case RunChecks:
		return checked{a.Round, good}
	case FireClock:
		return clockFired{a.Clock, a.Due}
	case EndRetention:
		return retentionEnded{a.Until}
	case Settle:
		return settled{}
	}
	return nil
}

// run does the i-th waiting task, twice.
func (m *sim) run(t *rapid.T, i int, good bool) {
	tk := m.tasks[i]
	m.tasks = slices.Delete(slices.Clone(m.tasks), i, i+1)
	for i := range 2 {
		before := len(m.log)
		cmd := m.command(tk, good)
		if cmd == nil {
			continue
		}
		if err := m.do(t, System, cmd); errors.Is(err, ErrNotYet) {
			m.tasks = append(m.tasks, tk)
			return
		} else if err != nil {
			t.Fatalf("task %+v: %v", tk.args, err)
		}
		if i > 0 && len(m.log) > before {
			t.Fatalf("task %+v did something new the second time", tk.args)
		}
	}
}

func (m *sim) due() []int {
	var ready []int
	for i, tk := range m.tasks {
		if !tk.at.After(m.now) {
			ready = append(ready, i)
		}
	}
	return ready
}

func TestNoSequenceReachesAnIllegalState(t *testing.T) {
	var mu sync.Mutex
	reached := map[string]int{}

	t.Run("shards", func(t *testing.T) {
		for range 40 {
			t.Run("", func(t *testing.T) {
				t.Parallel()
				rapid.Check(t, func(t *rapid.T) {
					m := newSim()
					seen := map[string]bool{}
					for range rapid.SampledFrom([]int{150, 100, 60, 20}).Draw(t, "steps") {
						m.now = m.now.Add(drawPause(t))
						if ready := m.due(); len(ready) > 0 && chance(t, 40) {
							m.run(t, rapid.SampledFrom(ready).Draw(t, "task"), chance(t, 75))
						} else {
							actor, cmd := draw(t, m.s, m.cast)
							_ = m.do(t, actor, cmd) // refusals are expected
						}
						seen[string(m.s.Job.State)] = true
						if m.s.Job.Outcome != nil {
							seen[string(*m.s.Job.Outcome)] = true
						}
					}
					finish(t, m)
					mu.Lock()
					defer mu.Unlock()
					for k := range seen {
						reached[k]++
					}
				})
			})
		}
	})

	// A run that never got anywhere would prove nothing.
	t.Logf("runs that reached each state and outcome: %v", reached)
	for _, want := range []string{"draft", "offered", "funded", "provisioning", "active", "submitted",
		"disputed", "closed", "accepted", "cancelled", "expired", "failed", "split"} {
		if reached[want] == 0 {
			t.Errorf("no run reached %q", want)
		}
	}
}

// finish checks that a job whose people have all gone away still ends, and that
// its sandbox is deleted, with nothing but tasks, timers and the host.
func finish(t *rapid.T, m *sim) {
	admin := Actor{RoleAdmin, m.cast.admin}
	if m.s.Job.OnHold {
		if err := m.do(t, admin, SetHold{false}); err != nil {
			t.Fatalf("releasing the hold: %v", err)
		}
	}
	switch m.s.Job.State {
	case Draft:
		return // costs nothing, so it may wait forever
	case Disputed:
		if err := m.do(t, admin, Resolve{OutcomeSplit, NoParty}); err != nil {
			t.Fatal(err)
		}
	}
	for range 200 {
		sb := m.s.Sandbox
		if sb != nil && sb.HostID != nil && sb.Observed != Destroyed {
			_ = m.do(t, Actor{RoleHost, *sb.HostID}, ReportSandbox{
				Sandbox: sb.ID, Generation: 1, Observed: nextObserved(*sb), Inputs: &Manifest{1, 1, "in"},
			})
		}
		if ready := m.due(); len(ready) > 0 {
			m.run(t, ready[0], true)
			continue
		}
		if len(m.tasks) == 0 {
			if sb == nil || sb.Observed == Destroyed {
				break
			}
			continue // the host has another step to report
		}
		m.now = slices.MinFunc(m.tasks, func(a, b task) int { return a.at.Compare(b.at) }).at
	}
	j := m.s.Job
	if j.State != Closed || j.SettledAt == nil {
		t.Fatalf("the job is stuck in %s, settled at %v", j.State, j.SettledAt)
	}
	if m.s.Sandbox != nil && m.s.Sandbox.Observed != Destroyed {
		t.Fatalf("the sandbox is still %s", m.s.Sandbox.Observed)
	}
}
