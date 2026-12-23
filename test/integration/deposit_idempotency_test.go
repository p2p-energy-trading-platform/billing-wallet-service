//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/provider/stripe"
	"billing-wallet-service/internal/service"
	"billing-wallet-service/internal/store/postgres"
	"billing-wallet-service/internal/worker"

	"github.com/google/uuid"
)

// fakeStripe follows Stripe's idempotency rule: the same key with the same
// parameters returns the first session; the same key with different parameters
// is an error. A new session must last at least 30 minutes, as Stripe documents.
type fakeStripe struct {
	mu        sync.Mutex
	sessions  map[string]stripeCall
	failNext  bool
	created   int
	cardState *fakeCards
	webhook   stripe.WebhookEvent // what ParseWebhook returns
}

type stripeCall struct {
	in     stripe.CheckoutInput
	result stripe.CheckoutResult
}

func (f *fakeStripe) Name() string { return "stripe" }

func (f *fakeStripe) CreateCheckout(_ context.Context, in stripe.CheckoutInput) (stripe.CheckoutResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.failNext {
		f.failNext = false
		return stripe.CheckoutResult{}, fmt.Errorf("%w: stripe timed out", domain.ErrUnavailable)
	}
	// Stripe sees expires_at in whole seconds.
	in.ExpiresAt = time.Unix(in.ExpiresAt.Unix(), 0)
	if previous, ok := f.sessions[in.IdempotencyKey]; ok {
		if !reflect.DeepEqual(previous.in, in) {
			return stripe.CheckoutResult{}, fmt.Errorf("%w: keys for idempotent requests can only be used with the same parameters", domain.ErrUnavailable)
		}
		return previous.result, nil
	}
	if time.Until(in.ExpiresAt) < 30*time.Minute {
		return stripe.CheckoutResult{}, fmt.Errorf("%w: expires_at must be at least 30 minutes from Checkout Session creation", domain.ErrUnavailable)
	}

	f.created++
	ref := fmt.Sprintf("cs_test_%d_%s", f.created, uuid.NewString())
	result := stripe.CheckoutResult{ProviderRef: ref, CheckoutURL: "https://checkout.stripe.test/" + ref}
	f.sessions[in.IdempotencyKey] = stripeCall{in: in, result: result}
	return result, nil
}

func (f *fakeStripe) ParseWebhook(http.Header, []byte) (stripe.WebhookEvent, error) {
	if f.webhook.EventID == "" {
		return stripe.WebhookEvent{}, errors.New("no webhook set")
	}
	return f.webhook, nil
}

func (f *fakeStripe) GetCheckoutStatus(context.Context, string) (stripe.CheckoutStatus, error) {
	return stripe.CheckoutStatus{}, errors.New("not used")
}

type depositIntentEnv struct {
	*depositEnv
	stripe  *fakeStripe
	usecase *service.WalletUsecase
}

func newDepositIntentEnv(t *testing.T) *depositIntentEnv {
	t.Helper()

	env := newDepositEnv(t)
	pool, err := postgres.NewPool(context.Background(), env.serviceURL)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)

	fake := &fakeStripe{sessions: map[string]stripeCall{}}
	usecase := service.NewWalletUsecase(
		postgres.NewWalletRepo(pool), postgres.NewDepositRepo(pool), postgres.NewWithdrawalRepo(pool),
		fake, service.DepositConfig{ChargeCurrency: "lkr", SessionTTL: service.DefaultSessionTTL},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	return &depositIntentEnv{depositEnv: env, stripe: fake, usecase: usecase}
}

func (e *depositIntentEnv) createIntent(userID uuid.UUID, key string, amount int64) (service.DepositIntentResult, error) {
	return e.usecase.CreateDepositIntent(context.Background(), service.CreateDepositInput{
		UserID:         userID,
		IdempotencyKey: key,
		Amount:         amount,
		SuccessURL:     "http://localhost:3000/wallet?deposit=success",
		CancelURL:      "http://localhost:3000/wallet?deposit=cancelled",
	})
}

func (e *depositIntentEnv) depositCount(t *testing.T, userID uuid.UUID) int {
	t.Helper()

	return e.count(t, `SELECT count(*) FROM deposits d JOIN wallets w ON w.id = d.wallet_id WHERE w.user_id = $1`, userID)
}

func TestRetriedDepositIntentReturnsTheSameDepositAndCheckout(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()

	first, err := e.createIntent(user, "deposit-key-1", 5_000)
	if err != nil {
		t.Fatalf("first request: %v", err)
	}
	// The response was lost, so the client sends the same request again a moment
	// later (Stripe compares expires_at in whole seconds).
	time.Sleep(1100 * time.Millisecond)
	retry, err := e.createIntent(user, "deposit-key-1", 5_000)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}

	if retry.Deposit.ID != first.Deposit.ID || retry.CheckoutURL != first.CheckoutURL {
		t.Fatalf("retry = %s %s, want the first deposit %s %s", retry.Deposit.ID, retry.CheckoutURL, first.Deposit.ID, first.CheckoutURL)
	}
	if n := e.depositCount(t, user); n != 1 {
		t.Fatalf("%d deposits, want 1", n)
	}
	if e.stripe.created != 1 {
		t.Fatalf("%d Stripe sessions, want 1", e.stripe.created)
	}
}

func TestDepositRetryAfterAFailedCheckoutReusesTheDeposit(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()

	e.stripe.failNext = true
	if _, err := e.createIntent(user, "deposit-key-2", 5_000); err == nil {
		t.Fatal("first request succeeded although Stripe failed")
	}
	retry, err := e.createIntent(user, "deposit-key-2", 5_000)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}

	if retry.CheckoutURL == "" || retry.Deposit.ProviderRef == nil {
		t.Fatalf("retry = %+v, want a checkout session", retry)
	}
	if n := e.depositCount(t, user); n != 1 {
		t.Fatalf("%d deposits, want 1 (no orphan left by the failed attempt)", n)
	}
}

// The stored expiry never changes, so it must leave Stripe's 30 minutes for as
// long as a deposit without a session can be retried: until the reconciler
// expires it.
func TestDepositRetryJustBeforeTheReconcilerExpiresItStillGetsACheckout(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()

	e.stripe.failNext = true
	if _, err := e.createIntent(user, "deposit-key-late", 5_000); err == nil {
		t.Fatal("first request succeeded although Stripe failed")
	}
	age := worker.DefaultDepositStaleAfter + worker.DefaultDepositInterval
	exec(t, e.db, `
		UPDATE deposits SET created_at = created_at - $1::interval, expires_at = expires_at - $1::interval
		WHERE idempotency_key = 'deposit-key-late'`, age.String())

	retry, err := e.createIntent(user, "deposit-key-late", 5_000)
	if err != nil {
		t.Fatalf("retry after %s: %v", age, err)
	}

	if retry.CheckoutURL == "" || retry.Deposit.ProviderRef == nil {
		t.Fatalf("retry = %+v, want a checkout session", retry)
	}
	if n := e.depositCount(t, user); n != 1 {
		t.Fatalf("%d deposits, want 1", n)
	}
}

func TestDepositKeyReusedForADifferentAmountIsRefused(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	if _, err := e.createIntent(user, "deposit-key-3", 5_000); err != nil {
		t.Fatalf("first request: %v", err)
	}

	_, err := e.createIntent(user, "deposit-key-3", 9_000)

	if !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("err = %v, want ErrIdempotencyConflict", err)
	}
	if n := e.depositCount(t, user); n != 1 {
		t.Fatalf("%d deposits, want 1", n)
	}
}

func TestDepositKeysAreScopedToTheUser(t *testing.T) {
	e := newDepositIntentEnv(t)
	alice, bob := uuid.New(), uuid.New()

	a, err := e.createIntent(alice, "same-key-123", 5_000)
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	b, err := e.createIntent(bob, "same-key-123", 5_000)
	if err != nil {
		t.Fatalf("bob: %v", err)
	}

	if a.Deposit.ID == b.Deposit.ID {
		t.Fatal("two users with the same key got the same deposit")
	}
}
