-- +goose Up
-- The wallet's Stripe customer, which holds its saved cards. Card details stay
-- with Stripe; billing keeps only this id. Created the first time it is needed.
ALTER TABLE wallets ADD COLUMN stripe_customer_id TEXT UNIQUE;

-- +goose Down
ALTER TABLE wallets DROP COLUMN IF EXISTS stripe_customer_id;
