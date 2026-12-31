package jobs

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// Seconds is a length of time that is written as whole seconds in JSON.
type Seconds int64

func (s Seconds) d() time.Duration { return time.Duration(s) * time.Second }

// Policy holds the business limits for a job. They come from a configuration
// file and are copied onto the job when it is offered, so a later change never
// affects a job that is already running.
type Policy struct {
	Offer             Seconds `json:"offer_seconds"`        // for a handler to answer and the user to choose
	Provisioning      Seconds `json:"provisioning_seconds"` // for a host to take the job, then for VM and inputs
	Connect           Seconds `json:"connect_seconds"`      // for the handler to claim an active job
	Work              Seconds `json:"work_seconds"`         // for the work itself
	RevisionMinimum   Seconds `json:"revision_minimum_seconds"`
	Verify            Seconds `json:"verify_seconds"` // for export and checks
	Review            Seconds `json:"review_seconds"` // then the artifact counts as accepted
	Claim             Seconds `json:"claim_seconds"`
	Retention         Seconds `json:"retention_seconds"`
	MaxRounds         int     `json:"max_rounds"`
	MaxCreateAttempts int     `json:"max_create_attempts"`
}

// Validate reports the first limit that is missing or not positive.
func (p Policy) Validate() error {
	for _, f := range []struct {
		name  string
		value int64
	}{
		{"offer_seconds", int64(p.Offer)},
		{"provisioning_seconds", int64(p.Provisioning)},
		{"connect_seconds", int64(p.Connect)},
		{"work_seconds", int64(p.Work)},
		{"revision_minimum_seconds", int64(p.RevisionMinimum)},
		{"verify_seconds", int64(p.Verify)},
		{"review_seconds", int64(p.Review)},
		{"claim_seconds", int64(p.Claim)},
		{"retention_seconds", int64(p.Retention)},
		{"max_rounds", int64(p.MaxRounds)},
		{"max_create_attempts", int64(p.MaxCreateAttempts)},
	} {
		if f.value <= 0 {
			return fmt.Errorf("policy: %s must be more than zero", f.name)
		}
	}
	return nil
}

// LoadPolicy reads and validates a policy file.
func LoadPolicy(path string) (Policy, error) {
	b, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return Policy{}, err
	}
	var p Policy
	if err := json.Unmarshal(b, &p); err != nil {
		return Policy{}, fmt.Errorf("policy %s: %w", path, err)
	}
	return p, p.Validate()
}
