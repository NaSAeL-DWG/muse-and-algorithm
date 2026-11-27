package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type posterRecord struct {
	Poster  Poster
	Claimed bool
}

func scanPoster(scanner interface{ Scan(...any) error }) (*posterRecord, error) {
	var raw []byte
	var claimed bool
	if err := scanner.Scan(&raw, &claimed); err != nil {
		return nil, err
	}
	r := &posterRecord{Claimed: claimed}
	if err := json.Unmarshal(raw, &r.Poster); err != nil {
		return nil, err
	}
	return r, nil
}

const selectPoster = `SELECT poster_json,claimed FROM posters`

func (s *store) getPoster(ctx context.Context, id string) (*posterRecord, error) {
	r, err := scanPoster(s.db.QueryRowContext(ctx, selectPoster+` WHERE job_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fail("POSTER_NOT_FOUND", "海报尚未创建")
	}
	return r, err
}

func posterEligible(job Job) bool {
	return job.Phase == "COMPLETED" && job.Manifest != nil && job.Review != nil && (job.Review.Verdict == "PASS" || job.Review.Verdict == "SKIPPED")
}

// enqueuePoster 在同一事务中复用或重排海报，任务编号唯一约束保证并发受理幂等。
func (s *store) enqueuePoster(ctx context.Context, id string, fontReady bool) (*Poster, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := scanRecord(tx.QueryRowContext(ctx, selectRecord+` WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if !posterEligible(job.Job) {
		return nil, fail("POSTER_UNAVAILABLE", "作品完成且审核通过后可创建海报")
	}
	r, err := scanPoster(tx.QueryRowContext(ctx, selectPoster+` WHERE job_id=?`, id))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if r != nil && r.Poster.Status != "ERROR" {
		return &r.Poster, nil
	}
	if r == nil {
		r = &posterRecord{Poster: Poster{JobID: id, Status: "QUEUED"}}
	} else {
		r.Poster.Status = "QUEUED"
		r.Poster.Error = nil
		// 上传失败时保留已暂存的海报，重试复用相同字节与对象标识。
		if r.Poster.Object != nil {
			r.Poster.Status = "UPLOADING"
		}
	}
	if r.Poster.Status == "QUEUED" && !fontReady {
		return nil, fail("POSTER_FONT_UNAVAILABLE", "海报中文字体未配置或无法读取，请配置TRIAL_POSTER_FONT后重试")
	}
	r.Claimed = false
	raw, err := json.Marshal(r.Poster)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO posters(job_id,status,poster_json,claimed) VALUES(?,?,?,0)
	 ON CONFLICT(job_id) DO UPDATE SET status=excluded.status,poster_json=excluded.poster_json,claimed=0`, id, r.Poster.Status, raw)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &r.Poster, nil
}

func savePoster(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, r *posterRecord) error {
	raw, err := json.Marshal(r.Poster)
	if err != nil {
		return err
	}
	_, err = exec.ExecContext(ctx, `UPDATE posters SET status=?,poster_json=?,claimed=? WHERE job_id=?`, r.Poster.Status, raw, r.Claimed, r.Poster.JobID)
	return err
}

func (s *store) savePoster(r *posterRecord) error {
	return savePoster(context.Background(), s.db, r)
}

func (s *store) claimPoster(ctx context.Context) (*posterRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := scanPoster(tx.QueryRowContext(ctx, selectPoster+` WHERE claimed=0 AND status IN ('QUEUED','UPLOADING') ORDER BY rowid LIMIT 1`))
	if err != nil {
		return nil, err
	}
	r.Claimed = true
	if r.Poster.Status == "QUEUED" {
		r.Poster.Status = "RENDERING"
	}
	if err = savePoster(ctx, tx, r); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

// recoverPosters 将可安全重做的本地渲染重新排队，上传阶段沿用持久化对象。
func (s *store) recoverPosters() error {
	rows, err := s.db.Query(selectPoster + ` WHERE status IN ('QUEUED','RENDERING','UPLOADING')`)
	if err != nil {
		return err
	}
	var records []*posterRecord
	for rows.Next() {
		r, err := scanPoster(rows)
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
		r.Poster.Error = nil
		if r.Poster.Status == "RENDERING" {
			r.Poster.Status = "QUEUED"
			r.Poster.Object = nil
		}
		if err = s.savePoster(r); err != nil {
			return err
		}
	}
	return nil
}
