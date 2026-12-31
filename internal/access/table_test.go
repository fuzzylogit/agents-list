package access

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeSource is a control plane that can go quiet in the ways a real one might.
type fakeSource struct {
	mu       sync.Mutex
	state    map[string]Update
	subs     map[chan Update]bool
	snapErr  error
	silent   bool // Watch stays open but sends nothing
	noWatch  bool // Watch fails
	lose     bool // updates reach the state but not Watch
	onWatch  func()
	snapWait time.Duration
}

func newFake(us ...Update) *fakeSource {
	f := &fakeSource{state: map[string]Update{}, subs: map[chan Update]bool{}}
	for _, u := range us {
		f.state[u.JobID] = u
	}
	return f
}

func (f *fakeSource) with(g func()) { f.mu.Lock(); defer f.mu.Unlock(); g() }

func (f *fakeSource) set(u Update) {
	f.with(func() { f.state[u.JobID] = u })
	f.send(u)
}

func (f *fakeSource) send(u Update) {
	f.with(func() {
		if !f.silent && !f.lose {
			for ch := range f.subs {
				ch <- u
			}
		}
	})
}

func (f *fakeSource) Snapshot(ctx context.Context) ([]Update, error) {
	f.mu.Lock()
	var us []Update
	for _, u := range f.state {
		us = append(us, u)
	}
	err, wait := f.snapErr, f.snapWait
	f.mu.Unlock()
	time.Sleep(wait)
	return us, err
}

func (f *fakeSource) Watch(ctx context.Context) (<-chan Update, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onWatch != nil {
		f.onWatch()
		f.onWatch = nil
	}
	if f.noWatch {
		return nil, errors.New("watch refused")
	}
	ch := make(chan Update, 100)
	f.subs[ch] = true
	go func() {
		for {
			select {
			case <-ctx.Done():
				f.with(func() { delete(f.subs, ch); close(ch) })
				return
			case <-time.After(5 * time.Second):
				f.with(func() {
					if !f.silent {
						ch <- Update{}
					}
				})
			}
		}
	}()
	return ch, nil
}

func active(epoch int64) Update   { return Update{JobID: "a", Epoch: epoch, Active: true} }
func inactive(epoch int64) Update { return Update{JobID: "a", Epoch: epoch} }

// withTable runs f with a table following src, on a fake clock.
func withTable(t *testing.T, src Source, f func(ctx context.Context, tb *Table)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		tb := NewTable(TableOptions{})
		go tb.Run(ctx, src)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		f(ctx, tb)
		cancel()
		time.Sleep(time.Minute)
	})
}

type closeFlag struct{ closed chan struct{} }

func (c closeFlag) Close() error { close(c.closed); return nil }

func admit(t *testing.T, ctx context.Context, tb *Table, epoch int64) closeFlag {
	t.Helper()
	s, err := tb.Admit(ctx, "a", epoch)
	if err != nil {
		t.Fatalf("control: admission at %d failed: %v", epoch, err)
	}
	c := closeFlag{make(chan struct{})}
	s.Own(c)
	return c
}

func (c closeFlag) isClosed() bool {
	synctest.Wait()
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// F6: late, repeated and reordered updates never restore access.
func TestLateUpdatesNeverRestoreAccess(t *testing.T) {
	for name, us := range map[string][]Update{
		"lower number":            {inactive(3), active(2)},
		"same number again":       {inactive(2), active(2)},
		"repeated":                {inactive(2), inactive(2), active(2), active(1)},
		"higher, then old active": {active(4), inactive(5), active(4)},
	} {
		t.Run(name, func(t *testing.T) {
			src := newFake(active(2))
			withTable(t, src, func(ctx context.Context, tb *Table) {
				c := admit(t, ctx, tb, 2)
				for _, u := range us {
					src.set(u)
				}
				if !c.isClosed() {
					t.Error("the open session survived")
				}
				time.Sleep(5 * time.Second) // let snapshots repeat the old state
				for e := int64(0); e < 7; e++ {
					if tb.Check("a", e) == nil {
						t.Errorf("number %d has access", e)
					}
				}
			})
		})
	}
}

func TestHigherNumberReplacesTheOld(t *testing.T) {
	src := newFake(active(1))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		old := admit(t, ctx, tb, 1)
		src.set(active(2))
		if !old.isClosed() {
			t.Error("the old session survived")
		}
		if tb.Check("a", 1) == nil {
			t.Error("the old number still works")
		}
		fresh := admit(t, ctx, tb, 2)
		src.set(active(2))
		if fresh.isClosed() {
			t.Error("a repeat of the current state closed a session")
		}
	})
}

func TestJobMissingFromSnapshotLosesAccess(t *testing.T) {
	src := newFake(active(1))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		c := admit(t, ctx, tb, 1)
		src.with(func() { delete(src.state, "a") })
		time.Sleep(3 * time.Second)
		if !c.isClosed() || tb.Check("a", 1) == nil {
			t.Error("a job missing from the snapshot kept access")
		}
	})
}

// An update lost by Watch is picked up by the next snapshot.
func TestLostUpdate(t *testing.T) {
	src := newFake(active(1))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		c := admit(t, ctx, tb, 1)
		src.with(func() { src.lose = true })
		src.set(inactive(2))
		time.Sleep(3 * time.Second)
		if !c.isClosed() {
			t.Error("a lost update left the session open")
		}
	})
}

// F5: nothing is let in before the first snapshot.
func TestRefusesUntilSnapshot(t *testing.T) {
	src := newFake(active(1))
	src.snapErr = errors.New("down")
	withTable(t, src, func(ctx context.Context, tb *Table) {
		src.send(active(1)) // Watch alone isn't enough
		synctest.Wait()
		if _, err := tb.Admit(ctx, "a", 1); !errors.Is(err, ErrNotReady) {
			t.Fatalf("got %v, want ErrNotReady", err)
		}
		src.with(func() { src.snapErr = nil })
		time.Sleep(3 * time.Second)
		admit(t, ctx, tb, 1)
	})
}

// F7: a change just before Watch opens, or while a snapshot is in flight.
func TestChangeBetweenWatchAndSnapshot(t *testing.T) {
	src := newFake(active(1))
	src.onWatch = func() { src.state["a"] = inactive(2) }
	withTable(t, src, func(ctx context.Context, tb *Table) {
		if tb.Check("a", 1) == nil {
			t.Error("the change was missed")
		}
	})

	src = newFake(active(1))
	src.snapWait = time.Second // the snapshot is read now and arrives later
	withTable(t, src, func(ctx context.Context, tb *Table) {
		src.set(inactive(2))
		src.set(Update{JobID: "b", Epoch: 1, Active: true})
		time.Sleep(time.Second)
		synctest.Wait()
		if tb.Check("a", 1) == nil {
			t.Error("an old snapshot restored access")
		}
		if err := tb.Check("b", 1); err != nil {
			t.Errorf("an old snapshot removed a job that Watch had added: %v", err)
		}
	})
}

// F8 and F9: losing contact ends access at 10 minutes, and use doesn't extend it.
func TestLosingContact(t *testing.T) {
	for name, br := range map[string]func(*fakeSource){
		"watch ends":        func(f *fakeSource) { f.noWatch, f.silent = true, true },
		"watch goes silent": func(f *fakeSource) { f.silent = true },
		"snapshots fail":    func(f *fakeSource) { f.snapErr = errors.New("down") },
		"both": func(f *fakeSource) {
			f.noWatch, f.silent, f.snapErr = true, true, errors.New("down")
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := newFake(active(1))
			withTable(t, src, func(ctx context.Context, tb *Table) {
				time.Sleep(20 * time.Second) // a quiet but healthy start
				c := admit(t, ctx, tb, 1)
				src.with(func() { br(src) })
				for range 9 {
					time.Sleep(time.Minute)
					if err := tb.Gate(ctx); err != nil { // traffic
						t.Fatal(err)
					}
					s, err := tb.Admit(ctx, "a", 1) // and reconnecting
					if err != nil {
						t.Fatalf("control: access ended too early: %v", err)
					}
					s.End()
				}
				if c.isClosed() {
					t.Fatal("control: the session ended too early")
				}
				time.Sleep(70 * time.Second)
				if !c.isClosed() {
					t.Error("the session outlived 10 minutes without contact")
				}
				if _, err := tb.Admit(ctx, "a", 1); err == nil {
					t.Error("a new login got in after 10 minutes without contact")
				}
				src.with(func() { src.noWatch, src.silent, src.snapErr = false, false, nil })
				time.Sleep(30 * time.Second)
				admit(t, ctx, tb, 1) // contact is back
			})
		})
	}
}

// A quiet system with heartbeats keeps access.
func TestQuietIsNotBroken(t *testing.T) {
	src := newFake(active(1))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		c := admit(t, ctx, tb, 1)
		time.Sleep(2 * time.Hour)
		if c.isClosed() {
			t.Error("a quiet system dropped a session")
		}
	})
}

func TestConfirm(t *testing.T) {
	src := newFake(active(5))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		c := admit(t, ctx, tb, 5)
		if err := tb.Confirm(ctx, "a", 4); err != nil || c.isClosed() {
			t.Errorf("a request about an old number: err %v, closed %v", err, c.isClosed())
		}
		// The order works before the Source delivers the change.
		if err := tb.Confirm(ctx, "a", 6); err != nil || !c.isClosed() {
			t.Errorf("err %v, closed %v", err, c.isClosed())
		}
		time.Sleep(5 * time.Second) // the Source still says active at 5
		if tb.Check("a", 5) == nil || tb.Check("a", 6) == nil {
			t.Error("access came back after it was confirmed as ended")
		}
		// A part that never heard of the job must still remember the order.
		if err := tb.Confirm(ctx, "b", 3); err != nil {
			t.Error(err)
		}
		src.set(Update{JobID: "b", Epoch: 2, Active: true})
		synctest.Wait()
		if tb.Check("b", 2) == nil {
			t.Error("a late update opened a job after it was confirmed closed")
		}
	})
}

type slowClose struct{ d time.Duration }

func (s slowClose) Close() error { time.Sleep(s.d); return nil }

func TestConfirmWaitsForSessionsToClose(t *testing.T) {
	src := newFake(active(1))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		s, err := tb.Admit(ctx, "a", 1)
		if err != nil {
			t.Fatal(err)
		}
		s.Own(slowClose{3 * time.Second})
		began := time.Now()
		short, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if tb.Confirm(short, "a", 2) == nil {
			t.Error("confirmed while a session was still closing")
		}
		if err := tb.Confirm(ctx, "a", 2); err != nil || time.Since(began) < 3*time.Second {
			t.Errorf("err %v after %v", err, time.Since(began))
		}
	})
}

// C5: a connection that finishes after the cut is closed, not used.
func TestOwnAfterCut(t *testing.T) {
	src := newFake(active(1))
	withTable(t, src, func(ctx context.Context, tb *Table) {
		s, err := tb.Admit(ctx, "a", 1)
		if err != nil {
			t.Fatal(err)
		}
		src.set(inactive(2))
		synctest.Wait()
		a, b := net.Pipe()
		defer b.Close()
		if s.Own(a) {
			t.Error("a late connection was accepted")
		}
		if _, err := a.Write([]byte("x")); err == nil {
			t.Error("a late connection was left open")
		}
		if s.Context().Err() == nil {
			t.Error("the session's context is still live")
		}
	})
}

func TestConnectionLimit(t *testing.T) {
	src := newFake(active(1), Update{JobID: "b", Epoch: 1, Active: true})
	withTable(t, src, func(ctx context.Context, tb *Table) {
		var last *Session
		for range 10 {
			s, err := tb.Admit(ctx, "a", 1)
			if err != nil {
				t.Fatal(err)
			}
			last = s
		}
		if _, err := tb.Admit(ctx, "a", 1); !errors.Is(err, ErrLimit) {
			t.Errorf("got %v, want ErrLimit", err)
		}
		if _, err := tb.Admit(ctx, "b", 1); err != nil {
			t.Errorf("one job's limit blocked another: %v", err)
		}
		last.End()
		if _, err := tb.Admit(ctx, "a", 1); err != nil {
			t.Errorf("a finished session still counts: %v", err)
		}
	})
}

// F1, F2 and F13: a part that was frozen passes nothing on until it knows the
// current numbers, and nothing at all if access ended meanwhile.
func TestGateAfterFreeze(t *testing.T) {
	for name, ended := range map[string]bool{"access ended": true, "access continues": false} {
		t.Run(name, func(t *testing.T) {
			for range 50 { // the order of events after a freeze varies
				src := newFake(active(1))
				withTable(t, src, func(ctx context.Context, tb *Table) {
					s, err := tb.Admit(ctx, "a", 1)
					if err != nil {
						t.Fatal(err)
					}
					s.Own(slowClose{time.Second})
					src.with(func() {
						src.lose, src.snapWait = true, 500*time.Millisecond
						if ended {
							src.state["a"] = inactive(2)
						}
					})
					tb.mu.Lock()
					tb.tick = tb.tick.Add(-10 * time.Second) // as if we had stood still
					tb.mu.Unlock()
					began := time.Now()
					err = tb.Gate(s.Context())
					if (err != nil) != ended {
						t.Fatalf("Gate returned %v", err)
					}
					if time.Since(began) < 500*time.Millisecond {
						t.Fatal("Gate did not wait for a fresh snapshot")
					}
				})
			}
		})
	}
}
