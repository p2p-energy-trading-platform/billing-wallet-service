package service

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"billing-wallet-service/internal/domain"

	"github.com/google/uuid"
)

const (
	defaultTransactionPageSize = 20
	maxTransactionPageSize     = 100
)

type ListTransactionsInput struct {
	UserID    uuid.UUID
	PageSize  int
	PageToken string
	Type      string // empty for every type
}

type TransactionPage struct {
	Transactions  []domain.Transaction
	NextPageToken string // empty on the last page
}

// ListTransactions returns one page of the user's wallet history, newest first.
func (u *WalletUsecase) ListTransactions(ctx context.Context, in ListTransactionsInput) (TransactionPage, error) {
	pageSize := in.PageSize
	if pageSize <= 0 {
		pageSize = defaultTransactionPageSize
	}
	pageSize = min(pageSize, maxTransactionPageSize)

	txType := domain.JournalType(in.Type)
	switch txType {
	case "", domain.JournalDeposit, domain.JournalWithdrawal, domain.JournalTradeSettlement, domain.JournalAdjustment:
	default:
		return TransactionPage{}, domain.NewValidationError("type", "must be DEPOSIT, WITHDRAWAL, TRADE_SETTLEMENT or ADJUSTMENT")
	}

	query := domain.TransactionQuery{Type: txType, Limit: pageSize + 1}
	if in.PageToken != "" {
		before, err := decodePageToken(in.PageToken)
		if err != nil {
			return TransactionPage{}, domain.NewValidationError("page_token", "is not a token from an earlier page")
		}
		query.Before = &before
	}

	// One extra entry shows whether another page follows.
	items, err := u.store.ListTransactions(ctx, in.UserID, query)
	if err != nil {
		return TransactionPage{}, err
	}

	page := TransactionPage{Transactions: items}
	if len(items) > pageSize {
		page.Transactions = items[:pageSize]
		page.NextPageToken = encodePageToken(items[pageSize-1].Position)
	}

	return page, nil
}

// A page token is the position of the last entry on the previous page. Clients
// treat it as opaque.
func encodePageToken(p domain.TransactionPosition) string {
	return base64.RawURLEncoding.EncodeToString([]byte(p.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + p.SortKey))
}

func decodePageToken(token string) (domain.TransactionPosition, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return domain.TransactionPosition{}, err
	}

	createdAt, sortKey, found := strings.Cut(string(raw), "|")
	if !found || sortKey == "" {
		return domain.TransactionPosition{}, domain.ErrValidation
	}

	at, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return domain.TransactionPosition{}, err
	}

	return domain.TransactionPosition{CreatedAt: at, SortKey: sortKey}, nil
}
