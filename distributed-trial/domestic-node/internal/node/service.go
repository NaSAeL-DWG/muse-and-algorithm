package node

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/image/font/opentype"
)

type Service struct {
	cfg              Config
	store            *store
	storageOverride  func(Snapshot) objectStorage
	generateOverride func(context.Context, Snapshot, Request) ([]byte, error)
	posterFont       *opentype.Font
	mockObjects      bool
	cancel           context.CancelFunc
	wg               sync.WaitGroup
	assetMu          sync.Mutex
}

// New 验证配置、打开独立数据库并恢复持久化阶段。
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	db, err := openStore(cfg)
	if err != nil {
		return nil, err
	}
	if err = db.recover(); err != nil {
		_ = db.db.Close()
		return nil, err
	}
	service := &Service{cfg: cfg, store: db}
	// 字体只影响海报能力，配置缺失时生成与原图交付继续服务。
	service.posterFont, _ = loadPosterFont(cfg.PosterFont)
	if err = service.inspectMockSnapshots(); err != nil {
		_ = db.db.Close()
		return nil, err
	}
	return service, nil
}

// NeedsMockObjects 保持已保存模拟对象的服务端口，允许新任务切换至COS。
func (s *Service) NeedsMockObjects() bool { return s.mockObjects }

func (s *Service) inspectMockSnapshots() error {
	s.mockObjects = s.cfg.Snapshot.StorageMode == "mock"
	rows, err := s.store.db.Query(`SELECT id,encrypted_config FROM jobs UNION ALL SELECT 'asset:'||id,encrypted_config FROM remote_assets`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var encrypted []byte
		if err = rows.Scan(&id, &encrypted); err != nil {
			return err
		}
		snapshot, err := decryptSnapshot(s.cfg.MasterKey, id, encrypted)
		if err != nil {
			return errors.New("历史任务配置读取失败，请核实国内节点数据与主密钥")
		}
		if snapshot.StorageMode == "mock" {
			s.mockObjects = true
			if snapshot.ObjectPublicURL != s.cfg.Snapshot.ObjectPublicURL {
				return errors.New("历史模拟对象仍使用既有公开地址，请保持TRIAL_OBJECT_PUBLIC_URL与原地址一致")
			}
		}
	}
	return rows.Err()
}

// Start 启动固定两个执行槽位；任务队列始终以数据库为准。
func (s *Service) Start(ctx context.Context) {
	ctx, s.cancel = context.WithCancel(ctx)
	for i := 0; i < 2; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ticker := time.NewTicker(150 * time.Millisecond)
			defer ticker.Stop()
			priority := i % 3
			for {
				if ctx.Err() != nil {
					return
				}
				if s.processNext(ctx, priority) {
					priority = (priority + 1) % 3
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
}

// Close 停止领取任务，取消在途调用并等待执行阶段落库。
func (s *Service) Close() error {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
	return s.store.db.Close()
}

func (s *Service) terminal(r *record, phase string, err *Error) {
	r.Job.Phase = phase
	r.Job.CanRecover = false
	if r.Request.Formal && phase == "UNKNOWN" {
		if state, stateErr := s.store.execution("job:" + r.Job.ID); stateErr == nil {
			r.Job.CanRecover = state.Generation.ResultURL != ""
		}
	}
	r.Job.Error = taskError(err)
	r.Claimed = false
	_ = s.store.save(r)
}

func publicError(err error, code, message string) *Error {
	var known *Error
	if errors.As(err, &known) {
		return known
	}
	return fail(code, message)
}

func (s *Service) process(ctx context.Context, r *record) {
	snapshot, err := decryptSnapshot(s.cfg.MasterKey, r.Job.ID, r.Encrypted)
	if err != nil {
		phase := "UNKNOWN"
		if r.Job.Phase == "UPLOADING" {
			phase = "UPLOADING"
		}
		s.terminal(r, phase, fail("CONFIG_UNAVAILABLE", "任务配置读取失败，保持已有生成事实并等待恢复"))
		return
	}
	if r.Job.Phase == "GENERATING" {
		generator := generate
		if s.generateOverride != nil {
			generator = s.generateOverride
		}
		var raw []byte
		if r.Request.Formal {
			raw, err = s.generateFormal(ctx, snapshot, r)
		} else {
			raw, err = generator(ctx, snapshot, r.Request)
		}
		if err != nil {
			var generation *generationError
			if errors.As(err, &generation) {
				phase := "FAILED"
				if generation.unknown {
					phase = "UNKNOWN"
				}
				s.terminal(r, phase, generation.detail)
				return
			}
			if r.Request.Formal && ctx.Err() != nil {
				state, stateErr := s.store.execution("job:" + r.Job.ID)
				if stateErr == nil && !state.Generation.InFlight {
					s.terminal(r, "QUEUED", nil)
					return
				}
			}
			known := publicError(err, "GENERATION_FAILED", "图片生成或图库读取失败")
			phase := "FAILED"
			if snapshot.GenerationMode == "huawei" && r.Job.Source == "AI" && (known.Code == "INVALID_IMAGE" || ctx.Err() != nil) {
				phase = "UNKNOWN"
				known = fail("GENERATION_UNKNOWN", "生图响应无法验证，等待核实供应商结果")
			}
			s.terminal(r, phase, known)
			return
		}
		r.Stage, err = prepareStage(s.cfg.DataDir, r, snapshot, raw)
		if err != nil {
			phase := "FAILED"
			known := publicError(err, "STAGING_FAILED", "图片暂存失败")
			if (r.Request.Formal || snapshot.GenerationMode == "huawei") && r.Job.Source == "AI" {
				phase = "UNKNOWN"
				known = fail("GENERATION_UNKNOWN", "生图结果校验或暂存未完成，等待核实")
			}
			s.terminal(r, phase, known)
			return
		}
		r.Job.Phase = "UPLOADING"
		if err = s.store.save(r); err != nil {
			return
		}
	}
	storage := s.storage(snapshot)
	if r.Job.Phase == "UPLOADING" {
		if r.Stage == nil {
			s.terminal(r, "UPLOADING", fail("STAGING_MISSING", "任务暂存清单缺失，等待核实已有生成结果"))
			return
		}
		for _, obj := range r.Stage.Objects {
			raw, err := s.readStaged(obj)
			if err == nil {
				err = storage.Put(ctx, obj, raw)
			}
			if err != nil {
				s.terminal(r, "UPLOADING", publicError(err, "UPLOAD_FAILED", "对象上传失败，暂存图片已保留"))
				return
			}
		}
		// 清单作为独立对象随图片上传，主节点仍只接收三个图片变体。
		manifestRaw, err := json.Marshal(r.Stage)
		if err != nil {
			s.terminal(r, "UPLOADING", fail("MANIFEST_INVALID", "对象清单序列化失败"))
			return
		}
		manifestHash := sha256.Sum256(manifestRaw)
		manifestObject := Object{Variant: "manifest", Key: "activities/" + r.Request.ActivityID + "/artworks/" + r.Job.ID + "/manifest.json", SHA256: hex.EncodeToString(manifestHash[:]), Bytes: int64(len(manifestRaw)), MIME: "application/json"}
		if err = storage.Put(ctx, manifestObject, manifestRaw); err != nil {
			s.terminal(r, "UPLOADING", publicError(err, "UPLOAD_FAILED", "对象清单上传失败，暂存图片已保留"))
			return
		}
		r.Job.Manifest = r.Stage
		r.Job.Phase = "STORED"
		r.Job.Error = nil
		if err = s.store.save(r); err != nil {
			return
		}
	}
	if r.Job.Phase == "STORED" || r.Job.Phase == "REVIEWING" {
		r.Job.Phase = "REVIEWING"
		if err = s.store.save(r); err != nil {
			return
		}
		if r.Stage == nil || len(r.Stage.Objects) == 0 {
			s.terminal(r, "FAILED", fail("STAGING_MISSING", "后审图片清单缺失"))
			return
		}
		original := r.Stage.Objects[0]
		raw, err := s.readStaged(original)
		if err != nil && r.Request.Formal {
			raw, err = storage.Get(ctx, original)
		}
		if err == nil {
			if r.Request.Formal && snapshot.Moderation != nil {
				r.Job.Review, err = s.reviewFormal(ctx, "job:"+r.Job.ID, *snapshot.Moderation, raw)
			} else {
				r.Job.Review, err = reviewImage(ctx, snapshot, raw, original.MIME)
			}
		}
		if err != nil {
			if r.Request.Formal && ctx.Err() != nil {
				s.terminal(r, "REVIEWING", nil)
				return
			}
			r.Job.Review = &Review{Verdict: "ERROR", Reason: "图片后审调用或读取失败"}
			if r.Request.Formal {
				if state, stateErr := s.store.execution("job:" + r.Job.ID); stateErr == nil {
					r.Job.Review.Attempts = state.Moderation.Attempts
					r.Job.Review.AttemptRecords = state.Moderation.Records
				}
			}
			s.terminal(r, "FAILED", publicError(err, "REVIEW_FAILED", "图片后审调用失败"))
			return
		}
		s.terminal(r, "COMPLETED", nil)
	}
}

func (s *Service) readStaged(obj Object) ([]byte, error) {
	if !validObjectKey(obj.Key) {
		return nil, fail("STAGING_INVALID", "暂存对象标识无效")
	}
	file := filepath.Join(s.cfg.DataDir, "staging", filepath.FromSlash(obj.Key))
	info, err := os.Stat(file)
	if err != nil || info.Size() != obj.Bytes || info.Size() > maxImageBytes {
		return nil, fail("STAGING_INVALID", "暂存图片缺失或长度不符")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fail("STAGING_INVALID", "暂存图片读取失败")
	}
	hash := sha256.Sum256(raw)
	if hex.EncodeToString(hash[:]) != obj.SHA256 {
		return nil, fail("STAGING_INVALID", "暂存图片摘要不符")
	}
	return raw, nil
}

func (s *Service) links(ctx context.Context, id string) (*Links, error) {
	r, err := s.store.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Job.Manifest == nil {
		return nil, fail("OBJECTS_UNAVAILABLE", "任务尚无已存储图片")
	}
	snapshot, err := decryptSnapshot(s.cfg.MasterKey, id, r.Encrypted)
	if err != nil {
		return nil, fail("CONFIG_UNAVAILABLE", "任务配置读取失败")
	}
	storage := s.storage(snapshot)
	result := &Links{ExpiresAt: time.Now().UTC().Add(s.cfg.LinkTTL).Truncate(time.Second), URLs: map[string]string{}}
	for _, obj := range r.Job.Manifest.Objects {
		result.URLs[obj.Variant], err = storage.Sign(ctx, obj, result.ExpiresAt)
		if err != nil {
			return nil, publicError(err, "SIGNING_FAILED", "授权链接生成失败")
		}
	}
	return result, nil
}

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }
