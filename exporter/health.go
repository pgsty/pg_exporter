package exporter

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

type healthState int32

const (
	healthStatusUnknown healthState = iota
	healthStatusDown
	healthStatusStarting
	healthStatusPrimary
	healthStatusReplica
)

func (s healthState) String() string {
	switch s {
	case healthStatusPrimary:
		return "primary"
	case healthStatusReplica:
		return "replica"
	case healthStatusStarting:
		return "starting"
	case healthStatusDown:
		return "down"
	default:
		return "unknown"
	}
}

type healthProbeFunc func(context.Context) (up, recovery, starting bool, err error)

// healthMonitor owns the lock-free HTTP health snapshot and the decoupled 1s
// background probe loop. Its zero value represents healthStatusUnknown.
type healthMonitor struct {
	status  atomic.Int32
	probeMu sync.Mutex
	loopMu  sync.Mutex
	cancel  context.CancelFunc
	doneCh  chan struct{}
}

func (h *healthMonitor) state() healthState {
	return healthState(h.status.Load())
}

func (h *healthMonitor) up() bool {
	s := h.state()
	return s == healthStatusPrimary || s == healthStatusReplica
}

func (h *healthMonitor) recovery() bool {
	return h.state() == healthStatusReplica
}

func (h *healthMonitor) text() string {
	return h.state().String()
}

func (h *healthMonitor) reset() {
	h.status.Store(int32(healthStatusUnknown))
}

func (h *healthMonitor) set(up, recovery, starting bool) {
	state := healthStatusDown
	if starting {
		state = healthStatusStarting
	} else if up {
		state = healthStatusPrimary
		if recovery {
			state = healthStatusReplica
		}
	}
	h.status.Store(int32(state))
}

func (h *healthMonitor) probe(ctx context.Context, probeFn healthProbeFunc) error {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	up, recovery, starting, err := probeFn(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	h.set(up, recovery, starting)
	return err
}

func (h *healthMonitor) start(probeFn healthProbeFunc) {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	if h.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	h.cancel = cancel
	h.doneCh = doneCh

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()

		// Decoupled 1s probe loop: HTTP health checks stay lock-free and never
		// wait on slow or failing /metrics scrapes.
		_ = h.probe(ctx, probeFn)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = h.probe(ctx, probeFn)
			}
		}
	}()
}

// stop cancels any in-flight probe and waits for the loop goroutine to exit
// while holding loopMu so concurrent start/stop calls cannot overlap two loops.
func (h *healthMonitor) stop() {
	h.loopMu.Lock()
	defer h.loopMu.Unlock()
	if h.cancel == nil {
		return
	}
	h.cancel()
	<-h.doneCh
	h.cancel = nil
	h.doneCh = nil
}
