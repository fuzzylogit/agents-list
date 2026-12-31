// Package drivertest checks that a driver keeps the promises in driver.Driver.
// Every driver runs it, the fake included, so that tests built on the fake say
// something about the real ones.
package drivertest

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/fuzzylogit/agents-list/internal/driver"
)

// Run checks a driver. It may share its place with other sandboxes, so the
// checks look only at their own. image is one the driver can start.
func Run(t *testing.T, d driver.Driver, image string) {
	create := func(t *testing.T) (driver.Spec, driver.Ref) {
		t.Helper()
		spec := driver.Spec{ID: uuid.New(), Attempt: 1, ImageDigest: image, Egress: driver.EgressPolicy(`{"preset": "none"}`)}
		ref, err := d.Create(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := d.Destroy(context.Background(), ref); err != nil {
				t.Errorf("cleaning up: %v", err)
			}
		})
		return spec, ref
	}
	// listed returns every sandbox the driver has for one ID.
	listed := func(t *testing.T, id uuid.UUID) []driver.Observed {
		t.Helper()
		all, err := d.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var mine []driver.Observed
		for _, o := range all {
			if o.ID == id {
				mine = append(mine, o)
			}
		}
		return mine
	}

	t.Run("repeating Create makes nothing new", func(t *testing.T) {
		spec, ref := create(t)
		again, err := d.Create(t.Context(), spec)
		if err != nil || again != ref {
			t.Errorf("got %q and %v, want %q", again, err, ref)
		}
		if have := listed(t, spec.ID); len(have) != 1 || have[0].Ref != ref || have[0].Frozen {
			t.Errorf("listed %+v", have)
		}
	})

	t.Run("two sandboxes are separate", func(t *testing.T) {
		one, a := create(t)
		two, b := create(t)
		if a == b {
			t.Fatalf("both are %q", a)
		}
		if err := d.Destroy(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		if len(listed(t, one.ID)) != 0 || len(listed(t, two.ID)) != 1 {
			t.Error("destroying one affected the other")
		}
	})

	t.Run("freeze and resume", func(t *testing.T) {
		spec, ref := create(t)
		for _, step := range []struct {
			do     func(context.Context, driver.Ref) error
			frozen bool
		}{{d.Freeze, true}, {d.Freeze, true}, {d.Resume, false}, {d.Resume, false}} {
			if err := step.do(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
			if have := listed(t, spec.ID); len(have) != 1 || have[0].Frozen != step.frozen {
				t.Errorf("listed %+v, want frozen %v", have, step.frozen)
			}
		}
	})

	t.Run("OpenStopped refuses a running sandbox and never starts a frozen one", func(t *testing.T) {
		spec, ref := create(t)
		if c, err := d.OpenStopped(t.Context(), ref); err == nil {
			_ = c.Close()
			t.Error("opened a running sandbox")
		}
		if err := d.Freeze(t.Context(), ref); err != nil {
			t.Fatal(err)
		}
		// The fake cannot connect, so only the effect is checked here.
		if c, err := d.OpenStopped(t.Context(), ref); err == nil {
			_ = c.Close()
		}
		if have := listed(t, spec.ID); len(have) != 1 || !have[0].Frozen {
			t.Errorf("listed %+v, want it still frozen", have)
		}
	})

	t.Run("destroyed means gone", func(t *testing.T) {
		spec, ref := create(t)
		for range 2 { // the second finds nothing, which is not an error
			if err := d.Destroy(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
			if have := listed(t, spec.ID); len(have) != 0 {
				t.Errorf("still listed: %+v", have)
			}
		}
		if err := d.Resume(t.Context(), ref); err == nil {
			t.Error("resumed a sandbox that is gone")
		}
		if err := d.SetEgress(t.Context(), ref, driver.EgressPolicy(`{}`)); err == nil {
			t.Error("changed the egress of a sandbox that is gone")
		}
	})
}
