//go:build integration

package integration

import (
	"sync"
	"testing"

	"github.com/google/uuid"
	billingv1 "github.com/p2p-energy-trading-platform/go-sdk/v2/gen/gridx/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const bankDestination = `{"bankName":"Bank of Ceylon","accountNumber":"1234567890"}`

func (e *historyEnv) requestWithdrawal(userID uuid.UUID, key string, amount int64, destination string) (*billingv1.Withdrawal, error) {
	response, err := e.wallet.RequestWithdrawal(asUser(userID), &billingv1.RequestWithdrawalRequest{
		IdempotencyKey:  key,
		Amount:          amount,
		DestinationJson: []byte(destination),
	})
	if err != nil {
		return nil, err
	}

	return response.GetWithdrawal(), nil
}

func (e *historyEnv) withdrawalCount(t *testing.T, userID uuid.UUID) int {
	t.Helper()

	return e.count(t, `SELECT count(*) FROM withdrawals w JOIN wallets wl ON wl.id = w.wallet_id WHERE wl.user_id = $1`, userID)
}

func TestRetriedWithdrawalReturnsTheSameWithdrawalAndReservesOnce(t *testing.T) {
	e := newHistoryEnv(t)
	user := e.fund(t, 10_000)

	first, err := e.requestWithdrawal(user, "withdraw-key-1", 3_000, bankDestination)
	if err != nil {
		t.Fatalf("first request: %v", err)
	}
	// The response was lost, so the client sends the same request again.
	retry, err := e.requestWithdrawal(user, "withdraw-key-1", 3_000, bankDestination)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}

	if retry.GetWithdrawalId() != first.GetWithdrawalId() {
		t.Fatalf("retry returned withdrawal %s, want the first one %s", retry.GetWithdrawalId(), first.GetWithdrawalId())
	}
	if n := e.withdrawalCount(t, user); n != 1 {
		t.Fatalf("%d withdrawals, want 1", n)
	}
	e.assertBalances(t, user, 7_000, 3_000)
	e.assertReservedMatchesHolds(t, user)
}

func TestWithdrawalRetrySucceedsAfterTheFundsAreReserved(t *testing.T) {
	e := newHistoryEnv(t)
	user := e.fund(t, 3_000)

	first, err := e.requestWithdrawal(user, "withdraw-all", 3_000, bankDestination)
	if err != nil {
		t.Fatalf("first request: %v", err)
	}
	// Nothing is left available, but a retry must still get the first withdrawal back.
	retry, err := e.requestWithdrawal(user, "withdraw-all", 3_000, bankDestination)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}

	if retry.GetWithdrawalId() != first.GetWithdrawalId() {
		t.Fatalf("retry returned withdrawal %s, want %s", retry.GetWithdrawalId(), first.GetWithdrawalId())
	}
	e.assertBalances(t, user, 0, 3_000)
}

func TestWithdrawalKeyReusedForADifferentRequestIsRefused(t *testing.T) {
	e := newHistoryEnv(t)
	user := e.fund(t, 10_000)
	if _, err := e.requestWithdrawal(user, "withdraw-key-2", 3_000, bankDestination); err != nil {
		t.Fatalf("first request: %v", err)
	}

	for name, retry := range map[string]func() (*billingv1.Withdrawal, error){
		"different amount": func() (*billingv1.Withdrawal, error) {
			return e.requestWithdrawal(user, "withdraw-key-2", 4_000, bankDestination)
		},
		"different destination": func() (*billingv1.Withdrawal, error) {
			return e.requestWithdrawal(user, "withdraw-key-2", 3_000, `{"bankName":"Sampath Bank","accountNumber":"999"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := retry()
			if status.Code(err) != codes.AlreadyExists {
				t.Fatalf("err = %v, want AlreadyExists", err)
			}
		})
	}

	if n := e.withdrawalCount(t, user); n != 1 {
		t.Fatalf("%d withdrawals, want 1", n)
	}
	e.assertBalances(t, user, 7_000, 3_000)
}

func TestWithdrawalKeysAreScopedToTheUser(t *testing.T) {
	e := newHistoryEnv(t)
	alice, bob := e.fund(t, 5_000), e.fund(t, 5_000)

	a, err := e.requestWithdrawal(alice, "same-key-123", 1_000, bankDestination)
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	b, err := e.requestWithdrawal(bob, "same-key-123", 1_000, bankDestination)
	if err != nil {
		t.Fatalf("bob: %v", err)
	}

	if a.GetWithdrawalId() == b.GetWithdrawalId() {
		t.Fatal("two users with the same key got the same withdrawal")
	}
	e.assertBalances(t, alice, 4_000, 1_000)
	e.assertBalances(t, bob, 4_000, 1_000)
}

func TestConcurrentRetriesCreateOneWithdrawal(t *testing.T) {
	e := newHistoryEnv(t)
	user := e.fund(t, 10_000)

	const attempts = 8
	ids := make([]string, attempts)
	errs := make([]error, attempts)
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := e.requestWithdrawal(user, "withdraw-race", 2_000, bankDestination)
			errs[i] = err
			if err == nil {
				ids[i] = w.GetWithdrawalId()
			}
		}()
	}
	wg.Wait()

	for i := range attempts {
		if errs[i] != nil {
			t.Fatalf("attempt %d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("attempt %d got withdrawal %s, want %s", i, ids[i], ids[0])
		}
	}
	if n := e.withdrawalCount(t, user); n != 1 {
		t.Fatalf("%d withdrawals, want 1", n)
	}
	e.assertBalances(t, user, 8_000, 2_000)
	e.assertReservedMatchesHolds(t, user)
}

func TestWithdrawalWithoutAnIdempotencyKeyIsRejected(t *testing.T) {
	e := newHistoryEnv(t)
	user := e.fund(t, 5_000)

	_, err := e.requestWithdrawal(user, "", 1_000, bankDestination)

	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
	e.assertBalances(t, user, 5_000, 0)
}
