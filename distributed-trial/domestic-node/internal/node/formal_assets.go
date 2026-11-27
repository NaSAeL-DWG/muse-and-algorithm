package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

func (s *Service) importAsset(ctx context.Context, id, kind, activity string, raw []byte) (*RemoteAsset, bool, error) {
	if !validID(id) || (!validID(activity) && !(activity == "" && kind == "POOL")) || (kind != "POOL" && kind != "QR" && kind != "MIGRATION") {
		return nil, false, fail("INVALID_REQUEST", "素材编号、活动或用途无效")
	}
	if _, _, err := decodeImage(raw); err != nil {
		return nil, false, err
	}
	hash := sha256.Sum256(raw)
	checksum := hex.EncodeToString(hash[:])
	asset, snapshot, err := s.store.getAsset(ctx, id)
	existing := err == nil
	if err != nil && !isMissing(err) {
		return nil, false, err
	}
	if existing {
		if asset.SHA256 != checksum || asset.Kind != kind || asset.ActivityID != activity {
			return nil, false, fail("CONTENT_CONFLICT", "同一素材编号已绑定其他内容")
		}
		if asset.Status == "READY" {
			return asset, true, nil
		}
	} else {
		if _, err := s.store.get(ctx, id); err == nil {
			return nil, false, fail("CONTENT_CONFLICT", "素材编号已绑定生成任务")
		} else if !isMissing(err) {
			return nil, false, err
		}
		snapshot = s.cfg.Snapshot
		objectActivity := activity
		if objectActivity == "" {
			objectActivity = "pool"
		}
		r := &record{Job: Job{ID: id}, Request: Request{ActivityID: objectActivity}}
		manifest, err := prepareStage(s.cfg.DataDir, r, snapshot, raw)
		if err != nil {
			return nil, false, err
		}
		obj := manifest.Objects[0]
		asset = &RemoteAsset{ID: id, Kind: kind, ActivityID: activity, Status: "UPLOADING", Manifest: manifest, Width: obj.Width, Height: obj.Height, MIME: obj.MIME, SHA256: checksum, CreatedAt: time.Now().UTC()}
		if err = s.store.saveAsset(asset, snapshot); err != nil {
			return nil, false, err
		}
	}
	storage := s.storage(snapshot)
	for _, obj := range asset.Manifest.Objects {
		data, err := s.readStaged(obj)
		if err == nil {
			err = storage.Put(ctx, obj, data)
		}
		if err != nil {
			asset.Error = publicError(err, "UPLOAD_FAILED", "素材上传失败，已保留暂存图片")
			_ = s.store.saveAsset(asset, snapshot)
			return nil, existing, asset.Error
		}
	}
	asset.Status = "READY"
	asset.Error = nil
	if err = s.store.saveAsset(asset, snapshot); err != nil {
		return nil, existing, err
	}
	return asset, existing, nil
}

// putAssetContent 在国内有界读取主节点转发的上传流，生成三图后返回元数据。
func (s *Service) putAssetContent(w http.ResponseWriter, r *http.Request, id string) {
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxImageBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		respondFailure(w, fail("INVALID_REQUEST", "素材文件超出20MiB或读取失败"))
		return
	}
	asset, existing, err := s.importAsset(r.Context(), id, r.URL.Query().Get("kind"), r.URL.Query().Get("activityId"), raw)
	if err != nil {
		respondFailure(w, err)
		return
	}
	status := http.StatusCreated
	if existing {
		status = http.StatusOK
	}
	writeJSON(w, status, asset)
}

// putAssetURL 让国内节点受限获取管理员选定的二维码或迁移图片。
func (s *Service) putAssetURL(w http.ResponseWriter, r *http.Request, id string) {
	var input struct {
		URL          string   `json:"url"`
		Kind         string   `json:"kind"`
		ActivityID   string   `json:"activityId"`
		AllowHTTP    bool     `json:"allowHttp"`
		AllowedHosts []string `json:"allowedHosts"`
	}
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	raw, err := downloadRemoteImage(r.Context(), input.URL, input.AllowHTTP, input.AllowedHosts, 30*time.Second)
	if err != nil {
		respondFailure(w, err)
		return
	}
	asset, existing, err := s.importAsset(r.Context(), id, input.Kind, input.ActivityID, raw)
	if err != nil {
		respondFailure(w, err)
		return
	}
	status := http.StatusCreated
	if existing {
		status = http.StatusOK
	}
	writeJSON(w, status, asset)
}

// getAsset 返回固定对象身份，主节点继续负责媒体访问的业务授权。
func (s *Service) getAsset(w http.ResponseWriter, r *http.Request, id string) {
	asset, _, err := s.resolveAsset(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

// listAssets 枚举国内素材元数据，池启用与内容可用性由主节点保存。
func (s *Service) listAssets(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.db.QueryContext(r.Context(), `SELECT asset_json FROM remote_assets ORDER BY rowid`)
	if err != nil {
		respondFailure(w, err)
		return
	}
	defer rows.Close()
	items := []RemoteAsset{}
	for rows.Next() {
		var raw []byte
		var asset RemoteAsset
		if err = rows.Scan(&raw); err != nil {
			respondFailure(w, err)
			return
		}
		if err = json.Unmarshal(raw, &asset); err != nil {
			respondFailure(w, err)
			return
		}
		if kind := r.URL.Query().Get("kind"); kind != "" && asset.Kind != kind {
			continue
		}
		if activity := r.URL.Query().Get("activityId"); activity != "" && asset.ActivityID != activity {
			continue
		}
		items = append(items, asset)
	}
	if err = rows.Err(); err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) signedObject(ctx context.Context, snapshot Snapshot, obj Object, download bool, filename string) (*PosterLinks, error) {
	if len(filename) > 300 || strings.ContainsAny(filename, "\r\n\x00") || filename != "" && filepath.Base(filename) != filename {
		return nil, fail("INVALID_REQUEST", "下载文件名无效")
	}
	disposition := "inline"
	if download {
		disposition = "attachment"
	}
	if filename != "" {
		disposition = mime.FormatMediaType(disposition, map[string]string{"filename": filename})
	}
	result := &PosterLinks{ExpiresAt: time.Now().UTC().Add(s.cfg.LinkTTL).Truncate(time.Second)}
	storage := s.storage(snapshot)
	var err error
	if signer, ok := storage.(interface {
		SignWithDisposition(context.Context, Object, time.Time, string) (string, error)
	}); ok {
		result.URL, err = signer.SignWithDisposition(ctx, obj, result.ExpiresAt, disposition)
	} else {
		result.URL, err = storage.Sign(ctx, obj, result.ExpiresAt)
	}
	if err != nil {
		return nil, publicError(err, "SIGNING_FAILED", "媒体授权链接生成失败")
	}
	return result, nil
}

// postAssetLinks 对单个变体按用途签发短期链接，浏览器直接访问对象桶。
func (s *Service) postAssetLinks(w http.ResponseWriter, r *http.Request, id string) {
	var input struct {
		Variant  string `json:"variant"`
		Download bool   `json:"download"`
		Filename string `json:"filename"`
	}
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	asset, snapshot, err := s.resolveAsset(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	if asset.Status != "READY" {
		respondFailure(w, fail("OBJECTS_UNAVAILABLE", "素材图片尚未上传完成"))
		return
	}
	for _, obj := range asset.Manifest.Objects {
		if obj.Variant == input.Variant {
			links, err := s.signedObject(r.Context(), snapshot, obj, input.Download, input.Filename)
			if err != nil {
				respondFailure(w, err)
				return
			}
			writeJSON(w, http.StatusOK, links)
			return
		}
	}
	respondFailure(w, fail("INVALID_REQUEST", "请求的图片变体不存在"))
}
