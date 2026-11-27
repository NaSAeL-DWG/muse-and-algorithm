package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

func (s *store) formalPosterContext(ctx context.Context, id string) (*FormalPosterInput, error) {
	var raw []byte
	if err := s.db.QueryRowContext(ctx, `SELECT context_json FROM poster_contexts WHERE id=?`, id).Scan(&raw); err != nil {
		return nil, err
	}
	var input FormalPosterInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, err
	}
	return &input, nil
}

func (s *store) enqueueFormalPoster(ctx context.Context, id string, input FormalPosterInput, fontReady bool) (*Poster, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	hash := semanticHash(input)
	var existingHash string
	err = tx.QueryRowContext(ctx, `SELECT content_hash FROM poster_contexts WHERE id=?`, id).Scan(&existingHash)
	if err != nil && !isMissing(err) {
		return nil, err
	}
	if err == nil && existingHash != hash {
		return nil, fail("CONTENT_CONFLICT", "同一海报编号已固定其他内容或二维码版本")
	}
	r, err := scanPoster(tx.QueryRowContext(ctx, selectPoster+` WHERE job_id=?`, id))
	if err != nil && !isMissing(err) {
		return nil, err
	}
	if r != nil {
		if existingHash == "" {
			return nil, fail("CONTENT_CONFLICT", "海报编号已由其他任务使用")
		}
		if r.Poster.Status != "ERROR" {
			return &r.Poster, nil
		}
		r.Poster.Status = "QUEUED"
		r.Poster.Error = nil
		r.Claimed = false
		if r.Poster.Object != nil {
			r.Poster.Status = "UPLOADING"
		}
	} else {
		r = &posterRecord{Poster: Poster{ID: id, JobID: id, AssetID: input.AssetID, Status: "QUEUED"}}
	}
	if r.Poster.Status == "QUEUED" && !fontReady {
		return nil, fail("POSTER_FONT_UNAVAILABLE", "海报中文字体不可用，请配置TRIAL_POSTER_FONT")
	}
	raw, _ := json.Marshal(r.Poster)
	inputRaw, _ := json.Marshal(input)
	if _, err = tx.ExecContext(ctx, `INSERT INTO posters(job_id,status,poster_json,claimed)VALUES(?,?,?,0)ON CONFLICT(job_id)DO UPDATE SET status=excluded.status,poster_json=excluded.poster_json,claimed=0`, id, r.Poster.Status, raw); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO poster_contexts(id,content_hash,context_json)VALUES(?,?,?)ON CONFLICT(id)DO NOTHING`, id, hash, inputRaw); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &r.Poster, nil
}

// putFormalPoster 固定主节点已授权的作品内容与活动二维码快照，复用相同版本海报。
func (s *Service) putFormalPoster(w http.ResponseWriter, r *http.Request, id string) {
	var input FormalPosterInput
	if err := decodeFormalRequest(w, r, &input); err != nil {
		respondFailure(w, err)
		return
	}
	if !validID(input.AssetID) || !validID(input.ActivityID) || input.ContentVersion < 1 || strings.TrimSpace(input.Title) == "" || utf8.RuneCountInString(input.Title) > 200 || utf8.RuneCountInString(input.Nickname) > 100 || utf8.RuneCountInString(input.ActivityName) > 200 || utf8.RuneCountInString(input.Prompt) > 4000 || utf8.RuneCountInString(input.Inscription) > 4000 {
		respondFailure(w, fail("INVALID_REQUEST", "海报内容或版本无效"))
		return
	}
	if _, _, err := s.resolveAsset(r.Context(), input.AssetID); err != nil {
		respondFailure(w, err)
		return
	}
	if input.QRAssetID != "" {
		qr, _, err := s.resolveAsset(r.Context(), input.QRAssetID)
		if err != nil {
			respondFailure(w, err)
			return
		}
		if qr.Kind != "QR" && qr.Kind != "POOL" || qr.Status != "READY" || qr.Kind == "QR" && qr.ActivityID != input.ActivityID {
			respondFailure(w, fail("INVALID_REQUEST", "二维码素材用途或活动归属无效"))
			return
		}
	} else if input.QRURL != "" {
		target, err := url.Parse(input.QRURL)
		if err != nil || target == nil || validateImageTarget(target, input.AllowHTTP, []string{target.Host}) != nil {
			respondFailure(w, fail("INVALID_REQUEST", "二维码CDN地址无效"))
			return
		}
	}
	poster, err := s.store.enqueueFormalPoster(r.Context(), id, input, s.posterFont != nil)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, poster)
}

// getFormalPoster 返回独立海报状态，调用方每次查询前检查作品发布权限。
func (s *Service) getFormalPoster(w http.ResponseWriter, r *http.Request, id string) {
	if _, err := s.store.formalPosterContext(r.Context(), id); err != nil {
		respondFailure(w, err)
		return
	}
	poster, err := s.store.getPoster(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, poster.Poster)
}

// postFormalPosterLinks 签发指定版本的完整海报下载链接。
func (s *Service) postFormalPosterLinks(w http.ResponseWriter, r *http.Request, id string) {
	if err := decodeFormalRequest(w, r, &struct{}{}); err != nil {
		respondFailure(w, err)
		return
	}
	input, err := s.store.formalPosterContext(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	poster, err := s.store.getPoster(r.Context(), id)
	if err != nil {
		respondFailure(w, err)
		return
	}
	if poster.Poster.Status != "READY" || poster.Poster.Object == nil {
		respondFailure(w, fail("POSTER_NOT_READY", "海报尚未准备完成"))
		return
	}
	_, snapshot, err := s.resolveAsset(r.Context(), input.AssetID)
	if err != nil {
		respondFailure(w, err)
		return
	}
	links, err := s.signedObject(r.Context(), snapshot, *poster.Poster.Object, true, "缪斯与算法-"+input.CollectionNumber+".png")
	if err != nil {
		respondFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, links)
}

func (s *Service) processFormalPoster(ctx context.Context, poster *posterRecord, input *FormalPosterInput) {
	asset, snapshot, err := s.resolveAsset(ctx, input.AssetID)
	if err != nil {
		s.finishPoster(poster, ctx, err)
		return
	}
	if poster.Poster.Status == "RENDERING" {
		if s.posterFont == nil {
			s.finishPoster(poster, ctx, fail("POSTER_FONT_UNAVAILABLE", "海报字体不可用"))
			return
		}
		raw, err := s.assetBytes(ctx, asset, snapshot, "display")
		var art image.Image
		if err == nil {
			art, _, err = decodeImage(raw)
		}
		var qr image.Image
		if err == nil && input.QRAssetID != "" {
			var qrAsset *RemoteAsset
			var qrSnapshot Snapshot
			qrAsset, qrSnapshot, err = s.resolveAsset(ctx, input.QRAssetID)
			if err == nil {
				raw, err = s.assetBytes(ctx, qrAsset, qrSnapshot, "original")
			}
			if err == nil {
				qr, _, err = decodeImage(raw)
			}
		} else if err == nil && input.QRURL != "" {
			// CDN二维码按需读取到本次合成内存，收藏海报之外不创建额外媒体资产。
			target, parseErr := url.Parse(input.QRURL)
			if parseErr != nil {
				err = fail("IMAGE_URL_NOT_ALLOWED", "二维码CDN地址无效")
			} else {
				raw, err = downloadRemoteImage(ctx, input.QRURL, input.AllowHTTP, []string{target.Host}, 30*time.Second)
			}
			if err == nil {
				qr, _, err = decodeImage(raw)
			}
		}
		if err != nil {
			s.finishPoster(poster, ctx, publicError(err, "POSTER_SOURCE_UNAVAILABLE", "海报图片或二维码读取失败"))
			return
		}
		raw, width, height, err := renderFormalPoster(art, qr, *input, s.posterFont)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			s.finishPoster(poster, ctx, err)
			return
		}
		key := path.Join("activities", input.ActivityID, "artworks", input.AssetID, "poster-"+poster.Poster.ID+".png")
		if err = writeDurable(filepath.Join(s.cfg.DataDir, "staging", filepath.FromSlash(key)), raw); err != nil {
			s.finishPoster(poster, ctx, fail("POSTER_STAGING_FAILED", "海报暂存失败"))
			return
		}
		hash := sha256.Sum256(raw)
		poster.Poster.Object = &Object{Variant: "poster", Key: key, SHA256: hex.EncodeToString(hash[:]), Bytes: int64(len(raw)), MIME: "image/png", Width: width, Height: height}
		poster.Poster.Status = "UPLOADING"
		poster.Poster.Error = nil
		if err = s.store.savePoster(poster); err != nil {
			return
		}
	}
	if poster.Poster.Object == nil {
		s.finishPoster(poster, ctx, fail("POSTER_STAGING_MISSING", "暂存海报缺失"))
		return
	}
	raw, err := s.readStaged(*poster.Poster.Object)
	if err != nil {
		poster.Poster.Object = nil
		s.finishPoster(poster, ctx, fail("POSTER_STAGING_MISSING", "暂存海报校验失败，可重新排版"))
		return
	}
	if err = s.storage(snapshot).Put(ctx, *poster.Poster.Object, raw); err != nil {
		s.finishPoster(poster, ctx, err)
		return
	}
	poster.Poster.Status = "READY"
	poster.Poster.Error = nil
	s.finishPoster(poster, ctx, nil)
}
