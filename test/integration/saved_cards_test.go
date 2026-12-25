//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/provider/stripe"
	"billing-wallet-service/internal/service"

	"github.com/google/uuid"
)

// ---- saved cards on the Stripe stand-in ----

type fakeCards struct {
	customers    map[string]string // customer id -> wallet id
	created      int               // CreateCustomer calls that made a new customer
	owner        map[string]string // payment method id -> customer id
	cards        map[string]stripe.Card
	defaults     map[string]string // customer id -> default payment method id
	detached     []string
	setups       []stripe.SetupInput
	charges      map[string]stripe.ChargeInput // idempotency key -> first charge
	chargeRefs   map[string]stripe.ChargeResult
	chargeErrors map[string]error
	chargeCalls  int
	redirect     string // when set, charges need 3-D Secure on this page
	decline      bool
}

func (f *fakeStripe) cardsState() *fakeCards {
	if f.cardState == nil {
		f.cardState = &fakeCards{
			customers: map[string]string{}, owner: map[string]string{}, cards: map[string]stripe.Card{},
			defaults: map[string]string{}, charges: map[string]stripe.ChargeInput{}, chargeRefs: map[string]stripe.ChargeResult{},
			chargeErrors: map[string]error{},
		}
	}
	return f.cardState
}

func (f *fakeStripe) CreateCustomer(_ context.Context, walletID, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	// Like Stripe's idempotency key customer:<wallet>: one customer per wallet.
	for id, wallet := range c.customers {
		if wallet == walletID {
			return id, nil
		}
	}
	c.created++
	id := fmt.Sprintf("cus_test_%d", c.created)
	c.customers[id] = walletID
	return id, nil
}

// saveCard plays the user completing the Stripe setup page.
func (f *fakeStripe) saveCard(customerID, brand, last4 string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	id := "pm_test_" + uuid.NewString()
	c.owner[id] = customerID
	c.cards[id] = stripe.Card{ID: id, Brand: brand, Last4: last4, ExpMonth: 9, ExpYear: 2099}
	return id
}


func (f *fakeStripe) setCardFingerprint(id, fingerprint string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	card := c.cards[id]
	card.Fingerprint = fingerprint
	c.cards[id] = card
}

func (f *fakeStripe) ListCards(_ context.Context, customerID string) (stripe.CardList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	list := stripe.CardList{DefaultID: c.defaults[customerID]}
	for id, owner := range c.owner {
		if owner == customerID {
			list.Cards = append(list.Cards, c.cards[id])
		}
	}
	return list, nil
}

func (f *fakeStripe) CreateSetupSession(_ context.Context, in stripe.SetupInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	c.setups = append(c.setups, in)
	return "https://checkout.stripe.test/setup/" + in.CustomerID, nil
}

func (f *fakeStripe) PaymentMethodCustomer(_ context.Context, paymentMethodID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cardsState().owner[paymentMethodID], nil
}

func (f *fakeStripe) DetachPaymentMethod(_ context.Context, paymentMethodID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	delete(c.owner, paymentMethodID)
	c.detached = append(c.detached, paymentMethodID)
	return nil
}

func (f *fakeStripe) SetDefaultPaymentMethod(_ context.Context, customerID, paymentMethodID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cardsState().defaults[customerID] = paymentMethodID
	return nil
}

func (f *fakeStripe) ChargeSavedCard(_ context.Context, in stripe.ChargeInput) (stripe.ChargeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardsState()
	c.chargeCalls++
	if first, ok := c.charges[in.IdempotencyKey]; ok {
		if first != in {
			return stripe.ChargeResult{}, fmt.Errorf("%w: keys for idempotent requests can only be used with the same parameters", domain.ErrUnavailable)
		}
		return c.chargeRefs[in.IdempotencyKey], c.chargeErrors[in.IdempotencyKey]
	}
	result := stripe.ChargeResult{ProviderRef: "pi_test_" + uuid.NewString(), RedirectURL: c.redirect}
	c.charges[in.IdempotencyKey] = in
	c.chargeRefs[in.IdempotencyKey] = result
	if c.decline {
		c.chargeErrors[in.IdempotencyKey] = fmt.Errorf("%w: Your card was declined.", domain.ErrPaymentDeclined)
	}
	return result, c.chargeErrors[in.IdempotencyKey]
}

// ---- helpers ----

const (
	setupSuccessURL = "http://localhost:3000/wallet?card=added"
	setupCancelURL  = "http://localhost:3000/wallet?card=cancelled"
)

// customerOf adds a card the way the app does: setup session, then the user saves a card.
func (e *depositIntentEnv) addCard(t *testing.T, user uuid.UUID, brand, last4 string) string {
	t.Helper()
	if _, err := e.usecase.CreateCardSetupSession(context.Background(), user, setupSuccessURL, setupCancelURL); err != nil {
		t.Fatalf("CreateCardSetupSession: %v", err)
	}
	setups := e.stripe.cardsState().setups
	return e.stripe.saveCard(setups[len(setups)-1].CustomerID, brand, last4)
}

func (e *depositIntentEnv) oneClick(user uuid.UUID, key string, amount int64, paymentMethodID string) (service.DepositIntentResult, error) {
	return e.usecase.CreateDepositIntent(context.Background(), service.CreateDepositInput{
		UserID: user, IdempotencyKey: key, Amount: amount, PaymentMethodID: paymentMethodID,
		SuccessURL: "http://localhost:3000/wallet?deposit=success",
		CancelURL:  "http://localhost:3000/wallet?deposit=cancelled",
	})
}

// ---- tests ----

func TestNoSavedCardsBeforeAnyAreAdded(t *testing.T) {
	e := newDepositIntentEnv(t)

	cards, err := e.usecase.ListPaymentMethods(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 0 {
		t.Fatalf("cards = %+v, want none", cards)
	}
	if e.stripe.cardsState().created != 0 {
		t.Fatal("listing cards created a Stripe customer")
	}
}

func TestCardSetupUsesOneStripeCustomerPerWallet(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()

	first, err := e.usecase.CreateCardSetupSession(context.Background(), user, setupSuccessURL, setupCancelURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.usecase.CreateCardSetupSession(context.Background(), user, setupSuccessURL, setupCancelURL); err != nil {
		t.Fatal(err)
	}

	if first == "" {
		t.Fatal("no setup page URL")
	}
	setups := e.stripe.cardsState().setups
	if e.stripe.cardsState().created != 1 || setups[0].CustomerID != setups[1].CustomerID {
		t.Fatalf("customers created %d, setups %+v; want one customer reused", e.stripe.cardsState().created, setups)
	}
	if n := e.count(t, `SELECT count(*) FROM wallets w WHERE w.user_id = $1 AND w.stripe_customer_id = $2`, user, setups[0].CustomerID); n != 1 {
		t.Fatalf("customer stored on %d wallets, want 1", n)
	}
}

func TestSavedCardsAreListedWithTheDefault(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	visa := e.addCard(t, user, "visa", "4242")
	e.addCard(t, user, "mastercard", "4444")
	if err := e.usecase.SetDefaultPaymentMethod(context.Background(), user, visa); err != nil {
		t.Fatal(err)
	}

	cards, err := e.usecase.ListPaymentMethods(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}

	if len(cards) != 2 {
		t.Fatalf("cards = %+v, want 2", cards)
	}
	for _, card := range cards {
		if card.IsDefault != (card.ID == visa) {
			t.Fatalf("card %+v: default should be only the visa", card)
		}
	}
}

func TestDuplicateCardsAreDeduplicatedAndDefaultIsPreserved(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	first := e.addCard(t, user, "visa", "4242")
	second := e.addCard(t, user, "visa", "4242")
	e.stripe.setCardFingerprint(first, "shared_fingerprint")
	e.stripe.setCardFingerprint(second, "shared_fingerprint")

	defaultID, keptID := first, second
	if defaultID > keptID {
		defaultID, keptID = keptID, defaultID
	}
	if err := e.usecase.SetDefaultPaymentMethod(context.Background(), user, defaultID); err != nil {
		t.Fatal(err)
	}

	cards, err := e.usecase.ListPaymentMethods(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Fatalf("cards = %+v, want one card", cards)
	}
	if cards[0].ID != keptID || !cards[0].IsDefault {
		t.Fatalf("card = %+v, want kept card %q as default", cards[0], keptID)
	}

	detached := e.stripe.cardsState().detached
	if len(detached) != 1 || detached[0] != defaultID {
		t.Fatalf("detached = %v, want duplicate %q", detached, defaultID)
	}
}

func TestCardsOfAnotherUserCannotBeUsed(t *testing.T) {
	e := newDepositIntentEnv(t)
	alice, mallory := uuid.New(), uuid.New()
	alicesCard := e.addCard(t, alice, "visa", "4242")
	e.addCard(t, mallory, "visa", "1111")
	ctx := context.Background()

	if err := e.usecase.RemovePaymentMethod(ctx, mallory, alicesCard); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("remove: err = %v, want ErrNotFound", err)
	}
	if err := e.usecase.SetDefaultPaymentMethod(ctx, mallory, alicesCard); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("set default: err = %v, want ErrNotFound", err)
	}
	if _, err := e.oneClick(mallory, "steal-1", 5_000, alicesCard); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("deposit: err = %v, want ErrNotFound", err)
	}
	if len(e.stripe.cardsState().detached) != 0 || len(e.stripe.cardsState().charges) != 0 {
		t.Fatal("another user's card was detached or charged")
	}
}

func TestRemovingACardDetachesIt(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "4242")

	if err := e.usecase.RemovePaymentMethod(context.Background(), user, card); err != nil {
		t.Fatal(err)
	}

	cards, _ := e.usecase.ListPaymentMethods(context.Background(), user)
	if len(cards) != 0 {
		t.Fatalf("cards = %+v, want none", cards)
	}
}

func TestCheckoutDepositSavesTheCardForNextTime(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()

	if _, err := e.createIntent(user, "first-deposit", 5_000); err != nil {
		t.Fatal(err)
	}

	for _, call := range e.stripe.sessions {
		if call.in.CustomerID == "" {
			t.Fatal("the Checkout deposit has no Stripe customer, so its card is not saved")
		}
	}
}

func TestOneClickDepositChargesTheSavedCardAndIsCreditedByTheWebhook(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "4242")

	result, err := e.oneClick(user, "one-click-1", 5_000, card)
	if err != nil {
		t.Fatal(err)
	}

	if result.CheckoutURL != "" {
		t.Fatalf("checkout URL = %q, want none (no 3-D Secure)", result.CheckoutURL)
	}
	if result.Deposit.ProviderRef == nil || len(e.stripe.sessions) != 0 {
		t.Fatalf("deposit = %+v; want a PaymentIntent and no Checkout session", result.Deposit)
	}
	charge := e.stripe.cardsState().charges["charge:"+result.Deposit.ID.String()]
	if charge.PaymentMethodID != card || charge.ChargeAmount != 5_000 || charge.CustomerID == "" {
		t.Fatalf("charge = %+v", charge)
	}

	// Stripe's payment_intent.succeeded webhook credits the wallet.
	e.confirmPaid(t, "evt_pi_1", *result.Deposit.ProviderRef, "lkr", 5_000)
	e.assertBalances(t, user, 5_000, 0)
}

func TestOneClickDepositNeeding3DSecureReturnsTheBankPage(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "3155")
	e.stripe.cardsState().redirect = "https://hooks.stripe.test/3d_secure/redirect"

	result, err := e.oneClick(user, "one-click-3ds", 5_000, card)
	if err != nil {
		t.Fatal(err)
	}

	if result.CheckoutURL != "https://hooks.stripe.test/3d_secure/redirect" {
		t.Fatalf("checkout URL = %q, want the bank's page", result.CheckoutURL)
	}
}

func TestRetriedOneClickDepositReturnsTheSameCharge(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "4242")

	first, err := e.oneClick(user, "one-click-retry", 5_000, card)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	retry, err := e.oneClick(user, "one-click-retry", 5_000, card)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}

	if retry.Deposit.ID != first.Deposit.ID || *retry.Deposit.ProviderRef != *first.Deposit.ProviderRef {
		t.Fatalf("retry = %+v, want the first deposit and charge %+v", retry.Deposit, first.Deposit)
	}
	if n := len(e.stripe.cardsState().charges); n != 1 {
		t.Fatalf("%d charges, want 1", n)
	}
}

func TestDeclinedCardIsFailedWebhookIsHandledAndRetryIsDeclined(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "0002")
	e.stripe.cardsState().decline = true

	const key = "declined"
	_, err := e.oneClick(user, key, 5_000, card)
	if !errors.Is(err, domain.ErrPaymentDeclined) {
		t.Fatalf("err = %v, want ErrPaymentDeclined", err)
	}
	var depositID uuid.UUID
	var providerRef, status string
	if err := e.db.QueryRowContext(context.Background(), `
		SELECT d.id, d.provider_ref, d.status
		FROM deposits d JOIN wallets w ON w.id = d.wallet_id
		WHERE w.user_id = $1 AND d.idempotency_key = $2`, user, key).
		Scan(&depositID, &providerRef, &status); err != nil {
		t.Fatalf("load declined deposit: %v", err)
	}
	if status != string(domain.DepositFailed) {
		t.Fatalf("status = %s, want FAILED", status)
	}
	if !strings.HasPrefix(providerRef, "pi_test_") {
		t.Fatalf("provider_ref = %q, want a PaymentIntent ID", providerRef)
	}
	e.assertBalances(t, user, 0, 0)

	if err := e.receiveWebhook(t, stripe.WebhookEvent{
		EventID: "evt_declined", Type: "payment_intent.payment_failed", ProviderRef: providerRef,
		PaymentIntent: providerRef, PaymentStatus: "unpaid", Currency: "lkr", SavedCard: true,
	}); err != nil {
		t.Fatalf("payment_failed webhook after decline: %v", err)
	}
	deposit, err := e.usecase.GetDeposit(context.Background(), user, depositID)
	if err != nil {
		t.Fatalf("get declined deposit after webhook: %v", err)
	}
	if deposit.Status != domain.DepositFailed || deposit.ProviderRef == nil || *deposit.ProviderRef != providerRef {
		t.Fatalf("deposit after webhook = %+v, want unchanged FAILED deposit", deposit)
	}
	e.assertBalances(t, user, 0, 0)

	_, err = e.oneClick(user, key, 5_000, card)
	if !errors.Is(err, domain.ErrPaymentDeclined) {
		t.Fatalf("retry err = %v, want ErrPaymentDeclined", err)
	}
	if calls := e.stripe.cardsState().chargeCalls; calls != 1 {
		t.Fatalf("saved-card charge calls = %d, want 1", calls)
	}
	if count := e.depositCount(t, user); count != 1 {
		t.Fatalf("deposit count = %d, want 1", count)
	}
	e.assertBalances(t, user, 0, 0)
}

func (e *depositIntentEnv) receiveWebhook(t *testing.T, evt stripe.WebhookEvent) error {
	t.Helper()
	e.stripe.webhook = evt
	_, err := e.usecase.ConfirmDeposit(context.Background(), nil, nil)
	return err
}

func TestSavedCardPaymentWebhookCreditsTheWallet(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "4242")
	result, err := e.oneClick(user, "webhook-paid", 5_000, card)
	if err != nil {
		t.Fatal(err)
	}

	err = e.receiveWebhook(t, stripe.WebhookEvent{
		EventID: "evt_paid", Type: "payment_intent.succeeded", ProviderRef: *result.Deposit.ProviderRef,
		PaymentIntent: *result.Deposit.ProviderRef, PaymentStatus: "paid", Currency: "lkr", AmountTotal: 5_000, SavedCard: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	e.assertBalances(t, user, 5_000, 0)
}

func TestSavedCardPaymentFailureFailsTheDeposit(t *testing.T) {
	e := newDepositIntentEnv(t)
	user := uuid.New()
	card := e.addCard(t, user, "visa", "4242")
	result, err := e.oneClick(user, "webhook-failed", 5_000, card)
	if err != nil {
		t.Fatal(err)
	}

	err = e.receiveWebhook(t, stripe.WebhookEvent{
		EventID: "evt_failed", Type: "payment_intent.payment_failed", ProviderRef: *result.Deposit.ProviderRef,
		PaymentIntent: *result.Deposit.ProviderRef, PaymentStatus: "unpaid", Currency: "lkr", SavedCard: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	deposit, err := e.usecase.GetDeposit(context.Background(), user, result.Deposit.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deposit.Status != domain.DepositFailed {
		t.Fatalf("status = %s, want FAILED", deposit.Status)
	}
	e.assertBalances(t, user, 0, 0)
}

func TestCheckoutPaymentIntentWebhooksAreIgnored(t *testing.T) {
	e := newDepositIntentEnv(t)

	// Checkout's own PaymentIntent: its deposit is settled by checkout.session.* events.
	err := e.receiveWebhook(t, stripe.WebhookEvent{
		EventID: "evt_checkout_pi", Type: "payment_intent.succeeded", ProviderRef: "pi_from_checkout",
		PaymentIntent: "pi_from_checkout", PaymentStatus: "paid", Currency: "lkr", AmountTotal: 5_000,
	})

	if err != nil {
		t.Fatalf("err = %v, want it ignored (an error makes Stripe retry for days)", err)
	}
}
