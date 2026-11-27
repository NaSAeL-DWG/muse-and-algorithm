package node

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cos "github.com/tencentyun/cos-go-sdk-v5"
)

type objectStorage interface {
	Put(context.Context, Object, []byte) error
	Get(context.Context, Object) ([]byte, error)
	Sign(context.Context, Object, time.Time) (string, error)
}

type mockStorage struct {
	root, publicURL string
	key             []byte
}

func (m *mockStorage) signature(key string, expiry string) string {
	mac := hmac.New(sha256.New, m.key)
	_, _ = mac.Write([]byte("trial-object\n" + key + "\n" + expiry))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *mockStorage) signatureWithDisposition(key, expiry, disposition string) string {
	if disposition == "" {
		return m.signature(key, expiry)
	}
	mac := hmac.New(sha256.New, m.key)
	_, _ = mac.Write([]byte("trial-object\n" + key + "\n" + expiry + "\n" + disposition))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *mockStorage) SignWithDisposition(ctx context.Context, obj Object, expires time.Time, disposition string) (string, error) {
	address, err := m.Sign(ctx, obj, expires)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(address)
	query := u.Query()
	query.Set("response-content-disposition", disposition)
	query.Set("signature", m.signatureWithDisposition(obj.Key, query.Get("expires"), disposition))
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func (m *mockStorage) Put(ctx context.Context, obj Object, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validObjectKey(obj.Key) {
		return fail("INVALID_OBJECT_KEY", "对象标识无效")
	}
	return writeDurable(filepath.Join(m.root, filepath.FromSlash(obj.Key)), raw)
}

// Get 从固定私有对象目录读取并核实内容，供国内节点派生海报使用。
func (m *mockStorage) Get(ctx context.Context, obj Object) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validObjectKey(obj.Key) || obj.Bytes < 1 || obj.Bytes > maxImageBytes {
		return nil, fail("OBJECT_READ_FAILED", "对象标识或长度无效")
	}
	file := m.root
	for _, part := range strings.Split(obj.Key, "/") {
		file = filepath.Join(file, part)
		info, err := os.Lstat(file)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return nil, fail("OBJECT_READ_FAILED", "私有对象读取失败")
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, fail("OBJECT_READ_FAILED", "私有对象读取失败")
	}
	defer f.Close()
	return readObjectBytes(f, obj)
}

func readObjectBytes(reader io.Reader, obj Object) ([]byte, error) {
	if obj.Bytes < 1 || obj.Bytes > maxImageBytes {
		return nil, fail("OBJECT_READ_FAILED", "对象长度超出限制")
	}
	raw, err := io.ReadAll(io.LimitReader(reader, obj.Bytes+1))
	if err != nil || int64(len(raw)) != obj.Bytes {
		return nil, fail("OBJECT_READ_FAILED", "对象内容长度不符")
	}
	hash := sha256.Sum256(raw)
	if hex.EncodeToString(hash[:]) != obj.SHA256 {
		return nil, fail("OBJECT_READ_FAILED", "对象内容摘要不符")
	}
	return raw, nil
}

func (m *mockStorage) Sign(ctx context.Context, obj Object, expires time.Time) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !validObjectKey(obj.Key) {
		return "", fail("INVALID_OBJECT_KEY", "对象标识无效")
	}
	expiry := strconv.FormatInt(expires.Unix(), 10)
	u, err := url.Parse(m.publicURL)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/objects/" + obj.Key
	u.RawQuery = url.Values{"expires": {expiry}, "signature": {m.signature(obj.Key, expiry)}}.Encode()
	return u.String(), nil
}

func validObjectKey(key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) != 5 || parts[0] != "activities" || parts[2] != "artworks" || !validID(parts[1]) || !validID(parts[3]) || strings.ContainsAny(key, "\\:\x00") || path.Clean(key) != key {
		return false
	}
	switch parts[4] {
	case "original.jpg", "original.png", "original.webp", "display.jpg", "display.png", "thumbnail.jpg", "thumbnail.png", "manifest.json", "poster-v1.png":
		return true
	}
	if strings.HasPrefix(parts[4], "poster-") && strings.HasSuffix(parts[4], ".png") {
		return validID(strings.TrimSuffix(strings.TrimPrefix(parts[4], "poster-"), ".png"))
	}
	return false
}

type cosStorage struct {
	client   *cos.Client
	snapshot Snapshot
}

func newCOSStorage(s Snapshot) *cosStorage {
	u, _ := url.Parse(s.COSBucketURL)
	client := cos.NewClient(&cos.BaseURL{BucketURL: u}, &http.Client{
		Timeout:       60 * time.Second,
		Transport:     &cos.AuthorizationTransport{SecretID: s.COSSecretID, SecretKey: s.COSSecretKey},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	return &cosStorage{client: client, snapshot: s}
}

func (s *cosStorage) Put(ctx context.Context, obj Object, raw []byte) error {
	headers := http.Header{}
	headers.Set("x-cos-meta-sha256", obj.SHA256)
	// LHCOS 的默认存储类型由服务端决定，此处省略 StorageClass。
	putResponse, err := s.client.Object.Put(ctx, obj.Key, bytes.NewReader(raw), &cos.ObjectPutOptions{ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: obj.MIME, ContentLength: obj.Bytes, XCosMetaXXX: &headers}})
	if err != nil {
		return cosFailure("UPLOAD_FAILED", "对象存储上传失败，暂存图片已保留", putResponse, err)
	}
	response, err := s.client.Object.Head(ctx, obj.Key, nil)
	if err != nil {
		return cosFailure("UPLOAD_VERIFY_FAILED", "对象存储元数据校验失败", response, err)
	}
	if response.Body != nil {
		_ = response.Body.Close()
	}
	size, err := strconv.ParseInt(response.Header.Get("Content-Length"), 10, 64)
	if err != nil || size != obj.Bytes || response.Header.Get("x-cos-meta-sha256") != obj.SHA256 {
		return fail("UPLOAD_VERIFY_FAILED", "对象长度或摘要元数据不一致")
	}
	return nil
}

// Get 通过任务固定的COS连接执行私有读取，下载正文经过长度与SHA256校验。
func (s *cosStorage) Get(ctx context.Context, obj Object) ([]byte, error) {
	if !validObjectKey(obj.Key) || obj.Bytes < 1 || obj.Bytes > maxImageBytes {
		return nil, fail("OBJECT_READ_FAILED", "对象标识或长度无效")
	}
	response, err := s.client.Object.Get(ctx, obj.Key, nil)
	if err != nil {
		return nil, cosFailure("OBJECT_READ_FAILED", "私有对象读取失败", response, err)
	}
	defer response.Body.Close()
	return readObjectBytes(response.Body, obj)
}

func cosFailure(code, message string, response *cos.Response, err error) *Error {
	status, upstreamCode, requestID := 0, "", ""
	if response != nil && response.Response != nil {
		status = response.StatusCode
		requestID = response.Header.Get("x-cos-request-id")
	}
	var upstream *cos.ErrorResponse
	if errors.As(err, &upstream) {
		upstreamCode = upstream.Code
		if upstream.RequestID != "" {
			requestID = upstream.RequestID
		}
		if upstream.Response != nil {
			status = upstream.Response.StatusCode
		}
	}
	if status != 0 {
		message += "（" + safeDiagnostic(status, upstreamCode, requestID) + "）"
	}
	return fail(code, message)
}

// 图片正文允许浏览器私有缓存五小时；签名有效期仍独立控制新网络请求。
const imageCacheControl = "private, max-age=18000"

func (s *cosStorage) Sign(ctx context.Context, obj Object, expires time.Time) (string, error) {
	query := url.Values{"response-cache-control": {imageCacheControl}}
	u, err := s.client.Object.GetPresignedURL(ctx, http.MethodGet, obj.Key, s.snapshot.COSSecretID, s.snapshot.COSSecretKey, time.Until(expires), &cos.PresignedURLOptions{Query: &query})
	if err != nil {
		return "", fail("SIGNING_FAILED", "对象授权链接生成失败")
	}
	return u.String(), nil
}

func (s *cosStorage) SignWithDisposition(ctx context.Context, obj Object, expires time.Time, disposition string) (string, error) {
	query := url.Values{"response-content-disposition": {disposition}, "response-cache-control": {imageCacheControl}}
	u, err := s.client.Object.GetPresignedURL(ctx, http.MethodGet, obj.Key, s.snapshot.COSSecretID, s.snapshot.COSSecretKey, time.Until(expires), &cos.PresignedURLOptions{Query: &query})
	if err != nil {
		return "", fail("SIGNING_FAILED", "媒体授权链接生成失败")
	}
	return u.String(), nil
}

func (s *Service) storage(snapshot Snapshot) objectStorage {
	if s.storageOverride != nil {
		return s.storageOverride(snapshot)
	}
	if snapshot.StorageMode == "cos" {
		return newCOSStorage(snapshot)
	}
	return &mockStorage{root: filepath.Join(s.cfg.DataDir, "objects"), publicURL: snapshot.ObjectPublicURL, key: s.cfg.MasterKey}
}

// ObjectHandler 提供独立端口私有对象读取，签名包含对象与过期时间。
func (s *Service) ObjectHandler() http.Handler {
	m := &mockStorage{root: filepath.Join(s.cfg.DataDir, "objects"), publicURL: s.cfg.Snapshot.ObjectPublicURL, key: s.cfg.MasterKey}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin != "" && origin != s.cfg.CORSOrigin {
			writeError(w, http.StatusForbidden, fail("ORIGIN_DENIED", "来源未获授权"))
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Type")
		}
		if r.Method == http.MethodOptions {
			method := r.Header.Get("Access-Control-Request-Method")
			if method != "GET" && method != "HEAD" {
				writeError(w, http.StatusMethodNotAllowed, fail("METHOD_NOT_ALLOWED", "只支持GET和HEAD"))
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, fail("METHOD_NOT_ALLOWED", "只支持GET和HEAD"))
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/objects/")
		if !strings.HasPrefix(r.URL.Path, "/objects/") || !validObjectKey(key) {
			writeError(w, http.StatusNotFound, fail("OBJECT_NOT_FOUND", "对象不存在"))
			return
		}
		query := r.URL.Query()
		expiry := query.Get("expires")
		expires, err := strconv.ParseInt(expiry, 10, 64)
		provided, decodeErr := hex.DecodeString(query.Get("signature"))
		disposition := query.Get("response-content-disposition")
		expected, _ := hex.DecodeString(m.signatureWithDisposition(key, expiry, disposition))
		if err != nil || decodeErr != nil || len(query["expires"]) != 1 || len(query["signature"]) != 1 || !hmac.Equal(provided, expected) || time.Now().Unix() >= expires {
			writeError(w, http.StatusForbidden, fail("SIGNATURE_INVALID", "对象授权无效或已过期"))
			return
		}
		// 对象目录只由上传器写入；逐层拒绝符号链接，保持读取范围固定。
		file := m.root
		for _, part := range strings.Split(key, "/") {
			file = filepath.Join(file, part)
			info, err := os.Lstat(file)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				writeError(w, http.StatusNotFound, fail("OBJECT_NOT_FOUND", "对象不存在"))
				return
			}
		}
		f, err := os.Open(file)
		if err != nil {
			writeError(w, http.StatusNotFound, fail("OBJECT_NOT_FOUND", "对象不存在"))
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, http.StatusNotFound, fail("OBJECT_NOT_FOUND", "对象不存在"))
			return
		}
		mime := "image/jpeg"
		if strings.HasSuffix(key, ".png") {
			mime = "image/png"
		}
		if strings.HasSuffix(key, ".webp") {
			mime = "image/webp"
		}
		if strings.HasSuffix(key, ".json") {
			mime = "application/json"
		}
		w.Header().Set("Content-Type", mime)
		if disposition != "" {
			w.Header().Set("Content-Disposition", disposition)
		}
		if disposition == "" && (strings.HasPrefix(filepath.Base(key), "original.") || strings.HasSuffix(key, "/poster-v1.png")) {
			w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(key)+`"`)
		}
		http.ServeContent(w, r, filepath.Base(file), info.ModTime(), f)
	})
}
