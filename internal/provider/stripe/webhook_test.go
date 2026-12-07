package stripe

import (
	"encoding/json"
	"net/http"
	"testing"

	stripego "github.com/stripe/stripe-go/v87"
	stripewebhook "github.com/stripe/stripe-go/v87/webhook"
)

const testWebhookSecret = "whsec_test_secret"

// signedEvent builds a webhook the way Stripe sends it: the event JSON and its signature header.
func signedEvent(t *testing.T, eventType string, object map[string]any) (http.Header, []byte) {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"id":          "evt_test_1",
		"object":      "event",
		"type":        eventType,
		"api_version": stripego.APIVersion,
		"data":        map[string]any{"object": object},
	})
	if err != nil {
		t.Fatal(err)
	}
	signed := stripewebhook.GenerateTestSignedPayload(&stripewebhook.UnsignedPayload{Payload: body, Secret: testWebhookSecret})
	headers := http.Header{}
	headers.Set("Stripe-Signature", signed.Header)
	return headers, body
}

func TestParseWebhookReadsASavedCardPayment(t *testing.T) {
	headers, body := signedEvent(t, "payment_intent.succeeded", map[string]any{
		"id": "pi_123", "object": "payment_intent", "status": "succeeded",
		"currency": "LKR", "amount_received": 5000,
		"metadata": map[string]string{"flow": "saved_card", "deposit_id": "d-1"},
	})

	evt, err := NewClient("sk_test", testWebhookSecret, 0).ParseWebhook(headers, body)
	if err != nil {
		t.Fatal(err)
	}

	want := WebhookEvent{
		EventID: "evt_test_1", Type: "payment_intent.succeeded",
		ProviderRef: "pi_123", PaymentIntent: "pi_123", PaymentStatus: "paid",
		Currency: "lkr", AmountTotal: 5000, SavedCard: true,
	}
	if evt != want {
		t.Fatalf("event = %+v\nwant    %+v", evt, want)
	}
}

func TestParseWebhookMarksCheckoutPaymentIntentsAsNotSavedCard(t *testing.T) {
	// Checkout makes its own PaymentIntent, without billing's metadata.
	headers, body := signedEvent(t, "payment_intent.succeeded", map[string]any{
		"id": "pi_from_checkout", "object": "payment_intent", "status": "succeeded",
		"currency": "lkr", "amount_received": 5000, "metadata": map[string]string{},
	})

	evt, err := NewClient("sk_test", testWebhookSecret, 0).ParseWebhook(headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if evt.SavedCard {
		t.Fatalf("event = %+v, want SavedCard false", evt)
	}
}

func TestParseWebhookStillReadsCheckoutSessions(t *testing.T) {
	headers, body := signedEvent(t, "checkout.session.completed", map[string]any{
		"id": "cs_123", "object": "checkout.session", "payment_status": "paid",
		"currency": "lkr", "amount_total": 5000, "payment_intent": "pi_456",
	})

	evt, err := NewClient("sk_test", testWebhookSecret, 0).ParseWebhook(headers, body)
	if err != nil {
		t.Fatal(err)
	}

	want := WebhookEvent{
		EventID: "evt_test_1", Type: "checkout.session.completed",
		ProviderRef: "cs_123", PaymentIntent: "pi_456", PaymentStatus: "paid",
		Currency: "lkr", AmountTotal: 5000,
	}
	if evt != want {
		t.Fatalf("event = %+v\nwant    %+v", evt, want)
	}
}
