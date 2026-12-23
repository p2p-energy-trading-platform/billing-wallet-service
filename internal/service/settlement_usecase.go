package service

import (
	"context"
	"time"

	"billing-wallet-service/internal/domain"
)

type SettlementStore interface {
	// SettleTrade settles one fill, looking up the seller's rate only once it knows
	// the trade is not already settled. A retry of a settled trade returns the
	// original result with AlreadySettled set.
	SettleTrade(ctx context.Context, request domain.SettleRequest, fees domain.FeeRates) (domain.SettlementResult, error)
}

type SettlementUsecase struct {
	store   SettlementStore
	fees    FeeRates
	metrics Metrics
}

func NewSettlementUsecase(store SettlementStore, fees FeeRates) *SettlementUsecase {
	return &SettlementUsecase{store: store, fees: fees, metrics: NopMetrics{}}
}

// SetMetrics is optional, so existing constructor calls and tests keep working.
func (u *SettlementUsecase) SetMetrics(m Metrics) { u.metrics = m }

// SettleTrade settles one matched trade. The seller pays the fee rate in effect when
// the trade executed. The buyer pays the rate locked in their hold.
func (u *SettlementUsecase) SettleTrade(ctx context.Context, request domain.SettleRequest) (result domain.SettlementResult, err error) {
	defer func() { u.metrics.ObserveSettlement(settlementResult(result, err)) }()

	if err := request.Validate(time.Now()); err != nil {
		return domain.SettlementResult{}, err
	}

	return u.store.SettleTrade(ctx, request, u.fees)
}
