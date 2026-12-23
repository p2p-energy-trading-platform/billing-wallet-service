package grpc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeRequestMetrics struct {
	method   string
	result   string
	calls    int
	inFlight int
	peak     int
}

func (f *fakeRequestMetrics) ObserveGRPCRequest(method, result string, _ time.Duration) {
	f.method, f.result = method, result
	f.calls++
}

func (f *fakeRequestMetrics) AddGRPCInFlight(delta int) {
	f.inFlight += delta
	if f.inFlight > f.peak {
		f.peak = f.inFlight
	}
}

func TestGRPCResult(t *testing.T) {
	tests := map[codes.Code]string{
		codes.OK:                 "ok",
		codes.Canceled:           "canceled",
		codes.InvalidArgument:    "rejected",
		codes.NotFound:           "rejected",
		codes.AlreadyExists:      "rejected",
		codes.PermissionDenied:   "rejected",
		codes.FailedPrecondition: "rejected",
		codes.Aborted:            "rejected",
		codes.Internal:           "error",
		codes.Unavailable:        "error",
		codes.DeadlineExceeded:   "error",
	}
	for code, want := range tests {
		if got := grpcResult(code); got != want {
			t.Errorf("grpcResult(%v) = %q, want %q", code, got, want)
		}
	}
}

func TestUnaryServerMetrics(t *testing.T) {
	info := &grpc.UnaryServerInfo{FullMethod: "/billing.v1.WalletService/GetWallet"}

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"ok", nil, "ok"},
		{"rejected", status.Error(codes.FailedPrecondition, "insufficient"), "rejected"},
		{"error", status.Error(codes.Internal, "boom"), "error"},
		{"plain error is unknown", errors.New("boom"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeRequestMetrics{}
			interceptor := UnaryServerMetrics(m)

			_, err := interceptor(context.Background(), nil, info,
				func(context.Context, any) (any, error) { return nil, tt.err })

			if !errors.Is(err, tt.err) {
				t.Fatalf("error changed: got %v, want %v", err, tt.err)
			}
			if m.calls != 1 || m.method != info.FullMethod || m.result != tt.want {
				t.Errorf("observed %d call(s) method=%q result=%q, want 1 %q %q",
					m.calls, m.method, m.result, info.FullMethod, tt.want)
			}
			if m.inFlight != 0 || m.peak != 1 {
				t.Errorf("in flight = %d (peak %d), want 0 (peak 1)", m.inFlight, m.peak)
			}
		})
	}
}

// A panic is turned into codes.Internal by the recovery interceptor, so metrics
// placed outside it must record "error", not miss the request.
func TestUnaryServerMetricsCountsRecoveredPanic(t *testing.T) {
	m := &fakeRequestMetrics{}
	chain := func(ctx context.Context, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		return UnaryServerMetrics(m)(ctx, nil, info, func(ctx context.Context, req any) (any, error) {
			return UnaryServerRecovery(testLogger())(ctx, req, info, h)
		})
	}

	info := &grpc.UnaryServerInfo{FullMethod: "/billing.v1.OrderBillingService/SettleTrade"}
	_, err := chain(context.Background(), info, func(context.Context, any) (any, error) { panic("boom") })

	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	if m.result != "error" || m.calls != 1 {
		t.Errorf("result=%q calls=%d, want error 1", m.result, m.calls)
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
