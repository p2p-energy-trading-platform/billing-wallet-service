package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/provider/stripe"

	"github.com/google/uuid"
)

// PaymentMethod is a saved card. Card details stay with Stripe.
type PaymentMethod struct {
	ID        string
	Brand     string
	Last4     string
	ExpMonth  int64
	ExpYear   int64
	IsDefault bool
}

// ListPaymentMethods returns the caller's saved cards. A wallet without a Stripe
// customer has none, and listing does not create one.
func (u *WalletUsecase) ListPaymentMethods(ctx context.Context, userID uuid.UUID) ([]PaymentMethod, error) {
	customerID, err := u.stripeCustomer(ctx, userID, false)
	if err != nil || customerID == "" {
		return nil, err
	}

	list, err := u.provider.ListCards(ctx, customerID)
	if err != nil {
		return nil, err
	}
	keep, extra := dedupeCards(list.Cards)
	for _, old := range extra {
		if old.ID == list.DefaultID {
			for _, k := range keep {
				if k.Fingerprint != old.Fingerprint {
					continue
				}
				if err := u.provider.SetDefaultPaymentMethod(ctx, customerID, k.ID); err != nil {
					return nil, err
				}
				list.DefaultID = k.ID
			}
		}
		// A failed detach is retried on the next list; the copy stays hidden.
		if err := u.provider.DetachPaymentMethod(ctx, old.ID); err != nil {
			slog.WarnContext(ctx, "detach duplicate card", "payment_method_id", old.ID, "error", err)
		}
	}
	methods := make([]PaymentMethod, 0, len(keep))
	for _, card := range keep {
		methods = append(methods, PaymentMethod{
			ID: card.ID, Brand: card.Brand, Last4: card.Last4,
			ExpMonth: card.ExpMonth, ExpYear: card.ExpYear,
			IsDefault: card.ID == list.DefaultID,
		})
	}
	return methods, nil
}

// CreateCardSetupSession returns a Stripe page where the user enters a card to save.
func (u *WalletUsecase) CreateCardSetupSession(ctx context.Context, userID uuid.UUID, successURL, cancelURL string) (string, error) {
	if successURL == "" || cancelURL == "" {
		return "", domain.NewValidationError("redirect_urls", "success_url and cancel_url are required")
	}
	customerID, err := u.stripeCustomer(ctx, userID, true)
	if err != nil {
		return "", err
	}
	return u.provider.CreateSetupSession(ctx, stripe.SetupInput{CustomerID: customerID, SuccessURL: successURL, CancelURL: cancelURL})
}

func (u *WalletUsecase) RemovePaymentMethod(ctx context.Context, userID uuid.UUID, paymentMethodID string) error {
	if _, err := u.ownCard(ctx, userID, paymentMethodID); err != nil {
		return err
	}
	return u.provider.DetachPaymentMethod(ctx, paymentMethodID)
}

func (u *WalletUsecase) SetDefaultPaymentMethod(ctx context.Context, userID uuid.UUID, paymentMethodID string) error {
	customerID, err := u.ownCard(ctx, userID, paymentMethodID)
	if err != nil {
		return err
	}
	return u.provider.SetDefaultPaymentMethod(ctx, customerID, paymentMethodID)
}

// stripeCustomer returns the wallet's Stripe customer, creating it when create is
// true and the wallet has none ("" otherwise).
func (u *WalletUsecase) stripeCustomer(ctx context.Context, userID uuid.UUID, create bool) (string, error) {
	walletID, customerID, err := u.store.StripeCustomer(ctx, userID)
	if err != nil || customerID != "" || !create {
		return customerID, err
	}

	created, err := u.provider.CreateCustomer(ctx, walletID.String(), userID.String())
	if err != nil {
		return "", err
	}
	return u.store.SetStripeCustomer(ctx, walletID, created)
}

// ownCard checks that the card is saved on the caller's customer. Someone else's
// card and an unknown card are both reported as not found.
func (u *WalletUsecase) ownCard(ctx context.Context, userID uuid.UUID, paymentMethodID string) (string, error) {
	if strings.TrimSpace(paymentMethodID) == "" {
		return "", domain.NewValidationError("payment_method_id", "is required")
	}
	customerID, err := u.stripeCustomer(ctx, userID, false)
	if err != nil {
		return "", err
	}
	owner, err := u.provider.PaymentMethodCustomer(ctx, paymentMethodID)
	if err != nil {
		return "", err
	}
	if customerID == "" || owner != customerID {
		return "", fmt.Errorf("%w: payment method", domain.ErrNotFound)
	}
	return customerID, nil
}
