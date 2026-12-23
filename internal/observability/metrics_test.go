package observability

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMetricsScrape(t *testing.T) {
	m := NewMetrics()
	m.ObserveGRPCRequest("/billing.v1.OrderBillingService/SettleTrade", "ok", 5*time.Millisecond)
	m.AddGRPCInFlight(1)
	m.SetDependencyUp("postgres", true)
	m.SetDependencyUp("redis", false)
	m.ObserveSettlement("settled")
	m.ObserveReservation("insufficient_funds")
	m.ObserveDepositWebhook("credited")
	m.ObserveContention("retried")
	m.ObserveContention("exhausted")
	m.ObserveProviderRequest("stripe", "create_checkout", "ok", 120*time.Millisecond)
	m.ObserveSweep("hold", true, time.Second)
	m.AddSweepItems("hold", "expired", 3)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`billing_wallet_grpc_requests_total{method="/billing.v1.OrderBillingService/SettleTrade",result="ok"} 1`,
		`billing_wallet_grpc_request_seconds_count{method="/billing.v1.OrderBillingService/SettleTrade",result="ok"} 1`,
		`billing_wallet_grpc_requests_in_flight 1`,
		`billing_wallet_dependency_up{dependency="postgres"} 1`,
		`billing_wallet_dependency_up{dependency="redis"} 0`,
		`billing_wallet_settlements_total{result="settled"} 1`,
		`billing_wallet_reservations_total{result="insufficient_funds"} 1`,
		`billing_wallet_deposit_webhooks_total{outcome="credited"} 1`,
		`billing_wallet_db_contention_total{outcome="retried"} 1`,
		`billing_wallet_db_contention_total{outcome="exhausted"} 1`,
		`billing_wallet_provider_request_seconds_count{operation="create_checkout",provider="stripe",result="ok"} 1`,
		`billing_wallet_sweeper_runs_total{result="ok",worker="hold"} 1`,
		`billing_wallet_sweeper_items_total{outcome="expired",worker="hold"} 3`,
		`billing_wallet_sweeper_last_success_timestamp_seconds{worker="hold"}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape is missing %q", want)
		}
	}
}
