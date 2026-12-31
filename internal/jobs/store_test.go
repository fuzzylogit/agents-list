package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"pgregory.net/rapid"

	"github.com/fuzzylogit/agents-list/internal/db/dbtest"
)

// outside stands in for everything a task calls. It answers the same way every
// time it is asked about the same thing, as the real parts must.
type outside struct{ badExport, badCheck int } // rounds that fail

func (outside) Update(context.Context, uuid.UUID, int64, bool) (bool, error) { return false, nil }

func (o outside) Export(_ context.Context, _ Sandbox, round int) (Manifest, error) {
	if round == o.badExport {
		return Manifest{}, ErrArtifactRejected
	}
	return Manifest{1, 1, fmt.Sprint("out", round)}, nil
}

func (o outside) Check(_ context.Context, _ uuid.UUID, round int, _ Manifest) (bool, error) {
	return round != o.badCheck, nil
}

func (outside) Closed(context.Context, uuid.UUID, Outcome, Party) error { return nil }

type approve struct{}

func (approve) Authorize(context.Context, uuid.UUID, uuid.UUID) (string, error) { return "test", nil }

// world is a store with a clock that the test moves, and a queue it runs by hand.
type world struct {
	*Store
	seed  dbtest.Seed
	cast  cast
	clock time.Time
}

func newWorld(t *testing.T) *world {
	pool := dbtest.New(t)
	store, err := NewStore(pool, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{Store: store, seed: dbtest.Fill(t, pool, 3), clock: time.Now()}
	w.now = func() time.Time { return w.clock }
	other := uuid.New()
	if _, err := pool.Exec(t.Context(), `INSERT INTO hosts (id, location) VALUES ($1, 'platform')`, other); err != nil {
		t.Fatal(err)
	}
	w.cast = cast{w.seed.User, uuid.New(), w.seed.Host, other, uuid.New(), w.seed.Handlers, w.seed.Listings}
	return w
}

func must(t rapid.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (w *world) draft(t rapid.TB) uuid.UUID {
	t.Helper()
	j, err := w.CreateDraft(context.Background(), w.seed.User, "platform", "a test job")
	must(t, err)
	return j.ID
}

func (w *world) do(t rapid.TB, id uuid.UUID, a Actor, cmd Command) {
	t.Helper()
	if _, err := w.Transition(context.Background(), id, AnyVersion, a, cmd); err != nil {
		t.Fatalf("%T: %v", cmd, err)
	}
}

func (w *world) snapshot(t rapid.TB, id uuid.UUID) Snapshot {
	t.Helper()
	s, err := load(context.Background(), w.pool, id, false)
	must(t, err)
	return s
}

// toActive takes a new job as far as a confirmed, running sandbox.
func (w *world) toActive(t rapid.TB) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := w.draft(t)
	user, handler := Actor{RoleUser, w.seed.User}, Actor{RoleHandler, w.seed.Handlers[0]}
	w.do(t, id, user, w.cast.offers(3))
	w.do(t, id, handler, AnswerOffer{true})
	hj, err := w.HandlerJob(ctx, handler.ID, id)
	must(t, err)
	_, err = w.SelectOffer(ctx, approve{}, id, AnyVersion, w.seed.User, hj.OfferID)
	must(t, err)
	host := Actor{RoleHost, w.seed.Host}
	sb := w.snapshot(t, id).Sandbox.ID
	w.do(t, id, host, TakeSandbox{sb})
	for _, o := range []Observed{Creating, AwaitingInputs, Ready} {
		w.do(t, id, host, ReportSandbox{sb, 1, o, "ref", &Manifest{1, 1, "in"}})
	}
	w.do(t, id, user, ConfirmInputs{"in"})
	return id
}

type queued struct {
	ID   int64
	Kind string
	Args json.RawMessage
	At   time.Time
}

func (q queued) decode(t rapid.TB) river.JobArgs {
	t.Helper()
	switch q.Kind {
	case "update_access":
		return decodeAs[UpdateAccess](t, q)
	case "export_artifact":
		return decodeAs[ExportArtifact](t, q)
	case "run_checks":
		return decodeAs[RunChecks](t, q)
	case "fire_clock":
		return decodeAs[FireClock](t, q)
	case "end_retention":
		return decodeAs[EndRetention](t, q)
	case "settle":
		return decodeAs[Settle](t, q)
	}
	t.Fatalf("unknown task %q", q.Kind)
	return nil
}

func decodeAs[A river.JobArgs](t rapid.TB, q queued) river.JobArgs {
	t.Helper()
	var a A
	must(t, json.Unmarshal(q.Args, &a))
	return a
}

func (w *world) waiting(t rapid.TB, id uuid.UUID) []queued {
	t.Helper()
	rows, err := w.pool.Query(context.Background(), `
		SELECT id, kind, args, scheduled_at FROM river_job WHERE args->>'job_id' = $1 ORDER BY scheduled_at, id`, id.String())
	must(t, err)
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queued])
	must(t, err)
	return all
}

// dump returns everything stored about a job, tasks included, as text.
func (w *world) dump(t rapid.TB, id uuid.UUID) string {
	t.Helper()
	var out string
	must(t, w.pool.QueryRow(context.Background(), `
		SELECT jsonb_pretty(jsonb_build_object(
		  'job',       (SELECT to_jsonb(x) FROM jobs x WHERE id = $1),
		  'offers',    (SELECT jsonb_agg(x ORDER BY id) FROM offers x WHERE job_id = $1),
		  'sandboxes', (SELECT jsonb_agg(x ORDER BY id) FROM sandboxes x WHERE job_id = $1),
		  'claims',    (SELECT jsonb_agg(x) FROM claims x WHERE job_id = $1),
		  'inputs',    (SELECT jsonb_agg(x) FROM input_manifests x WHERE job_id = $1),
		  'artifacts', (SELECT jsonb_agg(x ORDER BY round) FROM artifacts x WHERE job_id = $1),
		  'checks',    (SELECT jsonb_agg(x ORDER BY round) FROM check_runs x WHERE job_id = $1),
		  'events',    (SELECT jsonb_agg(x ORDER BY seq) FROM job_events x WHERE job_id = $1),
		  'feed',      (SELECT jsonb_agg(x ORDER BY handler_id, seq) FROM handler_feed x WHERE job_id = $1),
		  'tasks',     (SELECT jsonb_agg(jsonb_build_array(id, kind, args) ORDER BY id) FROM river_job
		                WHERE args->>'job_id' = $1::text)))`, id).Scan(&out))
	return out
}

// TestReplay runs random jobs against Postgres. Every task runs twice in a row,
// and the second run must leave every table as it was. Once the job is over all
// its tasks run a third time, long out of date, and must again change nothing.
func TestReplay(t *testing.T) {
	dbtest.URL(t) // skip here rather than in every shard
	var mu sync.Mutex
	replayed := map[string]int{}
	t.Run("shards", func(t *testing.T) {
		for range 4 {
			t.Run("", func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				rapid.Check(t, func(t *rapid.T) {
					w.clock = time.Now()
					for kind, n := range replay(t, w) {
						mu.Lock()
						replayed[kind] += n
						mu.Unlock()
					}
				})
			})
		}
	})
	t.Logf("tasks replayed: %v", replayed)
	for _, kind := range []string{"update_access", "export_artifact", "run_checks", "fire_clock", "end_retention", "settle"} {
		if replayed[kind] == 0 {
			t.Errorf("%s was never replayed", kind)
		}
	}
}

func replay(t *rapid.T, w *world) map[string]int {
	ctx := context.Background()
	out := outside{badExport: rapid.IntRange(0, 5).Draw(t, "bad export"), badCheck: rapid.IntRange(0, 5).Draw(t, "bad check")}
	tasks := &Tasks{Store: w.Store, Access: out, Exporter: out, Checker: out, Settlement: out}
	count := map[string]int{}
	var done []queued

	id := w.draft(t)
	if chance(t, 80) {
		id = w.toActive(t) // skip ahead, since the pure test covers the early states well
	}
	run := func(q queued) {
		args := q.decode(t)
		before := w.snapshot(t, id)
		err := tasks.Run(ctx, args)
		if errors.Is(err, ErrNotYet) {
			return
		}
		must(t, err)
		must(t, checkStep(before, w.snapshot(t, id)))
		once := w.dump(t, id)
		must(t, tasks.Run(ctx, args))
		if twice := w.dump(t, id); once != twice {
			t.Fatalf("%s %s did something new the second time\n--- once\n%s\n--- twice\n%s", q.Kind, q.Args, once, twice)
		}
		_, err = w.pool.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, q.ID)
		must(t, err)
		done = append(done, q)
		count[q.Kind]++
	}

	for range rapid.SampledFrom([]int{40, 25, 10}).Draw(t, "steps") {
		w.clock = w.clock.Add(drawPause(t))
		due := slices.DeleteFunc(w.waiting(t, id), func(q queued) bool { return q.At.After(w.clock) })
		if len(due) > 0 && chance(t, 50) {
			run(rapid.SampledFrom(due).Draw(t, "task"))
			continue
		}
		before := w.snapshot(t, id)
		actor, cmd := draw(t, before, w.cast)
		if _, err := w.Transition(ctx, id, AnyVersion, actor, cmd); err == nil {
			if err := checkStep(before, w.snapshot(t, id)); err != nil {
				t.Fatalf("%T in %s: %v", cmd, before.Job.State, err)
			}
		} else if !isRefusal(err) {
			t.Fatalf("%T in %s: %v", cmd, before.Job.State, err)
		}
	}

	// End the job, let every task run, then run them all again.
	admin := Actor{RoleAdmin, w.cast.admin}
	w.do(t, id, admin, SetHold{false})
	if s := w.snapshot(t, id); s.Job.State != Closed {
		w.do(t, id, admin, Cancel{})
	}
	for range 200 {
		left := w.waiting(t, id)
		if len(left) == 0 {
			break
		}
		if left[0].At.After(w.clock) {
			w.clock = left[0].At
		}
		run(left[0])
	}
	if left := w.waiting(t, id); len(left) > 0 {
		t.Fatalf("tasks never finished: %v", left)
	}
	end := w.dump(t, id)
	for _, q := range done {
		must(t, tasks.Run(ctx, q.decode(t)))
	}
	if again := w.dump(t, id); again != end {
		t.Fatalf("an old task changed a finished job\n--- before\n%s\n--- after\n%s", end, again)
	}
	return count
}

// isRefusal is true for the answers a caller can get for a bad request. Anything
// else, such as a database constraint, is a bug.
func isRefusal(err error) bool {
	for _, want := range []error{ErrNotFound, ErrNotAllowed, ErrOnHold, ErrInvalid, ErrFenced, ErrClaimed, ErrNoRounds} {
		if errors.Is(err, want) {
			return true
		}
	}
	return false
}

func TestRefusedChangeLeavesNothingBehind(t *testing.T) {
	w := newWorld(t)
	id := w.draft(t)
	before := w.dump(t, id)
	// Without the feed this fails after most of the work.
	_, err := w.pool.Exec(t.Context(), `ALTER TABLE handler_feed RENAME TO away`)
	must(t, err)
	if _, err := w.Transition(t.Context(), id, AnyVersion, Actor{RoleUser, w.seed.User}, w.cast.offers(3)); err == nil {
		t.Fatal("offered a job without telling the handlers")
	}
	_, err = w.pool.Exec(t.Context(), `ALTER TABLE away RENAME TO handler_feed`)
	must(t, err)
	if after := w.dump(t, id); after != before {
		t.Fatalf("something was saved:\n%s", after)
	}
}

// Each handler offers its own listing, and the sandbox is built from the winner's.
func TestJobTakesTheWinnersListing(t *testing.T) {
	w := newWorld(t)
	user := Actor{RoleUser, w.seed.User}
	id := w.draft(t)
	swapped := w.cast.offers(2)
	swapped.To[0].ListingVersion = w.seed.Listings[1]
	unknown := w.cast.offers(1)
	unknown.To[0].ListingVersion = uuid.New()
	for name, cmd := range map[string]Command{"another handler's": swapped, "unknown": unknown} {
		if _, err := w.Transition(t.Context(), id, AnyVersion, user, cmd); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s listing: got %v", name, err)
		}
	}
	w.do(t, id, user, w.cast.offers(3))
	winner := Actor{RoleHandler, w.seed.Handlers[1]} // not the first, which an accident would pick
	w.do(t, id, winner, AnswerOffer{true})
	if v := w.snapshot(t, id).Job.ListingVersion; v != nil {
		t.Errorf("the job has listing %s before anybody is hired", v)
	}
	hj, err := w.HandlerJob(t.Context(), winner.ID, id)
	must(t, err)
	_, err = w.SelectOffer(t.Context(), approve{}, id, AnyVersion, w.seed.User, hj.OfferID)
	must(t, err)
	s := w.snapshot(t, id)
	if s.Job.ListingVersion == nil || *s.Job.ListingVersion != w.seed.Listings[1] ||
		s.Sandbox.ImageDigest != "sha256:test-1" || string(s.Sandbox.EgressPolicy) != `{"preset": "none"}` {
		t.Errorf("listing %v, image %s, egress %s", s.Job.ListingVersion, s.Sandbox.ImageDigest, s.Sandbox.EgressPolicy)
	}
}

func TestStaleVersionIsRefused(t *testing.T) {
	w := newWorld(t)
	id := w.draft(t)
	user := Actor{RoleUser, w.seed.User}
	if _, err := w.Transition(t.Context(), id, 0, user, w.cast.offers(3)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Transition(t.Context(), id, 0, user, Cancel{}); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("got %v", err)
	}
}

func TestJobsOfOthersLookMissing(t *testing.T) {
	w := newWorld(t)
	id := w.draft(t)
	w.do(t, id, Actor{RoleUser, w.seed.User}, w.cast.offers(1))
	stranger := uuid.New()
	_, get := w.Get(t.Context(), stranger, id)
	_, cancel := w.Transition(t.Context(), id, 99, Actor{RoleUser, stranger}, Cancel{})
	_, read := w.HandlerJob(t.Context(), w.seed.Handlers[1], id)
	_, answer := w.Transition(t.Context(), id, AnyVersion, Actor{RoleHandler, w.seed.Handlers[1]}, AnswerOffer{true})
	for name, err := range map[string]error{"get": get, "cancel": cancel, "read": read, "answer": answer} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// atOnce runs f n times together and returns how many calls succeeded.
func atOnce(t *testing.T, n int, f func(i int) (bool, error)) int {
	t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range n {
		wg.Go(func() {
			ok, err := f(i)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if ok {
				won++
			}
		})
	}
	wg.Wait()
	return won
}

func TestOneWorkerWinsTheClaim(t *testing.T) {
	w := newWorld(t)
	id := w.toActive(t)
	won := atOnce(t, 8, func(i int) (bool, error) {
		_, err := w.Transition(context.Background(), id, AnyVersion,
			Actor{RoleHandler, w.seed.Handlers[0]}, ClaimJob{fmt.Sprint("worker-", i)})
		if errors.Is(err, ErrClaimed) {
			return false, nil
		}
		return err == nil, err
	})
	if won != 1 {
		t.Fatalf("%d workers hold the job", won)
	}
}

func TestOneHostTakesTheSandbox(t *testing.T) {
	w := newWorld(t)
	id := w.draft(t)
	user, handler := Actor{RoleUser, w.seed.User}, Actor{RoleHandler, w.seed.Handlers[0]}
	w.do(t, id, user, w.cast.offers(1))
	w.do(t, id, handler, AnswerOffer{true})
	w.do(t, id, user, SelectOffer{Offer: w.snapshot(t, id).Offers[0].ID, FundingRef: "test"})
	won := atOnce(t, 2, func(i int) (bool, error) {
		sb, err := w.TakeNext(context.Background(), []uuid.UUID{w.cast.host, w.cast.otherHost}[i])
		return sb != nil, err
	})
	if won != 1 {
		t.Fatalf("%d hosts took the sandbox", won)
	}
}

// TestSandboxGoesOnlyToAHostThatMayRunIt sends the command directly, as a host
// that skips TakeNext could.
func TestSandboxGoesOnlyToAHostThatMayRunIt(t *testing.T) {
	w := newWorld(t)
	stranger := uuid.New()
	_, err := w.pool.Exec(t.Context(), `INSERT INTO accounts (id, name) VALUES ($1, 'stranger')`, stranger)
	must(t, err)
	computer := func(owner uuid.UUID) uuid.UUID {
		id := uuid.New()
		_, err := w.pool.Exec(t.Context(), `INSERT INTO hosts (id, location, owner_account_id) VALUES ($1, 'user', $2)`, id, owner)
		must(t, err)
		return id
	}
	hosts := map[string]uuid.UUID{
		"ours": w.seed.Host, "the user's": computer(w.seed.User), "a stranger's": computer(stranger), "unknown": uuid.New(),
	}
	for location, may := range map[string]string{"platform": "ours", "user": "the user's"} {
		j, err := w.CreateDraft(t.Context(), w.seed.User, location, "a test job")
		must(t, err)
		user := Actor{RoleUser, w.seed.User}
		w.do(t, j.ID, user, w.cast.offers(1))
		w.do(t, j.ID, Actor{RoleHandler, w.seed.Handlers[0]}, AnswerOffer{true})
		w.do(t, j.ID, user, SelectOffer{Offer: w.snapshot(t, j.ID).Offers[0].ID, FundingRef: "test"})
		take := TakeSandbox{w.snapshot(t, j.ID).Sandbox.ID}
		for name, host := range hosts {
			if name == may {
				continue
			}
			if _, err := w.Transition(t.Context(), j.ID, AnyVersion, Actor{RoleHost, host}, take); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s host took a %s job: %v", name, location, err)
			}
			if sb, err := w.TakeNext(t.Context(), host); err != nil || sb != nil {
				t.Errorf("%s host was offered a %s job: %v, %v", name, location, sb, err)
			}
		}
		w.do(t, j.ID, Actor{RoleHost, hosts[may]}, take)
	}
}

func TestAccessUpdatesHaveTheirOwnQueue(t *testing.T) {
	w := newWorld(t)
	w.toActive(t)
	rows, err := w.pool.Query(t.Context(), `SELECT DISTINCT kind, queue FROM river_job ORDER BY kind`)
	must(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Kind, Queue string }])
	must(t, err)
	served := Queues()
	for _, q := range got {
		if (q.Kind == "update_access") != (q.Queue == accessQueue) {
			t.Errorf("%s is in queue %s", q.Kind, q.Queue)
		}
		if _, ok := served[q.Queue]; !ok {
			t.Errorf("nobody serves queue %s", q.Queue)
		}
	}
	if len(got) != 2 {
		t.Errorf("expected timers and an access update, got %v", got)
	}
}

// TestFailedCallsChangeNothing lets each outside part fail once. A failure must
// not count as an answer: not as a cut-off, and not as work that was rejected.
func TestFailedCallsChangeNothing(t *testing.T) {
	w := newWorld(t)
	id := w.toActive(t)
	host, handler := Actor{RoleHost, w.seed.Host}, Actor{RoleHandler, w.seed.Handlers[0]}
	good := outside{}
	broken := failing{errors.New("out of order")}
	try := func(kind string) {
		t.Helper()
		all := w.waiting(t, id)
		i := slices.IndexFunc(all, func(q queued) bool { return q.Kind == kind })
		if i < 0 {
			t.Fatalf("no %s is waiting", kind)
		}
		args, before := all[i].decode(t), w.dump(t, id)
		bad := &Tasks{Store: w.Store, Access: broken, Exporter: broken, Checker: broken, Settlement: broken}
		if err := bad.Run(t.Context(), args); !errors.Is(err, broken.error) {
			t.Errorf("%s hid the failure: %v", kind, err)
		}
		if after := w.dump(t, id); after != before {
			t.Errorf("a failed %s changed the job:\n%s", kind, after)
		}
		must(t, (&Tasks{Store: w.Store, Access: good, Exporter: good, Checker: good, Settlement: good}).Run(t.Context(), args))
		if w.dump(t, id) == before {
			t.Errorf("%s did nothing once it could", kind)
		}
	}
	_, err := w.pool.Exec(t.Context(), `DELETE FROM river_job WHERE kind = 'update_access'`) // the one that opened access
	must(t, err)
	w.do(t, id, handler, ClaimJob{"w1"})
	w.do(t, id, handler, Submit{"w1"})
	try("update_access")
	w.do(t, id, host, ReportSandbox{Sandbox: w.snapshot(t, id).Sandbox.ID, Generation: 1, Observed: Frozen})

	// The export was queued before this hold, and must not run during it.
	admin := Actor{RoleAdmin, w.cast.admin}
	w.do(t, id, admin, SetHold{true})
	early := ExportArtifact{JobID: id, Round: 1}
	must(t, (&Tasks{Store: w.Store, Exporter: broken}).Run(t.Context(), early))
	w.do(t, id, admin, SetHold{false})

	try("export_artifact")
	try("run_checks")
	w.do(t, id, Actor{RoleUser, w.seed.User}, Accept{})
	try("settle")
}

// stopper cuts access by stopping the machine.
type stopper struct{ outside }

func (stopper) Update(_ context.Context, _ uuid.UUID, _ int64, open bool) (bool, error) {
	return !open, nil
}

func TestStoppedMachineIsRecorded(t *testing.T) {
	w := newWorld(t)
	id := w.toActive(t)
	w.do(t, id, Actor{RoleUser, w.seed.User}, Cancel{})
	cut := UpdateAccess{JobID: id, Epoch: w.snapshot(t, id).Job.AccessEpoch}
	must(t, (&Tasks{Store: w.Store, Access: stopper{}}).Run(t.Context(), cut))
	if s := w.snapshot(t, id); s.Sandbox.Observed != Frozen || s.Job.CutEpoch != cut.Epoch {
		t.Errorf("the job was not told: %+v, %+v", s.Job, s.Sandbox)
	}
}

type failing struct{ error }

func (f failing) Update(context.Context, uuid.UUID, int64, bool) (bool, error) { return false, f.error }
func (f failing) Export(context.Context, Sandbox, int) (Manifest, error) {
	return Manifest{}, f.error
}
func (f failing) Check(context.Context, uuid.UUID, int, Manifest) (bool, error) {
	return false, f.error
}
func (f failing) Closed(context.Context, uuid.UUID, Outcome, Party) error { return f.error }

func TestOnlyTheHiredHandlerSeesProgress(t *testing.T) {
	w := newWorld(t)
	id := w.toActive(t)
	hired, err := w.HandlerJob(t.Context(), w.seed.Handlers[0], id)
	must(t, err)
	if hired.State == nil || *hired.State != Active || hired.AccessOpen == nil || !*hired.AccessOpen {
		t.Errorf("the hired handler sees %+v", hired)
	}
	other, err := w.HandlerJob(t.Context(), w.seed.Handlers[1], id)
	must(t, err)
	if other.OfferState != OfferWithdrawn || other.State != nil || other.Round != nil ||
		other.AccessOpen != nil || other.DeadlineAt != nil || other.Outcome != nil {
		t.Errorf("a handler that was not hired sees %+v", other)
	}
}

// TestFeedReaderMissesNothing reads the feed while many jobs write to it. A
// reader that trusted an ordinary sequence would skip numbers that commit late.
func TestFeedReaderMissesNothing(t *testing.T) {
	w := newWorld(t)
	const jobs = 60
	handler := w.seed.Handlers[0]
	ids := make([]uuid.UUID, jobs)
	for i := range ids {
		ids[i] = w.draft(t)
	}
	go atOnce(t, jobs, func(i int) (bool, error) {
		// Name the handlers in different orders, to invite a deadlock.
		send := w.cast.offers(3)
		if i%2 == 0 {
			slices.Reverse(send.To)
		}
		_, err := w.Transition(context.Background(), ids[i], AnyVersion, Actor{RoleUser, w.seed.User}, send)
		return true, err
	})
	seen := map[uuid.UUID]bool{}
	for after := int64(0); len(seen) < jobs; {
		events, err := w.ReadFeed(t.Context(), handler, after, 7, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) == 0 {
			t.Fatalf("the feed stopped after %d of %d events", len(seen), jobs)
		}
		for _, e := range events {
			if e.Seq != after+1 {
				t.Fatalf("event %d came after %d", e.Seq, after)
			}
			after = e.Seq
			seen[e.JobID] = true
		}
	}
}

// TestSummaryStaysOutOfRecords checks that what the user wrote is not copied
// into events, feeds or the queue, which outlive the job and reach logs.
func TestSummaryStaysOutOfRecords(t *testing.T) {
	w := newWorld(t)
	id := w.toActive(t)
	var copies int
	must(t, w.pool.QueryRow(t.Context(), `
		SELECT count(*) FROM (
		  SELECT to_jsonb(e)::text AS row FROM job_events e
		  UNION ALL SELECT to_jsonb(f)::text FROM handler_feed f
		  UNION ALL SELECT to_jsonb(q)::text FROM river_job q) all_rows
		WHERE row LIKE '%' || (SELECT shared_summary FROM jobs WHERE id = $1) || '%'`, id).Scan(&copies))
	if copies > 0 {
		t.Errorf("found the summary in %d records", copies)
	}
}
