package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

type App struct {
	config Config
	store  *Store
	client *http.Client
}

type workerFailure struct {
	status  int
	invalid bool
	code    string
}

func (e workerFailure) Error() string { return "国内节点暂不可用" }

func New(config Config) (*App, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	store, err := openStore(config.DataDir)
	if err != nil {
		return nil, err
	}
	// 启动时核验待处理快照密钥，避免环境变更悄然改变既有任务的审核设置。
	rows, err := store.db.Query(`SELECT precheck_snapshot FROM jobs WHERE precheck_state='PENDING' AND status IN ('QUEUED','PROCESSING','UNKNOWN')`)
	if err == nil {
		for rows.Next() {
			var sealed []byte
			if err = rows.Scan(&sealed); err != nil {
				break
			}
			if _, err = openPrecheck(config.MasterKey, sealed); err != nil {
				break
			}
		}
		if err == nil {
			err = rows.Err()
		}
		_ = rows.Close()
	}
	if err != nil {
		_ = store.db.Close()
		return nil, errors.New("待处理文字前审快照无法读取，请核对TRIAL_MASTER_KEY")
	}
	return &App{config: config, store: store, client: &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (a *App) Close() error { return a.store.db.Close() }

// workerRequest 只接受有界JSON；签名链接仅作为字符串交还浏览器。
func (a *App) workerRequest(ctx context.Context, method, path string, payload, result any) error {
	var body io.Reader
	if payload != nil {
		body = strings.NewReader(encode(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, a.config.WorkerURL+path, body)
	if err != nil {
		return workerFailure{}
	}
	req.Header.Set("Authorization", "Bearer "+a.config.NodeToken)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return workerFailure{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		failure := workerFailure{status: resp.StatusCode}
		// 错误响应只读取有界 JSON 错误码，供应商说明和图片正文均不进入公开结果。
		mediaType, _, parseErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if parseErr == nil && mediaType == "application/json" && resp.ContentLength <= 16<<10 {
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
			if readErr == nil && len(data) <= 16<<10 {
				var apiErr APIError
				decoder := json.NewDecoder(bytes.NewReader(data))
				decoder.DisallowUnknownFields()
				if decoder.Decode(&apiErr) == nil && decoder.Decode(new(any)) == io.EOF && errorCodePattern.MatchString(apiErr.Code) {
					failure.code = apiErr.Code
				}
			}
		}
		return failure
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || resp.ContentLength > 256<<10 {
		return workerFailure{invalid: true}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err != nil || len(data) > 256<<10 {
		return workerFailure{invalid: true}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(result) != nil || decoder.Decode(new(any)) != io.EOF {
		return workerFailure{invalid: true}
	}
	return nil
}

func (a *App) workerHealth(ctx context.Context) WorkerHealth {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var health WorkerHealth
	if err := a.workerRequest(ctx, http.MethodGet, "/internal/health/ready", nil, &health); err != nil || !health.OK || (health.StorageMode != "mock" && health.StorageMode != "cos") || (health.GenerationMode != "mock" && health.GenerationMode != "huawei") {
		return WorkerHealth{OK: false, Message: "国内节点暂不可达或配置尚未就绪"}
	}
	health.Message = ""
	return health
}

func (a *App) process(ctx context.Context, job storedJob) {
	if job.PrecheckState == "PENDING" {
		prepared, err := a.store.preparePrecheck(ctx, job.ID)
		if err != nil {
			var failure precheckFailure
			if errors.As(err, &failure) {
				_ = a.store.finishPrecheck(ctx, job.ID, Review{}, failure)
			}
			return
		}
		deadline, _ := time.Parse(time.RFC3339Nano, prepared.PrecheckDeadline)
		callDeadline := min(time.Now().Add(10*time.Second).UnixNano(), deadline.UnixNano())
		callCtx, cancel := context.WithDeadline(ctx, time.Unix(0, callDeadline))
		review, failure := a.callPrecheck(callCtx, prepared)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if a.store.finishPrecheck(ctx, job.ID, review, failure) != nil || failure != nil || review.Verdict == "DENIED" {
			return
		}
		job, err = a.store.get(ctx, job.ID)
		if err != nil {
			return
		}
	}
	if job.PrecheckState != "PASS" && job.PrecheckState != "SKIPPED" {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var remote RemoteJob
	err := a.workerRequest(callCtx, http.MethodGet, "/internal/jobs/"+job.ID, nil, &remote)
	var failure workerFailure
	if errors.As(err, &failure) && failure.status == http.StatusNotFound && job.RemoteVersion == 0 && job.Status != "UNKNOWN" {
		submission := Submission{ActivityID: "trial", Source: job.Source, Prompt: job.Prompt, FinalPrompt: job.FinalPrompt, ContentHash: job.ContentHash}
		// 重投始终复用持久化任务编号与内容摘要，国内节点负责幂等受理。
		err = a.workerRequest(callCtx, http.MethodPut, "/internal/jobs/"+job.ID, submission, &remote)
	}
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		err = a.store.applyRemote(ctx, job.ID, remote)
	}
	if err != nil {
		var apiErr *APIError
		invalid := errors.As(err, &apiErr) && apiErr.Code == "INVALID_WORKER_RESULT"
		if errors.As(err, &failure) && failure.invalid {
			invalid = true
		}
		if errors.As(err, &failure) && failure.status == http.StatusNotFound && (job.RemoteVersion > 0 || job.Status == "UNKNOWN") {
			invalid = true
		}
		_ = a.store.pollFailed(ctx, job.ID, invalid)
	}
}

// Run 从持久化队列恢复任务，以有界并行查询国内节点，退出时等待查询收尾。
func (a *App) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		jobs, err := a.store.pending(ctx)
		if err == nil {
			semaphore := make(chan struct{}, 4)
			var running sync.WaitGroup
			for _, job := range jobs {
				select {
				case semaphore <- struct{}{}:
				case <-ctx.Done():
					running.Wait()
					return
				}
				running.Add(1)
				go func(job storedJob) {
					defer running.Done()
					defer func() { <-semaphore }()
					a.process(ctx, job)
				}(job)
			}
			running.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
