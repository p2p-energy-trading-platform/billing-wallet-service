package observability

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const namespace = "billing_wallet"

// Metrics holds the Prometheus collectors for billing-wallet-service.
// Labels are bounded (method, result, worker); IDs never become labels.
type Metrics struct {
	registry *prometheus.Registry

	grpcRequests *prometheus.CounterVec
	grpcDuration *prometheus.HistogramVec
	grpcInFlight prometheus.Gauge
	dependencyUp *prometheus.GaugeVec

	settlements     *prometheus.CounterVec
	reservations    *prometheus.CounterVec
	depositWebhooks *prometheus.CounterVec

	sweepRuns        *prometheus.CounterVec
	sweepDuration    *prometheus.HistogramVec
	sweepItems       *prometheus.CounterVec
	sweepLastSuccess *prometheus.GaugeVec

	dbContention     *prometheus.CounterVec
	providerDuration *prometheus.HistogramVec
}

func NewMetrics() *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),

		grpcRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "grpc_requests_total",
			Help: "gRPC requests by method and result (ok, rejected, canceled, error).",
		}, []string{"method", "result"}),
		grpcDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "grpc_request_seconds",
			Help:    "gRPC request duration by method and result.",
			Buckets: prometheus.ExponentialBuckets(0.001, 2, 14),
		}, []string{"method", "result"}),
		grpcInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Name: "grpc_requests_in_flight",
			Help: "gRPC requests currently being handled.",
		}),
		dependencyUp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Name: "dependency_up",
			Help: "1 when the last probe of a dependency (postgres, redis) succeeded, else 0.",
		}, []string{"dependency"}),

		settlements: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "settlements_total",
			Help: "Trade settlements by result (settled, already_settled, rejected, canceled, error).",
		}, []string{"result"}),
		reservations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "reservations_total",
			Help: "Credit reservations by result (reserved, insufficient_funds, rejected, canceled, error).",
		}, []string{"result"}),
		depositWebhooks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "deposit_webhooks_total",
			Help: "Deposit webhooks by outcome (credited, credited_late, failed, expired, amount_mismatch, " +
				"duplicate, pending, ignored, no_change, invalid_signature, rejected, canceled, error).",
		}, []string{"outcome"}),

		sweepRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "sweeper_runs_total",
			Help: "Background sweeps by worker (hold, deposit) and result (ok, error).",
		}, []string{"worker", "result"}),
		sweepDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "sweeper_run_seconds",
			Help:    "Duration of one background sweep by worker.",
			Buckets: prometheus.ExponentialBuckets(0.01, 2, 12),
		}, []string{"worker"}),
		sweepItems: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "sweeper_items_total",
			Help: "Items handled by background sweeps, by worker and outcome.",
		}, []string{"worker", "outcome"}),
		sweepLastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Name: "sweeper_last_success_timestamp_seconds",
			Help: "Unix time of the last sweep that finished without failures, by worker.",
		}, []string{"worker"}),

		dbContention: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "db_contention_total",
			Help: "Transaction conflicts by outcome: retried (a retry followed) or exhausted (gave up).",
		}, []string{"outcome"}),
		providerDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "provider_request_seconds",
			Help:    "Payment provider call duration by provider, operation and result (ok, canceled, error).",
			Buckets: prometheus.ExponentialBuckets(0.01, 2, 12),
		}, []string{"provider", "operation", "result"}),
	}

	m.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.grpcRequests, m.grpcDuration, m.grpcInFlight, m.dependencyUp,
		m.settlements, m.reservations, m.depositWebhooks,
		m.sweepRuns, m.sweepDuration, m.sweepItems, m.sweepLastSuccess,
		m.dbContention, m.providerDuration,
	)

	return m
}

// Handler serves the registry in Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func (m *Metrics) ObserveGRPCRequest(method, result string, took time.Duration) {
	m.grpcRequests.WithLabelValues(method, result).Inc()
	m.grpcDuration.WithLabelValues(method, result).Observe(took.Seconds())
}

func (m *Metrics) AddGRPCInFlight(delta int) { m.grpcInFlight.Add(float64(delta)) }

func (m *Metrics) SetDependencyUp(dependency string, up bool) {
	v := 0.0
	if up {
		v = 1
	}
	m.dependencyUp.WithLabelValues(dependency).Set(v)
}

func (m *Metrics) ObserveSettlement(result string)  { m.settlements.WithLabelValues(result).Inc() }
func (m *Metrics) ObserveReservation(result string) { m.reservations.WithLabelValues(result).Inc() }
func (m *Metrics) ObserveDepositWebhook(outcome string) {
	m.depositWebhooks.WithLabelValues(outcome).Inc()
}

// ObserveContention counts transaction conflicts: "retried" or "exhausted".
func (m *Metrics) ObserveContention(outcome string) { m.dbContention.WithLabelValues(outcome).Inc() }

func (m *Metrics) ObserveProviderRequest(provider, operation, result string, took time.Duration) {
	m.providerDuration.WithLabelValues(provider, operation, result).Observe(took.Seconds())
}

// ObserveSweep records one finished sweep. Only a sweep without failures moves
// the last-success timestamp, so a stuck sweeper is visible as a growing age.
func (m *Metrics) ObserveSweep(worker string, ok bool, took time.Duration) {
	result := "ok"
	if ok {
		m.sweepLastSuccess.WithLabelValues(worker).SetToCurrentTime()
	} else {
		result = "error"
	}
	m.sweepRuns.WithLabelValues(worker, result).Inc()
	m.sweepDuration.WithLabelValues(worker).Observe(took.Seconds())
}

func (m *Metrics) AddSweepItems(worker, outcome string, n int) {
	if n > 0 {
		m.sweepItems.WithLabelValues(worker, outcome).Add(float64(n))
	}
}

// RegisterPool exposes pgx pool saturation as gauges read at scrape time.
func (m *Metrics) RegisterPool(pool *pgxpool.Pool) {
	gauge := func(name, help string, value func(*pgxpool.Stat) float64) {
		m.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: name, Help: help,
		}, func() float64 { return value(pool.Stat()) }))
	}
	gauge("postgres_pool_acquired_conns", "Connections currently in use.",
		func(s *pgxpool.Stat) float64 { return float64(s.AcquiredConns()) })
	gauge("postgres_pool_idle_conns", "Idle connections in the pool.",
		func(s *pgxpool.Stat) float64 { return float64(s.IdleConns()) })
	gauge("postgres_pool_max_conns", "Configured pool size.",
		func(s *pgxpool.Stat) float64 { return float64(s.MaxConns()) })
	gauge("postgres_pool_empty_acquires", "Acquires that had to wait because the pool was empty (cumulative).",
		func(s *pgxpool.Stat) float64 { return float64(s.EmptyAcquireCount()) })
}
