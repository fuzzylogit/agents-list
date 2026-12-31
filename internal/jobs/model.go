// Package jobs owns the lifecycle of a job: its state machine, the tasks that
// follow each change, and the feed that tells handlers about it.
//
// The rules live in decide.go as a pure function. Store.Transition is the only
// code that writes them to Postgres.
package jobs

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
)

// State is where a job is in its lifecycle.
type State string

const (
	Draft        State = "draft"
	Offered      State = "offered"
	Funded       State = "funded"
	Provisioning State = "provisioning"
	Active       State = "active"
	Submitted    State = "submitted"
	Disputed     State = "disputed"
	Closed       State = "closed"
)

// transitions lists every legal change of state. Anything else is refused.
var transitions = map[State][]State{
	Draft:        {Offered, Closed},
	Offered:      {Funded, Closed},
	Funded:       {Provisioning, Closed},
	Provisioning: {Active, Closed},
	Active:       {Submitted, Closed},
	Submitted:    {Active, Disputed, Closed},
	Disputed:     {Closed},
}

// Outcome says how a closed job ended.
type Outcome string

const (
	OutcomeAccepted  Outcome = "accepted"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeExpired   Outcome = "expired"
	OutcomeFailed    Outcome = "failed"
	OutcomeSplit     Outcome = "split"
)

// Party is who caused an outcome. NoParty means nobody did.
type Party string

const (
	NoParty       Party = ""
	PartyUser     Party = "user"
	PartyHandler  Party = "handler"
	PartyPlatform Party = "platform"
)

// Observed is the state of a sandbox as its host reports it.
type Observed string

const (
	Requested      Observed = "requested"
	Creating       Observed = "creating"
	AwaitingInputs Observed = "awaiting_inputs"
	Ready          Observed = "ready"
	Frozen         Observed = "frozen"
	Destroying     Observed = "destroying"
	Destroyed      Observed = "destroyed"
)

// Desired is the state the control plane wants a sandbox to be in.
type Desired string

const (
	WantReady     Desired = "ready"
	WantFrozen    Desired = "frozen"
	WantDestroyed Desired = "destroyed"
)

// observations lists the reports a host may make from each sandbox state.
// A sandbox can vanish at any time, so Destroyed is legal from all of them.
var observations = map[Observed][]Observed{
	Requested:      {Creating, Destroying, Destroyed},
	Creating:       {AwaitingInputs, Destroying, Destroyed},
	AwaitingInputs: {Ready, Destroying, Destroyed},
	Ready:          {Frozen, Destroying, Destroyed},
	Frozen:         {Ready, Destroying, Destroyed},
	Destroying:     {Destroyed},
}

// OfferState is where one handler's offer stands.
type OfferState string

const (
	OfferPending   OfferState = "pending"
	OfferAccepted  OfferState = "accepted"
	OfferDeclined  OfferState = "declined"
	OfferExpired   OfferState = "expired"
	OfferWithdrawn OfferState = "withdrawn"
	OfferWon       OfferState = "won"
)

// Errors that callers can act on. The API will turn them into stable codes.
var (
	// ErrNotFound also covers a job that belongs to somebody else, so that the
	// answer does not reveal that the job exists.
	ErrNotFound     = errors.New("job not found")
	ErrStaleVersion = errors.New("job has changed since it was read")
	ErrNotAllowed   = errors.New("not allowed in the current state")
	ErrOnHold       = errors.New("job is on hold")
	ErrInvalid      = errors.New("invalid command")
	ErrFenced       = errors.New("host no longer owns this sandbox")
	ErrClaimed      = errors.New("another worker holds this job")
	ErrNoRounds     = errors.New("no revision rounds remain")
	// ErrNotYet asks the task runner to try again shortly. It is not a failure.
	ErrNotYet = errors.New("not ready yet")
)

// Clock is a time limit that can be paused. While it runs, Due is set. While it
// is paused, Left is set. When it is off, both are nil.
type Clock struct {
	Due  *time.Time
	Left *time.Duration
}

func startClock(now time.Time, d time.Duration) Clock {
	due := now.Add(d)
	return Clock{Due: &due}
}

func (c Clock) paused(now time.Time) Clock {
	if c.Due == nil {
		return c
	}
	left := max(c.Due.Sub(now), 0)
	return Clock{Left: &left}
}

func (c Clock) resumed(now time.Time) Clock {
	if c.Left == nil {
		return c
	}
	return startClock(now, *c.Left)
}

// Job is one row of the jobs table.
type Job struct {
	ID             uuid.UUID
	UserAccountID  uuid.UUID
	HandlerID      *uuid.UUID // set when funded
	ListingVersion *uuid.UUID // the winning offer's, also set when funded
	State          State
	Version        int64
	Outcome        *Outcome // set only when closed
	Fault          *Party
	Round          int
	OnHold         bool
	Location       string // platform | user
	SharedSummary  string
	FundingRef     *string
	Policy         Policy
	Work           Clock // the handler's working time, kept across rounds
	Phase          Clock // the limit on the current wait, whatever it is
	AccessOpen     bool  // whether the hired handler may be connected
	AccessEpoch    int64 // the access number, raised each time access opens or closes
	CutEpoch       int64 // the newest epoch whose cut-off was confirmed
	SettledAt      *time.Time
}

// working reports whether the handler may work on the job. Access can still be
// closed for a moment then, until the last cut-off has been confirmed.
func (j Job) working() bool { return j.State == Active && !j.OnHold }

// Offer is one handler's chance to take a job.
type Offer struct {
	ID             uuid.UUID
	HandlerID      uuid.UUID
	ListingVersion uuid.UUID // one of this handler's own
	State          OfferState
	ExpiresAt      time.Time
}

func (o Offer) open() bool { return o.State == OfferPending || o.State == OfferAccepted }

// Listing is one version of what a handler offers. Versions never change.
type Listing struct {
	ID           uuid.UUID
	HandlerID    uuid.UUID
	ImageDigest  string
	EgressPolicy []byte
}

// Sandbox is the virtual machine for one job.
type Sandbox struct {
	ID             uuid.UUID
	JobID          uuid.UUID
	HostID         *uuid.UUID
	HostGeneration int64
	Desired        Desired
	Observed       Observed
	Attempt        int // which try at creating it this is, from 1
	DriverRef      string
	ImageDigest    string
	EgressPolicy   []byte
	RetainUntil    *time.Time
	DestroyedAt    *time.Time
}

// Host is a machine that runs sandboxes.
type Host struct {
	ID       uuid.UUID
	Location string     // platform | user
	Owner    *uuid.UUID // the account whose machine it is; nil for ours
}

// mayRun keeps a job for our servers off other people's machines, and a job for
// a user's own machine off everybody else's.
func (h Host) mayRun(j Job) bool {
	if h.Location != j.Location {
		return false
	}
	if h.Location == "user" {
		return h.Owner != nil && *h.Owner == j.UserAccountID
	}
	return h.Owner == nil
}

// Manifest describes a set of files without naming any of them.
type Manifest struct {
	FileCount int64
	SizeBytes int64
	RootHash  string
}

func (m Manifest) valid() bool {
	return m.FileCount >= 0 && m.SizeBytes >= 0 && m.RootHash != ""
}

// Inputs is the manifest of what the host loaded into the sandbox.
type Inputs struct {
	Manifest
	ConfirmedAt *time.Time
}

// Artifact is the export of the current round.
type Artifact struct {
	Manifest
	ChecksPassed *bool // nil until the checks have run
}

// Claim is a connector worker's lease on a job.
type Claim struct {
	Worker    string
	ExpiresAt time.Time
}

// Snapshot is everything the rules need to know about a job. The store loads it
// under a row lock.
type Snapshot struct {
	Job      Job
	Offers   []Offer
	Sandbox  *Sandbox
	Inputs   *Inputs
	Artifact *Artifact // current round only
	Claim    *Claim
}

func (s Snapshot) clone() Snapshot {
	s.Offers = slices.Clone(s.Offers)
	s.Sandbox = clonePtr(s.Sandbox)
	s.Inputs = clonePtr(s.Inputs)
	s.Artifact = clonePtr(s.Artifact)
	s.Claim = clonePtr(s.Claim)
	return s
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (s Snapshot) reviewable() bool {
	return s.Job.State == Submitted && s.Artifact != nil &&
		s.Artifact.ChecksPassed != nil && *s.Artifact.ChecksPassed
}
