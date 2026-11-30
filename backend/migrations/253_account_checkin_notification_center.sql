-- Account check-in plans are opt-in; preserve historical results when a plan is deleted.
CREATE TABLE IF NOT EXISTS account_checkin_tasks (
    account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    schedule_time VARCHAR(5) NOT NULL DEFAULT '08:00',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS account_checkin_results (
    account_id BIGINT NOT NULL,
    provider TEXT NOT NULL,
    checkin_day DATE NOT NULL,
    account_name TEXT NOT NULL,
    status TEXT NOT NULL,
    credit DOUBLE PRECISION NOT NULL DEFAULT 0,
    detail TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 1,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (account_id, provider, checkin_day)
);
CREATE INDEX IF NOT EXISTS idx_account_checkin_results_updated ON account_checkin_results(updated_at DESC);
CREATE TABLE IF NOT EXISTS notification_center_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    telegram_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    telegram_token_ciphertext TEXT NOT NULL DEFAULT '',
    telegram_chat_id TEXT NOT NULL DEFAULT '',
    checkin_success BOOLEAN NOT NULL DEFAULT TRUE,
    checkin_failure BOOLEAN NOT NULL DEFAULT TRUE,
    revision BIGINT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO notification_center_settings (id) VALUES (1) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS notification_center_deliveries (
    id BIGSERIAL PRIMARY KEY,
    event_key TEXT UNIQUE,
    settings_revision BIGINT NOT NULL,
    event_type TEXT NOT NULL,
    channel TEXT NOT NULL,
    title TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_notification_center_deliveries_pending ON notification_center_deliveries(id) WHERE status = 'pending';
