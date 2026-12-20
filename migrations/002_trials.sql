-- One-time Askable Pro trials and permanent paid-device history.

CREATE TABLE IF NOT EXISTS trial_grants (
    id              TEXT PRIMARY KEY,
    product_id      TEXT NOT NULL,
    subject         TEXT NOT NULL,
    device_id       TEXT NOT NULL,
    device_name     TEXT NOT NULL DEFAULT '',
    platform        TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL,                 -- 'active' | 'expired' | 'converted'
    started_at      TIMESTAMPTZ NOT NULL,
    expires_at      TIMESTAMPTZ NOT NULL,
    ended_at        TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (product_id, subject),
    UNIQUE (product_id, device_id)
);

CREATE INDEX IF NOT EXISTS idx_trial_grants_active_exp ON trial_grants(status, expires_at) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS paid_device_uses (
    product_id      TEXT NOT NULL,
    device_id       TEXT NOT NULL,
    subject         TEXT NOT NULL,
    first_seen_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (product_id, device_id)
);

INSERT INTO paid_device_uses (product_id, device_id, subject, first_seen_at)
SELECT ds.product_id, ds.device_id, ds.subject, ds.created_at
FROM device_seats ds
JOIN subscriptions s ON s.subject = ds.subject AND s.product_id = ds.product_id
ON CONFLICT (product_id, device_id) DO NOTHING;
