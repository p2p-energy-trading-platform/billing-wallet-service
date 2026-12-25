package stripe

import (
	"billing-wallet-service/internal/domain"
	"context"
	"errors"
	"fmt"
	"strings"

	stripego "github.com/stripe/stripe-go/v87"
)

// Card is a saved card as Stripe reports it. No card number is ever stored by billing.
type Card struct {
	ID          string
	Brand       string
	Last4       string
	ExpMonth    int64
	ExpYear     int64
	Fingerprint string
	Created     int64
}

type CardList struct {
	Cards     []Card
	DefaultID string
}

type SetupInput struct {
	CustomerID string
	SuccessURL string
	CancelURL  string
}

// ChargeInput charges a saved card for a deposit, without Stripe Checkout.
type ChargeInput struct {
	DepositID       string
	WalletID        string
	UserID          string
	CustomerID      string
	PaymentMethodID string
	CreditsAmount   int64
	ChargeCurrency  string
	ChargeAmount    int64
	// Where the bank sends the user back after 3-D Secure.
	ReturnURL      string
	IdempotencyKey string
}

type ChargeResult struct {
	ProviderRef string // the PaymentIntent id (pi_...)
	// The bank's 3-D Secure page, when the user has to confirm the payment there.
	RedirectURL string
}

// savedCardFlow marks the PaymentIntents billing creates for saved-card deposits,
// so their webhooks are told apart from PaymentIntents made by Checkout.
const savedCardFlow = "saved_card"

func (c *Client) CreateCustomer(ctx context.Context, walletID, userID string) (string, error) {
	params := &stripego.CustomerCreateParams{
		Metadata: map[string]string{"wallet_id": walletID, "user_id": userID},
	}
	// One customer per wallet, even when two requests create it at once.
	params.IdempotencyKey = stripego.String("customer:" + walletID)

	customer, err := c.stripeClient.V1Customers.Create(ctx, params)
	if err != nil {
		return "", fmt.Errorf("%w: stripe create customer: %v", domain.ErrUnavailable, err)
	}
	return customer.ID, nil
}

func (c *Client) ListCards(ctx context.Context, customerID string) (CardList, error) {
	customer, err := c.stripeClient.V1Customers.Retrieve(ctx, customerID, &stripego.CustomerRetrieveParams{})
	if err != nil {
		return CardList{}, fmt.Errorf("%w: stripe retrieve customer: %v", domain.ErrUnavailable, err)
	}

	var list CardList
	if customer.InvoiceSettings != nil && customer.InvoiceSettings.DefaultPaymentMethod != nil {
		list.DefaultID = customer.InvoiceSettings.DefaultPaymentMethod.ID
	}

	params := &stripego.CustomerListPaymentMethodsParams{Type: stripego.String("card")}
	params.Customer = stripego.String(customerID)
	for pm, err := range c.stripeClient.V1Customers.ListPaymentMethods(ctx, params).All(ctx) {
		if err != nil {
			return CardList{}, fmt.Errorf("%w: stripe list payment methods: %v", domain.ErrUnavailable, err)
		}
		if pm.Card == nil {
			continue
		}
		list.Cards = append(list.Cards, Card{
			ID:          pm.ID,
			Brand:       string(pm.Card.Brand),
			Last4:       pm.Card.Last4,
			ExpMonth:    pm.Card.ExpMonth,
			ExpYear:     pm.Card.ExpYear,
			Fingerprint: pm.Card.Fingerprint,
			Created:     pm.Created,
		})
	}
	return list, nil
}

func (c *Client) CreateSetupSession(ctx context.Context, in SetupInput) (string, error) {
	params := &stripego.CheckoutSessionCreateParams{
		Mode:                      stripego.String(string(stripego.CheckoutSessionModeSetup)),
		Customer:                  stripego.String(in.CustomerID),
		AllowedPaymentMethodTypes: []*string{stripego.String("card")},
		SuccessURL:                stripego.String(in.SuccessURL),
		CancelURL:                 stripego.String(in.CancelURL),
	}

	session, err := c.stripeClient.V1CheckoutSessions.Create(ctx, params)
	if err != nil {
		return "", fmt.Errorf("%w: stripe create setup session: %v", domain.ErrUnavailable, err)
	}
	return session.URL, nil
}

// PaymentMethodCustomer returns the customer a card is attached to, or "" if none.
func (c *Client) PaymentMethodCustomer(ctx context.Context, paymentMethodID string) (string, error) {
	pm, err := c.stripeClient.V1PaymentMethods.Retrieve(ctx, paymentMethodID, &stripego.PaymentMethodRetrieveParams{})
	if err != nil {
		var stripeErr *stripego.Error
		if errors.As(err, &stripeErr) && stripeErr.HTTPStatusCode == 404 {
			return "", nil
		}
		return "", fmt.Errorf("%w: stripe retrieve payment method: %v", domain.ErrUnavailable, err)
	}
	if pm.Customer == nil {
		return "", nil
	}
	return pm.Customer.ID, nil
}

func (c *Client) DetachPaymentMethod(ctx context.Context, paymentMethodID string) error {
	if _, err := c.stripeClient.V1PaymentMethods.Detach(ctx, paymentMethodID, &stripego.PaymentMethodDetachParams{}); err != nil {
		return fmt.Errorf("%w: stripe detach payment method: %v", domain.ErrUnavailable, err)
	}
	return nil
}

func (c *Client) SetDefaultPaymentMethod(ctx context.Context, customerID, paymentMethodID string) error {
	params := &stripego.CustomerUpdateParams{
		InvoiceSettings: &stripego.CustomerUpdateInvoiceSettingsParams{
			DefaultPaymentMethod: stripego.String(paymentMethodID),
		},
	}
	if _, err := c.stripeClient.V1Customers.Update(ctx, customerID, params); err != nil {
		return fmt.Errorf("%w: stripe set default payment method: %v", domain.ErrUnavailable, err)
	}
	return nil
}

// ChargeSavedCard charges a saved card while the user is in the app. When the
// bank asks for 3-D Secure, RedirectURL is its page; the result arrives by webhook.
func (c *Client) ChargeSavedCard(ctx context.Context, in ChargeInput) (ChargeResult, error) {
	params := &stripego.PaymentIntentCreateParams{
		Amount:                    stripego.Int64(in.ChargeAmount),
		Currency:                  stripego.String(strings.ToLower(in.ChargeCurrency)),
		Customer:                  stripego.String(in.CustomerID),
		PaymentMethod:             stripego.String(in.PaymentMethodID),
		AllowedPaymentMethodTypes: []*string{stripego.String("card")},
		Confirm:                   stripego.Bool(true),
		// Without Stripe.js: 3-D Secure comes back as a page to redirect to.
		UseStripeSDK: stripego.Bool(false),
		ReturnURL:    stripego.String(in.ReturnURL),
		Description:  stripego.String("Wallet top-up"),
		Metadata: map[string]string{
			"flow":            savedCardFlow,
			"deposit_id":      in.DepositID,
			"wallet_id":       in.WalletID,
			"user_id":         in.UserID,
			"credits_amount":  fmt.Sprintf("%d", in.CreditsAmount),
			"charge_currency": strings.ToLower(in.ChargeCurrency),
		},
	}
	if in.IdempotencyKey != "" {
		params.IdempotencyKey = stripego.String(in.IdempotencyKey)
	}

	intent, err := c.stripeClient.V1PaymentIntents.Create(ctx, params)
	if err != nil {
		var stripeErr *stripego.Error
		if errors.As(err, &stripeErr) && stripeErr.Type == stripego.ErrorTypeCard {
			// The user's own card problem ("Your card was declined."): safe to show.
			result := ChargeResult{}
			if stripeErr.PaymentIntent != nil {
				result.ProviderRef = stripeErr.PaymentIntent.ID
			}
			return result, fmt.Errorf("%w: %s", domain.ErrPaymentDeclined, stripeErr.Msg)
		}
		return ChargeResult{}, fmt.Errorf("%w: stripe charge saved card: %v", domain.ErrUnavailable, err)
	}

	result := ChargeResult{ProviderRef: intent.ID}
	if intent.NextAction != nil && intent.NextAction.RedirectToURL != nil {
		result.RedirectURL = intent.NextAction.RedirectToURL.URL
	}
	return result, nil
}

// paymentIntentStatus reports a saved-card deposit's PaymentIntent in the shape
// the deposit reconciler uses for Checkout sessions.
func (c *Client) paymentIntentStatus(ctx context.Context, ref string) (CheckoutStatus, error) {
	intent, err := c.stripeClient.V1PaymentIntents.Retrieve(ctx, ref, &stripego.PaymentIntentRetrieveParams{})
	if err != nil {
		return CheckoutStatus{}, fmt.Errorf("%w: stripe retrieve payment intent: %v", domain.ErrUnavailable, err)
	}

	status := CheckoutStatus{
		Status:        "open",
		PaymentStatus: "unpaid",
		PaymentIntent: intent.ID,
		Currency:      strings.ToLower(string(intent.Currency)),
		AmountTotal:   intent.AmountReceived,
	}
	switch intent.Status {
	case stripego.PaymentIntentStatusSucceeded:
		status.Status, status.PaymentStatus = "complete", "paid"
	case stripego.PaymentIntentStatusCanceled, stripego.PaymentIntentStatusRequiresPaymentMethod:
		// Declined or cancelled: this deposit will not be paid.
		status.Status = "expired"
	}
	return status, nil
}
