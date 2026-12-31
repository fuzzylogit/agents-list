package access

import (
	"context"
	"errors"
	"time"
)

// How this package ends access when the source says so:
//
// Three parts enforce it independently: the Gateway, where handlers connect,
// the Endpoint, which joins a handler's session to the job's VM, and the
// outbound proxy. Each keeps its own Table of current access numbers, fed by a
// Source. The Controller, in the control plane, asks each to confirm, and has
// the machine stopped if one doesn't answer in time. Its rules are in policy.go.

// Part is something that enforces access. Confirm returns nil only once the
// part has ended everything it holds for the job, up to and including epoch.
type Part interface {
	Confirm(ctx context.Context, jobID string, epoch int64) error
}

var (
	ErrNotReady = errors.New("access state is not known")
	ErrRefused  = errors.New("access refused")
	ErrLimit    = errors.New("too many connections for this job")
)

// elapsed is the time since t by whichever clock moved further. Go's monotonic
// clock can stop while a computer sleeps, and the wall clock can be set back.
func elapsed(t time.Time) time.Duration {
	now := time.Now()
	return max(now.Sub(t), now.Round(0).Sub(t.Round(0)))
}
