package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/fuzzylogit/agents-list/internal/access"
)

func next(t *testing.T, updates <-chan access.Update) access.Update {
	t.Helper()
	for timeout := time.After(10 * time.Second); ; {
		select {
		case u, open := <-updates:
			if !open {
				t.Fatal("the watch ended")
			}
			if u.JobID != "" { // skip heartbeats
				return u
			}
		case <-timeout:
			t.Fatal("no update after 10 seconds")
		}
	}
}

func TestAccessSource(t *testing.T) {
	w := newWorld(t)
	src := AccessSource{w.Store}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	updates, err := src.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	handler := Actor{RoleHandler, w.seed.Handlers[0]}
	id := w.toActive(t)
	w.do(t, id, handler, ClaimJob{"w1"})
	w.do(t, id, handler, Submit{"w1"})

	// Opened and closed: one update each, and nothing for other changes.
	for epoch, active := range []bool{true, false} {
		want := access.Update{JobID: id.String(), Epoch: int64(epoch + 1), Active: active}
		if got := next(t, updates); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}

	all, err := src.Snapshot(ctx)
	must(t, err)
	if want := (access.Update{JobID: id.String(), Epoch: 2}); len(all) != 1 || all[0] != want {
		t.Errorf("before the cut-off is confirmed: %+v, want %+v", all, want)
	}
	w.do(t, id, System, accessCut{Epoch: 2})
	if all, err = src.Snapshot(ctx); err != nil || len(all) != 0 {
		t.Errorf("after it: %+v, %v", all, err)
	}

	select {
	case got := <-updates:
		if got != (access.Update{}) {
			t.Errorf("got %+v, want a heartbeat", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("no heartbeat within 5 seconds")
	}

	// Losing the database connection must end the watch, not leave it silent.
	_, err = w.pool.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE pid <> pg_backend_pid() AND datname = current_database()`)
	must(t, err)
	for timeout := time.After(10 * time.Second); ; {
		select {
		case _, open := <-updates:
			if !open {
				return
			}
		case <-timeout:
			t.Fatal("the watch outlived its connection")
		}
	}
}
