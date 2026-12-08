package stripe

import (
	"context"
	"errors"
	"time"
)

// RequestMetrics is what the instrumented provider reports.
// observability.Metrics satisfies it.
type RequestMetrics interface {
	// ObserveProviderRequest: operation is create_checkout or get_checkout_status,
	// result is ok, canceled or error.
	ObserveProviderRequest(provider, operation, result string, took time.Duration)
}

// Instrumented times the provider's network calls. ParseWebhook only verifies a
// signature locally, so it passes through untimed.
type Instrumented struct {
	PaymentProvider
	metrics RequestMetrics
}

func NewInstrumented(inner PaymentProvider, metrics RequestMetrics) *Instrumented {
	return &Instrumented{PaymentProvider: inner, metrics: metrics}
}

func (p *Instrumented) CreateCheckout(ctx context.Context, in CheckoutInput) (CheckoutResult, error) {
	started := time.Now()
	result, err := p.PaymentProvider.CreateCheckout(ctx, in)
	p.metrics.ObserveProviderRequest(p.Name(), "create_checkout", requestResult(err), time.Since(started))
	return result, err
}

func (p *Instrumented) GetCheckoutStatus(ctx context.Context, ref string) (CheckoutStatus, error) {
	started := time.Now()
	status, err := p.PaymentProvider.GetCheckoutStatus(ctx, ref)
	p.metrics.ObserveProviderRequest(p.Name(), "get_checkout_status", requestResult(err), time.Since(started))
	return status, err
}

func requestResult(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "error"
	}
}

var _ PaymentProvider = (*Instrumented)(nil)
