-- Shiguang Billing & Subscription Service Schema (PostgreSQL)

CREATE TABLE IF NOT EXISTS plans (
    id              TEXT PRIMARY KEY,              -- e.g. 'askable:free', 'askable:pro', 'askable:ultra'
    product_id      TEXT NOT NULL,                 -- 'askable'
    tier            TEXT NOT NULL,                 -- 'free' | 'pro' | 'ultra'
    name            TEXT NOT NULL,
    billing_cycle   TEXT NOT NULL,                 -- 'monthly' | 'yearly' | 'lifetime'
    price_cents     BIGINT NOT NULL DEFAULT 0,
    currency        TEXT NOT NULL DEFAULT 'CNY',
    duration_days   INT NOT NULL DEFAULT 31,
    max_devices     INT NOT NULL DEFAULT 1,
    active          BOOLEAN NOT NULL DEFAULT TRUE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS orders (
    id              TEXT PRIMARY KEY,
    subject         TEXT NOT NULL,                 -- Shiguang user sub
    product_id      TEXT NOT NULL,
    plan_id         TEXT NOT NULL REFERENCES plans(id),
    amount_cents    BIGINT NOT NULL,
    currency        TEXT NOT NULL DEFAULT 'CNY',
    provider        TEXT NOT NULL,                 -- 'wechat' | 'alipay' | 'stripe'
    provider_txn_id TEXT,
    status          TEXT NOT NULL DEFAULT 'pending', -- 'pending' | 'paid' | 'closed' | 'refunded'
    expires_at      TIMESTAMPTZ NOT NULL,          -- payment window deadline
    paid_at         TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_orders_subject ON orders(subject, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_orders_pending_exp ON orders(status, expires_at) WHERE status = 'pending';

CREATE TABLE IF NOT EXISTS subscriptions (
    id              TEXT PRIMARY KEY,
    subject         TEXT NOT NULL,
    product_id      TEXT NOT NULL,
    tier            TEXT NOT NULL,                 -- 'free' | 'pro' | 'ultra'
    status          TEXT NOT NULL,                 -- 'active' | 'expired' | 'canceled'
    max_devices     INT NOT NULL DEFAULT 1,
    started_at      TIMESTAMPTZ NOT NULL,
    expires_at      TIMESTAMPTZ NOT NULL,
    last_order_id   TEXT REFERENCES orders(id),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (subject, product_id)
);

CREATE INDEX IF NOT EXISTS idx_subscriptions_active_exp ON subscriptions(status, expires_at) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS device_seats (
    subject         TEXT NOT NULL,
    product_id      TEXT NOT NULL,
    device_id       TEXT NOT NULL,
    device_name     TEXT NOT NULL DEFAULT '',
    platform        TEXT NOT NULL DEFAULT '',
    last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (subject, product_id, device_id)
);

CREATE INDEX IF NOT EXISTS idx_device_seats_last_seen ON device_seats(last_seen_at);

CREATE TABLE IF NOT EXISTS webhook_events (
    provider        TEXT NOT NULL,
    event_id        TEXT NOT NULL,
    order_id        TEXT NOT NULL,
    processed_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (provider, event_id)
);
