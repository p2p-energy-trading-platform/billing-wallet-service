package service

import (
	"context"
	"fmt"
	"time"

	"billing-wallet-service/internal/domain"

	"github.com/google/uuid"
)

type ReservationStore interface {
	// ReserveHold locks amount and snapshots the fee rate. A retry of the same order
	// returns the original hold, whatever amount and rate are passed this time.
	ReserveHold(ctx context.Context, request domain.ReserveRequest, fee domain.FeeConfig, amount int64) (domain.Reservation, error)
	ReleaseHold(ctx context.Context, orderID uuid.UUID, reason domain.ReleaseReason) (int64, error)
}

type ReservationUsecase struct {
	store   ReservationStore
	fees    FeeRates
	metrics Metrics
}

func NewReservationUsecase(store ReservationStore, fees FeeRates) *ReservationUsecase {
	return &ReservationUsecase{store: store, fees: fees, metrics: NopMetrics{}}
}

// SetMetrics is optional, so existing constructor calls and tests keep working.
func (u *ReservationUsecase) SetMetrics(m Metrics) { u.metrics = m }

// ReserveCredits locks what a buy order could cost at its maximum price. Billing
// computes this itself so OMS cannot drift from billing's rounding rules.
func (u *ReservationUsecase) ReserveCredits(ctx context.Context, request domain.ReserveRequest) (reservation domain.Reservation, err error) {
	defer func() { u.metrics.ObserveReservation(reservationResult(err)) }()

	now := time.Now()

	if err := request.Validate(now); err != nil {
		return domain.Reservation{}, err
	}

	fee, err := u.fees.ActiveFeeConfig(ctx, now)
	if err != nil {
		return domain.Reservation{}, fmt.Errorf("load active fee config: %w", err)
	}

	amount, err := domain.ReservationAmount(request.QtyWh, request.MaxPricePerKwh, fee.BuyerFeeBps)
	if err != nil {
		return domain.Reservation{}, err
	}

	return u.store.ReserveHold(ctx, request, fee, amount)
}

// ReleaseReservation returns whatever is left of an order's hold to the user.
func (u *ReservationUsecase) ReleaseReservation(ctx context.Context, orderID uuid.UUID, reason domain.ReleaseReason) (int64, error) {
	if err := reason.Validate(); err != nil {
		return 0, err
	}

	return u.store.ReleaseHold(ctx, orderID, reason)
}
