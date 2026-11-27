package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"path"
	"path/filepath"
	"time"
)

// processNext 让生图与海报交替优先领取，共用固定两个执行槽位。
func (s *Service) processNext(ctx context.Context, priority int) bool {
	poster := func() (bool, error) {
		r, err := s.store.claimPoster(ctx)
		if err != nil {
			return false, err
		}
		s.processPoster(ctx, r)
		return true, nil
	}
	job := func() (bool, error) {
		r, err := s.store.claim(ctx)
		if err != nil {
			return false, err
		}
		s.process(ctx, r)
		return true, nil
	}
	review := func() (bool, error) {
		r, err := s.store.claimRemoteReview(ctx)
		if err != nil {
			return false, err
		}
		s.processRemoteReview(ctx, r)
		return true, nil
	}
	queues := []func() (bool, error){job, poster, review}
	for offset := range queues {
		processed, err := queues[(priority+offset)%len(queues)]()
		if processed || !isMissing(err) {
			return processed
		}
	}
	return false
}

func (s *Service) finishPoster(r *posterRecord, ctx context.Context, err error) {
	r.Claimed = false
	if err != nil && ctx.Err() == nil {
		r.Poster.Status = "ERROR"
		r.Poster.Error = taskError(publicError(err, "POSTER_FAILED", "海报处理失败，可重试已有作品"))
	}
	// 正常退出保留执行阶段，重启继续渲染或复用暂存海报上传。
	_ = s.store.savePoster(r)
}

func (s *Service) processPoster(ctx context.Context, poster *posterRecord) {
	if input, err := s.store.formalPosterContext(ctx, poster.Poster.JobID); err == nil {
		s.processFormalPoster(ctx, poster, input)
		return
	} else if !isMissing(err) {
		s.finishPoster(poster, ctx, err)
		return
	}
	r, err := s.store.get(ctx, poster.Poster.JobID)
	if err != nil {
		s.finishPoster(poster, ctx, err)
		return
	}
	if !posterEligible(r.Job) {
		s.finishPoster(poster, ctx, fail("POSTER_UNAVAILABLE", "作品完成且审核通过后可创建海报"))
		return
	}
	snapshot, err := decryptSnapshot(s.cfg.MasterKey, r.Job.ID, r.Encrypted)
	if err != nil {
		s.finishPoster(poster, ctx, fail("CONFIG_UNAVAILABLE", "任务配置读取失败"))
		return
	}
	storage := s.storage(snapshot)
	if poster.Poster.Status == "RENDERING" {
		if s.posterFont == nil {
			s.finishPoster(poster, ctx, fail("POSTER_FONT_UNAVAILABLE", "海报中文字体未配置或无法读取，请配置TRIAL_POSTER_FONT后重试"))
			return
		}
		img, err := s.posterSource(ctx, r, storage)
		if err != nil {
			s.finishPoster(poster, ctx, err)
			return
		}
		raw, err := renderPoster(img, r.Request, r.Job.ID, s.posterFont)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			s.finishPoster(poster, ctx, err)
			return
		}
		key := path.Join("activities", r.Request.ActivityID, "artworks", r.Job.ID, "poster-v1.png")
		if err = writeDurable(filepath.Join(s.cfg.DataDir, "staging", filepath.FromSlash(key)), raw); err != nil {
			s.finishPoster(poster, ctx, fail("POSTER_STAGING_FAILED", "海报暂存失败，可重试已有作品"))
			return
		}
		hash := sha256.Sum256(raw)
		poster.Poster.Object = &Object{Variant: "poster", Key: key, SHA256: hex.EncodeToString(hash[:]), Bytes: int64(len(raw)), MIME: "image/png", Width: 1200, Height: 1600}
		poster.Poster.Status = "UPLOADING"
		poster.Poster.Error = nil
		if err = s.store.savePoster(poster); err != nil {
			return
		}
	}
	if poster.Poster.Object == nil {
		s.finishPoster(poster, ctx, fail("POSTER_STAGING_MISSING", "海报暂存清单缺失，可重试已有作品"))
		return
	}
	raw, err := s.readStaged(*poster.Poster.Object)
	if err != nil {
		// 缺失或损坏的暂存海报重新渲染，仍只处理已有作品。
		poster.Poster.Object = nil
		s.finishPoster(poster, ctx, fail("POSTER_STAGING_MISSING", "暂存海报缺失或校验失败，可重新生成海报"))
		return
	}
	if err = storage.Put(ctx, *poster.Poster.Object, raw); err != nil {
		s.finishPoster(poster, ctx, publicError(err, "POSTER_UPLOAD_FAILED", "海报上传失败，暂存海报已保留"))
		return
	}
	poster.Poster.Status = "READY"
	poster.Poster.Error = nil
	s.finishPoster(poster, ctx, nil)
}

func (s *Service) posterSource(ctx context.Context, r *record, storage objectStorage) (image.Image, error) {
	// 展示图已经校正EXIF方向；本地暂存缺失时只读取固定存储连接中的清单对象。
	for _, variant := range []string{"display", "original"} {
		for _, obj := range r.Job.Manifest.Objects {
			if obj.Variant != variant {
				continue
			}
			raw, err := s.readStaged(obj)
			if err != nil {
				raw, err = storage.Get(ctx, obj)
			}
			if err != nil {
				continue
			}
			img, mime, err := decodeImage(raw)
			if err != nil {
				continue
			}
			if variant == "original" && mime == "image/jpeg" {
				img = applyOrientation(img, exifOrientation(raw))
			}
			return img, nil
		}
	}
	return nil, fail("POSTER_SOURCE_UNAVAILABLE", "已有作品图片读取或校验失败，可稍后重试海报")
}

func (s *Service) posterLinks(ctx context.Context, id string) (*PosterLinks, error) {
	r, err := s.store.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !posterEligible(r.Job) {
		return nil, fail("POSTER_UNAVAILABLE", "作品完成且审核通过后可获取海报")
	}
	poster, err := s.store.getPoster(ctx, id)
	if err != nil {
		return nil, err
	}
	if poster.Poster.Status != "READY" || poster.Poster.Object == nil {
		return nil, fail("POSTER_NOT_READY", "海报尚未准备完成")
	}
	snapshot, err := decryptSnapshot(s.cfg.MasterKey, id, r.Encrypted)
	if err != nil {
		return nil, fail("CONFIG_UNAVAILABLE", "任务配置读取失败")
	}
	result := &PosterLinks{ExpiresAt: time.Now().UTC().Add(s.cfg.LinkTTL).Truncate(time.Second)}
	result.URL, err = s.storage(snapshot).Sign(ctx, *poster.Poster.Object, result.ExpiresAt)
	if err != nil {
		return nil, publicError(err, "SIGNING_FAILED", "海报授权链接生成失败")
	}
	return result, nil
}
