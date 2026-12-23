//go:build integration

package integration

import (
	"testing"

	"github.com/google/uuid"
	billingv1 "github.com/p2p-energy-trading-platform/go-sdk/v2/gen/gridx/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

func TestGridFeeSettlementAndReplay(t *testing.T) {
	env := newReservationEnv(t)
	buyer, order, seller := env.fund(t, 20_000), uuid.New(), uuid.New()
	reserve := limitOrder(buyer, order)
	reserve.QtyWh, reserve.MaxPricePerKwh = 2000, 5000
	if held := env.reserve(t, reserve).GetReservedAmount(); held != 10_150 {
		t.Fatalf("held = %d, want 10150", held)
	}

	request := fill(buyer, seller, order, 2000, 4600, false)
	request.GridFeePerKwh = 400
	first := env.settle(t, request)
	if first.GetAlreadySettled() || first.GetTradeValue() != 9200 || first.GetGridFeeAmount() != 800 ||
		first.GetBuyerFee() != 92 || first.GetSellerFee() != 92 || first.GetBuyerReleasedRemainder() != 0 {
		t.Fatalf("unexpected settlement: %v", first)
	}
	env.assertBalances(t, buyer, 9850, 58)
	env.assertBalances(t, seller, 9108, 0)
	env.assertReservedMatchesHolds(t, buyer)
	if revenue := env.systemBalance(t, "PLATFORM_REVENUE"); revenue != 184 {
		t.Errorf("platform revenue = %d, want 184", revenue)
	}
	if grid := env.systemBalance(t, "GRID_FEE_CLEARING"); grid != 800 {
		t.Errorf("grid clearing = %d, want 800", grid)
	}
	if n := env.count(t, `SELECT count(*) FROM ledger_lines WHERE journal_id = $1`, first.GetSettlementId()); n != 4 {
		t.Errorf("ledger lines = %d, want 4", n)
	}
	if n := env.count(t, `SELECT count(*) FROM trade_settlements WHERE trade_id = $1
		AND price_per_kwh = 4600 AND trade_value = 9200 AND grid_fee_per_kwh = 400 AND grid_fee_amount = 800`,
		request.GetTradeId()); n != 1 {
		t.Error("missing stored energy and grid amounts")
	}

	release, err := env.orders.ReleaseReservation(t.Context(), &billingv1.ReleaseReservationRequest{
		OrderId: order.String(), Reason: billingv1.ReleaseReason_RELEASE_REASON_FILLED,
	})
	if err != nil || release.GetReleasedAmount() != 58 {
		t.Fatalf("release = %v, err = %v", release, err)
	}
	replay := env.settle(t, request)
	first.AlreadySettled = true
	if !proto.Equal(first, replay) {
		t.Errorf("replay = %v, want %v", replay, first)
	}
	request.GridFeePerKwh--
	_, err = env.orders.SettleTrade(t.Context(), request)
	assertRejected(t, err, codes.AlreadyExists, "IDEMPOTENCY_CONFLICT")
	if n := env.count(t, `SELECT count(*) FROM journals`); n != 1 {
		t.Errorf("journals = %d, want 1", n)
	}
	if n := env.count(t, `SELECT count(*) FROM outbox WHERE topic = 'billing.trade.settled' AND key = $1
		AND payload @> '{"price_per_kwh":4600,"trade_value":9200,"grid_fee_per_kwh":400,"grid_fee_amount":800,
		                 "buyer_debit":10092,"seller_credit":9108,"platform_credit":184}'`, request.GetTradeId()); n != 1 {
		t.Errorf("matching trade events = %d, want 1", n)
	}
	env.assertBalances(t, buyer, 9908, 0)
	env.assertBooksBalance(t, 20_000)
}

func TestGridRateIsPartOfReplayEvenWhenChargeRoundsToZero(t *testing.T) {
	env := newReservationEnv(t)
	buyer, order := env.buyOrder(t, 10_000)
	request := fill(buyer, uuid.New(), order, 100, 405, false)
	request.GridFeePerKwh = 5
	first := env.settle(t, request)
	if first.GetTradeValue() != 41 || first.GetGridFeeAmount() != 0 {
		t.Fatalf("unexpected settlement: %v", first)
	}
	if n := env.count(t, `SELECT count(*) FROM ledger_lines WHERE journal_id = $1`, first.GetSettlementId()); n != 2 {
		t.Errorf("ledger lines = %d, want buyer and seller only", n)
	}
	request.GridFeePerKwh = 6
	_, err := env.orders.SettleTrade(t.Context(), request)
	assertRejected(t, err, codes.AlreadyExists, "IDEMPOTENCY_CONFLICT")
	env.assertBooksBalance(t, 10_000)
}

func TestLegacyTradeReplaysAfterGridFeeMigration(t *testing.T) {
	database := startPostgres(t)
	provider := newProvider(t, database.db)
	if _, err := provider.UpTo(t.Context(), 20261109094305); err != nil {
		t.Fatal(err)
	}

	// Recreate the rows read by replay using the pre-grid schema.
	env := &reservationEnv{db: database.db}
	buyer, seller := env.fund(t, 0), env.fund(t, 0)
	request := fill(buyer, seller, uuid.New(), 1000, 4550, true)
	journal := insertReturningID(t, database.db,
		`INSERT INTO journals (type, idempotency_key, ref_type, ref_id, metadata)
		 VALUES ('TRADE_SETTLEMENT', $1, 'trade', $2, '{"buy_order_final":true,"buyer_released_remainder":50}')
		 RETURNING id`, "settle:"+request.GetTradeId(), request.GetTradeId())
	exec(t, database.db,
		`INSERT INTO trade_settlements (trade_id, journal_id, buyer_wallet_id, seller_wallet_id,
		     buy_order_id, sell_order_id, qty_wh, price_per_kwh, trade_value, buyer_fee, seller_fee,
		     buyer_fee_bps, seller_fee_bps, buyer_fee_config_id, seller_fee_config_id)
		 SELECT $1, $2, b.id, s.id, $3, $4, 1000, 4550, 4550, 46, 46, 100, 100, f.id, f.id
		 FROM wallets b, wallets s, fee_configs f WHERE b.user_id = $5 AND s.user_id = $6`,
		request.GetTradeId(), journal, request.GetBuyOrderId(), request.GetSellOrderId(), buyer, seller)

	if _, err := provider.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	env.orders = billingv1.NewOrderBillingServiceClient(startServer(t, database.serviceURL))
	replay := env.settle(t, request)
	if !replay.GetAlreadySettled() || replay.GetSettlementId() != journal.String() ||
		replay.GetTradeValue() != 4550 || replay.GetGridFeeAmount() != 0 || replay.GetBuyerReleasedRemainder() != 50 {
		t.Fatalf("unexpected legacy replay: %v", replay)
	}
}
