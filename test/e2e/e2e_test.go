// Package e2e runs whole jobs through the real store, queue and feed, with a
// fake driver and small stand-ins for the parts that do not exist yet.
package e2e

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/fuzzylogit/agents-list/internal/db/dbtest"
	"github.com/fuzzylogit/agents-list/internal/driver/fake"
	"github.com/fuzzylogit/agents-list/internal/jobs"
)

type system struct {
	t       *testing.T
	pool    *pgxpool.Pool
	store   *jobs.Store
	seed    dbtest.Seed
	driver  *fake.Driver
	outside *outside
	stop    func()
}

func start(t *testing.T, change func(*jobs.Policy, *fake.Driver)) *system {
	t.Helper()
	return startWith(t, change, func(s *system) jobs.AccessControl { return s.outside })
}

// startWith is start with another AccessControl.
func startWith(t *testing.T, change func(*jobs.Policy, *fake.Driver), control func(*system) jobs.AccessControl) *system {
	t.Helper()
	pool := dbtest.New(t)
	policy, err := jobs.LoadPolicy("../../config/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	drv := &fake.Driver{}
	if change != nil {
		change(&policy, drv)
	}
	store, err := jobs.NewStore(pool, policy)
	if err != nil {
		t.Fatal(err)
	}
	s := &system{t: t, pool: pool, store: store, seed: dbtest.Fill(t, pool, 2), driver: drv}
	s.outside = &outside{driver: drv, open: map[uuid.UUID]bool{}, settled: map[uuid.UUID]jobs.Outcome{}}
	winner := &connector{handler: s.seed.Handlers[0], store: store, accepts: true}
	loser := &connector{handler: s.seed.Handlers[1], store: store}

	tasks := &jobs.Tasks{Store: store, Access: control(s), Exporter: s.outside, Checker: s.outside, Settlement: s.outside}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:  jobs.Queues(),
		Workers: tasks.Workers(),
		Logger:  slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	h := &host{id: s.seed.Host, store: store, driver: drv}
	every(ctx, t, &wg, "host", h.step)
	every(ctx, t, &wg, "winner", winner.step)
	every(ctx, t, &wg, "loser", loser.step)
	s.stop = sync.OnceFunc(func() {
		cancel()
		wg.Wait()
		if err := client.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(s.stop)
	return s
}

func (s *system) user(job uuid.UUID, cmd jobs.Command) {
	s.t.Helper()
	if _, err := s.store.Transition(s.t.Context(), job, jobs.AnyVersion, jobs.Actor{Role: jobs.RoleUser, ID: s.seed.User}, cmd); err != nil {
		s.t.Fatalf("%T: %v", cmd, err)
	}
}

func (s *system) wait(job uuid.UUID, what string, ok func(jobs.Snapshot) bool) jobs.Snapshot {
	s.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		snap, err := s.store.Get(s.t.Context(), s.seed.User, job)
		if err != nil {
			s.t.Fatal(err)
		}
		if ok(snap) {
			return snap
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("no sign of %q after 20 seconds: the job is %s, its sandbox %+v", what, snap.Job.State, snap.Sandbox)
		}
		time.Sleep(tick)
	}
}

func (s *system) offer() uuid.UUID {
	s.t.Helper()
	job, err := s.store.CreateDraft(s.t.Context(), s.seed.User, "platform", "Fix the failing test")
	if err != nil {
		s.t.Fatal(err)
	}
	var send jobs.SendOffers
	for i, h := range s.seed.Handlers {
		send.To = append(send.To, jobs.OfferTo{Handler: h, ListingVersion: s.seed.Listings[i]})
	}
	s.user(job.ID, send)
	return job.ID
}

func (s *system) hire() uuid.UUID {
	s.t.Helper()
	job := s.offer()
	snap := s.wait(job, "two answers", func(snap jobs.Snapshot) bool {
		return !slices.ContainsFunc(snap.Offers, func(o jobs.Offer) bool { return o.State == jobs.OfferPending })
	})
	i := slices.IndexFunc(snap.Offers, func(o jobs.Offer) bool { return o.State == jobs.OfferAccepted })
	if i < 0 {
		s.t.Fatal("nobody accepted")
	}
	accepted := snap.Offers[i]
	if _, err := s.store.SelectOffer(s.t.Context(), s.outside, job, jobs.AnyVersion, s.seed.User, accepted.ID); err != nil {
		s.t.Fatal(err)
	}
	return job
}

func (s *system) printTimeline(job uuid.UUID) {
	rows, err := s.pool.Query(context.Background(), `
		SELECT seq, split_part(actor, ':', 1), type, data->>'to', COALESCE(data->>'observed', '')
		FROM job_events WHERE job_id = $1 ORDER BY seq`, job)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var actor, kind, observed string
		var to *string
		if err := rows.Scan(&seq, &actor, &kind, &to, &observed); err != nil {
			s.t.Fatal(err)
		}
		state := "draft"
		if to != nil {
			state = *to
		}
		s.t.Logf("%2d  %-8s %-24s %-15s job is %s", seq, actor, kind, observed, state)
	}
}

// feed lists everything one handler has been told.
func (s *system) feed(handler int) []string {
	s.t.Helper()
	events, err := s.store.ReadFeed(context.Background(), s.seed.Handlers[handler], 0, 100, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	return types
}

func reviewable(round int) func(jobs.Snapshot) bool {
	return func(s jobs.Snapshot) bool {
		return s.Job.Round == round && s.Artifact != nil && s.Artifact.ChecksPassed != nil && *s.Artifact.ChecksPassed
	}
}

func destroyed(s jobs.Snapshot) bool {
	return s.Sandbox != nil && s.Sandbox.Observed == jobs.Destroyed && s.Job.SettledAt != nil
}

func (s *system) checkEnd(job uuid.UUID, want jobs.Outcome) {
	s.t.Helper()
	s.stop()
	s.printTimeline(job)
	if left, _ := s.driver.List(context.Background()); len(left) > 0 {
		s.t.Errorf("sandboxes left behind: %v", left)
	}
	if got := s.outside.settled[job]; got != want {
		s.t.Errorf("settled as %q, want %q", got, want)
	}
	if s.outside.open[job] {
		s.t.Error("access is still open")
	}
}

func TestJobFromOfferToDeletion(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	job := s.hire()

	s.wait(job, "inputs to confirm", func(s jobs.Snapshot) bool { return s.Inputs != nil })
	s.user(job, jobs.ConfirmInputs{RootHash: "inputs"})
	s.wait(job, "the first submission", reviewable(1))
	s.user(job, jobs.Revise{})
	s.wait(job, "the second submission", reviewable(2))
	s.user(job, jobs.Accept{})
	s.user(job, jobs.DeleteSandbox{})
	s.wait(job, "a deleted sandbox", destroyed)

	s.checkEnd(job, jobs.OutcomeAccepted)
	if want := []string{"job.offered", "offer.won", "job.ready", "job.ready", "job.closed"}; !slices.Equal(s.feed(0), want) {
		t.Errorf("the hired handler heard %v, want %v", s.feed(0), want)
	}
	if want := []string{"job.offered"}; !slices.Equal(s.feed(1), want) {
		t.Errorf("the handler that declined heard %v, want %v", s.feed(1), want)
	}
}

// With River's own retries, four failures in a row would take over five minutes.
func TestCutOffIsRetriedEverySecond(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.outside.failCloses(4)
	job := s.hire()
	s.wait(job, "inputs to confirm", func(s jobs.Snapshot) bool { return s.Inputs != nil })
	s.user(job, jobs.ConfirmInputs{RootHash: "inputs"})
	s.wait(job, "a submission", reviewable(1))
	s.user(job, jobs.Accept{})
	s.user(job, jobs.DeleteSandbox{})
	s.wait(job, "a deleted sandbox", destroyed)
	s.checkEnd(job, jobs.OutcomeAccepted)
}

func TestSandboxThatCannotBeCreated(t *testing.T) {
	t.Parallel()
	s := start(t, func(p *jobs.Policy, d *fake.Driver) { d.FailCreates = p.MaxCreateAttempts })
	job := s.hire()
	snap := s.wait(job, "a failed job", destroyed)
	if snap.Job.Fault == nil || *snap.Job.Fault != jobs.PartyPlatform {
		t.Errorf("fault is %v, want platform", snap.Job.Fault)
	}
	s.checkEnd(job, jobs.OutcomeFailed)
}

func TestOfferNobodyChoosesExpires(t *testing.T) {
	t.Parallel()
	s := start(t, func(p *jobs.Policy, _ *fake.Driver) { p.Offer = 1 })
	job := s.offer()
	s.wait(job, "an expired job", func(s jobs.Snapshot) bool { return s.Job.SettledAt != nil })
	s.checkEnd(job, jobs.OutcomeExpired)
}
