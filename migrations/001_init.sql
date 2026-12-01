-- Ledge schema v1. Amounts are BIGINT paise. INR only.

CREATE TABLE accounts (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id      TEXT        NOT NULL DEFAULT 'demo-user',
    name          VARCHAR(100) NOT NULL CHECK (length(trim(name)) > 0),
    currency      CHAR(3)     NOT NULL DEFAULT 'INR' CHECK (currency = 'INR'),
    kind          VARCHAR(10) NOT NULL DEFAULT 'CUSTOMER' CHECK (kind IN ('CUSTOMER', 'SYSTEM')),
    balance_paise BIGINT      NOT NULL DEFAULT 0,
    status        VARCHAR(10) NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'INACTIVE')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT customer_balance_non_negative CHECK (kind = 'SYSTEM' OR balance_paise >= 0)
);
CREATE INDEX accounts_owner_created_idx ON accounts (owner_id, created_at DESC);

-- External Clearing: asset (debit-normal). Funds entering/leaving the platform.
INSERT INTO accounts (id, owner_id, name, kind, balance_paise)
VALUES ('00000000-0000-0000-0000-000000000001', 'system', 'External Clearing', 'SYSTEM', 0);

CREATE TABLE transactions (
    id              UUID PRIMARY KEY,
    reference       VARCHAR(32) NOT NULL UNIQUE,
    type            VARCHAR(12) NOT NULL CHECK (type IN ('DEPOSIT', 'WITHDRAWAL', 'TRANSFER')),
    amount_paise    BIGINT      NOT NULL CHECK (amount_paise > 0),
    status          VARCHAR(12) NOT NULL DEFAULT 'COMPLETED' CHECK (status IN ('COMPLETED')),
    description     TEXT        NOT NULL DEFAULT '',
    from_account_id UUID REFERENCES accounts (id),
    to_account_id   UUID REFERENCES accounts (id),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (from_account_id IS DISTINCT FROM to_account_id)
);
CREATE INDEX transactions_created_idx ON transactions (created_at DESC, id DESC);
CREATE INDEX transactions_from_idx ON transactions (from_account_id, created_at DESC);
CREATE INDEX transactions_to_idx ON transactions (to_account_id, created_at DESC);
CREATE INDEX transactions_type_created_idx ON transactions (type, created_at DESC);

CREATE TABLE ledger_entries (
    id             UUID PRIMARY KEY,
    transaction_id UUID       NOT NULL REFERENCES transactions (id),
    account_id     UUID       NOT NULL REFERENCES accounts (id),
    entry_type     VARCHAR(6) NOT NULL CHECK (entry_type IN ('DEBIT', 'CREDIT')),
    amount_paise   BIGINT     NOT NULL CHECK (amount_paise > 0),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX ledger_entries_account_idx ON ledger_entries (account_id, created_at DESC);
CREATE INDEX ledger_entries_txn_idx ON ledger_entries (transaction_id);

CREATE TABLE idempotency_keys (
    scope           TEXT         NOT NULL,
    key             VARCHAR(255) NOT NULL,
    request_hash    CHAR(64)     NOT NULL,
    response_status INTEGER,
    response_body   JSONB,
    transaction_id  UUID REFERENCES transactions (id),
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, key)
);

-- Ledger and transactions are append-only.
CREATE FUNCTION reject_mutation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END $$;
CREATE TRIGGER ledger_entries_append_only BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION reject_mutation();
CREATE TRIGGER transactions_append_only BEFORE UPDATE OR DELETE ON transactions
    FOR EACH ROW EXECUTE FUNCTION reject_mutation();

-- Every transaction must balance at commit time.
CREATE FUNCTION assert_transaction_balanced() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE d BIGINT; c BIGINT;
BEGIN
    SELECT COALESCE(SUM(amount_paise) FILTER (WHERE entry_type = 'DEBIT'), 0),
           COALESCE(SUM(amount_paise) FILTER (WHERE entry_type = 'CREDIT'), 0)
      INTO d, c
      FROM ledger_entries WHERE transaction_id = NEW.transaction_id;
    IF d <> c THEN
        RAISE EXCEPTION 'transaction % unbalanced: debits % credits %', NEW.transaction_id, d, c;
    END IF;
    RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER ledger_entries_balanced AFTER INSERT ON ledger_entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION assert_transaction_balanced();
