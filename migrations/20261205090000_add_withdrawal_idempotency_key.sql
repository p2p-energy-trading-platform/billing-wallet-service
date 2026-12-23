-- +goose Up
-- A retried withdrawal request carries the same idempotency key, so it returns
-- the first withdrawal instead of creating a second one and reserving the funds
-- twice. Keys are scoped to the wallet (one wallet per user). Older rows have no
-- key; Postgres treats NULLs as distinct, so they never clash.
ALTER TABLE withdrawals ADD COLUMN idempotency_key TEXT;

CREATE UNIQUE INDEX withdrawals_wallet_idempotency_key
    ON withdrawals (wallet_id, idempotency_key);

-- +goose Down
DROP INDEX IF EXISTS withdrawals_wallet_idempotency_key;
ALTER TABLE withdrawals DROP COLUMN IF EXISTS idempotency_key;
