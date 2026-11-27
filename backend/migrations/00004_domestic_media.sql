-- +goose Up
ALTER TABLE jobs ADD COLUMN remote_job_id TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN remote_pool_id TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN remote_can_recover INTEGER NOT NULL DEFAULT 0;
ALTER TABLE activities ADD COLUMN qr_asset_id TEXT NOT NULL DEFAULT '';
CREATE TABLE remote_media (
    id TEXT PRIMARY KEY NOT NULL,
    kind TEXT NOT NULL,
    asset_json TEXT NOT NULL,
    review_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL
);
CREATE TABLE media_migrations (
    local_asset_id TEXT PRIMARY KEY NOT NULL,
    remote_asset_id TEXT NOT NULL,
    state TEXT NOT NULL,
    asset_json TEXT NOT NULL,
    local_asset_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE media_migrations;
DROP TABLE remote_media;
ALTER TABLE activities DROP COLUMN qr_asset_id;
ALTER TABLE jobs DROP COLUMN remote_job_id;
ALTER TABLE jobs DROP COLUMN remote_pool_id;
ALTER TABLE jobs DROP COLUMN remote_can_recover;
