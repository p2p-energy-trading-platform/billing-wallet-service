package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"billing-wallet-service/internal/domain"
)

func TestFailureResult(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"canceled", context.Canceled, "canceled"},
		{"wrapped canceled", fmt.Errorf("x: %w", context.Canceled), "canceled"},
		{"validation", domain.ErrValidation, "rejected"},
		{"bad amount", domain.ErrBadAmount, "rejected"},
		{"insufficient funds", domain.ErrInsufficientFunds, "rejected"},
		{"wrapped not found", fmt.Errorf("x: %w", domain.ErrNotFound), "rejected"},
		{"unavailable", domain.ErrUnavailable, "error"},
		{"contention", domain.ErrRetryableContention, "error"},
		{"deadline", context.DeadlineExceeded, "error"},
		{"unknown", errors.New("boom"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := failureResult(tt.err); got != tt.want {
				t.Errorf("failureResult(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestReservationResult(t *testing.T) {
	if got := reservationResult(nil); got != "reserved" {
		t.Errorf("nil = %q, want reserved", got)
	}
	if got := reservationResult(domain.ErrInsufficientFunds); got != "insufficient_funds" {
		t.Errorf("insufficient funds = %q, want insufficient_funds", got)
	}
	if got := reservationResult(domain.ErrWalletFrozen); got != "rejected" {
		t.Errorf("wallet frozen = %q, want rejected", got)
	}
	if got := reservationResult(errors.New("boom")); got != "error" {
		t.Errorf("unknown = %q, want error", got)
	}
}

func TestSettlementResult(t *testing.T) {
	if got := settlementResult(domain.SettlementResult{}, nil); got != "settled" {
		t.Errorf("settled = %q", got)
	}
	if got := settlementResult(domain.SettlementResult{AlreadySettled: true}, nil); got != "already_settled" {
		t.Errorf("already settled = %q", got)
	}
	if got := settlementResult(domain.SettlementResult{}, domain.ErrValidation); got != "rejected" {
		t.Errorf("validation = %q", got)
	}
	if got := settlementResult(domain.SettlementResult{}, context.Canceled); got != "canceled" {
		t.Errorf("canceled = %q", got)
	}
	if got := settlementResult(domain.SettlementResult{}, errors.New("boom")); got != "error" {
		t.Errorf("unknown = %q", got)
	}
}
