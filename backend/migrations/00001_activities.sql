-- +goose Up
CREATE TABLE activities (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) > 0),
    name TEXT NOT NULL CHECK (length(trim(name)) > 0),
    description TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('DRAFT', 'OPEN', 'ENDED')),
    public_visible INTEGER NOT NULL DEFAULT 0 CHECK (public_visible IN (0, 1)),
    created_at TEXT NOT NULL,
    ended_at TEXT,
    CHECK ((status = 'ENDED' AND ended_at IS NOT NULL) OR (status <> 'ENDED' AND ended_at IS NULL))
);

-- 数据库约束保证一个部署实例同时最多开放一场活动。
CREATE UNIQUE INDEX activities_single_open ON activities (status) WHERE status = 'OPEN';

-- +goose Down
DROP TABLE activities;
