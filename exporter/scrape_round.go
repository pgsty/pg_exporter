package exporter

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
)

type scrapeRounds struct {
	mu     sync.Mutex
	active *scrapeRound
}

type scrapeReader struct{ context.Context }

// A round owns the collection context. done publishes the immutable response
// after the gather, including any bounded collector still finishing on cancellation.
type scrapeRound struct {
	context.Context
	group   *scrapeRounds
	cancel  context.CancelFunc
	first   *scrapeReader
	readers map[*scrapeReader]struct{} // protected by group.mu
	done    chan struct{}

	snapshot http.Handler
	stopped  error
}

// Err is checked before starting each database and collector. A reader's
// context can already be canceled while its HTTP goroutine is still waking up.
func (r *scrapeRound) Err() error {
	if err := r.Context.Err(); err != nil || r.first.Err() == nil {
		return err
	}
	r.group.mu.Lock()
	defer r.group.mu.Unlock()
	return r.checkReadersLocked()
}

func (r *scrapeRound) checkReadersLocked() error {
	if err := r.Context.Err(); err != nil {
		return err
	}
	for reader := range r.readers {
		if reader.Err() == nil {
			return nil
		}
	}
	r.cancel()
	return r.Context.Err()
}

func (g *scrapeRounds) wait(ctx context.Context, e *Exporter, extra prometheus.Gatherer) (http.Handler, error) {
	reader := &scrapeReader{ctx}
	for {
		g.mu.Lock()
		if err := ctx.Err(); err != nil {
			g.mu.Unlock()
			return nil, err
		}
		r := g.active
		if r != nil && r.checkReadersLocked() != nil {
			g.mu.Unlock()
			select {
			case <-r.done:
				continue // the canceled pass drained; join or start a fresh one
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if r == nil {
			work, cancel := context.WithTimeout(context.Background(), httpWriteTimeout)
			r = &scrapeRound{
				Context: work,
				group:   g,
				cancel:  cancel,
				first:   reader,
				readers: make(map[*scrapeReader]struct{}),
				done:    make(chan struct{}),
			}
			g.active = r
			go r.collect(e, extra)
		}
		r.readers[reader] = struct{}{}
		g.mu.Unlock()

		select {
		case <-r.done:
			return r.snapshot, r.stopped
		case <-ctx.Done():
			g.mu.Lock()
			delete(r.readers, reader)
			last := g.active == r && len(r.readers) == 0
			_ = r.checkReadersLocked()
			g.mu.Unlock()
			if last {
				<-r.done // preserve cleanup of the last reader's bounded SQL
			}
			return nil, ctx.Err()
		}
	}
}

func (r *scrapeRound) collect(e *Exporter, extra prometheus.Gatherer) {
	var families []*dto.MetricFamily
	var gatherErr error
	locked := e.lock.LockContext(r) == nil
	if locked {
		families, gatherErr = gatherMetrics(r, e, extra)
	}

	r.group.mu.Lock()
	r.stopped = r.checkReadersLocked()
	r.group.active = nil
	if locked {
		e.lock.Unlock() // detach this round before a reload can complete
	}
	r.group.mu.Unlock()
	r.cancel()

	if r.stopped == nil {
		if gatherErr != nil {
			logErrorf("error gathering metrics: %v", gatherErr)
		}
		r.snapshot = promhttp.HandlerFor(prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
			return families, gatherErr
		}), promhttp.HandlerOpts{})
	}
	close(r.done)
}

// Runs under the exporter lock, in a goroutine outside net/http's panic recovery.
func gatherMetrics(ctx context.Context, e *Exporter, extra prometheus.Gatherer) (families []*dto.MetricFamily, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("metric gather panicked: %v", p)
		}
	}()
	registry := prometheus.NewRegistry()
	registry.MustRegister(requestCollector{Exporter: e, ctx: ctx})
	if extra == nil {
		return registry.Gather()
	}
	return (prometheus.Gatherers{extra, registry}).Gather()
}
