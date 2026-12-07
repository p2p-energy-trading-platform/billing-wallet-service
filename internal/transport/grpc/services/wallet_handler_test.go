package services

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"
	"billing-wallet-service/internal/service"
	"billing-wallet-service/internal/store/postgres"

	"github.com/google/uuid"
	billingv1 "github.com/p2p-energy-trading-platform/go-sdk/v2/gen/gridx/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type fakeWalletUsecase struct {
	wallet domain.Wallet
	err    error
	userID uuid.UUID
	calls  int

	page      service.TransactionPage
	listInput service.ListTransactionsInput

	methods      []service.PaymentMethod
	depositInput service.CreateDepositInput
	setupURLs    [2]string
	cardID       string
}

func (f *fakeWalletUsecase) GetWallet(_ context.Context, userID uuid.UUID) (domain.Wallet, error) {
	f.calls++
	f.userID = userID
	return f.wallet, f.err
}

func (f *fakeWalletUsecase) CreateDepositIntent(_ context.Context, in service.CreateDepositInput) (service.DepositIntentResult, error) {
	f.depositInput = in
	return service.DepositIntentResult{}, nil
}

func (f *fakeWalletUsecase) ConfirmDeposit(context.Context, http.Header, []byte) (postgres.DepositConfirmOutcome, error) {
	return postgres.DepositConfirmOutcome{}, nil
}

func (f *fakeWalletUsecase) GetDeposit(context.Context, uuid.UUID, uuid.UUID) (domain.Deposit, error) {
	return domain.Deposit{}, nil
}

func (f *fakeWalletUsecase) RequestWithdrawal(context.Context, uuid.UUID, string, int64, json.RawMessage) (domain.Withdrawal, error) {
	return domain.Withdrawal{}, nil
}

func (f *fakeWalletUsecase) CancelWithdrawal(context.Context, uuid.UUID, uuid.UUID) (domain.Withdrawal, error) {
	return domain.Withdrawal{}, nil
}

func (f *fakeWalletUsecase) ListWithdrawals(context.Context, uuid.UUID, int) ([]domain.Withdrawal, error) {
	return nil, nil
}

func (f *fakeWalletUsecase) ListTransactions(_ context.Context, in service.ListTransactionsInput) (service.TransactionPage, error) {
	f.calls++
	f.listInput = in
	return f.page, f.err
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestHandler(usecase WalletUsecase) *WalletHandler {
	return NewWalletHandler(usecase, discardLogger())
}

func contextWithUser(values ...string) context.Context {
	md := metadata.MD{}
	for _, value := range values {
		md.Append(userIDMetadataKey, value)
	}
	return metadata.NewIncomingContext(context.Background(), md)
}

func TestGetWalletMapsTheCallersWallet(t *testing.T) {
	userID := uuid.New()
	walletID := uuid.New()
	updatedAt := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	usecase := &fakeWalletUsecase{wallet: domain.Wallet{
		ID:        walletID,
		UserID:    userID,
		Available: 700,
		Reserved:  300,
		Status:    domain.WalletFrozen,
		UpdatedAt: updatedAt,
	}}

	response, err := newTestHandler(usecase).GetWallet(contextWithUser(userID.String()), &billingv1.GetWalletRequest{})

	if err != nil {
		t.Fatalf("GetWallet() unexpected error: %v", err)
	}
	if usecase.userID != userID {
		t.Errorf("looked up user %v, want %v", usecase.userID, userID)
	}

	wallet := response.GetWallet()
	if wallet.GetWalletId() != walletID.String() || wallet.GetUserId() != userID.String() {
		t.Errorf("ids = %q/%q, want %v/%v", wallet.GetWalletId(), wallet.GetUserId(), walletID, userID)
	}
	if wallet.GetAvailable() != 700 || wallet.GetReserved() != 300 || wallet.GetTotal() != 1000 {
		t.Errorf("balances = %d/%d/%d, want 700/300/1000", wallet.GetAvailable(), wallet.GetReserved(), wallet.GetTotal())
	}
	if wallet.GetStatus() != billingv1.WalletStatus_WALLET_STATUS_FROZEN {
		t.Errorf("status = %v, want FROZEN", wallet.GetStatus())
	}
	if !wallet.GetUpdatedAt().AsTime().Equal(updatedAt) {
		t.Errorf("updated_at = %v, want %v", wallet.GetUpdatedAt().AsTime(), updatedAt)
	}
}

func TestGetWalletMapsEveryStatus(t *testing.T) {
	tests := map[domain.WalletStatus]billingv1.WalletStatus{
		domain.WalletActive:        billingv1.WalletStatus_WALLET_STATUS_ACTIVE,
		domain.WalletFrozen:        billingv1.WalletStatus_WALLET_STATUS_FROZEN,
		domain.WalletClosed:        billingv1.WalletStatus_WALLET_STATUS_CLOSED,
		domain.WalletStatus("NEW"): billingv1.WalletStatus_WALLET_STATUS_UNSPECIFIED,
	}

	for status, want := range tests {
		t.Run(string(status), func(t *testing.T) {
			usecase := &fakeWalletUsecase{wallet: domain.Wallet{Status: status}}

			response, err := newTestHandler(usecase).GetWallet(contextWithUser(uuid.NewString()), &billingv1.GetWalletRequest{})

			if err != nil {
				t.Fatalf("GetWallet() unexpected error: %v", err)
			}
			if got := response.GetWallet().GetStatus(); got != want {
				t.Errorf("status = %v, want %v", got, want)
			}
		})
	}
}

func TestGetWalletRejectsBadIdentity(t *testing.T) {
	tests := []struct {
		name     string
		ctx      context.Context
		wantCode codes.Code
	}{
		{name: "no metadata", ctx: context.Background(), wantCode: codes.Unauthenticated},
		{name: "no user id", ctx: contextWithUser(), wantCode: codes.Unauthenticated},
		{name: "two user ids", ctx: contextWithUser(uuid.NewString(), uuid.NewString()), wantCode: codes.Unauthenticated},
		{name: "not a uuid", ctx: contextWithUser("not-a-uuid"), wantCode: codes.InvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usecase := &fakeWalletUsecase{}

			_, err := newTestHandler(usecase).GetWallet(tt.ctx, &billingv1.GetWalletRequest{})

			if code := status.Code(err); code != tt.wantCode {
				t.Errorf("code = %v, want %v", code, tt.wantCode)
			}
			if usecase.calls != 0 {
				t.Errorf("usecase called %d times, want 0", usecase.calls)
			}
		})
	}
}

func TestGetWalletMapsUsecaseErrors(t *testing.T) {
	usecase := &fakeWalletUsecase{err: domain.ErrUnavailable}

	_, err := newTestHandler(usecase).GetWallet(contextWithUser(uuid.NewString()), &billingv1.GetWalletRequest{})

	if code := status.Code(err); code != codes.Unavailable {
		t.Errorf("code = %v, want Unavailable", code)
	}
}

func TestListTransactionsMapsCompletedAndPendingEntries(t *testing.T) {
	userID := uuid.New()
	journalID := uuid.New()
	depositID := uuid.New()
	withdrawalID := uuid.New()
	balance := int64(100_000)
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	usecase := &fakeWalletUsecase{page: service.TransactionPage{
		Transactions: []domain.Transaction{
			{EntryID: 7, JournalID: &journalID, Type: domain.JournalDeposit, Amount: 100_000,
				BalanceAfter: &balance, Status: domain.TransactionCompleted, ReferenceID: depositID, CreatedAt: at},
			{Type: domain.JournalWithdrawal, Amount: -25_000, Status: domain.TransactionPending,
				ReferenceID: withdrawalID, CreatedAt: at},
		},
		NextPageToken: "next",
	}}

	response, err := newTestHandler(usecase).ListTransactions(contextWithUser(userID.String()), &billingv1.ListTransactionsRequest{
		PageSize: 2, PageToken: "token", Type: "DEPOSIT",
	})
	if err != nil {
		t.Fatalf("ListTransactions() unexpected error: %v", err)
	}

	want := service.ListTransactionsInput{UserID: userID, PageSize: 2, PageToken: "token", Type: "DEPOSIT"}
	if usecase.listInput != want {
		t.Errorf("input = %+v, want %+v", usecase.listInput, want)
	}
	if response.GetNextPageToken() != "next" {
		t.Errorf("NextPageToken = %q, want next", response.GetNextPageToken())
	}

	completed, pending := response.GetTransactions()[0], response.GetTransactions()[1]
	if completed.GetEntryId() != 7 || completed.GetJournalId() != journalID.String() ||
		completed.GetType() != "DEPOSIT" || completed.GetAmount() != 100_000 ||
		completed.GetBalanceAfter() != 100_000 || completed.GetReferenceId() != depositID.String() ||
		completed.GetStatus() != billingv1.TransactionStatus_TRANSACTION_STATUS_COMPLETED ||
		!completed.GetCreatedAt().AsTime().Equal(at) {
		t.Errorf("completed entry = %v", completed)
	}
	if pending.GetEntryId() != 0 || pending.GetJournalId() != "" || pending.GetBalanceAfter() != 0 ||
		pending.GetAmount() != -25_000 || pending.GetReferenceId() != withdrawalID.String() ||
		pending.GetStatus() != billingv1.TransactionStatus_TRANSACTION_STATUS_PENDING {
		t.Errorf("pending entry = %v", pending)
	}
}

func TestListTransactionsRequiresACaller(t *testing.T) {
	usecase := &fakeWalletUsecase{}

	_, err := newTestHandler(usecase).ListTransactions(context.Background(), &billingv1.ListTransactionsRequest{})

	if code := status.Code(err); code != codes.Unauthenticated {
		t.Errorf("code = %v, want Unauthenticated", code)
	}
	if usecase.calls != 0 {
		t.Error("called the use case without a caller")
	}
}

func TestListTransactionsMapsUsecaseErrors(t *testing.T) {
	tests := map[error]codes.Code{
		domain.NewValidationError("type", "bad"): codes.InvalidArgument,
		domain.ErrUnavailable:                    codes.Unavailable,
	}
	for err, want := range tests {
		usecase := &fakeWalletUsecase{err: err}

		_, got := newTestHandler(usecase).ListTransactions(contextWithUser(uuid.NewString()), &billingv1.ListTransactionsRequest{})

		if code := status.Code(got); code != want {
			t.Errorf("%v: code = %v, want %v", err, code, want)
		}
	}
}
