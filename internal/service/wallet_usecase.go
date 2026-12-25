package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/provider/stripe"
	"billing-wallet-service/internal/store/postgres"

	"github.com/google/uuid"
)

type WalletStore interface {
	FindWalletByUserID(ctx context.Context, userID uuid.UUID) (domain.Wallet, error)
	// CreateWallet returns the user's existing wallet if another request created it first.
	CreateWallet(ctx context.Context, userID uuid.UUID) (domain.Wallet, error)
	ListTransactions(ctx context.Context, userID uuid.UUID, query domain.TransactionQuery) ([]domain.Transaction, error)
	// StripeCustomer returns the wallet and its Stripe customer ("" when none yet).
	StripeCustomer(ctx context.Context, userID uuid.UUID) (walletID uuid.UUID, customerID string, err error)
	// SetStripeCustomer keeps an existing customer and returns the one stored.
	SetStripeCustomer(ctx context.Context, walletID uuid.UUID, customerID string) (string, error)
}

type DepositStore interface {
	CreatePendingDeposits(ctx context.Context, userID uuid.UUID, idempotencyKey string, d domain.Deposit) (domain.Deposit, error)
	AttachProviderRef(ctx context.Context, depositID uuid.UUID, providerRef string) (domain.Deposit, error)
	FailPendingDepositWithProviderRef(ctx context.Context, depositID uuid.UUID, providerRef string) error
	GetDepositForUser(ctx context.Context, userID, depositID uuid.UUID) (domain.Deposit, error)
	ConfirmDepositWebhook(
		ctx context.Context,
		provider, eventID, eventType, providerRef, paymentIntentID, paidCurrency string,
		paidAmount int64,
		isPaid bool,
		markTerminal *domain.DepositStatus,
	) (postgres.DepositConfirmOutcome, error)
	ListStalePendingDeposits(ctx context.Context, olderThan time.Time, limit int) ([]domain.Deposit, error)
	ExpireOrphanDeposit(ctx context.Context, depositID uuid.UUID) (bool, error)
}

type WithdrawalStore interface {
	RequestWithdrawal(ctx context.Context, userID, withdrawalID uuid.UUID, idempotencyKey string, amount int64, destination json.RawMessage) (domain.Withdrawal, error)
	CancelWithdrawal(ctx context.Context, userID, withdrawalID uuid.UUID) (domain.Withdrawal, error)
	ListWithdrawalsByUser(ctx context.Context, userID uuid.UUID, limit int) ([]domain.Withdrawal, error)
}

// DefaultSessionTTL is how long a deposit can be paid. Stripe refuses a session
// with less than 30 minutes left, and a retry must send the expiry that was stored
// with the deposit. The extra time covers our own database writes and any retry
// made before the deposit reconciler expires a deposit that has no session.
const DefaultSessionTTL = time.Hour

type DepositConfig struct {
	ChargeCurrency   string        // "lkr" or "usd"
	CreditsPerUSD    int64         // used only when ChargeCurrency == "usd" (e.g., 300 credits per 1 USD)
	MinDepositAmount int64         // minor units
	MaxDepositAmount int64         // minor units
	SessionTTL       time.Duration // DefaultSessionTTL when not set
	MinWithdrawal    int64         // minor units
}

type CreateDepositInput struct {
	UserID         uuid.UUID
	IdempotencyKey string
	Amount         int64
	SuccessURL     string
	CancelURL      string
	// Optional saved card to charge at once instead of opening Stripe Checkout.
	PaymentMethodID string
}

type DepositIntentResult struct {
	Deposit     domain.Deposit
	CheckoutURL string
}

type WalletUsecase struct {
	store    WalletStore
	dStore   DepositStore
	wStore   WithdrawalStore
	provider stripe.PaymentProvider
	cfg      DepositConfig
	logger   *slog.Logger
}

func NewWalletUsecase(
	store WalletStore,
	dStore DepositStore,
	wStore WithdrawalStore,
	provider stripe.PaymentProvider,
	cfg DepositConfig,
	logger *slog.Logger,
) *WalletUsecase {
	if cfg.ChargeCurrency == "" {
		cfg.ChargeCurrency = "lkr"
	}

	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultSessionTTL
	}

	if logger == nil {
		logger = slog.Default()
	}

	return &WalletUsecase{
		store:    store,
		dStore:   dStore,
		wStore:   wStore,
		provider: provider,
		cfg:      cfg,
		logger:   logger,
	}
}

// GetWallet returns the user's wallet. Wallets are created lazily on first use.
func (u *WalletUsecase) GetWallet(ctx context.Context, userID uuid.UUID) (domain.Wallet, error) {
	wallet, err := u.store.FindWalletByUserID(ctx, userID)
	if errors.Is(err, domain.ErrNotFound) {
		return u.store.CreateWallet(ctx, userID)
	}

	return wallet, err
}

func (u *WalletUsecase) CreateDepositIntent(ctx context.Context, in CreateDepositInput) (DepositIntentResult, error) {
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		return DepositIntentResult{}, domain.NewValidationError("idempotency_key", "is required")
	}
	if in.Amount <= 0 {
		return DepositIntentResult{}, domain.NewBadAmountError("amount", "must be positive")
	}
	if u.cfg.MinDepositAmount > 0 && in.Amount < u.cfg.MinDepositAmount {
		return DepositIntentResult{}, domain.NewBadAmountError("amount", fmt.Sprintf("minimum deposit is %d", u.cfg.MinDepositAmount))
	}
	if u.cfg.MaxDepositAmount > 0 && in.Amount > u.cfg.MaxDepositAmount {
		return DepositIntentResult{}, domain.NewBadAmountError("amount", fmt.Sprintf("maximum deposit is %d", u.cfg.MaxDepositAmount))
	}
	if in.SuccessURL == "" || in.CancelURL == "" {
		return DepositIntentResult{}, domain.NewValidationError("redirect_urls", "success_url and cancel_url are required")
	}

	chargeCurrency, chargeAmount, fxRate, err := u.computeCharge(in.Amount)
	if err != nil {
		return DepositIntentResult{}, err
	}

	// Checked before the deposit exists, so another user's card leaves nothing behind.
	var customerID string
	if in.PaymentMethodID != "" {
		customerID, err = u.ownCard(ctx, in.UserID, in.PaymentMethodID)
		if err != nil {
			return DepositIntentResult{}, err
		}

		cards, err := u.provider.ListCards(ctx, customerID)
		if err != nil {
			return DepositIntentResult{}, err
		}
		found := false
		for _, card := range cards.Cards {
			if card.ID != in.PaymentMethodID {
				continue
			}
			found = true
			if isCardExpired(card.ExpMonth, card.ExpYear, time.Now()) {
				return DepositIntentResult{}, domain.NewValidationError("payment_method_id", "card has expired")
			}
			break
		}
		if !found {
			return DepositIntentResult{}, fmt.Errorf("%w: payment method", domain.ErrNotFound)
		}
	} else {
		// Checkout saves the card on this customer, for one-click deposits later.
		customerID, err = u.stripeCustomer(ctx, in.UserID, true)
	}
	if err != nil {
		return DepositIntentResult{}, err
	}

	expiresAt := time.Now().UTC().Add(u.cfg.SessionTTL)
	depositID := uuid.New()

	// A retry with the same key gets the first deposit back.
	dep, err := u.dStore.CreatePendingDeposits(ctx, in.UserID, in.IdempotencyKey, domain.Deposit{
		ID:             depositID,
		Amount:         in.Amount,
		Provider:       u.provider.Name(),
		ChargeCurrency: chargeCurrency,
		ChargeAmount:   chargeAmount,
		FxRate:         fxRate,
		ExpiresAt:      &expiresAt,
	})
	if err != nil {
		return DepositIntentResult{}, err
	}
	if dep.Status == domain.DepositFailed && dep.ProviderRef != nil && strings.HasPrefix(*dep.ProviderRef, "pi_") {
		return DepositIntentResult{}, domain.ErrPaymentDeclined
	}
	if dep.Status != domain.DepositPending || dep.ExpiresAt == nil {
		// A retry of a deposit that has already finished: nothing left to pay.
		return DepositIntentResult{Deposit: dep}, nil
	}

	savedCard := in.PaymentMethodID != ""
	if dep.ProviderRef != nil && strings.HasPrefix(*dep.ProviderRef, "pi_") != savedCard {
		// The key was first used for the other way of paying.
		return DepositIntentResult{}, fmt.Errorf("deposit key %q: %w", in.IdempotencyKey, domain.ErrIdempotencyConflict)
	}
	if savedCard {
		return u.chargeSavedCard(ctx, in, dep, customerID)
	}

	// Built only from the stored deposit, so a retry sends Stripe the same
	// parameters under the same key and gets the same Checkout session back.
	checkout, err := u.provider.CreateCheckout(ctx, stripe.CheckoutInput{
		DepositID:      dep.ID.String(),
		WalletID:       dep.WalletID.String(),
		UserID:         in.UserID.String(),
		CreditsAmount:  dep.Amount,
		ChargeCurrency: dep.ChargeCurrency,
		ChargeAmount:   dep.ChargeAmount,
		SuccessURL:     in.SuccessURL,
		CancelURL:      in.CancelURL,
		ExpiresAt:      *dep.ExpiresAt,
		IdempotencyKey: "checkout:" + dep.ID.String(),
		CustomerID:     customerID,
	})
	if err != nil {
		// Deposit stays PENDING without provider_ref; reconciler expires orphan PENDING rows.
		return DepositIntentResult{}, err
	}

	if dep.ProviderRef == nil || *dep.ProviderRef != checkout.ProviderRef {
		dep, err = u.dStore.AttachProviderRef(ctx, dep.ID, checkout.ProviderRef)
		if err != nil {
			return DepositIntentResult{}, err
		}
	}

	return DepositIntentResult{
		Deposit:     dep,
		CheckoutURL: checkout.CheckoutURL,
	}, nil
}

// chargeSavedCard pays a deposit with a saved card. Built only from the stored
// deposit, so a retry gets the same PaymentIntent back. The wallet is credited by
// Stripe's payment_intent.succeeded webhook, like Checkout deposits.
func (u *WalletUsecase) chargeSavedCard(ctx context.Context, in CreateDepositInput, dep domain.Deposit, customerID string) (DepositIntentResult, error) {
	charge, err := u.provider.ChargeSavedCard(ctx, stripe.ChargeInput{
		DepositID:       dep.ID.String(),
		WalletID:        dep.WalletID.String(),
		UserID:          in.UserID.String(),
		CustomerID:      customerID,
		PaymentMethodID: in.PaymentMethodID,
		CreditsAmount:   dep.Amount,
		ChargeCurrency:  dep.ChargeCurrency,
		ChargeAmount:    dep.ChargeAmount,
		ReturnURL:       in.SuccessURL,
		IdempotencyKey:  "charge:" + dep.ID.String(),
	})
	if err != nil {
		if errors.Is(err, domain.ErrPaymentDeclined) && charge.ProviderRef != "" {
			if saveErr := u.dStore.FailPendingDepositWithProviderRef(ctx, dep.ID, charge.ProviderRef); saveErr != nil {
				u.logger.Error("failed to record declined saved-card deposit",
					slog.String("deposit_id", dep.ID.String()),
					slog.String("provider_ref", charge.ProviderRef),
					slog.Any("error", saveErr),
				)
			}
		}
		return DepositIntentResult{}, err
	}

	if dep.ProviderRef == nil || *dep.ProviderRef != charge.ProviderRef {
		dep, err = u.dStore.AttachProviderRef(ctx, dep.ID, charge.ProviderRef)
		if err != nil {
			return DepositIntentResult{}, err
		}
	}
	// Empty unless the bank asks for 3-D Secure on its own page.
	return DepositIntentResult{Deposit: dep, CheckoutURL: charge.RedirectURL}, nil
}

func (u *WalletUsecase) ConfirmDeposit(ctx context.Context, headers http.Header, rawBody []byte) (postgres.DepositConfirmOutcome, error) {
	evt, err := u.provider.ParseWebhook(headers, rawBody)
	if err != nil {
		return postgres.DepositConfirmOutcome{}, err
	}

	var isPaid bool
	var markTerminal *domain.DepositStatus

	switch evt.Type {
	case "checkout.session.completed":
		if evt.PaymentStatus != "paid" {
			// Async payment method still pending; wait for async_payment_succeeded/failed.
			return postgres.DepositConfirmOutcome{}, nil
		}
		isPaid = true
	case "checkout.session.async_payment_succeeded":
		isPaid = true
	case "checkout.session.async_payment_failed":
		st := domain.DepositFailed
		markTerminal = &st
	case "checkout.session.expired":
		st := domain.DepositExpired
		markTerminal = &st
	// Saved-card deposits. Checkout's own PaymentIntents are settled by the
	// checkout.session.* events above, so theirs are ignored.
	case "payment_intent.succeeded":
		if !evt.SavedCard {
			return postgres.DepositConfirmOutcome{}, nil
		}
		isPaid = true
	case "payment_intent.payment_failed":
		if !evt.SavedCard {
			return postgres.DepositConfirmOutcome{}, nil
		}
		st := domain.DepositFailed
		markTerminal = &st
	default:
		// Ignore unknown event types so Stripe stops retrying.
		return postgres.DepositConfirmOutcome{}, nil
	}

	outcome, err := u.dStore.ConfirmDepositWebhook(
		ctx,
		u.provider.Name(),
		evt.EventID,
		evt.Type,
		evt.ProviderRef,
		evt.PaymentIntent,
		evt.Currency,
		evt.AmountTotal,
		isPaid,
		markTerminal,
	)
	if err != nil {
		return postgres.DepositConfirmOutcome{}, err
	}

	if outcome.AmountMismatch {
		u.logger.Error("stripe deposit paid amount or currency mismatch; manual review required",
			slog.String("deposit_id", outcome.Deposit.ID.String()),
			slog.String("provider_ref", evt.ProviderRef),
			slog.Int64("expected_charge_amount", outcome.Deposit.ChargeAmount),
			slog.Int64("paid_amount", evt.AmountTotal),
			slog.String("expected_currency", outcome.Deposit.ChargeCurrency),
			slog.String("paid_currency", evt.Currency),
		)
	}
	if outcome.LateAfterExpiry {
		u.logger.Warn("deposit succeeded after expiry; credited and flagged for review",
			slog.String("deposit_id", outcome.Deposit.ID.String()),
			slog.String("provider_ref", evt.ProviderRef),
		)
	}

	return outcome, nil
}

func (u *WalletUsecase) GetDeposit(ctx context.Context, userID, depositID uuid.UUID) (domain.Deposit, error) {
	return u.dStore.GetDepositForUser(ctx, userID, depositID)
}

// RequestWithdrawal reserves the amount for a payout. A retry with the same
// idempotency key returns the first withdrawal instead of reserving again.
func (u *WalletUsecase) RequestWithdrawal(
	ctx context.Context,
	userID uuid.UUID,
	idempotencyKey string,
	amount int64,
	destination json.RawMessage,
) (domain.Withdrawal, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return domain.Withdrawal{}, domain.NewValidationError("idempotency_key", "is required")
	}
	if amount <= 0 {
		return domain.Withdrawal{}, domain.NewBadAmountError("amount", "must be positive")
	}
	if u.cfg.MinWithdrawal > 0 && amount < u.cfg.MinWithdrawal {
		return domain.Withdrawal{}, domain.NewBadAmountError("amount", fmt.Sprintf("minimum withdrawal is %d", u.cfg.MinWithdrawal))
	}
	if len(destination) == 0 || !json.Valid(destination) {
		return domain.Withdrawal{}, domain.NewValidationError("destination", "valid JSON destination details are required")
	}

	return u.wStore.RequestWithdrawal(ctx, userID, uuid.New(), idempotencyKey, amount, destination)
}

func (u *WalletUsecase) CancelWithdrawal(ctx context.Context, userID, withdrawalID uuid.UUID) (domain.Withdrawal, error) {
	return u.wStore.CancelWithdrawal(ctx, userID, withdrawalID)
}

func (u *WalletUsecase) ListWithdrawals(ctx context.Context, userID uuid.UUID, limit int) ([]domain.Withdrawal, error) {
	return u.wStore.ListWithdrawalsByUser(ctx, userID, limit)
}

func (u *WalletUsecase) computeCharge(creditsAmount int64) (string, int64, *string, error) {
	cur := strings.ToLower(strings.TrimSpace(u.cfg.ChargeCurrency))
	if cur == "lkr" {
		return "lkr", creditsAmount, nil, nil
	}
	if cur != "usd" {
		return "", 0, nil, domain.NewValidationError("charge_currency", "must be lkr or usd")
	}
	if u.cfg.CreditsPerUSD <= 0 {
		return "", 0, nil, fmt.Errorf("%w: CREDITS_PER_USD must be configured when charging in usd", domain.ErrUnavailable)
	}

	// Both creditsAmount and USD cents are 1/100 minor units:
	// charge_cents = ceil(credits_minor / CREDITS_PER_USD)
	chargeCents := (creditsAmount + u.cfg.CreditsPerUSD - 1) / u.cfg.CreditsPerUSD
	fxStr := fmt.Sprintf("%.8f", float64(u.cfg.CreditsPerUSD))
	return "usd", chargeCents, &fxStr, nil
}
