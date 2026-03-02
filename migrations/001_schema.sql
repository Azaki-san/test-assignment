-- migrations/001_schema.sql

-- User balances (one row per user, enforced non-negative)
CREATE TABLE IF NOT EXISTS balances (
    user_id    UUID        PRIMARY KEY,
    amount     NUMERIC(20,8) NOT NULL DEFAULT 0
                            CONSTRAINT balances_amount_non_negative CHECK (amount >= 0),
    currency   TEXT        NOT NULL DEFAULT 'USDT',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Withdrawal requests
CREATE TABLE IF NOT EXISTS withdrawals (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          UUID        NOT NULL,
    amount           NUMERIC(20,8) NOT NULL CONSTRAINT withdrawals_amount_positive CHECK (amount > 0),
    currency         TEXT        NOT NULL,
    destination      TEXT        NOT NULL,
    status           TEXT        NOT NULL DEFAULT 'pending'
                                 CONSTRAINT withdrawals_status_valid
                                 CHECK (status IN ('pending', 'confirmed', 'failed')),
    idempotency_key  TEXT        NOT NULL,
    payload_hash     TEXT        NOT NULL,
    response_body    JSONB,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT withdrawals_idempotency_key_unique UNIQUE (idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_withdrawals_user_id ON withdrawals (user_id);

-- Ledger entries: audit trail of balance changes
CREATE TABLE IF NOT EXISTS ledger_entries (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    withdrawal_id  UUID        NOT NULL REFERENCES withdrawals(id),
    user_id        UUID        NOT NULL,
    amount         NUMERIC(20,8) NOT NULL,
    type           TEXT        NOT NULL CONSTRAINT ledger_entries_type_valid
                               CHECK (type IN ('debit', 'credit')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ledger_entries_withdrawal_id ON ledger_entries (withdrawal_id);
