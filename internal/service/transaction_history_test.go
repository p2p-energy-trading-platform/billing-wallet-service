package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"billing-wallet-service/internal/domain"

	"github.com/google/uuid"
)

// history returns n entries, newest first, one second apart.
func history(n int) []domain.Transaction {
	newest := time.Date(2026, 11, 29, 12, 0, 0, 123456000, time.UTC)
	items := make([]domain.Transaction, n)
	for i := range items {
		at := newest.Add(-time.Duration(i) * time.Second)
		items[i] = domain.Transaction{
			EntryID:   int64(n - i),
			Type:      domain.JournalDeposit,
			CreatedAt: at,
			Position:  domain.TransactionPosition{CreatedAt: at, SortKey: fmt.Sprintf("l:%019d", n-i)},
		}
	}
	return items
}

func TestListTransactionsDefaultsAndCapsThePageSize(t *testing.T) {
	tests := []struct {
		pageSize, wantLimit int
	}{
		{0, 21},
		{-5, 21},
		{10, 11},
		{100, 101},
		{500, 101},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.pageSize), func(t *testing.T) {
			store := &fakeWalletStore{}

			_, err := newTestWalletUsecase(store).ListTransactions(context.Background(), ListTransactionsInput{PageSize: tt.pageSize})

			if err != nil {
				t.Fatalf("ListTransactions() unexpected error: %v", err)
			}
			// One more than the page size, to tell whether another page follows.
			if got := store.queries[0].Limit; got != tt.wantLimit {
				t.Errorf("Limit = %d, want %d", got, tt.wantLimit)
			}
		})
	}
}

func TestListTransactionsGivesATokenOnlyWhenMoreFollow(t *testing.T) {
	store := &fakeWalletStore{transactions: history(3)}
	usecase := newTestWalletUsecase(store)

	full, err := usecase.ListTransactions(context.Background(), ListTransactionsInput{PageSize: 3})
	if err != nil {
		t.Fatalf("ListTransactions() unexpected error: %v", err)
	}
	if len(full.Transactions) != 3 || full.NextPageToken != "" {
		t.Errorf("got %d entries and token %q, want 3 and no token", len(full.Transactions), full.NextPageToken)
	}

	first, err := usecase.ListTransactions(context.Background(), ListTransactionsInput{PageSize: 2})
	if err != nil {
		t.Fatalf("ListTransactions() unexpected error: %v", err)
	}
	if len(first.Transactions) != 2 || first.NextPageToken == "" {
		t.Fatalf("got %d entries and token %q, want 2 and a token", len(first.Transactions), first.NextPageToken)
	}
}

func TestListTransactionsContinuesAfterTheLastEntryOfThePreviousPage(t *testing.T) {
	items := history(3)
	store := &fakeWalletStore{transactions: items}
	usecase := newTestWalletUsecase(store)

	first, err := usecase.ListTransactions(context.Background(), ListTransactionsInput{PageSize: 2})
	if err != nil {
		t.Fatalf("ListTransactions() unexpected error: %v", err)
	}
	if _, err := usecase.ListTransactions(context.Background(), ListTransactionsInput{
		PageSize: 2, PageToken: first.NextPageToken,
	}); err != nil {
		t.Fatalf("ListTransactions() second page unexpected error: %v", err)
	}

	before := store.queries[1].Before
	if before == nil {
		t.Fatal("second page query has no position")
	}
	// The position survives the token exactly, down to the microsecond Postgres stores.
	if want := items[1].Position; !before.CreatedAt.Equal(want.CreatedAt) || before.SortKey != want.SortKey {
		t.Errorf("Before = %+v, want %+v", *before, want)
	}
}

func TestListTransactionsPassesTheTypeFilter(t *testing.T) {
	for _, txType := range []string{"", "DEPOSIT", "WITHDRAWAL", "TRADE_SETTLEMENT", "ADJUSTMENT"} {
		store := &fakeWalletStore{}

		if _, err := newTestWalletUsecase(store).ListTransactions(context.Background(), ListTransactionsInput{Type: txType}); err != nil {
			t.Fatalf("type %q: unexpected error: %v", txType, err)
		}
		if got := string(store.queries[0].Type); got != txType {
			t.Errorf("Type = %q, want %q", got, txType)
		}
	}
}

func TestListTransactionsRejectsBadInput(t *testing.T) {
	tests := map[string]ListTransactionsInput{
		"an unknown type":      {Type: "REFUND"},
		"a lowercase type":     {Type: "deposit"},
		"a token not base64":   {PageToken: "%%%"},
		"a token with no key":  {PageToken: encodePageToken(domain.TransactionPosition{CreatedAt: time.Now()})},
		"a token with no time": {PageToken: "fGw6MQ"}, // "|l:1"
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			store := &fakeWalletStore{}

			_, err := newTestWalletUsecase(store).ListTransactions(context.Background(), in)

			if !errors.Is(err, domain.ErrValidation) {
				t.Errorf("error = %v, want a validation error", err)
			}
			if len(store.queries) != 0 {
				t.Error("queried the store for bad input")
			}
		})
	}
}

func TestListTransactionsReturnsStoreErrors(t *testing.T) {
	store := &fakeWalletStore{listErr: domain.ErrUnavailable}

	_, err := newTestWalletUsecase(store).ListTransactions(context.Background(), ListTransactionsInput{UserID: uuid.New()})

	if !errors.Is(err, domain.ErrUnavailable) {
		t.Errorf("error = %v, want ErrUnavailable", err)
	}
}
