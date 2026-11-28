package exporter

import (
	"net/http"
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

type healthRequirement int

const (
	healthRequireAnyUp healthRequirement = iota
	healthRequirePrimary
	healthRequireReplica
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

// healthMonitor owns the lock-free HTTP health snapshot and the decoupled 1s
// background probe loop. Its zero value represents healthStatusUnknown.
type healthMonitor struct {
	status  atomic.Int32
	probeMu sync.Mutex
	loopMu  sync.Mutex
	stopCh  chan struct{}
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

// evaluate reads the atomic health snapshot once and derives both HTTP status
// code and plain-text body from that single value.
func (h *healthMonitor) evaluate(req healthRequirement) (statusCode int, body string) {
	state := h.state()
	body = state.String()
	if state != healthStatusPrimary && state != healthStatusReplica {
		return http.StatusServiceUnavailable, body
	}
	switch req {
	case healthRequirePrimary:
		if state == healthStatusPrimary {
			return http.StatusOK, body
		}
		return http.StatusNotFound, body
	case healthRequireReplica:
		if state == healthStatusReplica {
			return http.StatusOK, body
		}
		return http.StatusNotFound, body
	default:
		return http.StatusOK, body
	}
}

func (h *healthMonitor) probe(probeFn func() (up, recovery, starting bool, err error)) error {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	up, recovery, starting, err := probeFn()
	h.set(up, recovery, starting)
	return err
}

func (h *healthMonitor) start(probeFn func() (up, recovery, starting bool, err error)) {
	h.loopMu.Lock()
	if h.stopCh != nil {
		h.loopMu.Unlock()
		return
	}
	stopCh, doneCh := make(chan struct{}), make(chan struct{})
	h.stopCh, h.doneCh = stopCh, doneCh
	h.loopMu.Unlock()

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()

		// Decoupled 1s probe loop: HTTP health checks stay lock-free and never
		// wait on slow or failing /metrics scrapes.
		_ = h.probe(probeFn)
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				_ = h.probe(probeFn)
			}
		}
	}()
}

func (h *healthMonitor) stop() {
	h.loopMu.Lock()
	stopCh, doneCh := h.stopCh, h.doneCh
	h.stopCh, h.doneCh = nil, nil
	h.loopMu.Unlock()

	if stopCh == nil {
		return
	}
	close(stopCh)
	if doneCh != nil {
		<-doneCh
	}
}
