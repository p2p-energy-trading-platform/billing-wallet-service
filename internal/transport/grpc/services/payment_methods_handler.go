package services

import (
	"context"

	billingv1 "github.com/p2p-energy-trading-platform/go-sdk/v2/gen/gridx/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (h *WalletHandler) ListPaymentMethods(
	ctx context.Context,
	_ *billingv1.ListPaymentMethodsRequest,
) (*billingv1.ListPaymentMethodsResponse, error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}

	methods, err := h.usecase.ListPaymentMethods(ctx, userID)
	if err != nil {
		return nil, toStatus(h.logger, err)
	}

	response := &billingv1.ListPaymentMethodsResponse{}
	for _, m := range methods {
		response.PaymentMethods = append(response.PaymentMethods, &billingv1.PaymentMethod{
			PaymentMethodId: m.ID,
			Brand:           m.Brand,
			Last4:           m.Last4,
			ExpMonth:        int32(m.ExpMonth), //nolint:gosec // a month, 1-12
			ExpYear:         int32(m.ExpYear),  //nolint:gosec // a four-digit year
			IsDefault:       m.IsDefault,
		})
	}
	return response, nil
}

func (h *WalletHandler) CreateCardSetupSession(
	ctx context.Context,
	req *billingv1.CreateCardSetupSessionRequest,
) (*billingv1.CreateCardSetupSessionResponse, error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}

	url, err := h.usecase.CreateCardSetupSession(ctx, userID, req.GetSuccessUrl(), req.GetCancelUrl())
	if err != nil {
		return nil, toStatus(h.logger, err)
	}
	return &billingv1.CreateCardSetupSessionResponse{CheckoutUrl: url}, nil
}

func (h *WalletHandler) RemovePaymentMethod(
	ctx context.Context,
	req *billingv1.RemovePaymentMethodRequest,
) (*billingv1.RemovePaymentMethodResponse, error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetPaymentMethodId() == "" {
		return nil, status.Error(codes.InvalidArgument, "payment_method_id is required")
	}

	if err := h.usecase.RemovePaymentMethod(ctx, userID, req.GetPaymentMethodId()); err != nil {
		return nil, toStatus(h.logger, err)
	}
	return &billingv1.RemovePaymentMethodResponse{}, nil
}

func (h *WalletHandler) SetDefaultPaymentMethod(
	ctx context.Context,
	req *billingv1.SetDefaultPaymentMethodRequest,
) (*billingv1.SetDefaultPaymentMethodResponse, error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetPaymentMethodId() == "" {
		return nil, status.Error(codes.InvalidArgument, "payment_method_id is required")
	}

	if err := h.usecase.SetDefaultPaymentMethod(ctx, userID, req.GetPaymentMethodId()); err != nil {
		return nil, toStatus(h.logger, err)
	}
	return &billingv1.SetDefaultPaymentMethodResponse{}, nil
}
