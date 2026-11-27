-- +goose Up
CREATE TABLE captcha_settings (
    id INTEGER PRIMARY KEY CHECK (id=1),
    version INTEGER NOT NULL,
    config_cipher TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE captcha_records (
    id TEXT PRIMARY KEY,
    created_at TEXT NOT NULL,
    provider TEXT NOT NULL,
    purpose TEXT NOT NULL,
    config_version INTEGER NOT NULL,
    activity_id TEXT NOT NULL DEFAULT '',
    result TEXT NOT NULL,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    code TEXT NOT NULL,
    request_id TEXT NOT NULL,
    job_id TEXT NOT NULL DEFAULT '',
    accepted INTEGER NOT NULL DEFAULT 0,
    upstream_called INTEGER NOT NULL DEFAULT 0,
    details TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX captcha_records_time ON captcha_records(created_at DESC, id DESC);
CREATE INDEX captcha_records_provider_time ON captcha_records(provider, created_at DESC);
CREATE INDEX captcha_records_activity_time ON captcha_records(activity_id, created_at DESC);
CREATE INDEX captcha_records_request ON captcha_records(request_id);
CREATE INDEX captcha_records_job ON captcha_records(job_id);
CREATE TABLE captcha_consumptions (
    digest TEXT PRIMARY KEY,
    record_id TEXT NOT NULL REFERENCES captcha_records(id),
    created_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE captcha_consumptions;
DROP TABLE captcha_records;
DROP TABLE captcha_settings;
