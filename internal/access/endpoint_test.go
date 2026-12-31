package access

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// killCounter is a VM whose programs always stop at once.
type killCounter struct {
	VM
	kills int
}

func (k *killCounter) KillAll(context.Context) error { k.kills++; return nil }

// Programs count as gone only if they were stopped after the sessions closed. A
// session that is still open could start another one behind the first look.
func TestKillWaitsForSessionsToClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ca := newCA(t)
		vm := &killCounter{}
		e := NewEndpoint(EndpointConfig{JobID: "a", HandlerCA: ca.PublicKey(), HostKey: ca, VM: vm, Served: 1})
		ctx, cancel := context.WithCancel(t.Context())
		go e.killLoop(ctx)
		e.onChange(active(1))
		e.onChange(inactive(2))
		e.wake <- struct{}{} // left over from an earlier change
		time.Sleep(time.Second)
		if vm.kills != 0 {
			t.Error("programs were stopped before the sessions had closed")
		}
		e.onCut(inactive(2))
		synctest.Wait()
		select {
		case <-e.clean:
		default:
			t.Error("not clean after the sessions closed")
		}
		if vm.kills != 1 {
			t.Errorf("%d kills, want 1", vm.kills)
		}
		cancel()
		synctest.Wait()
	})
}
