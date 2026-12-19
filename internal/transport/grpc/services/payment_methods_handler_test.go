package services

import (
	"context"
	"testing"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/service"

	"github.com/google/uuid"
	billingv1 "github.com/p2p-energy-trading-platform/go-sdk/v2/gen/gridx/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (f *fakeWalletUsecase) ListPaymentMethods(_ context.Context, userID uuid.UUID) ([]service.PaymentMethod, error) {
	f.userID = userID
	return f.methods, f.err
}

func (f *fakeWalletUsecase) CreateCardSetupSession(_ context.Context, userID uuid.UUID, successURL, cancelURL string) (string, error) {
	f.userID, f.setupURLs = userID, [2]string{successURL, cancelURL}
	return "https://checkout.stripe.test/setup", f.err
}

func (f *fakeWalletUsecase) RemovePaymentMethod(_ context.Context, userID uuid.UUID, id string) error {
	f.userID, f.cardID = userID, id
	return f.err
}

func (f *fakeWalletUsecase) SetDefaultPaymentMethod(_ context.Context, userID uuid.UUID, id string) error {
	f.userID, f.cardID = userID, id
	return f.err
}

func TestListPaymentMethodsMapsTheCallersCards(t *testing.T) {
	user := uuid.New()
	usecase := &fakeWalletUsecase{methods: []service.PaymentMethod{
		{ID: "pm_1", Brand: "visa", Last4: "4242", ExpMonth: 9, ExpYear: 2030, IsDefault: true},
	}}

	response, err := newTestHandler(usecase).ListPaymentMethods(contextWithUser(user.String()), &billingv1.ListPaymentMethodsRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if usecase.userID != user {
		t.Errorf("listed for %v, want %v", usecase.userID, user)
	}
	cards := response.GetPaymentMethods()
	if len(cards) != 1 {
		t.Fatalf("cards = %v", cards)
	}
	card := cards[0]
	if card.GetPaymentMethodId() != "pm_1" || card.GetBrand() != "visa" || card.GetLast4() != "4242" ||
		card.GetExpMonth() != 9 || card.GetExpYear() != 2030 || !card.GetIsDefault() {
		t.Errorf("card = %v", card)
	}
}

func TestCreateCardSetupSessionReturnsTheStripePage(t *testing.T) {
	user := uuid.New()
	usecase := &fakeWalletUsecase{}

	response, err := newTestHandler(usecase).CreateCardSetupSession(contextWithUser(user.String()), &billingv1.CreateCardSetupSessionRequest{
		SuccessUrl: "http://app/wallet?card=added", CancelUrl: "http://app/wallet?card=cancelled",
	})
	if err != nil {
		t.Fatal(err)
	}

	if response.GetCheckoutUrl() != "https://checkout.stripe.test/setup" {
		t.Errorf("url = %q", response.GetCheckoutUrl())
	}
	if usecase.userID != user || usecase.setupURLs != [2]string{"http://app/wallet?card=added", "http://app/wallet?card=cancelled"} {
		t.Errorf("usecase got %v %v", usecase.userID, usecase.setupURLs)
	}
}

func TestRemoveAndSetDefaultPassTheCallerAndCard(t *testing.T) {
	user := uuid.New()
	ctx := contextWithUser(user.String())

	remove := &fakeWalletUsecase{}
	if _, err := newTestHandler(remove).RemovePaymentMethod(ctx, &billingv1.RemovePaymentMethodRequest{PaymentMethodId: "pm_1"}); err != nil {
		t.Fatal(err)
	}
	setDefault := &fakeWalletUsecase{}
	if _, err := newTestHandler(setDefault).SetDefaultPaymentMethod(ctx, &billingv1.SetDefaultPaymentMethodRequest{PaymentMethodId: "pm_2"}); err != nil {
		t.Fatal(err)
	}

	if remove.userID != user || remove.cardID != "pm_1" || setDefault.userID != user || setDefault.cardID != "pm_2" {
		t.Errorf("remove %v %q, default %v %q", remove.userID, remove.cardID, setDefault.userID, setDefault.cardID)
	}
}

func TestSomeoneElsesCardIsNotFound(t *testing.T) {
	usecase := &fakeWalletUsecase{err: domain.ErrNotFound}

	_, err := newTestHandler(usecase).RemovePaymentMethod(contextWithUser(uuid.NewString()), &billingv1.RemovePaymentMethodRequest{PaymentMethodId: "pm_x"})

	if status.Code(err) != codes.NotFound {
		t.Fatalf("err = %v, want NotFound", err)
	}
}

func TestDepositWithASavedCardPassesTheCard(t *testing.T) {
	usecase := &fakeWalletUsecase{}

	_, err := newTestHandler(usecase).CreateDepositIntent(contextWithUser(uuid.NewString()), &billingv1.CreateDepositIntentRequest{
		IdempotencyKey: "key-1", Amount: 5_000, SuccessUrl: "s", CancelUrl: "c", PaymentMethodId: "pm_1",
	})
	if err != nil {
		t.Fatal(err)
	}

	if usecase.depositInput.PaymentMethodID != "pm_1" {
		t.Fatalf("payment method = %q, want pm_1", usecase.depositInput.PaymentMethodID)
	}
}

func TestCardRequestsNeedTheCaller(t *testing.T) {
	_, err := newTestHandler(&fakeWalletUsecase{}).ListPaymentMethods(context.Background(), &billingv1.ListPaymentMethodsRequest{})

	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("err = %v, want Unauthenticated", err)
	}
}
