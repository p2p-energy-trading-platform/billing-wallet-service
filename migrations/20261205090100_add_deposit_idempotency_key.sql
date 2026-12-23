-- +goose Up
-- A retried deposit request carries the same idempotency key, so it reuses the
-- first deposit (and its Stripe Checkout session) instead of creating a new
-- deposit that Stripe then refuses. Keys are scoped to the wallet. Older rows
-- have no key; Postgres treats NULLs as distinct, so they never clash.
ALTER TABLE deposits ADD COLUMN idempotency_key TEXT;

CREATE UNIQUE INDEX deposits_wallet_idempotency_key
    ON deposits (wallet_id, idempotency_key);

-- +goose Down
DROP INDEX IF EXISTS deposits_wallet_idempotency_key;
ALTER TABLE deposits DROP COLUMN IF EXISTS idempotency_key;
