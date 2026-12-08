package stripe

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

type fakeProvider struct {
	err error
}

func (fakeProvider) Name() string { return "fake" }

func (f fakeProvider) CreateCheckout(context.Context, CheckoutInput) (CheckoutResult, error) {
	return CheckoutResult{ProviderRef: "cs_1"}, f.err
}

func (fakeProvider) ParseWebhook(http.Header, []byte) (WebhookEvent, error) {
	return WebhookEvent{EventID: "evt_1"}, nil
}

func (f fakeProvider) GetCheckoutStatus(context.Context, string) (CheckoutStatus, error) {
	return CheckoutStatus{Status: "open"}, f.err
}

type observedRequest struct {
	provider, operation, result string
}

type recordingRequestMetrics struct {
	seen []observedRequest
}

func (r *recordingRequestMetrics) ObserveProviderRequest(provider, operation, result string, _ time.Duration) {
	r.seen = append(r.seen, observedRequest{provider, operation, result})
}

func TestInstrumentedReportsProviderCalls(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"ok", nil, "ok"},
		{"canceled", context.Canceled, "canceled"},
		{"error", errors.New("stripe down"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &recordingRequestMetrics{}
			p := NewInstrumented(fakeProvider{err: tt.err}, m)

			result, err := p.CreateCheckout(context.Background(), CheckoutInput{})
			if !errors.Is(err, tt.err) || result.ProviderRef != "cs_1" {
				t.Fatalf("CreateCheckout changed the result: %+v, %v", result, err)
			}
			if _, err := p.GetCheckoutStatus(context.Background(), "cs_1"); !errors.Is(err, tt.err) {
				t.Fatalf("GetCheckoutStatus changed the error: %v", err)
			}

			want := []observedRequest{
				{"fake", "create_checkout", tt.want},
				{"fake", "get_checkout_status", tt.want},
			}
			if len(m.seen) != len(want) || m.seen[0] != want[0] || m.seen[1] != want[1] {
				t.Errorf("observed %+v, want %+v", m.seen, want)
			}
		})
	}
}

func TestInstrumentedPassesThroughLocalCalls(t *testing.T) {
	m := &recordingRequestMetrics{}
	p := NewInstrumented(fakeProvider{}, m)

	if p.Name() != "fake" {
		t.Errorf("Name = %q, want fake", p.Name())
	}
	if evt, err := p.ParseWebhook(nil, nil); err != nil || evt.EventID != "evt_1" {
		t.Errorf("ParseWebhook = %+v, %v", evt, err)
	}
	if len(m.seen) != 0 {
		t.Errorf("ParseWebhook was timed: %+v", m.seen)
	}
}
