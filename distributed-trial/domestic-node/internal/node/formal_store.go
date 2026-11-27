package node

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

func semanticHash(value any) string {
	raw, _ := json.Marshal(value)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (s *store) execution(id string) (*executionState, error) {
	var encrypted []byte
	err := s.db.QueryRow(`SELECT encrypted_state FROM execution_states WHERE id=?`, id).Scan(&encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return &executionState{}, nil
	}
	if err != nil {
		return nil, err
	}
	var state executionState
	if err = decryptValue(s.key, id, encrypted, &state); err != nil {
		return nil, fail("CONFIG_UNAVAILABLE", "任务执行预算读取失败")
	}
	return &state, nil
}

func (s *store) saveExecution(id string, state *executionState) error {
	encrypted, err := encryptValue(s.key, id, state)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO execution_states(id,encrypted_state) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET encrypted_state=excluded.encrypted_state`, id, encrypted)
	return err
}

func (s *store) getAsset(ctx context.Context, id string) (*RemoteAsset, Snapshot, error) {
	var raw, encrypted []byte
	err := s.db.QueryRowContext(ctx, `SELECT asset_json,encrypted_config FROM remote_assets WHERE id=?`, id).Scan(&raw, &encrypted)
	if err != nil {
		return nil, Snapshot{}, err
	}
	var asset RemoteAsset
	if err = json.Unmarshal(raw, &asset); err != nil {
		return nil, Snapshot{}, err
	}
	snapshot, err := decryptSnapshot(s.key, "asset:"+id, encrypted)
	return &asset, snapshot, err
}

func (s *store) saveAsset(asset *RemoteAsset, snapshot Snapshot) error {
	raw, err := json.Marshal(asset)
	if err != nil {
		return err
	}
	encrypted, err := encryptSnapshot(s.key, "asset:"+asset.ID, snapshot)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO remote_assets(id,asset_json,encrypted_config) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET asset_json=excluded.asset_json`, asset.ID, raw, encrypted)
	return err
}

func (s *Service) resolveAsset(ctx context.Context, id string) (*RemoteAsset, Snapshot, error) {
	asset, snapshot, err := s.store.getAsset(ctx, id)
	if err == nil {
		return asset, snapshot, nil
	}
	if !isMissing(err) {
		return nil, Snapshot{}, err
	}
	r, err := s.store.get(ctx, id)
	if err != nil {
		return nil, Snapshot{}, err
	}
	if r.Job.Manifest == nil || len(r.Job.Manifest.Objects) != 3 {
		return nil, Snapshot{}, fail("OBJECTS_UNAVAILABLE", "作品图片尚未存储完成")
	}
	snapshot, err = decryptSnapshot(s.cfg.MasterKey, id, r.Encrypted)
	if err != nil {
		return nil, Snapshot{}, fail("CONFIG_UNAVAILABLE", "媒体存储快照读取失败")
	}
	obj := r.Job.Manifest.Objects[0]
	return &RemoteAsset{ID: id, Kind: "ARTWORK", ActivityID: r.Request.ActivityID, Status: "READY", Manifest: r.Job.Manifest, Width: obj.Width, Height: obj.Height, MIME: obj.MIME, SHA256: obj.SHA256, CreatedAt: r.Job.CreatedAt}, snapshot, nil
}

type reviewRecord struct {
	Result   RemoteReview
	Input    FormalReviewInput
	Snapshot Snapshot
	Claimed  bool
}

func scanRemoteReview(scanner interface{ Scan(...any) error }, key []byte) (*reviewRecord, error) {
	var raw, encrypted []byte
	var r reviewRecord
	var claimed bool
	if err := scanner.Scan(&raw, &encrypted, &claimed); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &r.Result); err != nil {
		return nil, err
	}
	if err := decryptValue(key, "review:"+r.Result.ID, encrypted, &r); err != nil {
		return nil, fail("CONFIG_UNAVAILABLE", "复审配置快照读取失败")
	}
	// 公开状态独立持久化，密文只承载不可变输入和配置。
	if err := json.Unmarshal(raw, &r.Result); err != nil {
		return nil, err
	}
	r.Claimed = claimed
	return &r, nil
}

const selectRemoteReview = `SELECT review_json,encrypted_config,claimed FROM remote_reviews`

func (s *store) getRemoteReview(ctx context.Context, id string) (*reviewRecord, error) {
	return scanRemoteReview(s.db.QueryRowContext(ctx, selectRemoteReview+` WHERE id=?`, id), s.key)
}

func (s *store) createRemoteReview(ctx context.Context, id string, input FormalReviewInput) (*RemoteReview, error) {
	hash := semanticHash(input)
	if existing, err := s.getRemoteReview(ctx, id); err == nil {
		if semanticHash(existing.Input) != hash {
			return nil, fail("CONTENT_CONFLICT", "同一复审编号已绑定其他内容")
		}
		return &existing.Result, nil
	} else if !isMissing(err) {
		return nil, err
	}
	r := reviewRecord{Result: RemoteReview{ID: id, AssetID: input.AssetID, Status: "QUEUED"}, Input: input, Snapshot: Snapshot{Moderation: &input.Moderation}}
	raw, _ := json.Marshal(r.Result)
	encrypted, err := encryptValue(s.key, "review:"+id, r)
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO remote_reviews(id,content_hash,review_json,encrypted_config)VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, hash, raw, encrypted)
	if err != nil {
		return nil, err
	}
	existing, err := s.getRemoteReview(ctx, id)
	if err != nil {
		return nil, err
	}
	if semanticHash(existing.Input) != hash {
		return nil, fail("CONTENT_CONFLICT", "同一复审编号已绑定其他内容")
	}
	return &existing.Result, nil
}

func (s *store) saveRemoteReview(r *reviewRecord) error {
	raw, err := json.Marshal(r.Result)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE remote_reviews SET review_json=?,claimed=? WHERE id=?`, raw, r.Claimed, r.Result.ID)
	return err
}

func (s *store) claimRemoteReview(ctx context.Context) (*reviewRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, selectRemoteReview+` WHERE claimed=0 ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var selected *reviewRecord
	for rows.Next() {
		r, scanErr := scanRemoteReview(rows, s.key)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		if r.Result.Status == "QUEUED" {
			selected = r
			break
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	if selected == nil {
		return nil, sql.ErrNoRows
	}
	selected.Claimed = true
	selected.Result.Status = "REVIEWING"
	raw, _ := json.Marshal(selected.Result)
	if _, err = tx.ExecContext(ctx, `UPDATE remote_reviews SET review_json=?,claimed=1 WHERE id=?`, raw, selected.Result.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return selected, nil
}

func (s *store) recoverReviews() error {
	rows, err := s.db.Query(selectRemoteReview)
	if err != nil {
		return err
	}
	var records []*reviewRecord
	for rows.Next() {
		r, err := scanRemoteReview(rows, s.key)
		if err != nil {
			_ = rows.Close()
			return err
		}
		if r.Result.Status == "REVIEWING" {
			records = append(records, r)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, r := range records {
		r.Claimed = false
		r.Result.Status = "QUEUED"
		if err = s.saveRemoteReview(r); err != nil {
			return err
		}
	}
	return nil
}
