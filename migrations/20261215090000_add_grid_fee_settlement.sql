-- +goose Up
ALTER TABLE ledger_accounts
    DROP CONSTRAINT ledger_accounts_type_check,
    ADD CONSTRAINT ledger_accounts_type_check
        CHECK (type IN ('USER_WALLET', 'PLATFORM_REVENUE', 'PAYMENT_CLEARING', 'GRID_FEE_CLEARING'));

INSERT INTO ledger_accounts (type, name) VALUES ('GRID_FEE_CLEARING', 'Grid fee clearing');

ALTER TABLE trade_settlements
    ADD COLUMN grid_fee_per_kwh BIGINT NOT NULL DEFAULT 0 CHECK (grid_fee_per_kwh >= 0),
    ADD COLUMN grid_fee_amount BIGINT NOT NULL DEFAULT 0 CHECK (grid_fee_amount >= 0);

-- +goose Down
-- A nonzero rate is part of the replay key even when the charge rounded to zero.
LOCK TABLE trade_settlements IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM trade_settlements WHERE grid_fee_per_kwh <> 0 OR grid_fee_amount <> 0) THEN
        RAISE EXCEPTION 'Cannot remove grid fee data after settling trades with grid fees';
    END IF;
END;
$$;
-- +goose StatementEnd

ALTER TABLE trade_settlements DROP COLUMN grid_fee_amount, DROP COLUMN grid_fee_per_kwh;
DELETE FROM ledger_accounts WHERE type = 'GRID_FEE_CLEARING';

ALTER TABLE ledger_accounts
    DROP CONSTRAINT ledger_accounts_type_check,
    ADD CONSTRAINT ledger_accounts_type_check
        CHECK (type IN ('USER_WALLET', 'PLATFORM_REVENUE', 'PAYMENT_CLEARING'));
