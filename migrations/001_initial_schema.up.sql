-- Initial schema for the VPN service.
-- All statements are idempotent so the migration is safe to re-run.

CREATE EXTENSION IF NOT EXISTS "uuid-ossp";

-- users -----------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS users (
    id          UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    telegram_id BIGINT      UNIQUE NOT NULL,
    username    TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_users_telegram_id ON users (telegram_id);

-- subscriptions ---------------------------------------------------------------
CREATE TABLE IF NOT EXISTS subscriptions (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    user_id          UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    status           TEXT        NOT NULL CHECK (status IN ('active', 'expired', 'cancelled')),
    plan_id          TEXT        NOT NULL,
    starts_at        TIMESTAMPTZ NOT NULL,
    ends_at          TIMESTAMPTZ NOT NULL,
    payment_provider TEXT        NOT NULL CHECK (payment_provider IN ('stripe', 'btcpay', 'promo')),
    payment_ref      TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_subscriptions_user_id ON subscriptions (user_id);
CREATE INDEX IF NOT EXISTS idx_subscriptions_status  ON subscriptions (status);

-- promo_codes -----------------------------------------------------------------
CREATE TABLE IF NOT EXISTS promo_codes (
    id                 UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    code               TEXT        UNIQUE NOT NULL,
    created_by_user_id UUID        REFERENCES users (id) ON DELETE SET NULL,
    discount_type      TEXT        NOT NULL CHECK (discount_type IN ('trial_days', 'credit_days')),
    discount_value     INTEGER     NOT NULL,
    max_uses           INTEGER,
    uses_count         INTEGER     NOT NULL DEFAULT 0,
    expires_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_promo_codes_code ON promo_codes (code);

-- referrals -------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS referrals (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    referrer_user_id UUID        NOT NULL REFERENCES users (id)       ON DELETE CASCADE,
    referee_user_id  UUID        NOT NULL REFERENCES users (id)       ON DELETE CASCADE,
    promo_code_id    UUID        NOT NULL REFERENCES promo_codes (id) ON DELETE CASCADE,
    converted_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_referrals_referrer_user_id ON referrals (referrer_user_id);
CREATE INDEX IF NOT EXISTS idx_referrals_referee_user_id  ON referrals (referee_user_id);

-- referral_rewards ------------------------------------------------------------
CREATE TABLE IF NOT EXISTS referral_rewards (
    id                  UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    user_id             UUID        NOT NULL REFERENCES users (id)     ON DELETE CASCADE,
    trigger_type        TEXT        NOT NULL CHECK (trigger_type IN ('milestone', 'recurring')),
    days_granted        INTEGER     NOT NULL,
    source_referral_id  UUID        REFERENCES referrals (id) ON DELETE SET NULL,
    granted_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_referral_rewards_user_id ON referral_rewards (user_id);

-- vpn_nodes -------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS vpn_nodes (
    id                   UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    name                 TEXT        NOT NULL,
    region               TEXT        NOT NULL,
    marzban_url          TEXT        NOT NULL,
    is_active            BOOLEAN     NOT NULL DEFAULT TRUE,
    last_health_check_at TIMESTAMPTZ,
    health_status        TEXT        NOT NULL DEFAULT 'healthy' CHECK (health_status IN ('healthy', 'degraded', 'down')),
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- vpn_accounts ----------------------------------------------------------------
CREATE TABLE IF NOT EXISTS vpn_accounts (
    id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    user_id          UUID        NOT NULL REFERENCES users (id)     ON DELETE CASCADE,
    node_id          UUID        NOT NULL REFERENCES vpn_nodes (id) ON DELETE CASCADE,
    marzban_username TEXT        NOT NULL,
    subscription_url TEXT        NOT NULL,
    is_active        BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_vpn_accounts_user_id ON vpn_accounts (user_id);
