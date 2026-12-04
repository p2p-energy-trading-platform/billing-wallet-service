//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/store/postgres"

	"github.com/google/uuid"
)

type depositEnv struct {
	*reservationEnv
	deposits *postgres.DepositRepo
}

func newDepositEnv(t *testing.T) *depositEnv {
	t.Helper()

	env := newReservationEnv(t)
	pool, err := postgres.NewPool(context.Background(), env.serviceURL)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)

	return &depositEnv{reservationEnv: env, deposits: postgres.NewDepositRepo(pool)}
}

// pendingDeposit creates a deposit the way CreateDepositIntent does: pending, then
// given its Stripe Checkout session id.
func (e *depositEnv) pendingDeposit(t *testing.T, userID uuid.UUID, amount int64) (domain.Deposit, string) {
	t.Helper()
	ctx := context.Background()

	expiresAt := time.Now().Add(30 * time.Minute)
	created, err := e.deposits.CreatePendingDeposits(ctx, userID, uuid.NewString(), domain.Deposit{
		ID:             uuid.New(),
		Amount:         amount,
		Provider:       "stripe",
		ChargeCurrency: "lkr",
		ChargeAmount:   amount,
		ExpiresAt:      &expiresAt,
	})
	if err != nil {
		t.Fatalf("create pending deposit: %v", err)
	}

	sessionID := "cs_test_" + uuid.NewString()
	if _, err := e.deposits.AttachProviderRef(ctx, created.ID, sessionID); err != nil {
		t.Fatalf("attach provider ref: %v", err)
	}

	return created, sessionID
}

func (e *depositEnv) confirmPaid(t *testing.T, eventID, sessionID, currency string, amount int64) postgres.DepositConfirmOutcome {
	t.Helper()

	outcome, err := e.deposits.ConfirmDepositWebhook(context.Background(),
		"stripe", eventID, "checkout.session.completed", sessionID, "pi_test_"+eventID, currency, amount, true, nil)
	if err != nil {
		t.Fatalf("ConfirmDepositWebhook: %v", err)
	}

	return outcome
}

func TestPaidDepositCreditsTheWalletAndPostsABalancedJournal(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	deposit, sessionID := env.pendingDeposit(t, userID, 100_000)

	outcome := env.confirmPaid(t, "evt_1", sessionID, "lkr", 100_000)

	if !outcome.Processed || outcome.Deposit.Status != domain.DepositCompleted {
		t.Fatalf("outcome = %+v, want a completed deposit", outcome)
	}
	env.assertBalances(t, userID, 100_000, 0)

	var journalID uuid.UUID
	var provider, paymentIntent string
	err := env.db.QueryRowContext(context.Background(),
		`SELECT d.journal_id, j.metadata->>'provider', j.metadata->>'payment_intent_id'
		 FROM deposits d JOIN journals j ON j.id = d.journal_id WHERE d.id = $1`, deposit.ID).
		Scan(&journalID, &provider, &paymentIntent)
	if err != nil {
		t.Fatalf("read deposit journal: %v", err)
	}
	if provider != "stripe" || paymentIntent != "pi_test_evt_1" {
		t.Errorf("journal metadata = provider %q, payment intent %q", provider, paymentIntent)
	}
	if n := env.count(t, `SELECT count(*) FROM ledger_lines WHERE journal_id = $1`, journalID); n != 2 {
		t.Errorf("ledger lines = %d, want 2", n)
	}
	if n := env.count(t, `SELECT count(*) FROM (SELECT journal_id FROM ledger_lines GROUP BY journal_id HAVING SUM(amount) <> 0) j`); n != 0 {
		t.Errorf("%d journals do not sum to zero", n)
	}
}

func TestTheSamePaymentEventCreditsOnce(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	_, sessionID := env.pendingDeposit(t, userID, 100_000)

	env.confirmPaid(t, "evt_1", sessionID, "lkr", 100_000)
	env.confirmPaid(t, "evt_1", sessionID, "lkr", 100_000) // the same event redelivered
	env.confirmPaid(t, "evt_2", sessionID, "lkr", 100_000) // a different event for the same payment

	env.assertBalances(t, userID, 100_000, 0)
	if n := env.count(t, `SELECT count(*) FROM journals WHERE type = 'DEPOSIT'`); n != 1 {
		t.Errorf("deposit journals = %d, want 1", n)
	}
}

// Doc 06: the money was received, so a payment after expiry is still credited and
// flagged for review.
func TestAPaymentAfterExpiryIsCreditedAndFlagged(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	deposit, sessionID := env.pendingDeposit(t, userID, 100_000)
	exec(t, env.db, `UPDATE deposits SET status = 'EXPIRED' WHERE id = $1`, deposit.ID)

	outcome := env.confirmPaid(t, "evt_late", sessionID, "lkr", 100_000)

	if !outcome.LateAfterExpiry || outcome.Deposit.Status != domain.DepositCompleted {
		t.Fatalf("outcome = %+v, want completed and flagged late", outcome)
	}
	env.assertBalances(t, userID, 100_000, 0)

	var late string
	err := env.db.QueryRowContext(context.Background(),
		`SELECT j.metadata->>'late_after_expiry' FROM deposits d JOIN journals j ON j.id = d.journal_id WHERE d.id = $1`,
		deposit.ID).Scan(&late)
	if err != nil {
		t.Fatalf("read journal metadata: %v", err)
	}
	if late != "true" {
		t.Errorf("late_after_expiry = %q, want true", late)
	}
}

func TestAPaymentForADifferentAmountIsNotCredited(t *testing.T) {
	env := newDepositEnv(t)
	userID := uuid.New()
	_, sessionID := env.pendingDeposit(t, userID, 100_000)

	outcome := env.confirmPaid(t, "evt_1", sessionID, "lkr", 99_999)

	if !outcome.AmountMismatch || outcome.Processed {
		t.Errorf("outcome = %+v, want an unprocessed amount mismatch", outcome)
	}
	env.assertBalances(t, userID, 0, 0)
}
