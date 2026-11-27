-- +goose Up
ALTER TABLE activities ADD COLUMN api_image_quota INTEGER CHECK(api_image_quota IS NULL OR api_image_quota >= 0);
ALTER TABLE activities ADD COLUMN api_image_remaining INTEGER CHECK(api_image_remaining IS NULL OR api_image_remaining >= 0);
ALTER TABLE activities ADD COLUMN quota_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE jobs ADD COLUMN quota_fallback TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN quota_notice TEXT NOT NULL DEFAULT '';

CREATE TABLE generation_quota_jobs (
    job_id TEXT PRIMARY KEY REFERENCES jobs(id),
    activity_id TEXT NOT NULL REFERENCES activities(id),
    state TEXT NOT NULL CHECK(state IN ('RESERVED','CONSUMED','RELEASED'))
);
CREATE INDEX generation_quota_reserved ON generation_quota_jobs(activity_id,state);

-- 已受理的历史 API 任务纳入预占；活动默认无限制，已完成任务只记录消费去重标记。
INSERT INTO generation_quota_jobs(job_id,activity_id,state)
SELECT j.id,j.activity_id,CASE WHEN a.id IS NOT NULL THEN 'CONSUMED' ELSE 'RESERVED' END
FROM jobs j LEFT JOIN artworks a ON a.job_id=j.id
WHERE COALESCE(json_extract(j.generation_snapshot,'$.source'),'AI') <> 'FALLBACK'
AND ((a.id IS NOT NULL AND a.source='AI') OR (a.id IS NULL AND j.active=1));

-- +goose Down
DROP TABLE generation_quota_jobs;
ALTER TABLE jobs DROP COLUMN quota_notice;
ALTER TABLE jobs DROP COLUMN quota_fallback;
ALTER TABLE activities DROP COLUMN quota_version;
ALTER TABLE activities DROP COLUMN api_image_remaining;
ALTER TABLE activities DROP COLUMN api_image_quota;
