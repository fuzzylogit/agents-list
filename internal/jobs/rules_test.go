package jobs

import (
	"encoding/binary"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"
)

// This file holds what the property tests share: how to pick a random command,
// and the rules that must hold after any of them.

var testPolicy = Policy{
	Offer: 100, Provisioning: 200, Connect: 60, Work: 500, RevisionMinimum: 50, Verify: 70,
	Review: 300, Claim: 20, Retention: 700, MaxRounds: 3, MaxCreateAttempts: 3,
}

type cast struct {
	user, stranger, host, otherHost, admin uuid.UUID
	handlers                               []uuid.UUID
	listings                               []uuid.UUID // one for each handler
}

// offers is SendOffers to the first n handlers, each for its own listing.
func (c cast) offers(n int) SendOffers {
	var cmd SendOffers
	for i := range n {
		cmd.To = append(cmd.To, OfferTo{c.handlers[i], c.listings[i]})
	}
	return cmd
}

// catalog is what the store would load for those listings.
func (c cast) catalog() map[uuid.UUID]Listing {
	all := map[uuid.UUID]Listing{}
	for i, id := range c.listings {
		all[id] = Listing{ID: id, HandlerID: c.handlers[i], ImageDigest: fmt.Sprint("sha256:test-", i)}
	}
	return all
}

// legal repeats the design's transition table on purpose. Checking against the
// table in model.go would only compare the code with itself.
var legal = map[[2]State]bool{
	{Draft, Offered}: true, {Offered, Funded}: true, {Funded, Provisioning}: true,
	{Provisioning, Active}: true, {Active, Submitted}: true, {Submitted, Active}: true,
	{Submitted, Disputed}: true,
	{Draft, Closed}:       true, {Offered, Closed}: true, {Funded, Closed}: true, {Provisioning, Closed}: true,
	{Active, Closed}: true, {Submitted, Closed}: true, {Disputed, Closed}: true,
}

// checkStep returns the first rule that a change broke.
func checkStep(before, after Snapshot) error {
	b, a := before.Job, after.Job
	switch {
	case b.State != a.State && !legal[[2]State{b.State, a.State}]:
		return fmt.Errorf("illegal move from %s to %s", b.State, a.State)
	case a.AccessEpoch < b.AccessEpoch || a.CutEpoch < b.CutEpoch:
		return fmt.Errorf("an epoch went down")
	case a.AccessOpen != b.AccessOpen && a.AccessEpoch == b.AccessEpoch:
		return fmt.Errorf("access changed without a new epoch")
	case before.Claim != nil && after.Claim != nil && before.Claim.Worker != after.Claim.Worker &&
		a.AccessOpen:
		return fmt.Errorf("a new worker got in before the old one was cut off")
	case before.Artifact == nil && after.Artifact != nil && after.Sandbox.Observed != Frozen &&
		after.Sandbox.Observed != Destroyed:
		return fmt.Errorf("exported from a sandbox that is %s", after.Sandbox.Observed)
	case a.AccessOpen && !b.AccessOpen && a.CutEpoch < b.AccessEpoch:
		return fmt.Errorf("access opened before the last cut-off was confirmed")
	case b.State == Closed && (*a.Outcome != *b.Outcome || a.Round != b.Round):
		return fmt.Errorf("a closed job changed")
	case before.Sandbox != nil && before.Sandbox.Observed == Frozen && after.Sandbox.Observed == Ready &&
		before.Sandbox.Desired != WantReady:
		return fmt.Errorf("a sandbox that must stay stopped was started")
	case b.HandlerID != nil && *a.HandlerID != *b.HandlerID:
		return fmt.Errorf("the hired handler changed")
	case a.Round != b.Round && (a.Round != b.Round+1 || b.State != Submitted || a.State != Active):
		return fmt.Errorf("round went from %d to %d in %s", b.Round, a.Round, a.State)
	case before.Sandbox != nil && before.Sandbox.Observed == Destroyed && after.Sandbox.Observed != Destroyed:
		return fmt.Errorf("a destroyed sandbox came back")
	}
	return checkState(after)
}

func checkState(s Snapshot) error {
	j := s.Job
	won := 0
	for _, o := range s.Offers {
		if o.State == OfferWon {
			won++
			if j.HandlerID == nil || *j.HandlerID != o.HandlerID {
				return fmt.Errorf("the winning offer is not the hired handler's")
			}
			if j.ListingVersion == nil || *j.ListingVersion != o.ListingVersion {
				return fmt.Errorf("the job's listing is not the winning offer's")
			}
		}
		if o.open() && j.State != Offered {
			return fmt.Errorf("an offer is still open in %s", j.State)
		}
	}
	hired := !slices.Contains([]State{Draft, Offered, Closed}, j.State)
	ended := []State{Draft, Disputed, Closed}
	running := j.Work.Due != nil || j.Phase.Due != nil
	paused := j.Work.Left != nil || j.Phase.Left != nil
	switch {
	case (j.State == Closed) != (j.Outcome != nil):
		return fmt.Errorf("%s with outcome %v", j.State, j.Outcome)
	case won > 1 || (won == 1) != (j.HandlerID != nil) || (hired && won != 1):
		return fmt.Errorf("%d winning offers in %s", won, j.State)
	case (won == 1) != (s.Sandbox != nil):
		return fmt.Errorf("hired is %v but the sandbox is %v", won == 1, s.Sandbox)
	case j.Work.Due != nil && j.Work.Left != nil, j.Phase.Due != nil && j.Phase.Left != nil:
		return fmt.Errorf("a clock is both running and paused")
	case j.OnHold && running:
		return fmt.Errorf("a clock runs during a hold")
	case !j.OnHold && !slices.Contains(ended, j.State) && !running:
		return fmt.Errorf("nothing limits how long the job stays in %s", j.State)
	case j.OnHold && !slices.Contains(ended, j.State) && j.State != Active && !paused:
		return fmt.Errorf("a hold lost the clock in %s", j.State)
	case j.State == Active && !j.OnHold && j.Work.Due == nil:
		return fmt.Errorf("active without a deadline")
	case j.State != Active && j.Work.Due != nil:
		return fmt.Errorf("working time runs out in %s", j.State)
	case j.State == Closed && (running || paused):
		return fmt.Errorf("a closed job still has a clock")
	case s.Claim != nil && !j.working():
		return fmt.Errorf("a claim outlived the work")
	case j.AccessOpen && !j.working():
		return fmt.Errorf("access is open in %s, on hold %v", j.State, j.OnHold)
	case j.AccessOpen && s.Sandbox.Observed != Ready:
		return fmt.Errorf("access is open to a sandbox that is %s", s.Sandbox.Observed)
	case j.Round < 1 || j.Round > testPolicy.MaxRounds:
		return fmt.Errorf("round %d", j.Round)
	case j.CutEpoch > j.AccessEpoch:
		return fmt.Errorf("confirmed a cut-off that was never ordered")
	case j.State == Active && (s.Inputs == nil || s.Inputs.ConfirmedAt == nil):
		return fmt.Errorf("active before the user confirmed the inputs")
	case j.State == Active && s.Artifact != nil:
		return fmt.Errorf("active with an artifact for the round")
	case s.Artifact != nil && j.CutEpoch < j.AccessEpoch && j.State == Submitted:
		return fmt.Errorf("exported before access ended")
	case j.Outcome != nil && *j.Outcome == OutcomeAccepted && s.Artifact == nil:
		return fmt.Errorf("accepted with nothing delivered")
	}
	if sb := s.Sandbox; sb != nil {
		switch {
		case (sb.Observed == Destroyed) != (sb.DestroyedAt != nil):
			return fmt.Errorf("sandbox %s but destroyed at %v", sb.Observed, sb.DestroyedAt)
		case sb.Observed == Destroyed && sb.Desired != WantDestroyed:
			return fmt.Errorf("a destroyed sandbox is wanted %s", sb.Desired)
		case j.State == Closed && sb.Desired == WantReady:
			return fmt.Errorf("a closed job keeps a running sandbox")
		case j.State == Closed && sb.Desired == WantFrozen && sb.RetainUntil == nil:
			return fmt.Errorf("a kept sandbox has no end date")
		case j.State != Closed && sb.Desired == WantDestroyed && s.Artifact == nil:
			return fmt.Errorf("an open job lost its sandbox")
		case (j.State == Submitted || j.State == Disputed) && sb.Desired == WantReady:
			return fmt.Errorf("the sandbox may run in %s", j.State)
		case j.OnHold && sb.Desired == WantReady && sb.Observed == Ready:
			return fmt.Errorf("a hold left the sandbox running")
		}
	}
	return nil
}

// draw picks a command. Most of the time it is one that could work in this
// state, so that runs get deep. Otherwise it is anything from anyone.
func draw(t *rapid.T, s Snapshot, c cast) (Actor, Command) {
	user, admin := Actor{RoleUser, c.user}, Actor{RoleAdmin, c.admin}
	host := Actor{RoleHost, c.host}
	handler := Actor{RoleHandler, rapid.SampledFrom(c.handlers).Draw(t, "handler")}
	if s.Job.HandlerID != nil && chance(t, 90) {
		handler.ID = *s.Job.HandlerID
	}
	worker := rapid.SampledFrom([]string{"w1", "w2"}).Draw(t, "worker")
	if s.Claim != nil && chance(t, 80) {
		worker = s.Claim.Worker
	}

	offer := SelectOffer{Offer: uuid.Max, FundingRef: "ref"}
	if len(s.Offers) > 0 {
		offer.Offer = rapid.SampledFrom(s.Offers).Draw(t, "offer").ID
	}
	report := ReportSandbox{Generation: 1, DriverRef: "ref", Inputs: &Manifest{1, 1, "in"}}
	report.Observed = rapid.SampledFrom([]Observed{Requested, Creating, AwaitingInputs, Ready, Frozen,
		Destroying, Destroyed}).Draw(t, "observed")
	failed := ReportCreateFailed{Generation: 1, Attempt: rapid.IntRange(0, 4).Draw(t, "attempt")}
	take := TakeSandbox{}
	if sb := s.Sandbox; sb != nil {
		report.Sandbox, failed.Sandbox, take.Sandbox = sb.ID, sb.ID, sb.ID
		if sb.HostID != nil && chance(t, 95) {
			host.ID = *sb.HostID
		}
		if chance(t, 90) {
			report.Observed = nextObserved(*sb)
		}
		if chance(t, 80) {
			failed.Attempt = sb.Attempt
		}
	}
	if chance(t, 5) {
		report.Generation = 2
	}
	answer := AnswerOffer{Accept: chance(t, 80)}
	send := c.offers(len(c.handlers))
	if chance(t, 5) {
		send.To[0].ListingVersion = c.listings[1] // somebody else's
	}
	confirm := ConfirmInputs{RootHash: rapid.SampledFrom([]string{"in", "in", "in", "other"}).Draw(t, "hash")}
	resolve := Resolve{
		Outcome: rapid.SampledFrom([]Outcome{OutcomeAccepted, OutcomeCancelled, OutcomeFailed, OutcomeSplit, "x"}).Draw(t, "outcome"),
		Fault:   rapid.SampledFrom([]Party{NoParty, PartyUser, PartyHandler, PartyPlatform}).Draw(t, "fault"),
	}

	type pair struct {
		a Actor
		c Command
	}
	likely := map[State][]pair{
		Draft:        {{user, send}},
		Offered:      {{handler, answer}, {handler, answer}, {user, offer}},
		Funded:       {{host, take}},
		Provisioning: {{host, report}, {host, report}, {user, confirm}, {host, failed}},
		Active:       {{handler, ClaimJob{worker}}, {handler, Submit{worker}}, {handler, Heartbeat{worker}}, {host, report}},
		Submitted:    {{user, Accept{}}, {user, Revise{}}, {user, Dispute{}}, {host, report}},
		Disputed:     {{admin, resolve}, {host, report}},
		Closed:       {{host, report}, {user, DeleteSandbox{}}},
	}[s.Job.State]
	if s.Job.OnHold && chance(t, 40) {
		return admin, SetHold{false}
	}
	if chance(t, 80) {
		p := rapid.SampledFrom(likely).Draw(t, "likely")
		return p.a, p.c
	}
	cmd := rapid.SampledFrom([]Command{send, answer, offer, take, report, failed, confirm, ClaimJob{worker},
		Heartbeat{worker}, Submit{worker}, Abandon{}, Accept{}, Revise{}, Dispute{}, Cancel{}, resolve,
		SetHold{true}, SetHold{true}, SetHold{false}, DeleteSandbox{}}).Draw(t, "any")
	actor := rapid.SampledFrom([]Actor{user, user, handler, handler, host, admin, admin,
		{RoleUser, c.stranger}, {RoleHost, c.otherHost}}).Draw(t, "actor")
	return actor, cmd
}

func nextObserved(sb Sandbox) Observed {
	if sb.Desired == WantDestroyed {
		if sb.Observed == Destroying {
			return Destroyed
		}
		return Destroying
	}
	switch sb.Observed {
	case Requested:
		return Creating
	case Creating:
		return AwaitingInputs
	case Ready:
		if sb.Desired == WantFrozen {
			return Frozen
		}
	}
	return Ready
}

// chance is true about percent of the time. It is built from single bits because
// rapid's number generators prefer small values.
func chance(t *rapid.T, percent int) bool {
	n := 0
	for range 7 {
		n *= 2
		if rapid.Bool().Draw(t, "bit") {
			n++
		}
	}
	return n*100 < percent*128
}

// ids returns a source of predictable IDs, so that a failing run can be replayed.
func ids() func() uuid.UUID {
	n := uint64(0)
	return func() uuid.UUID {
		n++
		var id uuid.UUID
		binary.BigEndian.PutUint64(id[8:], n)
		return id
	}
}

func drawPause(t *rapid.T) time.Duration {
	if chance(t, 80) {
		return 0
	}
	return time.Duration(rapid.SampledFrom([]int{1, 5, 5, 30, 400}).Draw(t, "pause")) * time.Second
}
