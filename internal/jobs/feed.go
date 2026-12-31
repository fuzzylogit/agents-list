package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// FeedEvent tells a handler that something happened to a job. It carries no
// detail: the handler reads the job for that.
type FeedEvent struct {
	Seq   int64
	JobID uuid.UUID
	Type  string
}

// feedPoll is how often a waiting reader looks again. The target is delivery
// within 5 seconds.
const feedPoll = 500 * time.Millisecond

// ReadFeed returns up to limit events after a position, oldest first. If there
// are none it waits, up to the given time. A handler that saves its position
// only after handling an event sees each one at least once.
func (s *Store) ReadFeed(ctx context.Context, handler uuid.UUID, after int64, limit int, wait time.Duration) ([]FeedEvent, error) {
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	poll := time.NewTicker(feedPoll)
	defer poll.Stop()
	for {
		rows, err := s.pool.Query(ctx, `
			SELECT seq, job_id, type FROM handler_feed
			WHERE handler_id = $1 AND seq > $2 ORDER BY seq LIMIT $3`, handler, after, limit)
		if err != nil {
			return nil, err
		}
		events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[FeedEvent])
		if err != nil || len(events) > 0 {
			return events, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return nil, nil
		case <-poll.C:
		}
	}
}

// HandlerJob is what a handler may see of a job. The fields after Summary are
// nil unless this handler was hired.
type HandlerJob struct {
	JobID      uuid.UUID
	OfferID    uuid.UUID
	OfferState OfferState
	ExpiresAt  time.Time
	Summary    string
	State      *State
	Round      *int
	AccessOpen *bool // a worker that took over waits for this
	DeadlineAt *time.Time
	Outcome    *Outcome
}

// HandlerJob returns a job that was offered to this handler.
func (s *Store) HandlerJob(ctx context.Context, handler, job uuid.UUID) (HandlerJob, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT job_id, offer_id, offer_state, expires_at, shared_summary, job_state, round, access_open, deadline_at, outcome
		FROM handler_jobs WHERE handler_id = $1 AND job_id = $2`, handler, job)
	if err != nil {
		return HandlerJob{}, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[HandlerJob])
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}
