package service

import (
	"errors"
	"fmt"
	"testing"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/store/postgres"

	"github.com/google/uuid"
)

func TestDepositWebhookResult(t *testing.T) {
	failed, expired := domain.DepositFailed, domain.DepositExpired
	dep := domain.Deposit{ID: uuid.New()}

	tests := []struct {
		name     string
		outcome  postgres.DepositConfirmOutcome
		isPaid   bool
		terminal *domain.DepositStatus
		want     string
	}{
		{"credited", postgres.DepositConfirmOutcome{Processed: true, Deposit: dep}, true, nil, "credited"},
		{"credited late", postgres.DepositConfirmOutcome{Processed: true, Deposit: dep, LateAfterExpiry: true}, true, nil, "credited_late"},
		{"amount mismatch", postgres.DepositConfirmOutcome{Deposit: dep, AmountMismatch: true}, true, nil, "amount_mismatch"},
		{"failed", postgres.DepositConfirmOutcome{Processed: true, Deposit: dep}, false, &failed, "failed"},
		{"expired", postgres.DepositConfirmOutcome{Processed: true, Deposit: dep}, false, &expired, "expired"},
		{"duplicate event", postgres.DepositConfirmOutcome{}, true, nil, "duplicate"},
		{"already completed", postgres.DepositConfirmOutcome{Deposit: dep}, true, nil, "no_change"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := depositWebhookResult(tt.outcome, tt.isPaid, tt.terminal); got != tt.want {
				t.Errorf("depositWebhookResult = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWebhookErrorResult(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"bad signature", domain.ErrWebhookSignatureInvalid, "invalid_signature"},
		{"wrapped bad signature", fmt.Errorf("x: %w", domain.ErrWebhookSignatureInvalid), "invalid_signature"},
		{"deposit not found yet", domain.ErrNotFound, "rejected"},
		{"database down", domain.ErrUnavailable, "error"},
		{"malformed body", errors.New("decode Stripe checkout session"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := webhookErrorResult(tt.err); got != tt.want {
				t.Errorf("webhookErrorResult(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
