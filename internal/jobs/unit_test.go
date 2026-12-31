package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Unit tests for single rules, with the exact result each one should give. They
// need no database.

func (m *sim) user() Actor    { return Actor{RoleUser, m.cast.user} }
func (m *sim) handler() Actor { return Actor{RoleHandler, m.cast.handlers[0]} }
func (m *sim) host() Actor    { return Actor{RoleHost, m.cast.host} }
func (m *sim) admin() Actor   { return Actor{RoleAdmin, m.cast.admin} }

// ok applies a command that must work.
func (m *sim) ok(t *testing.T, a Actor, cmd Command) {
	t.Helper()
	if err := m.do(t, a, cmd); err != nil {
		t.Fatalf("%T in %s: %v", cmd, m.s.Job.State, err)
	}
}

// refused applies a command that must fail in a certain way.
func (m *sim) refused(t *testing.T, a Actor, cmd Command, want error) {
	t.Helper()
	if err := m.do(t, a, cmd); !errors.Is(err, want) {
		t.Errorf("%T by %s in %s: got %v, want %v", cmd, a.Role, m.s.Job.State, err, want)
	}
}

func (m *sim) report(t *testing.T, o Observed) {
	t.Helper()
	m.ok(t, m.host(), ReportSandbox{m.s.Sandbox.ID, 1, o, "ref", &Manifest{1, 1, "in"}})
}

// jobIn returns a job that has reached a state by the usual path. Submitted
// means submitted, exported and checked, so the user may answer.
func jobIn(t *testing.T, want State) *sim {
	t.Helper()
	m := newSim()
	steps := []struct {
		reaches State
		do      func()
	}{
		{Offered, func() { m.ok(t, m.user(), m.cast.offers(3)) }},
		{Funded, func() {
			m.ok(t, m.handler(), AnswerOffer{true})
			m.ok(t, m.user(), SelectOffer{m.s.Offers[0].ID, "ref"})
		}},
		{Provisioning, func() { m.ok(t, m.host(), TakeSandbox{m.s.Sandbox.ID}) }},
		{Active, func() {
			m.report(t, Creating)
			m.report(t, AwaitingInputs)
			m.report(t, Ready)
			m.ok(t, m.user(), ConfirmInputs{"in"})
		}},
		{Submitted, func() {
			m.submit(t)
			m.ok(t, System, checked{m.s.Job.Round, true})
		}},
		{Disputed, func() { m.ok(t, m.user(), Dispute{}) }},
	}
	for _, s := range steps {
		if m.s.Job.State == want {
			break
		}
		s.do()
		if m.s.Job.State != s.reaches {
			t.Fatalf("reached %s, want %s", m.s.Job.State, s.reaches)
		}
	}
	m.tasks = nil // each test looks only at what it caused
	return m
}

// submit claims, submits and exports, and leaves the checks to the caller.
func (m *sim) submit(t *testing.T) {
	t.Helper()
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.ok(t, m.handler(), Submit{"w1"})
	m.ok(t, System, accessCut{Epoch: m.s.Job.AccessEpoch})
	m.report(t, Frozen)
	m.ok(t, System, exported{m.s.Job.Round, Manifest{1, 1, "out"}})
}

// fire lets a clock run out.
func (m *sim) fire(t *testing.T, name string) {
	t.Helper()
	c := m.s.Job.Phase
	if name == clockWork {
		c = m.s.Job.Work
	}
	if c.Due == nil {
		t.Fatalf("the %s clock is not running in %s", name, m.s.Job.State)
	}
	m.now = *c.Due
	m.ok(t, System, clockFired{name, *c.Due})
}

func (m *sim) queued() []string {
	kinds := []string{}
	for _, tk := range m.tasks {
		kinds = append(kinds, tk.args.Kind())
	}
	return kinds
}

func TestHowJobsEnd(t *testing.T) {
	for name, c := range map[string]struct {
		from    State
		end     func(*testing.T, *sim)
		outcome Outcome
		fault   Party
	}{
		"user accepts":           {Submitted, func(t *testing.T, m *sim) { m.ok(t, m.user(), Accept{}) }, OutcomeAccepted, NoParty},
		"user never answers":     {Submitted, func(t *testing.T, m *sim) { m.fire(t, clockPhase) }, OutcomeAccepted, NoParty},
		"user cancels a draft":   {Draft, func(t *testing.T, m *sim) { m.ok(t, m.user(), Cancel{}) }, OutcomeCancelled, PartyUser},
		"user cancels the work":  {Active, func(t *testing.T, m *sim) { m.ok(t, m.user(), Cancel{}) }, OutcomeCancelled, PartyUser},
		"admin cancels":          {Active, func(t *testing.T, m *sim) { m.ok(t, m.admin(), Cancel{}) }, OutcomeCancelled, PartyPlatform},
		"handler gives up":       {Active, func(t *testing.T, m *sim) { m.ok(t, m.handler(), Abandon{}) }, OutcomeCancelled, PartyHandler},
		"nobody is chosen":       {Offered, func(t *testing.T, m *sim) { m.fire(t, clockPhase) }, OutcomeExpired, NoParty},
		"no host takes it":       {Funded, func(t *testing.T, m *sim) { m.fire(t, clockPhase) }, OutcomeFailed, PartyPlatform},
		"VM never comes up":      {Provisioning, func(t *testing.T, m *sim) { m.fire(t, clockPhase) }, OutcomeFailed, PartyPlatform},
		"handler never connects": {Active, func(t *testing.T, m *sim) { m.fire(t, clockPhase) }, OutcomeFailed, PartyHandler},
		"handler misses the deadline": {Active, func(t *testing.T, m *sim) {
			m.ok(t, m.handler(), ClaimJob{"w1"})
			m.fire(t, clockWork)
		}, OutcomeExpired, PartyHandler},
		"user never confirms the inputs": {Provisioning, func(t *testing.T, m *sim) {
			m.report(t, Creating)
			m.report(t, AwaitingInputs)
			m.report(t, Ready)
			m.fire(t, clockPhase)
		}, OutcomeExpired, PartyUser},
		"VM dies during the work": {Active, func(t *testing.T, m *sim) { m.report(t, Destroyed) }, OutcomeFailed, PartyPlatform},
		"export gets stuck": {Active, func(t *testing.T, m *sim) {
			m.ok(t, m.handler(), ClaimJob{"w1"})
			m.ok(t, m.handler(), Submit{"w1"})
			m.fire(t, clockPhase)
		}, OutcomeFailed, PartyPlatform},
		"admin splits a dispute": {Disputed, func(t *testing.T, m *sim) {
			m.ok(t, m.admin(), Resolve{OutcomeSplit, PartyHandler})
		}, OutcomeSplit, PartyHandler},
		"checks fail in every round": {Active, func(t *testing.T, m *sim) {
			for range testPolicy.MaxRounds {
				m.submit(t)
				m.ok(t, System, checked{m.s.Job.Round, false})
				if m.s.Job.State == Active {
					m.report(t, Ready)
				}
			}
		}, OutcomeFailed, PartyHandler},
	} {
		t.Run(name, func(t *testing.T) {
			m := jobIn(t, c.from)
			c.end(t, m)
			j := m.s.Job
			if j.State != Closed || *j.Outcome != c.outcome {
				t.Fatalf("job is %s with outcome %v, want closed and %s", j.State, j.Outcome, c.outcome)
			}
			fault := NoParty
			if j.Fault != nil {
				fault = *j.Fault
			}
			if fault != c.fault {
				t.Errorf("fault is %q, want %q", fault, c.fault)
			}
		})
	}
}

func TestSubmitQueuesOneOfEach(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.tasks = nil
	m.ok(t, m.handler(), Submit{"w1"})
	if got, want := m.queued(), []string{"update_access", "fire_clock"}; !reflect.DeepEqual(got, want) {
		t.Errorf("submit queued %v, want %v", got, want)
	}
	m.tasks = nil
	m.ok(t, System, accessCut{Epoch: m.s.Job.AccessEpoch})
	if got := m.queued(); len(got) != 0 {
		t.Errorf("queued %v while the sandbox was still running", got)
	}
	m.report(t, Frozen)
	if got, want := m.queued(), []string{"export_artifact"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the stopped sandbox queued %v, want %v", got, want)
	}
}

func TestExportWaitsForTheCutOffToo(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.ok(t, m.handler(), Submit{"w1"})
	m.tasks = nil
	m.report(t, Frozen)
	if got := m.queued(); len(got) != 0 {
		t.Errorf("queued %v before the cut-off was confirmed", got)
	}
	m.ok(t, System, accessCut{Epoch: m.s.Job.AccessEpoch})
	if got, want := m.queued(), []string{"export_artifact"}; !reflect.DeepEqual(got, want) {
		t.Errorf("queued %v, want %v", got, want)
	}
}

// A late report must not restart what the export is about to read.
func TestStoppedSandboxStaysStopped(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.ok(t, m.handler(), Submit{"w1"})
	m.report(t, Frozen)
	started := ReportSandbox{Sandbox: m.s.Sandbox.ID, Generation: 1, Observed: Ready}
	m.refused(t, m.host(), started, ErrNotAllowed)
	m.ok(t, System, accessCut{Epoch: m.s.Job.AccessEpoch})
	m.refused(t, m.host(), started, ErrNotAllowed)
	m.ok(t, System, exported{1, Manifest{1, 1, "out"}})
	m.refused(t, m.host(), started, ErrNotAllowed)
}

// When a confirmation is missing, whoever cuts the access stops the machine. The
// job must know, even if the host that runs it has stalled.
func TestCutOffThatStoppedTheMachine(t *testing.T) {
	t.Run("after a submission", func(t *testing.T) {
		m := jobIn(t, Active)
		m.ok(t, m.handler(), ClaimJob{"w1"})
		m.ok(t, m.handler(), Submit{"w1"})
		m.tasks = nil
		m.ok(t, System, accessCut{m.s.Job.AccessEpoch, true})
		if got, want := m.queued(), []string{"export_artifact"}; !reflect.DeepEqual(got, want) {
			t.Errorf("queued %v, want %v", got, want)
		}
	})
	t.Run("when a worker takes over", func(t *testing.T) {
		m := jobIn(t, Active)
		m.ok(t, m.handler(), ClaimJob{"old"})
		m.now = m.now.Add(testPolicy.Claim.d())
		m.ok(t, m.handler(), ClaimJob{"new"})
		cut := accessCut{m.s.Job.AccessEpoch, true}
		m.ok(t, System, cut)
		if m.s.Job.AccessOpen || m.s.Sandbox.Observed != Frozen || m.s.Sandbox.Desired != WantReady {
			t.Errorf("want a stopped sandbox that is to start again, with access closed: %+v, %+v", m.s.Job, m.s.Sandbox)
		}
		m.report(t, Ready)
		m.ok(t, System, cut) // a repeat, now out of date
		if !m.s.Job.AccessOpen || m.s.Sandbox.Observed != Ready {
			t.Errorf("the new worker did not get access: %+v, %+v", m.s.Job, m.s.Sandbox)
		}
	})
}

func TestRevisionWaitsForARunningSandbox(t *testing.T) {
	m := jobIn(t, Submitted)
	m.ok(t, m.user(), Revise{})
	if m.s.Job.AccessOpen {
		t.Error("access opened to a stopped sandbox")
	}
	m.refused(t, m.handler(), ClaimJob{"w1"}, ErrNotAllowed)
	m.report(t, Ready)
	if !m.s.Job.AccessOpen {
		t.Error("access stayed closed")
	}
	m.ok(t, m.handler(), ClaimJob{"w1"})
}

func TestSubmitAfterTheDeadline(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.now = *m.s.Job.Work.Due // and the timer is late
	m.refused(t, m.handler(), Submit{"w1"}, ErrNotAllowed)
}

func TestHeartbeatKeepsTheLease(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.now = m.now.Add(testPolicy.Claim.d() - time.Second)
	m.ok(t, m.handler(), Heartbeat{"w1"})
	m.now = m.now.Add(testPolicy.Claim.d() - time.Second)
	m.refused(t, m.handler(), ClaimJob{"w2"}, ErrClaimed)
	m.refused(t, m.handler(), Heartbeat{"w2"}, ErrClaimed)
	m.now = m.now.Add(time.Second)
	m.ok(t, m.handler(), ClaimJob{"w2"})
}

// Every limit a running job uses must come from its own copy of the policy.
func TestNewPolicyLeavesRunningJobsAlone(t *testing.T) {
	m := jobIn(t, Offered)
	changed := Policy{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}
	step := func(a Actor, cmd Command) {
		t.Helper()
		d, err := decide(m.s, a, cmd, env{now: m.now, policy: changed, newID: m.id,
			host: &Host{ID: a.ID, Location: "platform"}, listings: m.cast.catalog()})
		if err != nil {
			t.Fatalf("%T: %v", cmd, err)
		}
		m.s = d.Snapshot
	}
	left := func(c Clock, want Seconds) {
		t.Helper()
		if got := c.Due.Sub(m.now); got != want.d() {
			t.Errorf("%s left in %s, want %s", got, m.s.Job.State, want.d())
		}
	}
	report := func(o Observed) { step(m.host(), ReportSandbox{m.s.Sandbox.ID, 1, o, "ref", &Manifest{1, 1, "in"}}) }
	step(m.handler(), AnswerOffer{true})
	step(m.user(), SelectOffer{m.s.Offers[0].ID, "ref"})
	left(m.s.Job.Phase, testPolicy.Provisioning)
	step(m.host(), TakeSandbox{m.s.Sandbox.ID})
	left(m.s.Job.Phase, testPolicy.Provisioning)
	report(Creating)
	report(AwaitingInputs)
	report(Ready)
	step(m.user(), ConfirmInputs{"in"})
	left(m.s.Job.Work, testPolicy.Work)
	left(m.s.Job.Phase, testPolicy.Connect)
	step(m.handler(), ClaimJob{"w1"})
	left(Clock{Due: &m.s.Claim.ExpiresAt}, testPolicy.Claim)
	step(m.handler(), Submit{"w1"})
	left(m.s.Job.Phase, testPolicy.Verify)
	report(Frozen)
	step(System, accessCut{Epoch: m.s.Job.AccessEpoch})
	step(System, exported{1, Manifest{1, 1, "out"}})
	step(System, checked{1, true})
	left(m.s.Job.Phase, testPolicy.Review)
	step(m.user(), Accept{})
	left(Clock{Due: m.s.Sandbox.RetainUntil}, testPolicy.Retention)
}

// What each party hears, in order.
func TestHandlerIsToldOfAHold(t *testing.T) {
	m := jobIn(t, Active)
	d, err := decide(m.s, m.admin(), SetHold{true}, env{now: m.now})
	if err != nil {
		t.Fatal(err)
	}
	if want := []feedItem{{m.cast.handlers[0], "job.held"}}; !reflect.DeepEqual(d.feed, want) {
		t.Errorf("the feed got %v, want %v", d.feed, want)
	}
}

func TestHoldGivesBackTheSameTime(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.now = m.now.Add(100 * time.Second)
	epoch := m.s.Job.AccessEpoch
	m.ok(t, m.admin(), SetHold{true})
	if m.s.Job.AccessEpoch != epoch+1 || m.s.Claim != nil || m.s.Sandbox.Desired != WantFrozen {
		t.Errorf("the hold left access open: %+v", m.s.Job)
	}
	m.refused(t, m.handler(), ClaimJob{"w1"}, ErrOnHold)
	m.refused(t, m.user(), Cancel{}, ErrOnHold)

	m.now = m.now.Add(24 * time.Hour)
	m.ok(t, m.admin(), SetHold{false})
	if m.s.Job.AccessOpen {
		t.Error("access reopened before the cut-off was confirmed")
	}
	m.refused(t, m.handler(), ClaimJob{"w1"}, ErrNotAllowed)
	m.ok(t, System, accessCut{Epoch: epoch + 1})
	if left := m.s.Job.Work.Due.Sub(m.now); left != 400*time.Second {
		t.Errorf("%s of work left, want 400s", left)
	}
	if !m.s.Job.AccessOpen || m.s.Sandbox.Desired != WantReady || m.s.Job.AccessEpoch != epoch+2 {
		t.Errorf("the release did not reopen access: %+v", m.s.Job)
	}
}

func TestTakeoverWaitsForTheOldWorker(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"old"})
	epoch := m.s.Job.AccessEpoch
	m.refused(t, m.handler(), ClaimJob{"new"}, ErrClaimed)
	m.now = m.now.Add(testPolicy.Claim.d())
	m.ok(t, m.handler(), ClaimJob{"new"})
	if m.s.Job.AccessOpen || m.s.Job.AccessEpoch != epoch+1 {
		t.Fatalf("the old worker still has access: %+v", m.s.Job)
	}
	m.refused(t, m.handler(), Submit{"new"}, ErrNotAllowed)
	m.refused(t, m.handler(), Submit{"old"}, ErrClaimed)
	m.ok(t, System, accessCut{Epoch: epoch + 1})
	if !m.s.Job.AccessOpen || m.s.Job.AccessEpoch != epoch+2 || m.s.Claim.Worker != "new" {
		t.Fatalf("the new worker did not get access: %+v", m.s.Job)
	}
	m.ok(t, m.handler(), Submit{"new"})
}

// A cut-off that is confirmed during a hold must not start the export, and the
// release must not forget it.
func TestReleaseStartsAWaitingExport(t *testing.T) {
	m := jobIn(t, Active)
	m.ok(t, m.handler(), ClaimJob{"w1"})
	m.ok(t, m.handler(), Submit{"w1"})
	m.ok(t, m.admin(), SetHold{true})
	m.report(t, Frozen)
	m.tasks = nil
	m.ok(t, System, accessCut{Epoch: m.s.Job.AccessEpoch})
	if len(m.tasks) != 0 {
		t.Errorf("a held job queued %v", m.queued())
	}
	m.ok(t, m.admin(), SetHold{false})
	if got, want := m.queued(), []string{"export_artifact", "fire_clock"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the release queued %v, want %v", got, want)
	}
	if m.s.Sandbox.Desired != WantFrozen {
		t.Errorf("the release would start the sandbox before its export: %+v", m.s.Sandbox)
	}
}

func TestRevisionTime(t *testing.T) {
	for name, c := range map[string]struct{ used, want time.Duration }{
		"time left carries over":  {100 * time.Second, 400 * time.Second},
		"too little is topped up": {testPolicy.Work.d() - time.Second, testPolicy.RevisionMinimum.d()},
	} {
		t.Run(name, func(t *testing.T) {
			m := jobIn(t, Active)
			m.ok(t, m.handler(), ClaimJob{"w1"})
			m.now = m.now.Add(c.used)
			m.submit(t)
			m.ok(t, System, checked{1, true})
			m.now = m.now.Add(time.Minute) // review time is not the handler's
			m.ok(t, m.user(), Revise{})
			if left := m.s.Job.Work.Due.Sub(m.now); left != c.want {
				t.Errorf("%s left, want %s", left, c.want)
			}
		})
	}
}

func TestRevisionsRunOut(t *testing.T) {
	m := jobIn(t, Submitted)
	for range testPolicy.MaxRounds - 1 {
		m.ok(t, m.user(), Revise{})
		m.report(t, Ready)
		m.submit(t)
		m.refused(t, m.user(), Accept{}, ErrNotAllowed) // not before the checks
		m.ok(t, System, checked{m.s.Job.Round, true})
	}
	m.refused(t, m.user(), Revise{}, ErrNoRounds)
	m.ok(t, m.user(), Accept{})
}

func TestLateTimersDoNothing(t *testing.T) {
	m := jobIn(t, Offered)
	old := clockFired{clockPhase, *m.s.Job.Phase.Due}
	m.refused(t, System, old, ErrNotYet)
	m.ok(t, m.handler(), AnswerOffer{true})
	m.ok(t, m.user(), SelectOffer{m.s.Offers[0].ID, "ref"})
	m.now = old.Due.Add(time.Second)
	m.ok(t, System, old)
	if m.s.Job.State != Funded {
		t.Errorf("an old timer moved the job to %s", m.s.Job.State)
	}
}

func TestOfferEndsOnTimeEvenIfTheTimerIsLate(t *testing.T) {
	m := jobIn(t, Offered)
	m.now = *m.s.Job.Phase.Due
	m.refused(t, m.handler(), AnswerOffer{true}, ErrNotAllowed)
}

func TestInputsMustBeTheOnesShown(t *testing.T) {
	m := jobIn(t, Provisioning)
	m.refused(t, m.user(), ConfirmInputs{"in"}, ErrNotAllowed) // nothing loaded yet
	m.report(t, Creating)
	m.report(t, AwaitingInputs)
	m.refused(t, m.host(), ReportSandbox{Sandbox: m.s.Sandbox.ID, Generation: 1, Observed: Ready}, ErrInvalid)
	m.report(t, Ready)
	m.refused(t, m.user(), ConfirmInputs{"other"}, ErrInvalid)
	if m.s.Job.State != Provisioning {
		t.Errorf("job is %s", m.s.Job.State)
	}
}

func TestReplacedHostIsRefused(t *testing.T) {
	m := jobIn(t, Provisioning)
	id := m.s.Sandbox.ID
	m.refused(t, m.host(), ReportSandbox{Sandbox: id, Generation: 0, Observed: Creating}, ErrFenced)
	m.refused(t, Actor{RoleHost, m.cast.otherHost}, ReportSandbox{Sandbox: id, Generation: 1, Observed: Creating}, ErrFenced)
}

func TestHostCannotDestroyUnasked(t *testing.T) {
	m := jobIn(t, Active)
	m.refused(t, m.host(), ReportSandbox{Sandbox: m.s.Sandbox.ID, Generation: 1, Observed: Destroying}, ErrNotAllowed)
}

func TestDeliveredWorkSurvivesItsSandbox(t *testing.T) {
	m := jobIn(t, Submitted)
	m.report(t, Destroyed)
	if m.s.Job.State != Submitted {
		t.Fatalf("job is %s", m.s.Job.State)
	}
	m.refused(t, m.user(), Revise{}, ErrNotAllowed) // there is nothing left to revise in
	m.ok(t, m.user(), Accept{})
}

func TestSandboxAfterClosing(t *testing.T) {
	t.Run("kept for a while, then deleted", func(t *testing.T) {
		m := jobIn(t, Submitted)
		m.ok(t, m.user(), Accept{})
		sb := m.s.Sandbox
		if sb.Desired != WantFrozen || sb.RetainUntil.Sub(m.now) != testPolicy.Retention.d() {
			t.Fatalf("sandbox is %+v", sb)
		}
		m.refused(t, System, retentionEnded{*sb.RetainUntil}, ErrNotYet)
		m.now = *sb.RetainUntil
		m.ok(t, System, retentionEnded{m.now})
		if m.s.Sandbox.Desired != WantDestroyed || m.s.Sandbox.Observed == Destroyed {
			t.Errorf("want it ordered but not yet confirmed: %+v", m.s.Sandbox)
		}
	})
	t.Run("never taken by a host", func(t *testing.T) {
		m := jobIn(t, Funded)
		m.ok(t, m.user(), Cancel{})
		if m.s.Sandbox.Observed != Destroyed {
			t.Errorf("sandbox is %s", m.s.Sandbox.Observed)
		}
	})
}

func TestCommandsFromTheWrongRole(t *testing.T) {
	all := []Command{SendOffers{}, AnswerOffer{}, SelectOffer{}, TakeSandbox{}, ReportSandbox{}, ReportCreateFailed{},
		ConfirmInputs{}, ClaimJob{}, Heartbeat{}, Submit{}, Abandon{}, Accept{}, Revise{}, Dispute{}, Cancel{},
		Resolve{}, SetHold{}, DeleteSandbox{}, accessCut{}, exported{}, exportRejected{}, checked{}, clockFired{},
		retentionEnded{}, settled{}}
	may := map[Role]string{
		RoleUser:    "SendOffers SelectOffer ConfirmInputs Accept Revise Dispute Cancel DeleteSandbox",
		RoleHandler: "AnswerOffer ClaimJob Heartbeat Submit Abandon",
		RoleHost:    "TakeSandbox ReportSandbox ReportCreateFailed",
		RoleAdmin:   "Cancel Resolve SetHold",
		RoleSystem:  "accessCut exported exportRejected checked clockFired retentionEnded settled",
	}
	m := jobIn(t, Active)
	for _, a := range []Actor{m.user(), m.handler(), m.host(), m.admin(), System} {
		for _, cmd := range all {
			name := reflect.TypeOf(cmd).Name()
			allowed := strings.Contains(" "+may[a.Role]+" ", " "+name+" ")
			if got := authorize(m.s, a, cmd) == nil; got != allowed {
				t.Errorf("%s may send %s: got %v, want %v", a.Role, name, got, allowed)
			}
		}
	}
	other := Actor{RoleHandler, m.cast.handlers[1]}
	if err := authorize(m.s, other, Submit{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a handler that was not hired got %v", err)
	}
	if err := authorize(m.s, Actor{RoleUser, uuid.Max}, Cancel{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a stranger got %v", err)
	}
}

func TestPolicyFile(t *testing.T) {
	if _, err := LoadPolicy("../../config/policy.json"); err != nil {
		t.Errorf("the policy we ship: %v", err)
	}
	for name, text := range map[string]string{
		"a missing limit": `{"offer_seconds": 5}`,
		"not JSON":        `offer: 5`,
		"a wrong type":    `{"offer_seconds": "5"}`,
	} {
		path := filepath.Join(t.TempDir(), "policy.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(path); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
