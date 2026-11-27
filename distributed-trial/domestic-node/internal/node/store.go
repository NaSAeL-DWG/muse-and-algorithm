package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

type record struct {
	Job       Job
	Request   Request
	Encrypted []byte
	Stage     *Manifest
	Claimed   bool
}

type store struct {
	db  *sql.DB
	key []byte
}

func openStore(cfg Config) (*store, error) {
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(cfg.DataDir, "jobs.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db: db, key: cfg.MasterKey}
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
	CREATE TABLE IF NOT EXISTS jobs (
	 id TEXT PRIMARY KEY, content_hash TEXT NOT NULL, phase TEXT NOT NULL, job_json BLOB NOT NULL,
	 request_json BLOB NOT NULL, encrypted_config BLOB NOT NULL, stage_json BLOB,
	 claimed INTEGER NOT NULL DEFAULT 0, has_error INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE IF NOT EXISTS node_meta (id TEXT PRIMARY KEY, value BLOB NOT NULL);
	CREATE TABLE IF NOT EXISTS posters (
	 job_id TEXT PRIMARY KEY, status TEXT NOT NULL, poster_json BLOB NOT NULL,
	 claimed INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE IF NOT EXISTS execution_states (id TEXT PRIMARY KEY, encrypted_state BLOB NOT NULL);
	CREATE TABLE IF NOT EXISTS remote_assets (id TEXT PRIMARY KEY, asset_json BLOB NOT NULL, encrypted_config BLOB NOT NULL);
	CREATE TABLE IF NOT EXISTS remote_reviews (id TEXT PRIMARY KEY, content_hash TEXT NOT NULL, review_json BLOB NOT NULL, encrypted_config BLOB NOT NULL, claimed INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE IF NOT EXISTS poster_contexts (id TEXT PRIMARY KEY, content_hash TEXT NOT NULL, context_json BLOB NOT NULL);`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	// 固定主密钥验证失败时停止启动，避免旧任务因配置丢失被错误恢复。
	var sentinel []byte
	err = db.QueryRow(`SELECT value FROM node_meta WHERE id='key-check'`).Scan(&sentinel)
	if errors.Is(err, sql.ErrNoRows) {
		sentinel, err = encryptSnapshot(cfg.MasterKey, "key-check", Snapshot{GenerationMode: "key-check"})
		if err == nil {
			_, err = db.Exec(`INSERT INTO node_meta(id,value) VALUES('key-check',?)`, sentinel)
		}
	} else if err == nil {
		_, err = decryptSnapshot(cfg.MasterKey, "key-check", sentinel)
	}
	if err != nil {
		_ = db.Close()
		return nil, errors.New("国内节点主密钥与持久化数据不匹配")
	}
	return s, nil
}

func scanRecord(scanner interface{ Scan(...any) error }) (*record, error) {
	var r record
	var jobRaw, requestRaw, stageRaw []byte
	var claimed int
	err := scanner.Scan(&jobRaw, &requestRaw, &r.Encrypted, &stageRaw, &claimed)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(jobRaw, &r.Job); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(requestRaw, &r.Request); err != nil {
		return nil, err
	}
	if len(stageRaw) > 0 {
		r.Stage = &Manifest{}
		if err = json.Unmarshal(stageRaw, r.Stage); err != nil {
			return nil, err
		}
	}
	r.Claimed = claimed != 0
	return &r, nil
}

const selectRecord = `SELECT job_json,request_json,encrypted_config,stage_json,claimed FROM jobs`

func (s *store) get(ctx context.Context, id string) (*record, error) {
	return scanRecord(s.db.QueryRowContext(ctx, selectRecord+` WHERE id=?`, id))
}

func (s *store) create(ctx context.Context, id string, request Request, encrypted []byte) (*Job, error) {
	now := time.Now().UTC()
	job := Job{ID: id, ContentHash: request.ContentHash, Source: request.Source, Phase: "QUEUED", ResultVersion: 1, CreatedAt: now, UpdatedAt: now}
	if request.Formal {
		job.AssetID = id
	}
	jobRaw, _ := json.Marshal(job)
	requestRaw, _ := json.Marshal(request)
	result, err := s.db.ExecContext(ctx, `INSERT INTO jobs(id,content_hash,phase,job_json,request_json,encrypted_config) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, request.ContentHash, job.Phase, jobRaw, requestRaw, encrypted)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		existing, err := s.get(ctx, id)
		if err != nil {
			return nil, err
		}
		if existing.Job.ContentHash != request.ContentHash {
			return nil, fail("CONTENT_CONFLICT", "同一任务编号已绑定其他内容")
		}
		return &existing.Job, nil
	}
	return &job, nil
}

func saveRecord(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, r *record) error {
	r.Job.UpdatedAt = time.Now().UTC()
	r.Job.ResultVersion++
	jobRaw, err := json.Marshal(r.Job)
	if err != nil {
		return err
	}
	var stageRaw []byte
	if r.Stage != nil {
		stageRaw, err = json.Marshal(r.Stage)
		if err != nil {
			return err
		}
	}
	_, err = exec.ExecContext(ctx, `UPDATE jobs SET phase=?,job_json=?,stage_json=?,claimed=?,has_error=? WHERE id=?`, r.Job.Phase, jobRaw, stageRaw, r.Claimed, r.Job.Error != nil, r.Job.ID)
	return err
}

func (s *store) save(r *record) error { return saveRecord(context.Background(), s.db, r) }

func (s *store) claim(ctx context.Context) (*record, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := scanRecord(tx.QueryRowContext(ctx, selectRecord+` WHERE claimed=0 AND has_error=0 AND phase IN ('QUEUED','UPLOADING','STORED','REVIEWING') ORDER BY rowid LIMIT 1`))
	if err != nil {
		return nil, err
	}
	r.Claimed = true
	if r.Job.Phase == "QUEUED" {
		r.Job.Phase = "GENERATING"
	}
	if err = saveRecord(ctx, tx, r); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

func (s *store) recover() error {
	rows, err := s.db.Query(selectRecord + ` WHERE phase IN ('GENERATING','UPLOADING','STORED','REVIEWING')`)
	if err != nil {
		return err
	}
	var records []*record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			_ = rows.Close()
			return err
		}
		records = append(records, r)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, r := range records {
		r.Claimed = false
		if r.Job.Phase == "GENERATING" {
			state, stateErr := s.execution("job:" + r.Job.ID)
			if r.Request.Formal && stateErr == nil && !state.Generation.InFlight {
				r.Job.Phase = "QUEUED"
				r.Job.Error = nil
			} else {
				r.Job.Phase = "UNKNOWN"
				if r.Request.Formal && stateErr == nil {
					r.Job.CanRecover = state.Generation.ResultURL != ""
				}
				r.Job.Error = fail("GENERATION_UNKNOWN", "进程在生成调用边界中断，等待核实供应商结果")
			}
		} else {
			r.Job.Error = nil
		}
		if err := s.save(r); err != nil {
			return err
		}
	}
	if err := s.recoverReviews(); err != nil {
		return err
	}
	return s.recoverPosters()
}

func (s *store) retry(ctx context.Context, id string) (*Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := scanRecord(tx.QueryRowContext(ctx, selectRecord+` WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if r.Job.Phase != "UPLOADING" || r.Stage == nil {
		return nil, fail("UPLOAD_RETRY_UNAVAILABLE", "任务没有可重试的暂存图片")
	}
	if !r.Claimed {
		r.Job.Error = nil
		if err = saveRecord(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &r.Job, nil
}
