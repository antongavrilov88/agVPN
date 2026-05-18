-- Records every webhook event we've successfully processed. The unique
-- (provider, event_id) constraint is the idempotency lock under at-least-once
-- delivery: a duplicate webhook re-runs Record, hits the constraint, and the
-- handler returns ErrAlreadyExists which the service maps to a no-op.

CREATE TABLE IF NOT EXISTS payment_events (
    id           UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    provider     TEXT        NOT NULL CHECK (provider IN ('stripe', 'btcpay')),
    event_id     TEXT        NOT NULL,
    user_id      UUID        REFERENCES users (id),
    plan_id      TEXT        NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (provider, event_id)
);

CREATE INDEX IF NOT EXISTS idx_payment_events_user ON payment_events (user_id);
