package postgres

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"
)

func recordContention(t *testing.T) func() []string {
	t.Helper()

	var mu sync.Mutex
	var seen []string
	SetContentionObserver(func(outcome string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, outcome)
	})
	t.Cleanup(func() { SetContentionObserver(nil) })

	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestContentionObserverReportsRetryThenSuccess(t *testing.T) {
	seen := recordContention(t)

	calls := 0
	err := retryOnContention(context.Background(), 3, time.Millisecond, func() error {
		calls++
		if calls == 1 {
			return domain.ErrRetryableContention
		}
		return nil
	})

	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if got, want := seen(), []string{"retried"}; !reflect.DeepEqual(got, want) {
		t.Errorf("observed %v, want %v", got, want)
	}
}

func TestContentionObserverReportsExhausted(t *testing.T) {
	seen := recordContention(t)

	err := retryOnContention(context.Background(), 3, time.Millisecond, func() error {
		return domain.ErrRetryableContention
	})

	if err == nil {
		t.Fatal("err = nil, want ErrRetryableContention")
	}
	if got, want := seen(), []string{"retried", "retried", "exhausted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("observed %v, want %v", got, want)
	}
}

func TestContentionObserverIgnoresOtherErrorsAndSuccess(t *testing.T) {
	seen := recordContention(t)

	_ = retryOnContention(context.Background(), 3, time.Millisecond, func() error { return nil })
	_ = retryOnContention(context.Background(), 3, time.Millisecond, func() error { return domain.ErrNotFound })

	if got := seen(); len(got) != 0 {
		t.Errorf("observed %v, want nothing", got)
	}
}
