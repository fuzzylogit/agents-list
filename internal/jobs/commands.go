package jobs

import (
	"time"

	"github.com/google/uuid"
)

// Role is the kind of caller behind a command.
type Role string

const (
	RoleUser    Role = "user"
	RoleHandler Role = "handler"
	RoleHost    Role = "host"
	RoleAdmin   Role = "admin"
	RoleSystem  Role = "system" // our own tasks
)

// Actor is who sends a command. ID is the account, handler, host or staff
// member. It is empty for the system.
type Actor struct {
	Role Role
	ID   uuid.UUID
}

// System is the actor behind tasks and timers.
var System = Actor{Role: RoleSystem}

func (a Actor) String() string {
	if a.Role == RoleSystem {
		return string(a.Role)
	}
	return string(a.Role) + ":" + a.ID.String()
}

// Command is a request to change a job. The set is closed: decide handles each
// one, and nothing else can change a job.
type Command interface {
	name() string
	roles() []Role
}

type (
	// SendOffers offers a draft to one or more handlers.
	SendOffers struct{ To []OfferTo }
	// OfferTo names a handler and the version of its listing that it is hired for.
	OfferTo struct{ Handler, ListingVersion uuid.UUID }
	// AnswerOffer is a handler taking or declining its offer.
	AnswerOffer struct{ Accept bool }
	// SelectOffer picks one accepted offer. Service.SelectOffer sends it after
	// the FundingGate has approved.
	SelectOffer struct {
		Offer      uuid.UUID
		FundingRef string
	}
	// TakeSandbox is a host taking on a requested sandbox.
	TakeSandbox struct{ Sandbox uuid.UUID }
	// ReportSandbox is a host saying what state a sandbox is in.
	ReportSandbox struct {
		Sandbox    uuid.UUID
		Generation int64
		Observed   Observed
		DriverRef  string
		Inputs     *Manifest // required with the first Ready
	}
	// ReportCreateFailed is a host saying that one attempt to create failed.
	ReportCreateFailed struct {
		Sandbox    uuid.UUID
		Generation int64
		Attempt    int
	}
	// ConfirmInputs is the user agreeing that these files are all the agent may
	// see. The hash ties the answer to what the user was shown.
	ConfirmInputs struct{ RootHash string }
	// ClaimJob takes the work lease for one connector worker.
	ClaimJob struct{ Worker string }
	// Heartbeat keeps the lease.
	Heartbeat struct{ Worker string }
	// Submit ends the round and hands over the work.
	Submit struct{ Worker string }
	// Abandon is the handler giving up.
	Abandon struct{}
	// Accept, Revise and Dispute are the user's answers to checked work.
	Accept  struct{}
	Revise  struct{}
	Dispute struct{}
	// Cancel ends a job early.
	Cancel struct{}
	// Resolve records an admin's decision on a dispute.
	Resolve struct {
		Outcome Outcome
		Fault   Party
	}
	// SetHold turns the admin hold on or off.
	SetHold struct{ On bool }
	// DeleteSandbox is the user choosing not to keep a closed job's sandbox.
	DeleteSandbox struct{}

	// The commands below come from tasks.

	// accessCut says that a cut-off is confirmed. MachineStopped is true if that
	// took stopping the machine, whether or not its host has noticed.
	accessCut struct {
		Epoch          int64
		MachineStopped bool
	}
	exported struct {
		Round    int
		Manifest Manifest
	}
	exportRejected struct{ Round int }
	checked        struct {
		Round  int
		Passed bool
	}
	clockFired struct {
		Clock string
		Due   time.Time
	}
	retentionEnded struct{ Until time.Time }
	settled        struct{}
)

func (SendOffers) name() string         { return "offers_sent" }
func (AnswerOffer) name() string        { return "offer_answered" }
func (SelectOffer) name() string        { return "offer_selected" }
func (TakeSandbox) name() string        { return "sandbox_taken" }
func (ReportSandbox) name() string      { return "sandbox_reported" }
func (ReportCreateFailed) name() string { return "sandbox_create_failed" }
func (ConfirmInputs) name() string      { return "inputs_confirmed" }
func (ClaimJob) name() string           { return "claimed" }
func (Heartbeat) name() string          { return "heartbeat" }
func (Submit) name() string             { return "submitted" }
func (Abandon) name() string            { return "abandoned" }
func (Accept) name() string             { return "accepted" }
func (Revise) name() string             { return "revision_requested" }
func (Dispute) name() string            { return "disputed" }
func (Cancel) name() string             { return "cancelled" }
func (Resolve) name() string            { return "dispute_resolved" }
func (SetHold) name() string            { return "hold_changed" }
func (DeleteSandbox) name() string      { return "sandbox_delete_requested" }
func (accessCut) name() string          { return "access_cut" }
func (exported) name() string           { return "exported" }
func (exportRejected) name() string     { return "export_rejected" }
func (checked) name() string            { return "checked" }
func (clockFired) name() string         { return "clock_fired" }
func (retentionEnded) name() string     { return "retention_ended" }
func (settled) name() string            { return "settled" }

func (SendOffers) roles() []Role         { return []Role{RoleUser} }
func (AnswerOffer) roles() []Role        { return []Role{RoleHandler} }
func (SelectOffer) roles() []Role        { return []Role{RoleUser} }
func (TakeSandbox) roles() []Role        { return []Role{RoleHost} }
func (ReportSandbox) roles() []Role      { return []Role{RoleHost} }
func (ReportCreateFailed) roles() []Role { return []Role{RoleHost} }
func (ConfirmInputs) roles() []Role      { return []Role{RoleUser} }
func (ClaimJob) roles() []Role           { return []Role{RoleHandler} }
func (Heartbeat) roles() []Role          { return []Role{RoleHandler} }
func (Submit) roles() []Role             { return []Role{RoleHandler} }
func (Abandon) roles() []Role            { return []Role{RoleHandler} }
func (Accept) roles() []Role             { return []Role{RoleUser} }
func (Revise) roles() []Role             { return []Role{RoleUser} }
func (Dispute) roles() []Role            { return []Role{RoleUser} }
func (Cancel) roles() []Role             { return []Role{RoleUser, RoleAdmin} }
func (Resolve) roles() []Role            { return []Role{RoleAdmin} }
func (SetHold) roles() []Role            { return []Role{RoleAdmin} }
func (DeleteSandbox) roles() []Role      { return []Role{RoleUser} }
func (accessCut) roles() []Role          { return []Role{RoleSystem} }
func (exported) roles() []Role           { return []Role{RoleSystem} }
func (exportRejected) roles() []Role     { return []Role{RoleSystem} }
func (checked) roles() []Role            { return []Role{RoleSystem} }
func (clockFired) roles() []Role         { return []Role{RoleSystem} }
func (retentionEnded) roles() []Role     { return []Role{RoleSystem} }
func (settled) roles() []Role            { return []Role{RoleSystem} }
