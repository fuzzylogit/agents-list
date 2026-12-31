// Package driver defines what a host can do with a sandbox, wherever it runs.
package driver

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// Ref names a sandbox in the driver's own terms, such as an EC2 instance ID.
type Ref string

// Spec describes the sandbox to create.
type Spec struct {
	ID          uuid.UUID // the sandbox ID
	Attempt     int       // together with ID, the key that makes Create safe to repeat
	ImageDigest string
	Egress      EgressPolicy
}

// EgressPolicy names what a sandbox may reach. It is passed on unread here.
type EgressPolicy = json.RawMessage

// Observed is one sandbox the driver has.
type Observed struct {
	ID     uuid.UUID
	Ref    Ref
	Frozen bool
}

// Driver creates and destroys sandboxes. It never handles the contents of a
// job: files and commands go through Dial and OpenStopped.
type Driver interface {
	// Create is safe to repeat for the same ID and attempt.
	Create(ctx context.Context, spec Spec) (Ref, error)
	Dial(ctx context.Context, ref Ref) (*ssh.Client, error)
	SetEgress(ctx context.Context, ref Ref, p EgressPolicy) error
	// Freeze stops all processes and keeps the disk.
	Freeze(ctx context.Context, ref Ref) error
	Resume(ctx context.Context, ref Ref) error
	// OpenStopped reads the disk of a frozen sandbox from a separate clean
	// machine. It never starts the sandbox, and fails if it is running.
	OpenStopped(ctx context.Context, ref Ref) (*ssh.Client, error)
	// Destroy returns nil only once the sandbox is gone. Destroying one that is
	// already gone is not an error.
	Destroy(ctx context.Context, ref Ref) error
	List(ctx context.Context) ([]Observed, error)
}
