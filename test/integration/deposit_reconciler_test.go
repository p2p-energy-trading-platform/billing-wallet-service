//go:build integration

package integration

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/provider/stripe"
	"billing-wallet-service/internal/worker"

	"github.com/google/uuid"
)

// orphanDeposit creates a pending deposit that never got a Checkout session, as
// happens when Stripe refuses to create one.
func (e *depositEnv) orphanDeposit(t *testing.T, userID uuid.UUID) domain.Deposit {
	t.Helper()

	expiresAt := time.Now().Add(30 * time.Minute)
	created, err := e.deposits.CreatePendingDeposits(context.Background(), userID, uuid.NewString(), domain.Deposit{
		ID:             uuid.New(),
		Amount:         10_000,
		Provider:       "stripe",
		ChargeCurrency: "lkr",
		ChargeAmount:   10_000,
		ExpiresAt:      &expiresAt,
	})
	if err != nil {
		t.Fatalf("create pending deposit: %v", err)
	}

	return created
}

func (e *depositEnv) depositStatus(t *testing.T, userID, depositID uuid.UUID) domain.DepositStatus {
	t.Helper()

	dep, err := e.deposits.GetDepositForUser(context.Background(), userID, depositID)
	if err != nil {
		t.Fatalf("get deposit: %v", err)
	}

	return dep.Status
}

// sweepAll runs one sweep that treats every pending deposit as stale.
func (e *depositEnv) sweepAll(provider stripe.PaymentProvider) worker.DepositSweepStats {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reconciler := worker.NewDepositReconciler(e.deposits, provider, time.Minute, time.Nanosecond, 50, logger)

	return reconciler.Sweep(context.Background())
}

func TestSweepExpiresADepositThatNeverGotACheckoutSession(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	orphan := env.orphanDeposit(t, userID)
	open, sessionID := env.pendingDeposit(t, userID, 20_000)
	provider := stripe.NewMockProvider()
	provider.Sessions[sessionID] = stripe.CheckoutStatus{Status: "open", PaymentStatus: "unpaid"}

	stats := env.sweepAll(provider)

	if got := env.depositStatus(t, userID, orphan.ID); got != domain.DepositExpired {
		t.Errorf("orphan status = %s, want EXPIRED", got)
	}
	// A deposit whose Checkout is still open is left for the user to pay.
	if got := env.depositStatus(t, userID, open.ID); got != domain.DepositPending {
		t.Errorf("open deposit status = %s, want PENDING", got)
	}
	if stats.Expired != 1 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want 1 expired, 1 skipped, none failed", stats)
	}

	// The next sweep no longer sees the orphan.
	if again := env.sweepAll(provider); again.Checked != 1 || again.Failed != 0 {
		t.Errorf("second sweep = %+v, want only the open deposit checked", again)
	}
}

func TestExpireOrphanDepositLeavesDepositsWithASessionAlone(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	// Listed as an orphan, then given its session before the sweep reached it.
	withSession, _ := env.pendingDeposit(t, userID, 20_000)

	expired, err := env.deposits.ExpireOrphanDeposit(context.Background(), withSession.ID)

	if err != nil {
		t.Fatalf("ExpireOrphanDeposit: %v", err)
	}
	if expired {
		t.Error("expired a deposit that has a Checkout session")
	}
	if got := env.depositStatus(t, userID, withSession.ID); got != domain.DepositPending {
		t.Errorf("status = %s, want PENDING", got)
	}
}

func TestExpireOrphanDepositOnlyExpiresPendingDeposits(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	orphan := env.orphanDeposit(t, userID)
	if _, err := env.deposits.ExpireOrphanDeposit(context.Background(), orphan.ID); err != nil {
		t.Fatalf("first ExpireOrphanDeposit: %v", err)
	}

	again, err := env.deposits.ExpireOrphanDeposit(context.Background(), orphan.ID)

	if err != nil || again {
		t.Errorf("second ExpireOrphanDeposit = %v, %v; want false, nil", again, err)
	}
}
