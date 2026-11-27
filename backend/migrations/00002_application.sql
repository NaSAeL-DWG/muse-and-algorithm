-- +goose Up
ALTER TABLE activities ADD COLUMN qr_url TEXT NOT NULL DEFAULT '';
ALTER TABLE activities ADD COLUMN state_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE activities ADD COLUMN archived_at TEXT;

CREATE TABLE styles (
    id TEXT PRIMARY KEY NOT NULL,
    activity_id TEXT NOT NULL REFERENCES activities(id),
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    prompt_template TEXT NOT NULL,
    aspect_ratio TEXT NOT NULL DEFAULT '1:1',
    enabled INTEGER NOT NULL DEFAULT 1,
    state_version INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE sessions (
    token_hash TEXT PRIMARY KEY NOT NULL,
    csrf_token TEXT NOT NULL,
    role TEXT NOT NULL CHECK(role IN ('PARTICIPANT','ADMIN')),
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE TABLE config_versions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL CHECK(kind IN ('GENERATION','MODERATION','KEYWORDS')),
    state TEXT NOT NULL DEFAULT 'DRAFT',
    document TEXT NOT NULL,
    tested TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL
);
CREATE TABLE app_state (
    id INTEGER PRIMARY KEY CHECK(id=1),
    generation_version INTEGER NOT NULL REFERENCES config_versions(id),
    moderation_version INTEGER NOT NULL REFERENCES config_versions(id),
    keyword_version INTEGER NOT NULL REFERENCES config_versions(id),
    emergency_restore TEXT,
    state_version INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE jobs (
    id TEXT PRIMARY KEY NOT NULL,
    activity_id TEXT NOT NULL REFERENCES activities(id),
    session_hash TEXT NOT NULL REFERENCES sessions(token_hash),
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    nickname TEXT NOT NULL,
    prompt TEXT NOT NULL,
    style_id TEXT NOT NULL,
    final_prompt TEXT NOT NULL,
    status TEXT NOT NULL,
    stage TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    moderation_snapshot TEXT NOT NULL,
    generation_snapshot TEXT NOT NULL,
    keywords_snapshot TEXT NOT NULL,
    review_snapshot TEXT,
    review_keywords TEXT,
    review_actor TEXT,
    current_review_id TEXT,
    active INTEGER NOT NULL DEFAULT 1,
    state_version INTEGER NOT NULL DEFAULT 1,
    lease_token TEXT,
    lease_until TEXT,
    upstream_request_id TEXT NOT NULL DEFAULT '',
    upstream_task_id TEXT NOT NULL DEFAULT '',
    upstream_result_url TEXT NOT NULL DEFAULT '',
    generation_attempt_count INTEGER NOT NULL DEFAULT 0,
    generation_deadline TEXT,
    generation_next_attempt TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(session_hash,idempotency_key)
);
CREATE UNIQUE INDEX jobs_one_active_session ON jobs(session_hash) WHERE active=1;
CREATE INDEX jobs_queue ON jobs(active,stage,created_at);
CREATE TABLE artworks (
    id TEXT PRIMARY KEY NOT NULL,
    job_id TEXT NOT NULL UNIQUE REFERENCES jobs(id),
    activity_id TEXT NOT NULL REFERENCES activities(id),
    title TEXT NOT NULL,
    nickname TEXT NOT NULL,
    prompt TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('PENDING','APPROVED','DENIED','ERROR','WITHDRAWN')),
    source TEXT NOT NULL CHECK(source IN ('AI','FALLBACK')),
    asset_json TEXT NOT NULL,
    content_version INTEGER NOT NULL DEFAULT 1,
    state_version INTEGER NOT NULL DEFAULT 1,
    current_run_id TEXT,
    published_at TEXT,
    withdrawn_at TEXT,
    display_mode TEXT NOT NULL DEFAULT 'QUEUED',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX artworks_gallery ON artworks(activity_id,status,created_at);
CREATE TABLE moderation_runs (
    id TEXT PRIMARY KEY NOT NULL,
    job_id TEXT NOT NULL REFERENCES jobs(id),
    artwork_id TEXT,
    check_kind TEXT NOT NULL,
    execution_status TEXT NOT NULL,
    verdict TEXT,
    reason TEXT NOT NULL DEFAULT '',
    matches_json TEXT NOT NULL DEFAULT '[]',
    config_snapshot TEXT NOT NULL,
    trigger_kind TEXT NOT NULL DEFAULT 'AUTOMATIC',
    trigger_by TEXT NOT NULL DEFAULT 'SYSTEM',
    review_id TEXT,
    target_version INTEGER NOT NULL,
    content_version INTEGER NOT NULL DEFAULT 1,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    deadline TEXT NOT NULL,
    next_attempt_at TEXT,
    completed_at TEXT
);
CREATE INDEX moderation_runs_job ON moderation_runs(job_id,started_at);
CREATE TABLE moderation_attempts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT NOT NULL REFERENCES moderation_runs(id),
    attempt_number INTEGER NOT NULL,
    provider_request_id TEXT NOT NULL DEFAULT '',
    verdict TEXT,
    error_code TEXT,
    latency_ms INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(run_id,attempt_number)
);
CREATE TABLE review_requests (
    id TEXT PRIMARY KEY NOT NULL,
    job_id TEXT NOT NULL REFERENCES jobs(id),
    artwork_id TEXT,
    stage TEXT NOT NULL,
    target_version INTEGER NOT NULL,
    actor TEXT NOT NULL,
    execution_status TEXT NOT NULL DEFAULT 'RUNNING',
    verdict TEXT,
    reason TEXT NOT NULL DEFAULT '',
    completed_at TEXT,
    created_at TEXT NOT NULL
);
CREATE TABLE publication_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    activity_id TEXT NOT NULL REFERENCES activities(id),
    artwork_id TEXT NOT NULL,
    state_version INTEGER NOT NULL,
    type TEXT NOT NULL,
    payload TEXT NOT NULL,
    occurred_at TEXT NOT NULL
);
CREATE INDEX publication_events_activity ON publication_events(activity_id,id);
CREATE TABLE admin_actions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    target_id TEXT NOT NULL,
    target_version INTEGER NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE TABLE operation_keys (
    scope TEXT NOT NULL,
    key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    result_id TEXT NOT NULL,
    PRIMARY KEY(scope,key)
);
CREATE TABLE archive_records (
    id TEXT PRIMARY KEY NOT NULL,
    activity_id TEXT NOT NULL REFERENCES activities(id),
    path TEXT NOT NULL,
    manifest TEXT NOT NULL,
    created_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE archive_records;
DROP TABLE operation_keys;
DROP TABLE admin_actions;
DROP TABLE publication_events;
DROP TABLE review_requests;
DROP TABLE moderation_attempts;
DROP TABLE moderation_runs;
DROP TABLE artworks;
DROP TABLE jobs;
DROP TABLE app_state;
DROP TABLE config_versions;
DROP TABLE sessions;
DROP TABLE styles;
ALTER TABLE activities DROP COLUMN archived_at;
ALTER TABLE activities DROP COLUMN state_version;
ALTER TABLE activities DROP COLUMN qr_url;
