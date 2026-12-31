package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// AnyVersion skips the version check. Hosts and tasks use it, because their
// commands carry their own guard, such as a round or a generation.
const AnyVersion int64 = -1

// Store reads and changes jobs in Postgres.
type Store struct {
	pool   *pgxpool.Pool
	queue  *river.Client[pgx.Tx]
	policy Policy
	now    func() time.Time
}

// NewStore returns a store that copies policy onto each job it offers.
func NewStore(pool *pgxpool.Pool, policy Policy) (*Store, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	queue, err := river.NewClient(riverpgxv5.New(pool), &river.Config{}) // inserts only
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, queue: queue, policy: policy, now: time.Now}, nil
}

// time is now, at the precision Postgres keeps.
func (s *Store) time() time.Time { return s.now().UTC().Truncate(time.Microsecond) }

// env collects what the rules need for one command, and fixes the time for it.
func (s *Store) env(ctx context.Context, q querier, before Snapshot, actor Actor, cmd Command) (env, error) {
	e := env{now: s.time(), policy: s.policy, newID: uuid.New}
	var err error
	var versions []uuid.UUID
	switch c := cmd.(type) {
	case TakeSandbox:
		e.host, err = loadHost(ctx, q, actor.ID)
		return e, err
	case SendOffers:
		for _, to := range c.To {
			versions = append(versions, to.ListingVersion)
		}
	case SelectOffer:
		for _, o := range before.Offers {
			versions = append(versions, o.ListingVersion)
		}
	default:
		return e, nil
	}
	e.listings, err = loadListings(ctx, q, versions)
	return e, err
}

// CreateDraft starts a job. Nobody but the user can see it until it is offered.
func (s *Store) CreateDraft(ctx context.Context, user uuid.UUID, location, summary string) (Job, error) {
	if summary == "" || (location != "platform" && location != "user") {
		return Job{}, ErrInvalid
	}
	id := uuid.New()
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO jobs (id, user_account_id, state, location, shared_summary, policy)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			id, user, Draft, location, summary, s.policy); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO job_events (job_id, seq, type, actor, data, at) VALUES ($1, 0, 'created', $2, '{}', $3)`,
			id, Actor{RoleUser, user}.String(), s.time())
		return err
	})
	if err != nil {
		return Job{}, err
	}
	snap, err := load(ctx, s.pool, id, false)
	return snap.Job, err
}

// Get returns a job to the user who owns it.
func (s *Store) Get(ctx context.Context, user, id uuid.UUID) (Snapshot, error) {
	snap, err := load(ctx, s.pool, id, false)
	if err == nil && snap.Job.UserAccountID != user {
		return Snapshot{}, ErrNotFound
	}
	return snap, err
}

// Transition applies one command to a job in one transaction: the change, its
// event, the handler feed and the follow-up tasks are saved together or not at
// all. No other code may write a job.
//
// Locks are taken in a fixed order, job then sandbox then feed counters, so two
// transitions cannot deadlock.
func (s *Store) Transition(ctx context.Context, id uuid.UUID, expectedVersion int64, actor Actor, cmd Command) (Job, error) {
	var job Job
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		before, err := load(ctx, tx, id, true)
		if err != nil {
			return err
		}
		e, err := s.env(ctx, tx, before, actor, cmd)
		if err != nil {
			return err
		}
		d, err := decide(before, actor, cmd, e)
		if err != nil {
			return err
		}
		// After decide, so that a stranger never learns the version is stale.
		if expectedVersion != AnyVersion && expectedVersion != before.Job.Version {
			return ErrStaleVersion
		}
		job = d.Job
		if !d.changed {
			return saveClaim(ctx, tx, id, d.Claim)
		}
		d.Job.Version++
		job = d.Job
		if err := save(ctx, tx, before, d.Snapshot); err != nil {
			return err
		}
		if err := s.record(ctx, tx, before.Job, d, actor, cmd); err != nil {
			return err
		}
		if d.Job.AccessEpoch != before.Job.AccessEpoch {
			if err := publishAccess(ctx, tx, d.Job); err != nil {
				return err
			}
		}
		return s.enqueue(ctx, tx, d.tasks)
	})
	return job, err
}

// FundingGate decides whether a hire may go ahead. How it does so, and whether
// money is involved, is outside this package. It may be asked twice about the
// same offer.
type FundingGate interface {
	Authorize(ctx context.Context, job, offer uuid.UUID) (ref string, err error)
}

// SelectOffer hires the handler behind an accepted offer, once gate approves.
func (s *Store) SelectOffer(ctx context.Context, gate FundingGate, id uuid.UUID, expectedVersion int64, user, offer uuid.UUID) (Job, error) {
	actor := Actor{RoleUser, user}
	snap, err := load(ctx, s.pool, id, false)
	if err != nil {
		return Job{}, err
	}
	// Don't bother the gate with a hire that would be refused anyway.
	cmd := SelectOffer{Offer: offer}
	e, err := s.env(ctx, s.pool, snap, actor, cmd)
	if err != nil {
		return Job{}, err
	}
	if _, err := decide(snap, actor, cmd, e); err != nil {
		return Job{}, err
	}
	// The gate may use the network, so it runs outside the transaction.
	ref, err := gate.Authorize(ctx, id, offer)
	if err != nil {
		return Job{}, fmt.Errorf("funding: %w", err)
	}
	return s.Transition(ctx, id, expectedVersion, actor, SelectOffer{Offer: offer, FundingRef: ref})
}

// TakeNext gives a host one waiting sandbox that it may run. It returns nil when
// there is none.
func (s *Store) TakeNext(ctx context.Context, host uuid.UUID) (*Sandbox, error) {
	// No lock here: Transition takes them in the right order and settles races. It
	// also checks again that this host may run the job.
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.job_id FROM sandboxes s
		JOIN jobs j ON j.id = s.job_id
		JOIN hosts h ON h.id = $1 AND h.location = j.location
		  AND (h.owner_account_id IS NULL OR h.owner_account_id = j.user_account_id)
		WHERE s.host_id IS NULL AND s.observed = 'requested' AND NOT j.on_hold
		ORDER BY j.created_at LIMIT 10`, host)
	if err != nil {
		return nil, err
	}
	type candidate struct{ Sandbox, Job uuid.UUID }
	waiting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return nil, err
	}
	for _, c := range waiting {
		_, err := s.Transition(ctx, c.Job, AnyVersion, Actor{RoleHost, host}, TakeSandbox{c.Sandbox})
		if errors.Is(err, ErrNotAllowed) {
			continue // another host was faster, or the job was closed
		}
		if err != nil {
			return nil, err
		}
		snap, err := load(ctx, s.pool, c.Job, false)
		return snap.Sandbox, err
	}
	return nil, nil
}

// HostSandboxes lists what a host should be running, for it to compare with
// what it has.
func (s *Store) HostSandboxes(ctx context.Context, host uuid.UUID) ([]Sandbox, error) {
	rows, err := s.pool.Query(ctx, selectSandbox+` WHERE host_id = $1 AND observed <> 'destroyed' ORDER BY id`, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanSandbox)
}

func loadHost(ctx context.Context, q querier, id uuid.UUID) (*Host, error) {
	rows, err := q.Query(ctx, `SELECT id, location, owner_account_id FROM hosts WHERE id = $1`, id)
	if err != nil {
		return nil, err
	}
	return optional(pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Host]))
}

func loadListings(ctx context.Context, q querier, versions []uuid.UUID) (map[uuid.UUID]Listing, error) {
	rows, err := q.Query(ctx, `
		SELECT v.id, l.handler_id, v.image_digest, v.egress_policy
		FROM listing_versions v JOIN listings l ON l.id = v.listing_id WHERE v.id = ANY($1)`, versions)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Listing])
	listings := make(map[uuid.UUID]Listing, len(all))
	for _, l := range all {
		listings[l.ID] = l
	}
	return listings, err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const selectSandbox = `
	SELECT id, job_id, host_id, host_generation, desired, observed, attempt, driver_ref,
	       image_digest, egress_policy, retain_until, destroyed_at
	FROM sandboxes`

func scanSandbox(row pgx.CollectableRow) (Sandbox, error) {
	var sb Sandbox
	err := row.Scan(&sb.ID, &sb.JobID, &sb.HostID, &sb.HostGeneration, &sb.Desired, &sb.Observed, &sb.Attempt,
		&sb.DriverRef, &sb.ImageDigest, &sb.EgressPolicy, &sb.RetainUntil, &sb.DestroyedAt)
	return sb, err
}

func load(ctx context.Context, q querier, id uuid.UUID, lock bool) (Snapshot, error) {
	var forUpdate, forUpdateJob string
	if lock {
		forUpdate, forUpdateJob = " FOR UPDATE", " FOR UPDATE OF j"
	}
	var s Snapshot
	j := &s.Job
	err := q.QueryRow(ctx, `
		SELECT j.id, j.user_account_id, j.listing_version, j.handler_id, j.state, j.version, j.outcome,
		       j.fault_party, j.round, j.on_hold, j.location, j.shared_summary, j.funding_ref, j.policy,
		       j.deadline_at, j.remaining, j.phase_due_at, j.phase_remaining,
		       j.access_open, j.access_epoch, j.cut_epoch, j.settled_at
		FROM jobs j
		WHERE j.id = $1`+forUpdateJob, id).Scan(
		&j.ID, &j.UserAccountID, &j.ListingVersion, &j.HandlerID, &j.State, &j.Version, &j.Outcome,
		&j.Fault, &j.Round, &j.OnHold, &j.Location, &j.SharedSummary, &j.FundingRef, &j.Policy,
		&j.Work.Due, &j.Work.Left, &j.Phase.Due, &j.Phase.Left,
		&j.AccessOpen, &j.AccessEpoch, &j.CutEpoch, &j.SettledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, err
	}

	rows, err := q.Query(ctx, selectSandbox+` WHERE job_id = $1 AND purpose = 'work'`+forUpdate, id)
	if err != nil {
		return s, err
	}
	if s.Sandbox, err = optional(pgx.CollectExactlyOneRow(rows, scanSandbox)); err != nil {
		return s, err
	}
	rows, err = q.Query(ctx, `
		SELECT id, handler_id, listing_version, state, expires_at FROM offers WHERE job_id = $1 ORDER BY id`, id)
	if err != nil {
		return s, err
	}
	if s.Offers, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Offer]); err != nil {
		return s, err
	}
	rows, err = q.Query(ctx, `
		SELECT file_count, size_bytes, root_hash, confirmed_at FROM input_manifests WHERE job_id = $1`, id)
	if err != nil {
		return s, err
	}
	if s.Inputs, err = optional(pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Inputs])); err != nil {
		return s, err
	}
	rows, err = q.Query(ctx, `
		SELECT a.file_count, a.size_bytes, a.root_hash, c.passed
		FROM artifacts a LEFT JOIN check_runs c USING (job_id, round)
		WHERE a.job_id = $1 AND a.round = $2`, id, j.Round)
	if err != nil {
		return s, err
	}
	if s.Artifact, err = optional(pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Artifact])); err != nil {
		return s, err
	}
	rows, err = q.Query(ctx, `SELECT worker, expires_at FROM claims WHERE job_id = $1`, id)
	if err != nil {
		return s, err
	}
	s.Claim, err = optional(pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Claim]))
	return s, err
}

func optional[T any](v T, err error) (*T, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &v, err
}

func save(ctx context.Context, tx pgx.Tx, before, after Snapshot) error {
	j := after.Job
	b := &pgx.Batch{}
	b.Queue(`
		UPDATE jobs SET handler_id = $2, state = $3, version = $4, outcome = $5, fault_party = $6,
		  round = $7, on_hold = $8, funding_ref = $9, policy = $10, deadline_at = $11, remaining = $12,
		  phase_due_at = $13, phase_remaining = $14, access_epoch = $15, cut_epoch = $16, settled_at = $17,
		  access_open = $18, listing_version = $19
		WHERE id = $1`,
		j.ID, j.HandlerID, j.State, j.Version, j.Outcome, j.Fault, j.Round, j.OnHold, j.FundingRef, j.Policy,
		j.Work.Due, j.Work.Left, j.Phase.Due, j.Phase.Left, j.AccessEpoch, j.CutEpoch, j.SettledAt, j.AccessOpen,
		j.ListingVersion)
	if sb := after.Sandbox; sb != nil {
		b.Queue(`
			INSERT INTO sandboxes (id, job_id, host_id, host_generation, desired, observed, attempt, driver_ref,
			  image_digest, egress_policy, retain_until, destroyed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (id) DO UPDATE SET host_id = $3, host_generation = $4, desired = $5, observed = $6,
			  attempt = $7, driver_ref = $8, retain_until = $11, destroyed_at = $12`,
			sb.ID, sb.JobID, sb.HostID, sb.HostGeneration, sb.Desired, sb.Observed, sb.Attempt, sb.DriverRef,
			sb.ImageDigest, sb.EgressPolicy, sb.RetainUntil, sb.DestroyedAt)
	}
	for _, o := range after.Offers {
		if slices.Contains(before.Offers, o) {
			continue
		}
		b.Queue(`
			INSERT INTO offers (id, job_id, handler_id, listing_version, state, expires_at) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (id) DO UPDATE SET state = $5, expires_at = $6`,
			o.ID, j.ID, o.HandlerID, o.ListingVersion, o.State, o.ExpiresAt)
	}
	if in := after.Inputs; in != nil {
		b.Queue(`
			INSERT INTO input_manifests (job_id, file_count, size_bytes, root_hash, confirmed_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (job_id) DO UPDATE SET confirmed_at = $5`,
			j.ID, in.FileCount, in.SizeBytes, in.RootHash, in.ConfirmedAt)
	}
	// A failed check moves on to the next round and drops the artifact from the
	// snapshot, so the verdict is saved from the event below rather than here.
	if a := after.Artifact; a != nil {
		b.Queue(`
			INSERT INTO artifacts (job_id, round, file_count, size_bytes, root_hash) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING`, j.ID, j.Round, a.FileCount, a.SizeBytes, a.RootHash)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	return saveClaim(ctx, tx, j.ID, after.Claim)
}

func saveClaim(ctx context.Context, tx pgx.Tx, job uuid.UUID, c *Claim) error {
	if c == nil {
		_, err := tx.Exec(ctx, `DELETE FROM claims WHERE job_id = $1`, job)
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO claims (job_id, worker, expires_at) VALUES ($1, $2, $3)
		ON CONFLICT (job_id) DO UPDATE SET worker = $2, expires_at = $3`, job, c.Worker, c.ExpiresAt)
	return err
}

// record appends the job event and the handler feed. Events never hold
// summaries, names or anything from inside a sandbox.
func (s *Store) record(ctx context.Context, tx pgx.Tx, before Job, d decision, actor Actor, cmd Command) error {
	data := map[string]any{"from": before.State, "to": d.Job.State, "round": before.Round}
	switch c := cmd.(type) {
	case checked:
		data["passed"] = c.Passed
		if _, err := tx.Exec(ctx, `
			INSERT INTO check_runs (job_id, round, passed) VALUES ($1, $2, $3)`,
			before.ID, before.Round, c.Passed); err != nil {
			return err
		}
	case accessCut:
		data["machine_stopped"] = c.MachineStopped
	case ReportSandbox:
		data["observed"] = c.Observed
	case SetHold:
		data["on"] = c.On
	case AnswerOffer:
		data["accept"] = c.Accept
	}
	if before.Outcome == nil && d.Job.Outcome != nil {
		data["outcome"] = *d.Job.Outcome
		if d.Job.Fault != nil {
			data["fault"] = *d.Job.Fault
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO job_events (job_id, seq, type, actor, data, at) VALUES ($1, $2, $3, $4, $5, $6)`,
		d.Job.ID, d.Job.Version, cmd.name(), actor.String(), data, d.env.now); err != nil {
		return err
	}
	return appendFeed(ctx, tx, d.Job.ID, d.feed)
}

func appendFeed(ctx context.Context, tx pgx.Tx, job uuid.UUID, items []feedItem) error {
	// Counters are always locked in the same order.
	slices.SortStableFunc(items, func(a, b feedItem) int {
		return cmp.Compare(a.handler.String(), b.handler.String())
	})
	for _, it := range items {
		if _, err := tx.Exec(ctx, `
			WITH next AS (
			  INSERT INTO feed_counters (handler_id, last_seq) VALUES ($1, 1)
			  ON CONFLICT (handler_id) DO UPDATE SET last_seq = feed_counters.last_seq + 1
			  RETURNING last_seq)
			INSERT INTO handler_feed (handler_id, seq, job_id, type)
			SELECT $1, last_seq, $2, $3 FROM next`, it.handler, job, it.kind); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) enqueue(ctx context.Context, tx pgx.Tx, tasks []task) error {
	if len(tasks) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(tasks))
	for i, t := range tasks {
		params[i].Args = t.args
		if !t.at.IsZero() {
			params[i].InsertOpts = &river.InsertOpts{ScheduledAt: t.at}
		}
	}
	_, err := s.queue.InsertManyTx(ctx, tx, params)
	return err
}
