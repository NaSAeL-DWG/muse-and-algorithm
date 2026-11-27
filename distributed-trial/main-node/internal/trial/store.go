package trial

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

const jobColumns = `payload, final_prompt, content_hash, remote_version, remote_digest, quota_state,
 precheck_snapshot, precheck_state, precheck_attempts, precheck_deadline, poll_failures`

type scanner interface{ Scan(...any) error }

func openStore(directory string) (*Store, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(directory, "main.sqlite"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON;
 CREATE TABLE IF NOT EXISTS activity (
 id INTEGER PRIMARY KEY CHECK(id=1), quota_limit INTEGER, remaining INTEGER,
 reserved INTEGER NOT NULL DEFAULT 0 CHECK(reserved>=0), version INTEGER NOT NULL DEFAULT 1,
 visible INTEGER NOT NULL DEFAULT 1);
 INSERT OR IGNORE INTO activity(id) VALUES(1);
 CREATE TABLE IF NOT EXISTS jobs (
 id TEXT PRIMARY KEY, idempotency_key TEXT NOT NULL UNIQUE, request_hash TEXT NOT NULL,
 payload TEXT NOT NULL, final_prompt TEXT NOT NULL, content_hash TEXT NOT NULL,
 status TEXT NOT NULL, created_at TEXT NOT NULL, next_poll TEXT NOT NULL,
 remote_version INTEGER NOT NULL DEFAULT 0, remote_digest TEXT NOT NULL DEFAULT '', quota_state TEXT NOT NULL,
 precheck_snapshot BLOB NOT NULL, precheck_state TEXT NOT NULL,
 precheck_attempts INTEGER NOT NULL DEFAULT 0, precheck_deadline TEXT NOT NULL DEFAULT '',
 poll_failures INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS jobs_poll ON jobs(status,next_poll);`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	var digestColumn int
	err = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('jobs') WHERE name='remote_digest'`).Scan(&digestColumn)
	if err == nil && digestColumn == 0 {
		_, err = db.Exec(`ALTER TABLE jobs ADD COLUMN remote_digest TEXT NOT NULL DEFAULT ''`)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func scanJob(row scanner) (storedJob, error) {
	var job storedJob
	var payload string
	err := row.Scan(&payload, &job.FinalPrompt, &job.ContentHash, &job.RemoteVersion, &job.RemoteDigest, &job.QuotaState,
		&job.PrecheckSnapshot, &job.PrecheckState, &job.PrecheckAttempts, &job.PrecheckDeadline, &job.PollFailures)
	if errors.Is(err, sql.ErrNoRows) {
		return job, errNotFound
	}
	if err != nil {
		return job, err
	}
	err = json.Unmarshal([]byte(payload), &job.Job)
	return job, err
}

func readQuota(ctx context.Context, tx *sql.Tx) (Quota, bool, error) {
	var limit, remaining sql.NullInt64
	var quota Quota
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT quota_limit,remaining,reserved,version,visible FROM activity WHERE id=1`).Scan(&limit, &remaining, &quota.Reserved, &quota.Version, &visible)
	if err != nil {
		return quota, false, err
	}
	if limit.Valid {
		quota.Limit = &limit.Int64
		quota.Remaining = &remaining.Int64
		available := remaining.Int64 - quota.Reserved
		quota.Available = &available
		if remaining.Int64 == 0 {
			quota.Notice = NoticeExhausted
		} else if available == 0 {
			quota.Notice = NoticeReserved
		}
	}
	return quota, visible, nil
}

// create 在同一事务中处理幂等键、来源固定和配额预占。
func (s *Store) create(ctx context.Context, request CreateRequest, idempotencyKey string, snapshot []byte, precheckEnabled bool) (Job, error) {
	if !keyPattern.MatchString(idempotencyKey) || strings.TrimSpace(request.Prompt) == "" || utf8.RuneCountInString(request.Prompt) > 800 || !utf8.ValidString(request.Prompt) || !utf8.ValidString(request.StylePrompt) {
		return Job{}, errInvalid
	}
	if request.Source == "" {
		request.Source = "AI"
	}
	if request.Source != "AI" && request.Source != "FALLBACK" {
		return Job{}, errInvalid
	}
	finalPrompt := request.Prompt
	if request.StylePrompt != "" {
		finalPrompt += "\n画风：" + request.StylePrompt
	}
	if utf8.RuneCountInString(finalPrompt) > 800 {
		return Job{}, errInvalid
	}
	digest := sha256.Sum256([]byte(encode(request)))
	requestHash := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	var existingHash string
	err = tx.QueryRowContext(ctx, `SELECT request_hash FROM jobs WHERE idempotency_key=?`, idempotencyKey).Scan(&existingHash)
	if err == nil {
		if requestHash != existingHash {
			return Job{}, &APIError{"IDEMPOTENCY_CONFLICT", "同一幂等键已用于其他提交内容"}
		}
		job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE idempotency_key=?`, idempotencyKey))
		return job.Job, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Job{}, err
	}
	quota, _, err := readQuota(ctx, tx)
	if err != nil {
		return Job{}, err
	}
	var randomID [16]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return Job{}, err
	}
	stamp := nowString()
	job := storedJob{Job: Job{ID: hex.EncodeToString(randomID[:]), Prompt: request.Prompt, Source: request.Source, Status: "QUEUED", Phase: "QUEUED", CreatedAt: stamp, UpdatedAt: stamp}, FinalPrompt: finalPrompt, QuotaState: "NONE", PrecheckSnapshot: snapshot, PrecheckState: "SKIPPED"}
	if precheckEnabled {
		job.PrecheckState = "PENDING"
	}
	if job.Source == "AI" && quota.Available != nil && *quota.Available <= 0 {
		job.Source = "FALLBACK"
		job.Notice = quota.Notice
	} else if job.Source == "FALLBACK" {
		job.Notice = NoticeFallback
	}
	if job.Source == "AI" {
		job.QuotaState = "RESERVED"
		if _, err := tx.ExecContext(ctx, `UPDATE activity SET reserved=reserved+1 WHERE id=1`); err != nil {
			return Job{}, err
		}
	}
	job.ContentHash = contentHash("trial", job.Source, job.Prompt, job.FinalPrompt)
	_, err = tx.ExecContext(ctx, `INSERT INTO jobs(id,idempotency_key,request_hash,payload,final_prompt,content_hash,status,created_at,next_poll,quota_state,precheck_snapshot,precheck_state)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, job.ID, idempotencyKey, requestHash, encode(job.Job), job.FinalPrompt, job.ContentHash, job.Status, stamp, stamp, job.QuotaState, job.PrecheckSnapshot, job.PrecheckState)
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return job.Job, nil
}

func (s *Store) get(ctx context.Context, id string) (storedJob, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
}

func (s *Store) snapshot(ctx context.Context, public bool) (Quota, bool, []Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Quota{}, false, nil, err
	}
	defer tx.Rollback()
	quota, visible, err := readQuota(ctx, tx)
	if err != nil {
		return quota, visible, nil, err
	}
	items := make([]Job, 0)
	if public && !visible {
		return quota, visible, items, nil
	}
	query := `SELECT payload FROM jobs`
	if public {
		query += ` WHERE status='PUBLISHED'`
	}
	query += ` ORDER BY created_at DESC`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return quota, visible, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return quota, visible, nil, err
		}
		var job Job
		if err := json.Unmarshal([]byte(payload), &job); err != nil {
			return quota, visible, nil, err
		}
		if public {
			job.Manifest, job.Review, job.Error = nil, nil, nil
			job.WithdrawalReason = ""
		}
		items = append(items, job)
	}
	return quota, visible, items, rows.Err()
}

func (s *Store) setQuota(ctx context.Context, limit *int64, expectedVersion int64, reset bool) (Quota, error) {
	if limit != nil && (*limit < 0 || *limit > 1_000_000_000) {
		return Quota{}, errInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Quota{}, err
	}
	defer tx.Rollback()
	quota, _, err := readQuota(ctx, tx)
	if err != nil {
		return quota, err
	}
	if quota.Version != expectedVersion {
		return quota, errConflict
	}
	if reset {
		limit = quota.Limit
	}
	if limit != nil && *limit < quota.Reserved {
		return quota, &APIError{"QUOTA_RESERVED", "新额度需覆盖当前处理中任务预占"}
	}
	if reset || !reflect.DeepEqual(limit, quota.Limit) {
		_, err = tx.ExecContext(ctx, `UPDATE activity SET quota_limit=?,remaining=?,version=version+1 WHERE id=1`, limit, limit)
		if err != nil {
			return quota, err
		}
	}
	quota, _, err = readQuota(ctx, tx)
	if err != nil {
		return quota, err
	}
	return quota, tx.Commit()
}

func saveJob(ctx context.Context, tx *sql.Tx, job storedJob, nextPoll string) error {
	_, err := tx.ExecContext(ctx, `UPDATE jobs SET payload=?,status=?,remote_version=?,remote_digest=?,quota_state=?,precheck_state=?,precheck_attempts=?,precheck_deadline=?,poll_failures=?,next_poll=? WHERE id=?`,
		encode(job.Job), job.Status, job.RemoteVersion, job.RemoteDigest, job.QuotaState, job.PrecheckState, job.PrecheckAttempts, job.PrecheckDeadline, job.PollFailures, nextPoll, job.ID)
	return err
}

func finishQuota(ctx context.Context, tx *sql.Tx, job *storedJob, consume bool) error {
	if job.QuotaState != "RESERVED" {
		return nil
	}
	query := `UPDATE activity SET reserved=reserved-1 WHERE id=1`
	job.QuotaState = "RELEASED"
	if consume {
		query = `UPDATE activity SET reserved=reserved-1,remaining=CASE WHEN remaining IS NULL THEN NULL ELSE remaining-1 END WHERE id=1`
		job.QuotaState = "CONSUMED"
	}
	_, err := tx.ExecContext(ctx, query)
	return err
}

func manifestEqual(a, b *Manifest) bool {
	if a == nil || b == nil {
		return a == b
	}
	left, right := *a, *b
	left.Objects = append([]Object(nil), a.Objects...)
	right.Objects = append([]Object(nil), b.Objects...)
	sort.Slice(left.Objects, func(i, j int) bool { return left.Objects[i].Variant < left.Objects[j].Variant })
	sort.Slice(right.Objects, func(i, j int) bool { return right.Objects[i].Variant < right.Objects[j].Variant })
	return reflect.DeepEqual(left, right)
}

// applyRemote 将对象清单接纳、配额消费和自动发布合并为一次持久化事务。
func (s *Store) applyRemote(ctx context.Context, id string, remote RemoteJob) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if err != nil {
		return err
	}
	if job.Status != "QUEUED" && job.Status != "PROCESSING" && job.Status != "UNKNOWN" {
		return nil
	}
	if remote.ResultVersion < job.RemoteVersion {
		return nil
	}
	digestBytes := sha256.Sum256([]byte(encode(remote)))
	remoteDigest := hex.EncodeToString(digestBytes[:])
	if !validRemote(remote, job) || (job.Manifest != nil && remote.Manifest != nil && !manifestEqual(job.Manifest, remote.Manifest)) || (remote.ResultVersion == job.RemoteVersion && job.RemoteDigest != "" && remoteDigest != job.RemoteDigest) {
		return &APIError{"INVALID_WORKER_RESULT", "国内节点返回的对象元数据未通过校验，任务保留等待核实"}
	}
	job.RemoteDigest = remoteDigest
	job.Phase, job.RemoteVersion, job.PollFailures = remote.Phase, remote.ResultVersion, 0
	job.Status, job.Error = "PROCESSING", nil
	job.UpdatedAt = nowString()
	if remote.Manifest != nil {
		job.Manifest = remote.Manifest
		if err := finishQuota(ctx, tx, &job, true); err != nil {
			return err
		}
	}
	if remote.Review != nil {
		job.Review = remote.Review
	}
	if remote.Error != nil {
		job.Error = safeWorkerError(remote.Error)
	}
	switch remote.Phase {
	case "QUEUED":
		job.Status = "QUEUED"
	case "UNKNOWN":
		job.Status = "UNKNOWN"
		job.Error = &APIError{"GENERATION_UNKNOWN", "生成结果未知，任务和配额预占已保留"}
	case "FAILED":
		job.Status = "ERROR"
		if job.Error == nil {
			job.Error = &APIError{"GENERATION_FAILED", "国内节点确认任务执行失败"}
		}
		if job.Manifest == nil {
			if err := finishQuota(ctx, tx, &job, false); err != nil {
				return err
			}
		}
	case "COMPLETED":
		switch job.Review.Verdict {
		case "PASS", "SKIPPED":
			job.Status = "PUBLISHED"
		case "DENIED":
			job.Status = "DENIED"
		case "ERROR":
			job.Status = "ERROR"
			if job.Error == nil {
				job.Error = &APIError{"POSTCHECK_ERROR", "图片后审执行失败，作品保持私有"}
			}
		}
	}
	if err := saveJob(ctx, tx, job, time.Now().UTC().Add(2*time.Second).Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) pending(ctx context.Context) ([]storedJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE status IN ('QUEUED','PROCESSING','UNKNOWN') AND next_poll<=? ORDER BY next_poll LIMIT 100`, nowString())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []storedJob
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Store) pollFailed(ctx context.Context, id string, invalid bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if err != nil {
		return err
	}
	if job.Status != "QUEUED" && job.Status != "PROCESSING" && job.Status != "UNKNOWN" {
		return nil
	}
	job.PollFailures++
	delay := time.Duration(1<<min(job.PollFailures, 5)) * time.Second
	job.Error = &APIError{"WORKER_UNREACHABLE", "国内节点暂不可达，任务已保留并自动重试查询"}
	if invalid {
		job.Status, job.Phase = "UNKNOWN", "UNKNOWN"
		job.Error = &APIError{"INVALID_WORKER_RESULT", "国内节点返回的元数据未通过校验，任务保留等待核实"}
	}
	job.UpdatedAt = nowString()
	if err := saveJob(ctx, tx, job, time.Now().UTC().Add(delay).Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) publicAllowed(ctx context.Context, id string) bool {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs JOIN activity ON activity.id=1 WHERE jobs.id=? AND jobs.status='PUBLISHED' AND activity.visible=1`, id).Scan(&count)
	return err == nil && count == 1
}

// moderatePublication 只允许巡视已发布或已撤展的作品，恢复复用原有审核结果。
func (s *Store) moderatePublication(ctx context.Context, id, reason string, restore bool) (Job, error) {
	if !restore && (strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > 300) {
		return Job{}, errInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if err != nil {
		return Job{}, err
	}
	if restore {
		if job.Status != "WITHDRAWN" || job.Manifest == nil || job.Review == nil || (job.Review.Verdict != "PASS" && job.Review.Verdict != "SKIPPED") {
			return Job{}, errConflict
		}
		job.Status, job.WithdrawalReason = "PUBLISHED", ""
	} else {
		if job.Status != "PUBLISHED" {
			return Job{}, errConflict
		}
		job.Status, job.WithdrawalReason = "WITHDRAWN", reason
	}
	job.UpdatedAt = nowString()
	if err := saveJob(ctx, tx, job, nowString()); err != nil {
		return Job{}, err
	}
	return job.Job, tx.Commit()
}

func (s *Store) setVisibility(ctx context.Context, visible bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE activity SET visible=? WHERE id=1`, visible)
	return err
}
