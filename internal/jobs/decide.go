package jobs

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
)

// env is what the rules may use from outside the job. Passing it in keeps
// decide free of clocks and randomness.
type env struct {
	now    time.Time
	policy Policy // for new offers only; running jobs use their own copy
	newID  func() uuid.UUID
	host   *Host // the host that sent TakeSandbox, as we know it
	// listings holds the versions that SendOffers names, or those of the job's
	// offers for SelectOffer.
	listings map[uuid.UUID]Listing
}

type feedItem struct {
	handler uuid.UUID
	kind    string
}

type task struct {
	args river.JobArgs
	at   time.Time // zero means now
}

// decision is the result of a command: the new snapshot and what follows from it.
type decision struct {
	Snapshot
	changed bool // false for a repeat that has nothing left to do
	feed    []feedItem
	tasks   []task
	recut   bool // close access even though the work goes on
	env     env
}

// decide applies one command to a job. It is pure: the caller stores the result.
func decide(before Snapshot, actor Actor, cmd Command, e env) (decision, error) {
	d := decision{Snapshot: before.clone(), env: e, changed: true}
	if err := authorize(before, actor, cmd); err != nil {
		return d, err
	}
	if err := d.apply(actor, cmd); err != nil {
		return d, err
	}
	if d.changed {
		d.settleConsequences(before)
	}
	return d, nil
}

func authorize(s Snapshot, a Actor, cmd Command) error {
	if !slices.Contains(cmd.roles(), a.Role) {
		return ErrNotFound
	}
	switch a.Role {
	case RoleUser:
		if a.ID != s.Job.UserAccountID {
			return ErrNotFound
		}
	case RoleHandler:
		if _, answering := cmd.(AnswerOffer); answering {
			if !slices.ContainsFunc(s.Offers, func(o Offer) bool { return o.HandlerID == a.ID }) {
				return ErrNotFound
			}
		} else if s.Job.HandlerID == nil || *s.Job.HandlerID != a.ID {
			return ErrNotFound
		}
	}
	// A hold stops both parties. Hosts, admins and tasks carry on, because the
	// facts they report stay true.
	if s.Job.OnHold && (a.Role == RoleUser || a.Role == RoleHandler) {
		return ErrOnHold
	}
	return nil
}

func (d *decision) apply(actor Actor, cmd Command) error {
	j := &d.Job
	switch c := cmd.(type) {
	case SendOffers:
		return d.sendOffers(c)
	case AnswerOffer:
		return d.answerOffer(actor.ID, c.Accept)
	case SelectOffer:
		return d.selectOffer(c)
	case TakeSandbox:
		return d.takeSandbox(actor.ID, c)
	case ReportSandbox:
		return d.reportSandbox(actor.ID, c)
	case ReportCreateFailed:
		return d.reportCreateFailed(actor.ID, c)
	case ConfirmInputs:
		return d.confirmInputs(c)
	case ClaimJob:
		return d.claim(c.Worker)
	case Heartbeat:
		if err := d.holdsClaim(c.Worker); err != nil {
			return err
		}
		d.Claim.ExpiresAt = d.env.now.Add(j.Policy.Claim.d())
		d.changed = false // the store writes the lease without a new version
		return nil
	case Submit:
		if err := d.holdsClaim(c.Worker); err != nil {
			return err
		}
		if !j.AccessOpen {
			return fmt.Errorf("%w: this worker has not had access yet", ErrNotAllowed)
		}
		if expired(j.Work, d.env.now) {
			return fmt.Errorf("%w: the deadline has passed", ErrNotAllowed)
		}
		j.Work = j.Work.paused(d.env.now)
		j.Phase = startClock(d.env.now, j.Policy.Verify.d())
		return d.move(Submitted)
	case Abandon:
		if !slices.Contains([]State{Funded, Provisioning, Active}, j.State) {
			return ErrNotAllowed
		}
		return d.close(OutcomeCancelled, PartyHandler)
	case Accept:
		if !d.reviewable() {
			return ErrNotAllowed
		}
		return d.close(OutcomeAccepted, NoParty)
	case Revise:
		if !d.reviewable() || !d.sandboxAlive() {
			return ErrNotAllowed
		}
		if j.Round >= j.Policy.MaxRounds {
			return ErrNoRounds
		}
		return d.nextRound(PartyUser)
	case Dispute:
		if !d.reviewable() {
			return ErrNotAllowed
		}
		j.Phase = Clock{}
		return d.move(Disputed)
	case Cancel:
		if j.State == Closed {
			return ErrNotAllowed
		}
		if actor.Role == RoleAdmin {
			return d.close(OutcomeCancelled, PartyPlatform)
		}
		return d.close(OutcomeCancelled, PartyUser)
	case Resolve:
		return d.resolve(c)
	case SetHold:
		return d.setHold(c.On)
	case DeleteSandbox:
		if j.State != Closed || d.Sandbox == nil {
			return ErrNotAllowed
		}
		d.changed = d.Sandbox.Desired != WantDestroyed
		d.Sandbox.Desired = WantDestroyed
		return nil
	case accessCut:
		d.changed = c.Epoch > j.CutEpoch
		j.CutEpoch = max(j.CutEpoch, c.Epoch)
		if c.Epoch > j.AccessEpoch {
			return ErrInvalid
		}
		if d.changed {
			if c.MachineStopped && c.Epoch == j.AccessEpoch && d.Sandbox.Observed == Ready {
				d.Sandbox.Observed = Frozen // no access until a host has started it again
			}
			d.queueExport()
		}
		return nil
	case exported:
		if d.stale(c.Round) || d.Artifact != nil {
			d.changed = false
			return nil
		}
		if !c.Manifest.valid() {
			return ErrInvalid
		}
		d.Artifact = &Artifact{Manifest: c.Manifest}
		d.queue(RunChecks{JobID: j.ID, Round: j.Round})
		return nil
	case exportRejected:
		if d.stale(c.Round) || d.Artifact != nil {
			d.changed = false
			return nil
		}
		return d.nextRound(PartyHandler)
	case checked:
		if d.stale(c.Round) || d.Artifact == nil || d.Artifact.ChecksPassed != nil {
			d.changed = false
			return nil
		}
		d.Artifact.ChecksPassed = &c.Passed
		if !c.Passed {
			return d.nextRound(PartyHandler)
		}
		j.Phase = startClock(d.env.now, j.Policy.Review.d())
		return nil
	case clockFired:
		return d.clockFired(c)
	case retentionEnded:
		sb := d.Sandbox
		if j.State != Closed || j.OnHold || sb == nil || sb.Desired != WantFrozen ||
			sb.RetainUntil == nil || !sb.RetainUntil.Equal(c.Until) {
			d.changed = false
			return nil
		}
		if d.env.now.Before(c.Until) {
			return ErrNotYet
		}
		sb.Desired = WantDestroyed
		return nil
	case settled:
		if j.State != Closed {
			return ErrNotAllowed
		}
		d.changed = j.SettledAt == nil
		if d.changed {
			j.SettledAt = &d.env.now
		}
		return nil
	}
	return fmt.Errorf("%w: unknown command %T", ErrInvalid, cmd)
}

// move changes the state, and is the only place that does.
func (d *decision) move(to State) error {
	if !slices.Contains(transitions[d.Job.State], to) {
		return fmt.Errorf("%w: %s to %s", ErrNotAllowed, d.Job.State, to)
	}
	d.Job.State = to
	return nil
}

func (d *decision) sendOffers(c SendOffers) error {
	if d.Job.State != Draft {
		return ErrNotAllowed
	}
	if len(c.To) == 0 {
		return fmt.Errorf("%w: no handlers named", ErrInvalid)
	}
	d.Job.Policy = d.env.policy
	d.Job.Phase = startClock(d.env.now, d.Job.Policy.Offer.d())
	for i, to := range c.To {
		if slices.ContainsFunc(c.To[:i], func(o OfferTo) bool { return o.Handler == to.Handler }) {
			return fmt.Errorf("%w: a handler is named twice", ErrInvalid)
		}
		if l, ok := d.env.listings[to.ListingVersion]; !ok || l.HandlerID != to.Handler {
			return fmt.Errorf("%w: that listing is not this handler's", ErrInvalid)
		}
		d.Offers = append(d.Offers, Offer{
			ID: d.env.newID(), HandlerID: to.Handler, ListingVersion: to.ListingVersion,
			State: OfferPending, ExpiresAt: *d.Job.Phase.Due,
		})
		d.tell(to.Handler, "job.offered")
	}
	return d.move(Offered)
}

func (d *decision) answerOffer(handler uuid.UUID, accept bool) error {
	if d.Job.State != Offered || expired(d.Job.Phase, d.env.now) {
		return ErrNotAllowed
	}
	want := OfferDeclined
	if accept {
		want = OfferAccepted
	}
	i := slices.IndexFunc(d.Offers, func(o Offer) bool { return o.HandlerID == handler })
	switch o := &d.Offers[i]; {
	case o.State == want:
		d.changed = false
	case o.State == OfferPending, o.State == OfferAccepted && !accept:
		o.State = want
	default:
		return ErrNotAllowed
	}
	return nil
}

func (d *decision) selectOffer(c SelectOffer) error {
	if d.Job.State != Offered || expired(d.Job.Phase, d.env.now) {
		return ErrNotAllowed
	}
	i := slices.IndexFunc(d.Offers, func(o Offer) bool { return o.ID == c.Offer })
	if i < 0 {
		return ErrNotFound
	}
	if d.Offers[i].State != OfferAccepted {
		return ErrNotAllowed
	}
	listing, ok := d.env.listings[d.Offers[i].ListingVersion]
	if !ok {
		return fmt.Errorf("%w: its listing is missing", ErrInvalid)
	}
	d.Offers[i].State = OfferWon
	d.endOpenOffers(OfferWithdrawn)
	handler := d.Offers[i].HandlerID
	d.Job.HandlerID = &handler
	d.Job.ListingVersion = &listing.ID
	d.Job.FundingRef = &c.FundingRef
	d.Job.Phase = startClock(d.env.now, d.Job.Policy.Provisioning.d())
	d.tell(handler, "offer.won")
	d.Sandbox = &Sandbox{
		ID: d.env.newID(), JobID: d.Job.ID, Desired: WantReady, Observed: Requested,
		Attempt: 1, ImageDigest: listing.ImageDigest, EgressPolicy: listing.EgressPolicy,
	}
	return d.move(Funded)
}

func (d *decision) endOpenOffers(state OfferState) {
	for i := range d.Offers {
		if d.Offers[i].open() {
			d.Offers[i].State = state
			d.tell(d.Offers[i].HandlerID, "offer."+string(state))
		}
	}
}

func (d *decision) takeSandbox(host uuid.UUID, c TakeSandbox) error {
	sb := d.Sandbox
	if sb == nil || sb.ID != c.Sandbox {
		return ErrNotFound
	}
	// Whoever runs the sandbox receives the user's files, so this is checked here
	// and not left to whoever offers the job to hosts.
	if d.env.host == nil || d.env.host.ID != host || !d.env.host.mayRun(d.Job) {
		return ErrNotFound
	}
	if sb.HostID != nil && *sb.HostID == host {
		d.changed = false
		return nil
	}
	if d.Job.State != Funded || d.Job.OnHold || sb.HostID != nil {
		return ErrNotAllowed
	}
	sb.HostID = &host
	sb.HostGeneration = 1
	d.Job.Phase = startClock(d.env.now, d.Job.Policy.Provisioning.d())
	return d.move(Provisioning)
}

// ownSandbox refuses a host that has been replaced.
func (d *decision) ownSandbox(host, sandbox uuid.UUID, generation int64) error {
	sb := d.Sandbox
	if sb == nil || sb.ID != sandbox {
		return ErrNotFound
	}
	if sb.HostID == nil || *sb.HostID != host || sb.HostGeneration != generation {
		return ErrFenced
	}
	return nil
}

func (d *decision) reportSandbox(host uuid.UUID, c ReportSandbox) error {
	if err := d.ownSandbox(host, c.Sandbox, c.Generation); err != nil {
		return err
	}
	sb := d.Sandbox
	if sb.Observed == c.Observed {
		d.changed = false
		return nil
	}
	if !slices.Contains(observations[sb.Observed], c.Observed) {
		return fmt.Errorf("%w: sandbox cannot go from %s to %s", ErrNotAllowed, sb.Observed, c.Observed)
	}
	// It must stay stopped, or the export could read a running machine. A host that
	// has just started it, on an older order, stops it again.
	if sb.Observed == Frozen && c.Observed == Ready && sb.Desired != WantReady {
		return fmt.Errorf("%w: this sandbox must stay stopped", ErrNotAllowed)
	}
	if c.Observed == Destroying && sb.Desired != WantDestroyed {
		return fmt.Errorf("%w: nobody asked to destroy this sandbox", ErrNotAllowed)
	}
	if c.Observed == Ready && d.Inputs == nil {
		if c.Inputs == nil || !c.Inputs.valid() {
			return fmt.Errorf("%w: a ready sandbox needs an input manifest", ErrInvalid)
		}
		d.Inputs = &Inputs{Manifest: *c.Inputs}
	}
	sb.Observed = c.Observed
	if c.DriverRef != "" {
		sb.DriverRef = c.DriverRef
	}
	if c.Observed != Destroyed {
		d.queueExport()
		return d.activateIfReady()
	}
	sb.DestroyedAt = &d.env.now
	sb.RetainUntil = nil
	// Losing the VM ends the job, unless the work has already been exported.
	if sb.Desired != WantDestroyed && d.Job.State != Closed && d.Artifact == nil {
		return d.close(OutcomeFailed, PartyPlatform)
	}
	return nil
}

func (d *decision) reportCreateFailed(host uuid.UUID, c ReportCreateFailed) error {
	if err := d.ownSandbox(host, c.Sandbox, c.Generation); err != nil {
		return err
	}
	sb := d.Sandbox
	if c.Attempt > sb.Attempt {
		return ErrInvalid
	}
	// A repeat of an old report, or one that no longer matters.
	if c.Attempt < sb.Attempt || d.Job.State != Provisioning ||
		(sb.Observed != Requested && sb.Observed != Creating) {
		d.changed = false
		return nil
	}
	if sb.Attempt >= d.Job.Policy.MaxCreateAttempts {
		return d.close(OutcomeFailed, PartyPlatform)
	}
	sb.Attempt++
	return nil
}

func (d *decision) confirmInputs(c ConfirmInputs) error {
	if d.Job.State != Provisioning || d.Inputs == nil {
		return ErrNotAllowed
	}
	if d.Inputs.RootHash != c.RootHash {
		return fmt.Errorf("%w: these are not the inputs in the sandbox", ErrInvalid)
	}
	if d.Inputs.ConfirmedAt != nil {
		d.changed = false
		return nil
	}
	d.Inputs.ConfirmedAt = &d.env.now
	return d.activateIfReady()
}

// activateIfReady starts the work once both halves are true, in either order.
func (d *decision) activateIfReady() error {
	if d.Job.State != Provisioning || d.Job.OnHold || d.Sandbox.Observed != Ready ||
		d.Inputs == nil || d.Inputs.ConfirmedAt == nil {
		return nil
	}
	d.Job.Work = startClock(d.env.now, d.Job.Policy.Work.d())
	return d.move(Active)
}

func (d *decision) claim(worker string) error {
	if d.Job.State != Active || (!d.Job.AccessOpen && d.Claim == nil) {
		return ErrNotAllowed
	}
	if worker == "" {
		return ErrInvalid
	}
	until := d.env.now.Add(d.Job.Policy.Claim.d())
	if d.Claim != nil && d.Claim.Worker == worker {
		d.Claim.ExpiresAt = until
		d.changed = false
		return nil
	}
	if d.Claim != nil && d.env.now.Before(d.Claim.ExpiresAt) {
		return ErrClaimed
	}
	// The last worker may still be connected or have programs running. Access
	// opens for the new one only once those are confirmed gone.
	d.recut = d.Claim != nil
	d.Claim = &Claim{Worker: worker, ExpiresAt: until}
	d.Job.Phase = Clock{} // the handler has shown up
	return nil
}

func (d *decision) holdsClaim(worker string) error {
	if d.Job.State != Active {
		return ErrNotAllowed
	}
	if d.Claim == nil || d.Claim.Worker != worker {
		return ErrClaimed
	}
	return nil
}

func (d *decision) sandboxAlive() bool {
	return d.Sandbox != nil && d.Sandbox.Observed != Destroyed
}

// nextRound sends a submission back to the handler. If that is not possible the
// job fails. asked is who sent it back, or whose work was not good enough.
func (d *decision) nextRound(asked Party) error {
	if !d.sandboxAlive() {
		return d.close(OutcomeFailed, PartyPlatform)
	}
	if d.Job.Round >= d.Job.Policy.MaxRounds {
		return d.close(OutcomeFailed, asked)
	}
	d.Job.Round++
	d.Artifact = nil
	// Working time carries over, topped up so that a revision is possible.
	left := d.Job.Policy.RevisionMinimum.d()
	if d.Job.Work.Left != nil {
		left = max(left, *d.Job.Work.Left)
	}
	d.Job.Work, d.Job.Phase = startClock(d.env.now, left), Clock{}
	return d.move(Active)
}

func (d *decision) resolve(c Resolve) error {
	if d.Job.State != Disputed {
		return ErrNotAllowed
	}
	if !slices.Contains([]Outcome{OutcomeAccepted, OutcomeCancelled, OutcomeFailed, OutcomeSplit}, c.Outcome) ||
		!slices.Contains([]Party{NoParty, PartyUser, PartyHandler, PartyPlatform}, c.Fault) {
		return ErrInvalid
	}
	return d.close(c.Outcome, c.Fault)
}

func (d *decision) setHold(on bool) error {
	j := &d.Job
	if j.OnHold == on {
		d.changed = false
		return nil
	}
	j.OnHold = on
	if on {
		return nil // settleConsequences pauses the clocks
	}
	if j.State == Active { // a submitted job's working time stays paused
		j.Work = j.Work.resumed(d.env.now)
	}
	j.Phase = j.Phase.resumed(d.env.now)
	if j.State == Offered {
		for i := range d.Offers {
			if d.Offers[i].open() {
				d.Offers[i].ExpiresAt = *j.Phase.Due
			}
		}
	}
	if j.State == Submitted {
		d.queueExport()
	}
	if sb := d.Sandbox; j.State == Closed && sb != nil && sb.Desired == WantFrozen && sb.RetainUntil != nil {
		d.tasks = append(d.tasks, task{EndRetention{JobID: j.ID, Until: *sb.RetainUntil}, *sb.RetainUntil})
	}
	return d.activateIfReady()
}

func (d *decision) clockFired(c clockFired) error {
	j := &d.Job
	clock := j.Phase
	if c.Clock == clockWork {
		clock = j.Work
	}
	// The job has moved on since this timer was set.
	if clock.Due == nil || !clock.Due.Equal(c.Due) {
		d.changed = false
		return nil
	}
	if d.env.now.Before(c.Due) {
		return ErrNotYet
	}
	if c.Clock == clockWork {
		return d.close(OutcomeExpired, PartyHandler)
	}
	switch j.State {
	case Offered:
		return d.close(OutcomeExpired, NoParty)
	case Provisioning:
		if d.Sandbox.Observed == Ready || d.Sandbox.Observed == Frozen {
			return d.close(OutcomeExpired, PartyUser) // never confirmed the inputs
		}
		return d.close(OutcomeFailed, PartyPlatform)
	case Active:
		return d.close(OutcomeFailed, PartyHandler) // never claimed the job
	case Submitted:
		if d.reviewable() {
			return d.close(OutcomeAccepted, NoParty)
		}
		return d.close(OutcomeFailed, PartyPlatform) // export or checks got stuck
	default: // Funded: no host took it
		return d.close(OutcomeFailed, PartyPlatform)
	}
}

// close is the one way a job ends, whatever the outcome.
func (d *decision) close(outcome Outcome, fault Party) error {
	if err := d.move(Closed); err != nil {
		return err
	}
	j := &d.Job
	j.Outcome = &outcome
	if fault != NoParty {
		j.Fault = &fault
	}
	j.Work, j.Phase = Clock{}, Clock{}
	if outcome == OutcomeExpired {
		d.endOpenOffers(OfferExpired)
	} else {
		d.endOpenOffers(OfferWithdrawn)
	}
	if sb := d.Sandbox; sb != nil && (sb.Observed == Ready || sb.Observed == Frozen) {
		until := d.env.now.Add(j.Policy.Retention.d())
		sb.RetainUntil = &until
		d.tasks = append(d.tasks, task{EndRetention{JobID: j.ID, Until: until}, until})
	}
	d.queue(Settle{JobID: j.ID})
	if j.HandlerID != nil {
		d.tell(*j.HandlerID, "job.closed")
	}
	return nil
}

// settleConsequences works out everything that follows from the new state
// rather than from the command, so no command can forget it.
func (d *decision) settleConsequences(before Snapshot) {
	j := &d.Job
	if !j.working() {
		d.Claim = nil
	}
	if before.Job.working() && j.State == Active && j.OnHold {
		d.tell(*j.HandlerID, "job.held")
	}
	if before.Job.State != Disputed && j.State == Disputed {
		d.tell(*j.HandlerID, "job.disputed")
	}
	// Access closes at once. It opens only when there is a running sandbox to
	// reach, and after the last cut-off is confirmed.
	usable := j.working() && d.Sandbox.Observed == Ready
	closing := j.AccessOpen && (!usable || d.recut)
	opening := !j.AccessOpen && usable && j.CutEpoch >= j.AccessEpoch
	if closing || opening {
		j.AccessOpen = opening
		j.AccessEpoch++
		d.queue(UpdateAccess{JobID: j.ID, Epoch: j.AccessEpoch})
	}
	if opening && d.Claim == nil {
		j.Phase = startClock(d.env.now, j.Policy.Connect.d())
		d.tell(*j.HandlerID, "job.ready")
	}

	if j.OnHold {
		j.Work, j.Phase = j.Work.paused(d.env.now), j.Phase.paused(d.env.now)
	}
	d.queueTimer(clockWork, before.Job.Work, j.Work)
	d.queueTimer(clockPhase, before.Job.Phase, j.Phase)

	if d.Sandbox != nil {
		d.Sandbox.Desired = d.desired()
		// No host ever took it, so there is nothing for a driver to confirm.
		if d.Sandbox.Desired == WantDestroyed && d.Sandbox.HostID == nil && d.Sandbox.Observed != Destroyed {
			d.Sandbox.Observed = Destroyed
			d.Sandbox.DestroyedAt = &d.env.now
		}
	}
}

// desired is what the sandbox should be, given the job.
func (d *decision) desired() Desired {
	sb := d.Sandbox
	booted := sb.Observed == Ready || sb.Observed == Frozen
	switch {
	case sb.Desired == WantDestroyed || sb.Observed == Destroyed:
		return WantDestroyed
	case d.Job.State == Closed && booted:
		return WantFrozen
	case d.Job.State == Closed:
		return WantDestroyed // nothing in it is worth keeping
	case d.Job.State == Submitted || d.Job.State == Disputed:
		// Stopped before the export, so that nothing the handler left behind can
		// still change the work, and kept that way in case of a revision.
		return WantFrozen
	case d.Job.OnHold && booted:
		return WantFrozen
	}
	return WantReady
}

func (d *decision) stale(round int) bool {
	return d.Job.State != Submitted || d.Job.Round != round
}

// queueExport starts the export, but only once access has certainly ended and the
// sandbox has stopped. Whichever comes last calls it.
func (d *decision) queueExport() {
	j := d.Job
	if j.State == Submitted && !j.OnHold && d.Artifact == nil &&
		d.Sandbox.Observed == Frozen && j.CutEpoch >= j.AccessEpoch {
		d.queue(ExportArtifact{JobID: j.ID, Round: j.Round})
	}
}

func (d *decision) queueTimer(name string, before, after Clock) {
	if after.Due == nil || (before.Due != nil && before.Due.Equal(*after.Due)) {
		return
	}
	d.tasks = append(d.tasks, task{FireClock{JobID: d.Job.ID, Clock: name, Due: *after.Due}, *after.Due})
}

func (d *decision) queue(args river.JobArgs) { d.tasks = append(d.tasks, task{args: args}) }

func (d *decision) tell(handler uuid.UUID, kind string) {
	d.feed = append(d.feed, feedItem{handler, kind})
}

func expired(c Clock, now time.Time) bool { return c.Due != nil && !now.Before(*c.Due) }
