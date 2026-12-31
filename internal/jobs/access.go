package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/fuzzylogit/agents-list/internal/access"
)

// accessChannel is the Postgres channel that carries access changes. A message
// is delivered only if the transaction that made the change commits.
const accessChannel = "job_access"

// heartbeat is how long a watch stays quiet before it checks its connection and
// tells the reader that it is still there. The interface promises 5 seconds, and
// the check itself may take up to pingLimit.
const (
	heartbeat = 3 * time.Second
	pingLimit = time.Second
)

// AccessSource publishes each job's access number from the store.
type AccessSource struct{ Store *Store }

var _ access.Source = AccessSource{}

func publishAccess(ctx context.Context, tx pgx.Tx, j Job) error {
	msg, err := json.Marshal(access.Update{JobID: j.ID.String(), Epoch: j.AccessEpoch, Active: j.AccessOpen})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, accessChannel, string(msg))
	return err
}

// Snapshot lists the jobs with open access, and those whose last cut-off nobody
// has confirmed yet.
func (a AccessSource) Snapshot(ctx context.Context) ([]access.Update, error) {
	rows, err := a.Store.pool.Query(ctx, `
		SELECT id::text, access_epoch, access_open FROM jobs
		WHERE access_open OR cut_epoch < access_epoch`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[access.Update])
}

// Watch sends every access change that commits after it returns.
func (a AccessSource) Watch(ctx context.Context) (<-chan access.Update, error) {
	pooled, err := a.Store.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	// Taken out of the pool, because a listening connection must not be reused.
	conn := pooled.Hijack()
	shut := func() { _ = conn.Close(context.WithoutCancel(ctx)) }
	if _, err := conn.Exec(ctx, `LISTEN `+accessChannel); err != nil {
		shut()
		return nil, err
	}
	updates := make(chan access.Update)
	go func() {
		defer close(updates)
		defer shut()
		for {
			quiet, cancel := context.WithTimeout(ctx, heartbeat)
			n, err := conn.WaitForNotification(quiet)
			timedOut := errors.Is(quiet.Err(), context.DeadlineExceeded)
			cancel()
			var u access.Update // empty, so a heartbeat unless there is news
			if err != nil {
				if ctx.Err() != nil || !timedOut || !alive(ctx, conn) {
					return
				}
			} else if json.Unmarshal([]byte(n.Payload), &u) != nil {
				return // not ours; the reader starts again from a snapshot
			}
			select {
			case updates <- u:
			case <-ctx.Done():
				return
			}
		}
	}()
	return updates, nil
}

func alive(ctx context.Context, conn *pgx.Conn) bool {
	ctx, cancel := context.WithTimeout(ctx, pingLimit)
	defer cancel()
	return conn.Ping(ctx) == nil
}

// Current reads one job's committed access number. It is the Controller's
// Current, so that a late repeat can't stop a machine that is in use again.
func (a AccessSource) Current(ctx context.Context, jobID string) (access.Update, error) {
	u := access.Update{JobID: jobID}
	err := a.Store.pool.QueryRow(ctx, `SELECT access_epoch, access_open FROM jobs WHERE id = $1`, jobID).
		Scan(&u.Epoch, &u.Active)
	return u, err
}

type controller struct{ c *access.Controller }

// NewAccessControl returns the real AccessControl. The Controller owns the
// 4-second limit, the alarm and the order to stop the machine.
func NewAccessControl(c *access.Controller) AccessControl { return controller{c} }

func (a controller) Update(ctx context.Context, job uuid.UUID, epoch int64, open bool) (bool, error) {
	return a.c.Update(ctx, job.String(), epoch, open)
}
