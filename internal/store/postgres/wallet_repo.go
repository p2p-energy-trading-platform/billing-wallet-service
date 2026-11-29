package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"billing-wallet-service/internal/domain"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const walletColumns = `id, user_id, available, reserved, status, version, created_at, updated_at`

type WalletRepo struct {
	pool *pgxpool.Pool
}

func NewWalletRepo(pool *pgxpool.Pool) *WalletRepo {
	return &WalletRepo{pool: pool}
}

func (r *WalletRepo) FindWalletByUserID(ctx context.Context, userID uuid.UUID) (domain.Wallet, error) {
	wallet, err := scanWallet(r.pool.QueryRow(ctx,
		`SELECT `+walletColumns+` FROM wallets WHERE user_id = $1`, userID))
	if err != nil {
		return domain.Wallet{}, fmt.Errorf("find wallet: %w", mapNotFound(err))
	}

	return wallet, nil
}

// CreateWallet returns the user's wallet, creating it if needed.
func (r *WalletRepo) CreateWallet(ctx context.Context, userID uuid.UUID) (domain.Wallet, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Wallet{}, fmt.Errorf("begin create wallet: %w", mapError(err))
	}
	defer func() { _ = tx.Rollback(ctx) }()

	wallet, err := ensureWallet(ctx, tx, userID)
	if err != nil {
		return domain.Wallet{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Wallet{}, fmt.Errorf("commit create wallet: %w", mapError(err))
	}

	return wallet, nil
}

// ensureWallet creates the wallet and its ledger account together, so a wallet
// never exists without an account to post to. When a concurrent transaction wins
// the insert, this waits for it to commit and returns that wallet.
func ensureWallet(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Wallet, error) {
	wallet, err := scanWallet(tx.QueryRow(ctx,
		`INSERT INTO wallets (user_id) VALUES ($1)
		 ON CONFLICT (user_id) DO NOTHING
		 RETURNING `+walletColumns, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		wallet, err = scanWallet(tx.QueryRow(ctx,
			`SELECT `+walletColumns+` FROM wallets WHERE user_id = $1`, userID))
		if err != nil {
			return domain.Wallet{}, fmt.Errorf("read existing wallet: %w", mapError(err))
		}

		return wallet, nil
	}
	if err != nil {
		return domain.Wallet{}, fmt.Errorf("insert wallet: %w", mapError(err))
	}

	_, err = tx.Exec(ctx,
		`INSERT INTO ledger_accounts (type, wallet_id, name) VALUES ($1, $2, $3)`,
		domain.AccountUserWallet, wallet.ID, "wallet:"+userID.String())
	if err != nil {
		return domain.Wallet{}, fmt.Errorf("insert ledger account: %w", mapError(err))
	}

	return wallet, nil
}

func scanWallet(row pgx.Row) (domain.Wallet, error) {
	var wallet domain.Wallet
	err := row.Scan(
		&wallet.ID,
		&wallet.UserID,
		&wallet.Available,
		&wallet.Reserved,
		&wallet.Status,
		&wallet.Version,
		&wallet.CreatedAt,
		&wallet.UpdatedAt,
	)

	return wallet, err
}

func mapNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: wallet", domain.ErrNotFound)
	}

	return mapError(err)
}

// ListTransactions returns the user's wallet history, newest first: its ledger lines,
// plus deposits and withdrawals that are still pending. A user without a wallet has
// no history.
func (r *WalletRepo) ListTransactions(ctx context.Context, userID uuid.UUID, query domain.TransactionQuery) ([]domain.Transaction, error) {
	var beforeTime *time.Time
	var beforeKey string
	if query.Before != nil {
		beforeTime, beforeKey = &query.Before.CreatedAt, query.Before.SortKey
	}

	// sort_key breaks ties between entries created at the same instant. Ledger line
	// ids are zero padded so they compare in numeric order.
	rows, err := r.pool.Query(ctx, `
		WITH wallet AS (
			SELECT w.id AS wallet_id, a.id AS account_id
			FROM wallets w
			LEFT JOIN ledger_accounts a ON a.wallet_id = w.id
			WHERE w.user_id = $1
		),
		history AS (
			SELECT 'l:' || lpad(l.id::text, 19, '0') AS sort_key, l.id AS entry_id, j.id AS journal_id,
			       j.type, l.amount, l.balance_after, 'COMPLETED' AS status, j.ref_id AS reference_id,
			       l.created_at
			FROM ledger_lines l
			JOIN journals j ON j.id = l.journal_id
			WHERE l.account_id = (SELECT account_id FROM wallet)
			UNION ALL
			SELECT 'd:' || d.id::text, 0, NULL::uuid, 'DEPOSIT', d.amount, NULL::bigint, 'PENDING', d.id,
			       d.created_at
			FROM deposits d
			WHERE d.wallet_id = (SELECT wallet_id FROM wallet) AND d.status = 'PENDING'
			UNION ALL
			SELECT 'w:' || x.id::text, 0, NULL::uuid, 'WITHDRAWAL', -x.amount, NULL::bigint, 'PENDING', x.id,
			       x.created_at
			FROM withdrawals x
			WHERE x.wallet_id = (SELECT wallet_id FROM wallet) AND x.status IN ('PENDING', 'APPROVED')
		)
		SELECT sort_key, entry_id, journal_id, type, amount, balance_after, status, reference_id, created_at
		FROM history
		WHERE ($2::text = '' OR type = $2::text)
		  AND ($3::timestamptz IS NULL OR (created_at, sort_key) < ($3::timestamptz, $4::text))
		ORDER BY created_at DESC, sort_key DESC
		LIMIT $5`,
		userID, string(query.Type), beforeTime, beforeKey, query.Limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list transactions: %w", mapError(err))
	}
	defer rows.Close()

	var items []domain.Transaction
	for rows.Next() {
		var t domain.Transaction
		if err := rows.Scan(
			&t.Position.SortKey, &t.EntryID, &t.JournalID, &t.Type, &t.Amount, &t.BalanceAfter,
			&t.Status, &t.ReferenceID, &t.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan transaction: %w", mapError(err))
		}
		t.Position.CreatedAt = t.CreatedAt
		items = append(items, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list transactions: %w", mapError(err))
	}

	return items, nil
}
