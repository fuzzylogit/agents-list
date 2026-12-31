package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
)

const (
	clockWork  = "work"
	clockPhase = "phase"
)

// The follow-up tasks. Each may run more than once, so each one checks where
// the job stands before it acts, and passes a stable key to whatever it calls.
type (
	// UpdateAccess tells the gateway and the job endpoint about a new epoch.
	UpdateAccess struct {
		JobID uuid.UUID `json:"job_id"`
		Epoch int64     `json:"epoch"`
	}
	// ExportArtifact copies the work out of the sandbox.
	ExportArtifact struct {
		JobID uuid.UUID `json:"job_id"`
		Round int       `json:"round"`
	}
	// RunChecks runs the listing's checks on an exported artifact.
	RunChecks struct {
		JobID uuid.UUID `json:"job_id"`
		Round int       `json:"round"`
	}
	// FireClock ends a time limit. It does nothing if the limit has moved.
	FireClock struct {
		JobID uuid.UUID `json:"job_id"`
		Clock string    `json:"clock"`
		Due   time.Time `json:"due"`
	}
	// EndRetention deletes a sandbox that was kept after its job closed.
	EndRetention struct {
		JobID uuid.UUID `json:"job_id"`
		Until time.Time `json:"until"`
	}
	// Settle tells the SettlementHook how a job ended.
	Settle struct {
		JobID uuid.UUID `json:"job_id"`
	}
)

// Kind names each task in the queue. Renaming one strands tasks already queued.
func (UpdateAccess) Kind() string   { return "update_access" }
func (ExportArtifact) Kind() string { return "export_artifact" }
func (RunChecks) Kind() string      { return "run_checks" }
func (FireClock) Kind() string      { return "fire_clock" }
func (EndRetention) Kind() string   { return "end_retention" }
func (Settle) Kind() string         { return "settle" }

// accessQueue is only for UpdateAccess, so slow exports and checks cannot delay it.
const accessQueue = "access"

// InsertOpts sends the task to its own queue.
func (UpdateAccess) InsertOpts() river.InsertOpts { return river.InsertOpts{Queue: accessQueue} }

// Queues lists the queues a worker process must serve.
func Queues() map[string]river.QueueConfig {
	return map[string]river.QueueConfig{
		river.QueueDefault: {MaxWorkers: 20},
		accessQueue:        {MaxWorkers: 100}, // they mostly wait for confirmations
	}
}

// ErrArtifactRejected is returned by an Exporter when the work breaks the export
// rules, such as a link that leaves its folder. Any other error means the export
// itself went wrong and is tried again.
var ErrArtifactRejected = errors.New("artifact rejected")

// AccessControl passes the access number to every gateway, every proxy and the
// job endpoint.
//
// With open false it returns nil only once all of this is confirmed for that
// epoch: every gateway has closed the handler's connections, every proxy blocks
// the machine's outbound traffic, and the programs the handler left running are
// stopped, either by the endpoint or because the machine itself is stopped. One
// part's answer is not enough. Export, and access for another worker, wait for it.
//
// The implementation owns the 4-second limit in the design's "Ending access". If a
// confirmation is still missing 4 seconds after the call, it raises an alert and
// stops the machine itself, not through the host. Nothing in this package times
// that. It returns machineStopped true if it stopped the machine, and only once
// the machine is reported stopped. The sandbox then counts as frozen, so access
// stays closed until its host has started it again.
//
// If it returns an error it is called again after a second, for as long as it
// takes. With open true, machineStopped is ignored.
//
// Calls can repeat and can arrive out of order, so a slow "open" may come after a
// newer "close". Every receiver must ignore an epoch lower than the one it holds.
type AccessControl interface {
	Update(ctx context.Context, job uuid.UUID, epoch int64, open bool) (machineStopped bool, err error)
}

// Exporter copies the artifact out of a sandbox, once per job and round. It is
// called only after AccessControl has confirmed the cut-off and the host has
// stopped the sandbox. It must read the disk with OpenStopped, never start it.
type Exporter interface {
	Export(ctx context.Context, sandbox Sandbox, round int) (Manifest, error)
}

// Checker runs automatic checks. A pass is evidence, not proof.
type Checker interface {
	Check(ctx context.Context, job uuid.UUID, round int, artifact Manifest) (passed bool, err error)
}

// SettlementHook hears how each job ended. It may be told twice.
type SettlementHook interface {
	Closed(ctx context.Context, job uuid.UUID, outcome Outcome, fault Party) error
}

// Tasks runs the follow-up tasks.
type Tasks struct {
	Store      *Store
	Access     AccessControl
	Exporter   Exporter
	Checker    Checker
	Settlement SettlementHook
}

// Run does one task. ErrNotYet means it should be tried again shortly.
func (t *Tasks) Run(ctx context.Context, args river.JobArgs) error {
	switch a := args.(type) {
	case UpdateAccess:
		s, err := load(ctx, t.Store.pool, a.JobID, false)
		if err != nil || s.Job.AccessEpoch != a.Epoch {
			return err // a newer epoch has its own task
		}
		open := s.Job.AccessOpen
		stopped, err := t.Access.Update(ctx, a.JobID, a.Epoch, open)
		if err != nil || open {
			return err
		}
		return t.transition(ctx, a.JobID, accessCut{a.Epoch, stopped})

	case ExportArtifact:
		s, err := load(ctx, t.Store.pool, a.JobID, false)
		if err != nil || s.Job.State != Submitted || s.Job.Round != a.Round ||
			s.Job.OnHold || s.Artifact != nil || s.Sandbox.Observed != Frozen { // the end of a hold queues it again
			return err
		}
		m, err := t.Exporter.Export(ctx, *s.Sandbox, a.Round)
		if errors.Is(err, ErrArtifactRejected) {
			return t.transition(ctx, a.JobID, exportRejected{a.Round})
		}
		if err != nil {
			return err
		}
		return t.transition(ctx, a.JobID, exported{a.Round, m})

	case RunChecks:
		s, err := load(ctx, t.Store.pool, a.JobID, false)
		if err != nil || s.Job.State != Submitted || s.Job.Round != a.Round ||
			s.Artifact == nil || s.Artifact.ChecksPassed != nil {
			return err
		}
		passed, err := t.Checker.Check(ctx, a.JobID, a.Round, s.Artifact.Manifest)
		if err != nil {
			return err
		}
		return t.transition(ctx, a.JobID, checked{a.Round, passed})

	case FireClock:
		return t.transition(ctx, a.JobID, clockFired{a.Clock, a.Due})

	case EndRetention:
		return t.transition(ctx, a.JobID, retentionEnded{a.Until})

	case Settle:
		s, err := load(ctx, t.Store.pool, a.JobID, false)
		if err != nil || s.Job.SettledAt != nil {
			return err
		}
		if s.Job.Outcome == nil {
			return ErrNotAllowed
		}
		var fault Party
		if s.Job.Fault != nil {
			fault = *s.Job.Fault
		}
		if err := t.Settlement.Closed(ctx, a.JobID, *s.Job.Outcome, fault); err != nil {
			return err
		}
		return t.transition(ctx, a.JobID, settled{})
	}
	return fmt.Errorf("unknown task %T", args)
}

func (t *Tasks) transition(ctx context.Context, job uuid.UUID, cmd Command) error {
	_, err := t.Store.Transition(ctx, job, AnyVersion, System, cmd)
	return err
}

// Workers returns the River workers for every task.
func (t *Tasks) Workers() *river.Workers {
	w := river.NewWorkers()
	addWorker[UpdateAccess](w, t)
	addWorker[ExportArtifact](w, t)
	addWorker[RunChecks](w, t)
	addWorker[FireClock](w, t)
	addWorker[EndRetention](w, t)
	addWorker[Settle](w, t)
	return w
}

// snooze is the wait before a task that was not ready is tried again.
const snooze = time.Second

func addWorker[A river.JobArgs](w *river.Workers, t *Tasks) {
	river.AddWorker(w, river.WorkFunc(func(ctx context.Context, job *river.Job[A]) error {
		err := t.Run(ctx, job.Args)
		if errors.Is(err, ErrNotYet) {
			return river.JobSnooze(snooze)
		}
		// River waits longer after each failure and gives up in the end. Neither
		// will do for a cut-off, so this one tries again every second for good.
		if err != nil && job.Queue == accessQueue {
			slog.ErrorContext(ctx, "access update failed, trying again", "args", job.Args, "error", err)
			return river.JobSnooze(snooze)
		}
		return err
	}))
}
