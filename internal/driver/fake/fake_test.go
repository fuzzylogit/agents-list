package fake

import (
	"testing"

	"github.com/google/uuid"

	"github.com/fuzzylogit/agents-list/internal/driver"
	"github.com/fuzzylogit/agents-list/internal/driver/drivertest"
)

func TestDriver(t *testing.T) { drivertest.Run(t, &Driver{}, "sha256:test") }

func TestPlannedFailures(t *testing.T) {
	d := &Driver{FailCreates: 1}
	spec := driver.Spec{ID: uuid.New(), Attempt: 1}
	if _, err := d.Create(t.Context(), spec); err == nil {
		t.Error("the planned failure did not happen")
	}
	if _, err := d.Create(t.Context(), spec); err != nil {
		t.Errorf("only one failure was planned: %v", err)
	}
}
