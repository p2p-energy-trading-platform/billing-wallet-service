//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"

	"billing-wallet-service/internal/store/postgres"

	"github.com/google/uuid"
	billingv1 "github.com/p2p-energy-trading-platform/go-sdk/v2/gen/gridx/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type historyEnv struct {
	*depositEnv
	wallet      billingv1.WalletServiceClient
	withdrawals *postgres.WithdrawalRepo
}

func newHistoryEnv(t *testing.T) *historyEnv {
	t.Helper()

	env := newDepositEnv(t)
	pool, err := postgres.NewPool(context.Background(), env.serviceURL)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)

	return &historyEnv{
		depositEnv:  env,
		wallet:      startWalletServer(t, env.serviceURL),
		withdrawals: postgres.NewWithdrawalRepo(pool),
	}
}

func (e *historyEnv) withdraw(t *testing.T, userID uuid.UUID, amount int64) uuid.UUID {
	t.Helper()

	w, err := e.withdrawals.RequestWithdrawal(context.Background(), userID, uuid.New(), uuid.NewString(), amount,
		json.RawMessage(`{"bankName":"Bank of Ceylon","accountNumber":"1234567890"}`))
	if err != nil {
		t.Fatalf("RequestWithdrawal: %v", err)
	}

	return w.ID
}

func (e *historyEnv) list(t *testing.T, userID uuid.UUID, request *billingv1.ListTransactionsRequest) *billingv1.ListTransactionsResponse {
	t.Helper()

	response, err := e.wallet.ListTransactions(asUser(userID), request)
	if err != nil {
		t.Fatalf("ListTransactions: %v", err)
	}

	return response
}

// activity gives a user, in order: a paid deposit, a deposit still awaiting payment,
// a pending withdrawal, a cancelled withdrawal and a trade as the buyer. It returns
// the reference ids of what the history shows, newest first.
func (e *historyEnv) activity(t *testing.T) (userID uuid.UUID, want []string) {
	t.Helper()

	userID = uuid.New()
	paid, sessionID := e.pendingDeposit(t, userID, 100_000)
	e.confirmPaid(t, "evt_"+uuid.NewString(), sessionID, "lkr", 100_000)
	awaiting, _ := e.pendingDeposit(t, userID, 50_000)
	pending := e.withdraw(t, userID, 20_000)
	cancelled := e.withdraw(t, userID, 10_000)
	if _, err := e.withdrawals.CancelWithdrawal(context.Background(), userID, cancelled); err != nil {
		t.Fatalf("CancelWithdrawal: %v", err)
	}

	orderID := uuid.New()
	e.reserve(t, limitOrder(userID, orderID))
	trade := fill(userID, e.fund(t, 0), orderID, testQtyWh, testPrice, true)
	e.settle(t, trade)

	return userID, []string{trade.GetTradeId(), pending.String(), awaiting.ID.String(), paid.ID.String()}
}

func referenceIDs(items []*billingv1.TransactionItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.GetReferenceId())
	}
	return ids
}

func TestListTransactionsShowsLedgerEntriesAndPendingRequestsNewestFirst(t *testing.T) {
	env := newHistoryEnv(t)
	userID, want := env.activity(t)

	items := env.list(t, userID, &billingv1.ListTransactionsRequest{}).GetTransactions()

	if got := referenceIDs(items); !equal(got, want) {
		t.Fatalf("references = %v, want %v (the cancelled withdrawal moved no money)", got, want)
	}

	trade, withdrawal, awaiting, paid := items[0], items[1], items[2], items[3]
	completed := billingv1.TransactionStatus_TRANSACTION_STATUS_COMPLETED
	pending := billingv1.TransactionStatus_TRANSACTION_STATUS_PENDING

	if trade.GetType() != "TRADE_SETTLEMENT" || trade.GetStatus() != completed || trade.GetAmount() >= 0 ||
		trade.GetEntryId() == 0 || trade.GetJournalId() == "" {
		t.Errorf("trade = %v, want a completed debit with a ledger entry", trade)
	}
	if withdrawal.GetType() != "WITHDRAWAL" || withdrawal.GetStatus() != pending || withdrawal.GetAmount() != -20_000 ||
		withdrawal.GetEntryId() != 0 || withdrawal.GetJournalId() != "" || withdrawal.GetBalanceAfter() != 0 {
		t.Errorf("withdrawal = %v, want a pending debit of 20000 with no ledger entry", withdrawal)
	}
	if awaiting.GetType() != "DEPOSIT" || awaiting.GetStatus() != pending || awaiting.GetAmount() != 50_000 {
		t.Errorf("awaiting deposit = %v, want a pending credit of 50000", awaiting)
	}
	if paid.GetType() != "DEPOSIT" || paid.GetStatus() != completed || paid.GetAmount() != 100_000 ||
		paid.GetBalanceAfter() != 100_000 {
		t.Errorf("paid deposit = %v, want a completed credit of 100000 leaving 100000", paid)
	}
	// The trade's balance follows on from the deposit: the total only moves with the ledger.
	if trade.GetBalanceAfter() != 100_000+trade.GetAmount() {
		t.Errorf("trade balance after = %d, want %d", trade.GetBalanceAfter(), 100_000+trade.GetAmount())
	}
}

func TestListTransactionsFiltersByType(t *testing.T) {
	env := newHistoryEnv(t)
	userID, all := env.activity(t)

	tests := map[string][]string{
		"DEPOSIT":          all[2:4],
		"WITHDRAWAL":       all[1:2],
		"TRADE_SETTLEMENT": all[0:1],
		"ADJUSTMENT":       {},
	}
	for txType, want := range tests {
		t.Run(txType, func(t *testing.T) {
			response := env.list(t, userID, &billingv1.ListTransactionsRequest{Type: txType})

			if got := referenceIDs(response.GetTransactions()); !equal(got, want) {
				t.Errorf("references = %v, want %v", got, want)
			}
		})
	}
}

func TestListTransactionsPagesThroughEveryEntryOnce(t *testing.T) {
	env := newHistoryEnv(t)
	userID, want := env.activity(t)

	var got []string
	request := &billingv1.ListTransactionsRequest{PageSize: 1}
	for page := 0; ; page++ {
		if page > len(want) {
			t.Fatal("pagination did not end")
		}
		response := env.list(t, userID, request)
		got = append(got, referenceIDs(response.GetTransactions())...)
		if response.GetNextPageToken() == "" {
			break
		}
		request.PageToken = response.GetNextPageToken()
	}

	if !equal(got, want) {
		t.Errorf("references = %v, want %v", got, want)
	}
}

// A withdrawal requested while the user pages through stays out of later pages,
// which only hold older entries.
func TestListTransactionsLaterPagesIgnoreNewEntries(t *testing.T) {
	env := newHistoryEnv(t)
	userID, want := env.activity(t)

	first := env.list(t, userID, &billingv1.ListTransactionsRequest{PageSize: 2})
	env.withdraw(t, userID, 1_000)
	rest := env.list(t, userID, &billingv1.ListTransactionsRequest{PageSize: 10, PageToken: first.GetNextPageToken()})

	got := append(referenceIDs(first.GetTransactions()), referenceIDs(rest.GetTransactions())...)
	if !equal(got, want) {
		t.Errorf("references = %v, want %v", got, want)
	}
}

func TestListTransactionsOnlyShowsTheCallersHistory(t *testing.T) {
	env := newHistoryEnv(t)
	env.activity(t)

	stranger := env.list(t, uuid.New(), &billingv1.ListTransactionsRequest{})
	if n := len(stranger.GetTransactions()); n != 0 || stranger.GetNextPageToken() != "" {
		t.Errorf("user without a wallet got %d entries and token %q, want none", n, stranger.GetNextPageToken())
	}

	funded := env.list(t, env.fund(t, 5_000), &billingv1.ListTransactionsRequest{})
	if n := len(funded.GetTransactions()); n != 0 {
		t.Errorf("another user's empty wallet showed %d entries, want none", n)
	}
}

func TestListTransactionsRejectsBadRequests(t *testing.T) {
	env := newHistoryEnv(t)

	tests := map[string]*billingv1.ListTransactionsRequest{
		"an unknown type": {Type: "REFUND"},
		"a forged token":  {PageToken: "not-a-token"},
	}
	for name, request := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := env.wallet.ListTransactions(asUser(uuid.New()), request)

			if code := status.Code(err); code != codes.InvalidArgument {
				t.Errorf("code = %v, want InvalidArgument", code)
			}
		})
	}

	if _, err := env.wallet.ListTransactions(context.Background(), &billingv1.ListTransactionsRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("no caller: code = %v, want Unauthenticated", status.Code(err))
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
