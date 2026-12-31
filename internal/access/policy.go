package access

import "time"

// This file holds the rules for when access counts as ended, as decided in
// docs/proposals/001-ending-access.md. Keep them all here, so a later change to
// that decision needs a change in one place.

// StopAfter is how long the Controller waits for every confirmation before it
// raises an alarm and has the machine stopped.
const StopAfter = 4 * time.Second

// StopOverdue is how long an ordered stop may stay unconfirmed before the
// Controller raises an alarm about the stop itself.
const StopOverdue = 2 * time.Minute

// confirmed says what is known so far about one job's cut-off.
type confirmed struct {
	gateways bool // every gateway closed the handler's connections
	endpoint bool // the endpoint closed its sessions and stopped leftover programs
	proxies  bool // every proxy blocks the machine, on old connections too
	ordered  bool // the machine was told to stop
	stopped  bool // the machine is confirmed stopped
}

// everyone reports whether no part is missing. If one is, StopAfter brings an
// alarm and a machine stop.
func (c confirmed) everyone() bool { return c.gateways && c.endpoint && c.proxies }

// ended reports whether the control plane may treat access as ended.
//
// Normally that takes everyone. Once a stop has been ordered it can't be taken
// back, so only a stopped machine will do, whoever confirms late. That stands in
// for the endpoint, because it ends programs, and one part must still say that
// the handler's sessions are closed. It doesn't stand in for a proxy: a frozen
// one may still hold data to send.
func (c confirmed) ended() bool {
	if !c.ordered {
		return c.everyone()
	}
	return c.stopped && (c.gateways || c.endpoint) && c.proxies
}
