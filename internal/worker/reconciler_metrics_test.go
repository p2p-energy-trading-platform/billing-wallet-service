package worker

import (
	"context"
	"sync"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"

	"github.com/google/uuid"
)

type recordingMetrics struct {
	mu     sync.Mutex
	sweeps []string // "worker:ok" or "worker:fail"
	items  map[string]int
	done   chan struct{}
}

func newRecordingMetrics() *recordingMetrics {
	return &recordingMetrics{items: map[string]int{}, done: make(chan struct{}, 1)}
}

func (r *recordingMetrics) ObserveSweep(worker string, ok bool, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := "fail"
	if ok {
		state = "ok"
	}
	r.sweeps = append(r.sweeps, worker+":"+state)
	select {
	case r.done <- struct{}{}:
	default:
	}
}

func (r *recordingMetrics) AddSweepItems(worker, outcome string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[worker+":"+outcome] += n
}

func TestReconcilerRunReportsSweep(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	store := &fakeHoldStore{
		orderIDs: []uuid.UUID{a, b},
		results: map[uuid.UUID]domain.HoldExpiry{
			a: {Expired: true, Released: 10},
			b: {Expired: true, Released: 20},
		},
	}

	m := newRecordingMetrics()
	r := NewReconciler(store, time.Hour, 10, discard())
	r.SetMetrics(m)

	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r.Run(ctx)
	}()

	select {
	case <-m.done:
	case <-time.After(2 * time.Second):
		t.Fatal("first sweep was not reported")
	}
	cancel()
	<-finished

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sweeps) != 1 || m.sweeps[0] != "hold:ok" {
		t.Errorf("sweeps = %v, want [hold:ok]", m.sweeps)
	}
	if m.items["hold:expired"] != 2 {
		t.Errorf("expired items = %d, want 2", m.items["hold:expired"])
	}
}

func TestReconcilerRunReportsFailedSweep(t *testing.T) {
	store := &fakeHoldStore{listErr: context.DeadlineExceeded}

	m := newRecordingMetrics()
	r := NewReconciler(store, time.Hour, 10, discard())
	r.SetMetrics(m)

	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r.Run(ctx)
	}()

	select {
	case <-m.done:
	case <-time.After(2 * time.Second):
		t.Fatal("failed sweep was not reported")
	}
	cancel()
	<-finished

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sweeps) != 1 || m.sweeps[0] != "hold:fail" {
		t.Errorf("sweeps = %v, want [hold:fail]", m.sweeps)
	}
}

func TestReconcilerWithoutMetricsDoesNotPanic(t *testing.T) {
	r := NewReconciler(&fakeHoldStore{}, time.Hour, 10, discard())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.Run(ctx) // the default nop metrics must be safe
}
