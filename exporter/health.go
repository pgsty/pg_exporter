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

const healthProbeInterval = time.Second

type healthSnapshot struct {
	state      healthState
	observedAt time.Time
}

// healthMonitor owns the lock-free HTTP health snapshot and the decoupled 1s
// background probe loop. Its zero value represents healthStatusUnknown.
type healthMonitor struct {
	snapshot     atomic.Pointer[healthSnapshot]
	probeTimeout time.Duration // fixed before the initial observation
	probeMu      sync.Mutex
	loopMu       sync.Mutex
	cancel       context.CancelFunc
	doneCh       chan struct{}
}

func (h *healthMonitor) state() healthState {
	s := h.snapshot.Load()
	// Allow the next tick, its probe budget and one missed tick. A blocked
	// driver may not return promptly when its context expires.
	if s == nil || time.Since(s.observedAt) >= 2*healthProbeInterval+h.probeTimeout {
		return healthStatusUnknown
	}
	return s.state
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
	h.snapshot.Store(nil)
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
	h.snapshot.Store(&healthSnapshot{state: state, observedAt: time.Now()})
}

func (h *healthMonitor) probe(ctx context.Context, probeFn healthProbeFunc) error {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	started := time.Now()
	up, recovery, starting, err := probeFn(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A late success can contain a role sampled before a promotion.
	if up && h.probeTimeout > 0 && time.Since(started) >= h.probeTimeout {
		return context.DeadlineExceeded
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
		ticker := time.NewTicker(healthProbeInterval)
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
