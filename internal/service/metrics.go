package service

import (
	"context"
	"errors"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/store/postgres"

	"github.com/google/uuid"
)

// Metrics is what the usecases report. observability.Metrics satisfies it.
type Metrics interface {
	// ObserveSettlement: settled, already_settled, rejected, canceled or error.
	ObserveSettlement(result string)
	// ObserveReservation: reserved, insufficient_funds, rejected, canceled or error.
	ObserveReservation(result string)
	// ObserveDepositWebhook: credited, credited_late, failed, expired, amount_mismatch,
	// duplicate, pending, ignored, no_change, invalid_signature, rejected, canceled or error.
	ObserveDepositWebhook(outcome string)
}

// NopMetrics is the default, and can be embedded in test fakes.
type NopMetrics struct{}

func (NopMetrics) ObserveSettlement(string)     {}
func (NopMetrics) ObserveReservation(string)    {}
func (NopMetrics) ObserveDepositWebhook(string) {}

// failureResult classifies a failed operation. Caller mistakes and business
// refusals are "rejected", so only real failures count as "error".
func failureResult(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, domain.ErrUnavailable),
		errors.Is(err, domain.ErrRetryableContention),
		errors.Is(err, context.DeadlineExceeded):
		return "error"
	case isRejection(err):
		return "rejected"
	default:
		return "error"
	}
}

func isRejection(err error) bool {
	for _, target := range []error{
		domain.ErrBadAmount, domain.ErrValidation, domain.ErrMarketOrderNeedsCollar,
		domain.ErrInsufficientFunds, domain.ErrWalletFrozen, domain.ErrHoldInsufficient,
		domain.ErrPriceExceedsReservation, domain.ErrNotFound, domain.ErrHoldNotFound,
		domain.ErrIdempotencyConflict, domain.ErrAlreadySettled,
		domain.ErrWebhookSignatureInvalid, domain.ErrCallerNotAllowed,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func reservationResult(err error) string {
	switch {
	case err == nil:
		return "reserved"
	case errors.Is(err, domain.ErrInsufficientFunds):
		return "insufficient_funds"
	default:
		return failureResult(err)
	}
}

func settlementResult(result domain.SettlementResult, err error) string {
	switch {
	case err != nil:
		return failureResult(err)
	case result.AlreadySettled:
		return "already_settled"
	default:
		return "settled"
	}
}

// webhookErrorResult classifies a webhook that failed before or while being stored.
// A bad signature is its own outcome: a spike means someone is probing the endpoint
// or the signing secret is wrong.
func webhookErrorResult(err error) string {
	if errors.Is(err, domain.ErrWebhookSignatureInvalid) {
		return "invalid_signature"
	}
	return failureResult(err)
}

// depositWebhookResult says what a stored webhook did to the deposit.
func depositWebhookResult(outcome postgres.DepositConfirmOutcome, isPaid bool, terminal *domain.DepositStatus) string {
	switch {
	case outcome.AmountMismatch:
		return "amount_mismatch"
	case outcome.LateAfterExpiry:
		return "credited_late"
	case outcome.Processed && isPaid:
		return "credited"
	case outcome.Processed && terminal != nil && *terminal == domain.DepositFailed:
		return "failed"
	case outcome.Processed && terminal != nil:
		return "expired"
	case outcome.Deposit.ID == uuid.Nil:
		// The event was already stored, so no deposit was touched.
		return "duplicate"
	default:
		// Deposit exists but needs no change, e.g. already completed.
		return "no_change"
	}
}
