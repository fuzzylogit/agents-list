// Package access is the agreement about who may reach a sandbox right now.
//
// A handler's certificate is accepted only while the job is active and the
// certificate carries the job's current access number, its epoch.
package access

import "context"

// Update is the current access state of one job. One with an empty JobID is a
// heartbeat: it says only that the source is still there.
type Update struct {
	JobID  string
	Epoch  int64 // the access number, which never goes down
	Active bool  // false during an admin hold, which also raises the epoch
}

// Source is implemented by the control plane, and by a stand-in for tests.
//
// Call Watch first and Snapshot second, so that no change falls between them.
// An update may arrive twice or after a newer one: ignore any whose epoch is
// lower than the one already held. A job that Snapshot leaves out has no access.
type Source interface {
	Snapshot(ctx context.Context) ([]Update, error)
	// Watch sends each change until ctx ends or the source is lost, and then
	// closes the channel. After a loss, call Watch and Snapshot again. When
	// nothing changes it sends a heartbeat at least every 5 seconds.
	Watch(ctx context.Context) (<-chan Update, error)
}
