package access

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakePart confirms after a delay. A negative delay means it is frozen.
type fakePart struct{ after time.Duration }

func (p fakePart) Confirm(ctx context.Context, _ string, _ int64) error {
	if p.after >= 0 {
		// Repeats start over, so model a part that finishes at a fixed time.
		select {
		case <-time.After(p.after):
			return nil
		case <-ctx.Done():
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

type fakeMachine struct {
	began   time.Time
	ordered atomic.Int64 // time from the start to the first order
	takes   time.Duration
	fails   atomic.Int32
	calls   atomic.Int32
}

func (m *fakeMachine) Stop(ctx context.Context, _ string) error {
	if m.calls.Add(1) == 1 {
		m.ordered.Store(int64(time.Since(m.began)))
	}
	if m.fails.Add(-1) >= 0 {
		return errors.New("not yet")
	}
	select {
	case <-time.After(m.takes):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestControllerUpdate(t *testing.T) {
	const ok, frozen = 100 * time.Millisecond, time.Duration(-1)
	for _, tc := range []struct {
		name                     string
		gateway, endpoint, proxy time.Duration
		stop, confirmed          bool
		missing                  string
	}{
		{"all well", ok, ok, ok, false, true, ""},
		{"gateway frozen", frozen, ok, ok, true, true, "gateway"},
		{"endpoint frozen", ok, frozen, ok, true, true, "endpoint"},
		{"gateway and endpoint frozen", frozen, frozen, ok, true, false, "gateway, endpoint"},
		{"proxy frozen", ok, ok, frozen, true, false, "proxy"},
		{"all frozen", frozen, frozen, frozen, true, false, "gateway, endpoint, proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := &fakeMachine{began: time.Now(), takes: time.Second}
				m.fails.Store(2)
				var alarm string
				c := &Controller{
					Parts: func(string) Parts {
						return Parts{Gateways: []Part{fakePart{tc.gateway}}, Endpoint: fakePart{tc.endpoint}, Proxies: []Part{fakePart{tc.proxy}}}
					},
					Machine: m,
					Current: func(context.Context, string) (Update, error) { return Update{JobID: "a", Epoch: 2}, nil },
					Alarm:   func(_ string, _ int64, missing string) { alarm = missing },
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				stopped, err := c.Update(ctx, "a", 2, false)
				if want := tc.stop && tc.confirmed; stopped != want {
					t.Errorf("machineStopped is %v, want %v", stopped, want)
				}
				if (err == nil) != tc.confirmed {
					t.Errorf("Update returned %v", err)
				}
				if got := m.calls.Load() > 0; got != tc.stop {
					t.Errorf("machine stop ordered: %v", got)
				}
				if tc.stop && time.Duration(m.ordered.Load()) != StopAfter {
					t.Errorf("stop ordered after %v", time.Duration(m.ordered.Load()))
				}
				if alarm != tc.missing {
					t.Errorf("alarm %q, want %q", alarm, tc.missing)
				}
			})
		})
	}
}

var endpointFrozen = Parts{Gateways: []Part{fakePart{0}}, Endpoint: fakePart{-1}, Proxies: []Part{fakePart{0}}}

// A handler with root can fake the endpoint's answer, so the stop must happen.
func TestControllerMustStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := []Part{fakePart{0}}
		m := &fakeMachine{began: time.Now(), takes: 30 * time.Second}
		alarms := 0
		c := &Controller{
			Parts:   func(string) Parts { return Parts{Gateways: all, Endpoint: all[0], Proxies: all, MustStop: true} },
			Machine: m,
			Alarm:   func(string, int64, string) { alarms++ },
		}
		began := time.Now()
		stopped, err := c.Update(t.Context(), "a", 2, false)
		if err != nil || !stopped || time.Since(began) != m.takes || m.ordered.Load() != 0 || alarms != 0 {
			t.Errorf("err %v after %v, ordered at %v, %d alarms", err, time.Since(began), time.Duration(m.ordered.Load()), alarms)
		}
	})
}

// The stop itself must be confirmed, not just ordered.
func TestControllerWaitsForStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Controller{
			Parts:   func(string) Parts { return endpointFrozen },
			Machine: &fakeMachine{began: time.Now(), takes: time.Hour},
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := c.Update(ctx, "a", 2, false); err == nil {
			t.Error("confirmed before the machine had stopped")
		}
	})
}

// Every part confirms, but the machine that must stop doesn't. Someone must
// hear, even though each call gives up long before the stop is overdue.
func TestControllerAlarmWhenStopFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := []Part{fakePart{0}}
		m := &fakeMachine{began: time.Now(), takes: time.Hour}
		var alarms []string
		c := &Controller{
			Parts:   func(string) Parts { return Parts{Gateways: all, Endpoint: all[0], Proxies: all, MustStop: true} },
			Machine: m,
			Alarm:   func(_ string, _ int64, missing string) { alarms = append(alarms, missing) },
		}
		for time.Since(m.began) < StopOverdue+30*time.Second {
			if time.Since(m.began) < StopOverdue && len(alarms) != 0 {
				t.Errorf("alarms %q after %v", alarms, time.Since(m.began))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
			if stopped, err := c.Update(ctx, "a", 2, false); err == nil || stopped {
				t.Errorf("machineStopped %v, err %v", stopped, err)
			}
			cancel()
			synctest.Wait()
		}
		if len(alarms) != 1 || alarms[0] != "machine stop" {
			t.Errorf("alarms %q", alarms)
		}
	})
}

// The machine stopped, but a proxy is still missing long after. That is an alarm
// about the proxy only: nothing is wrong with the stop.
func TestControllerNoAlarmAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		good := fakePart{0}
		m := &fakeMachine{began: time.Now(), takes: time.Second}
		var alarms []string
		c := &Controller{
			Parts: func(string) Parts {
				return Parts{Gateways: []Part{good}, Endpoint: good, Proxies: []Part{fakePart{-1}}}
			},
			Machine: m,
			Alarm:   func(_ string, _ int64, missing string) { alarms = append(alarms, missing) },
		}
		for time.Since(m.began) < 2*StopOverdue {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
			if _, err := c.Update(ctx, "a", 2, false); err == nil {
				t.Error("confirmed without the proxy")
			}
			cancel()
			synctest.Wait()
		}
		if len(alarms) == 0 {
			t.Error("no alarm about the proxy")
		}
		for _, a := range alarms {
			if a != "proxy" {
				t.Errorf("alarm about %q", a)
			}
		}
	})
}

// The machine stopped once, but later calls can't confirm it again. The job waits
// for that, so someone must hear, after the usual two minutes and not before.
func TestControllerAlarmWhenStopFailsLater(t *testing.T) {
	for name, limit := range map[string]time.Duration{"short calls": 50 * time.Second, "one long call": time.Hour} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				good := fakePart{0}
				proxy := fakePart{-1}
				m := &fakeMachine{began: time.Now(), takes: time.Second}
				var alarms []string
				c := &Controller{
					Parts: func(string) Parts {
						return Parts{Gateways: []Part{good}, Endpoint: good, Proxies: []Part{proxy}}
					},
					Machine: m,
					Alarm:   func(_ string, _ int64, missing string) { alarms = append(alarms, missing) },
				}
				update := func(limit time.Duration) {
					ctx, cancel := context.WithTimeout(t.Context(), limit)
					defer cancel()
					if stopped, err := c.Update(ctx, "a", 2, false); err == nil || stopped {
						t.Errorf("machineStopped %v, err %v", stopped, err)
					}
				}
				update(50 * time.Second)
				synctest.Wait()

				proxy, alarms = good, nil
				m.fails.Store(1 << 30)
				failing := time.Now()
				for time.Since(failing) < StopOverdue+30*time.Second {
					if time.Since(failing) < StopOverdue && len(alarms) != 0 {
						t.Errorf("alarms %q after %v", alarms, time.Since(failing))
					}
					update(limit)
					synctest.Wait()
				}
				if len(alarms) != 1 || alarms[0] != "machine stop" {
					t.Errorf("alarms %q", alarms)
				}
			})
		})
	}
}

func TestControllerNeedsEveryPart(t *testing.T) {
	good, bad := fakePart{0}, fakePart{-1}
	for name, p := range map[string]Parts{
		"no gateways":    {nil, good, []Part{good}, false},
		"no endpoint":    {[]Part{good}, nil, []Part{good}, false},
		"no proxies":     {[]Part{good}, good, nil, false},
		"second gateway": {[]Part{good, bad}, good, []Part{good}, false},
		"second proxy":   {[]Part{good}, good, []Part{good, bad}, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			m := &fakeMachine{began: time.Now()}
			c := &Controller{Parts: func(string) Parts { return p }, Machine: m}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			_, _ = c.Update(ctx, "a", 2, false)
			if m.calls.Load() == 0 {
				t.Errorf("%s: passed as fully confirmed", name)
			}
		})
	}
}

// A late repeat of an old request must not stop a machine that is in use again.
func TestControllerSuperseded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &fakeMachine{began: time.Now()}
		c := &Controller{
			Parts:   func(string) Parts { return endpointFrozen },
			Machine: m,
			Current: func(context.Context, string) (Update, error) { return active(3), nil },
		}
		if _, err := c.Update(t.Context(), "a", 2, false); !errors.Is(err, ErrSuperseded) || m.calls.Load() > 0 {
			t.Errorf("got %v, with %d stop orders", err, m.calls.Load())
		}
		// If the state can't be read, stop the machine anyway.
		c.Current = func(context.Context, string) (Update, error) { return Update{}, errors.New("down") }
		if stopped, err := c.Update(t.Context(), "a", 2, false); err != nil || !stopped || m.calls.Load() == 0 {
			t.Errorf("got %v, with %d stop orders", err, m.calls.Load())
		}
	})
}

// A part that confirms after the stop was ordered can't take the order back, so
// Update must wait for the machine and say that it stopped.
func TestControllerLateConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		late := make(chan struct{})
		time.AfterFunc(StopAfter+500*time.Millisecond, func() { close(late) })
		p := endpointFrozen
		p.Endpoint = partFunc(func(ctx context.Context) error {
			select {
			case <-late:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		m := &fakeMachine{began: time.Now(), takes: 5 * time.Second}
		c := &Controller{Parts: func(string) Parts { return p }, Machine: m}
		stopped, err := c.Update(t.Context(), "a", 2, false)
		if err != nil || !stopped || time.Since(m.began) != StopAfter+m.takes {
			t.Errorf("machineStopped %v, err %v after %v", stopped, err, time.Since(m.began))
		}
	})
}

// The first call stops the machine but runs out of time waiting for a frozen
// gateway. The gateway answers the second call, which must still report the stop.
func TestControllerReportsAnEarlierStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &fakeMachine{began: time.Now(), takes: time.Second}
		gateway := errors.New("frozen")
		p := Parts{Gateways: []Part{partFunc(func(context.Context) error { return gateway })}, Endpoint: fakePart{0}, Proxies: []Part{fakePart{-1}}}
		c := &Controller{Parts: func(string) Parts { return p }, Machine: m}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if stopped, err := c.Update(ctx, "a", 2, false); err == nil || stopped {
			t.Fatalf("first call: machineStopped %v, err %v", stopped, err)
		}
		synctest.Wait() // the first call has let go of the parts
		gateway, p.Proxies = nil, []Part{fakePart{0}}
		if stopped, err := c.Update(t.Context(), "a", 2, false); err != nil || !stopped {
			t.Errorf("second call: machineStopped %v, err %v", stopped, err)
		}
		// The next cut-off starts afresh.
		if stopped, err := c.Update(t.Context(), "a", 4, false); err != nil || stopped {
			t.Errorf("next cut-off: machineStopped %v, err %v", stopped, err)
		}
	})
}

type partFunc func(context.Context) error

func (f partFunc) Confirm(ctx context.Context, _ string, _ int64) error { return f(ctx) }
