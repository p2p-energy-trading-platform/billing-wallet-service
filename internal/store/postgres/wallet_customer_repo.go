package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// StripeCustomer returns the user's wallet id and its Stripe customer id ("" when
// it has none yet), creating the wallet on first use.
func (r *WalletRepo) StripeCustomer(ctx context.Context, userID uuid.UUID) (uuid.UUID, string, error) {
	var walletID uuid.UUID
	var customerID *string

	err := inTx(ctx, r.pool, func(tx pgx.Tx) error {
		wallet, err := ensureWallet(ctx, tx, userID)
		if err != nil {
			return err
		}
		walletID = wallet.ID
		return tx.QueryRow(ctx, `SELECT stripe_customer_id FROM wallets WHERE id = $1`, wallet.ID).Scan(&customerID)
	})
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("read wallet stripe customer: %w", mapError(err))
	}
	if customerID == nil {
		return walletID, "", nil
	}
	return walletID, *customerID, nil
}

// SetStripeCustomer saves the wallet's Stripe customer unless it already has one,
// and returns the one it ends up with.
func (r *WalletRepo) SetStripeCustomer(ctx context.Context, walletID uuid.UUID, customerID string) (string, error) {
	var stored string
	err := r.pool.QueryRow(ctx, `
		UPDATE wallets SET stripe_customer_id = $2
		WHERE id = $1 AND stripe_customer_id IS NULL
		RETURNING stripe_customer_id`,
		walletID, customerID,
	).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		err = r.pool.QueryRow(ctx, `SELECT stripe_customer_id FROM wallets WHERE id = $1`, walletID).Scan(&stored)
	}
	if err != nil {
		return "", fmt.Errorf("save wallet stripe customer: %w", mapError(err))
	}
	return stored, nil
}
