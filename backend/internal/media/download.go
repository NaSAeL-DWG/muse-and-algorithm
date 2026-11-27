package media

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type DownloadOptions struct {
	AllowedHosts []string
	AllowHTTP    bool
	Timeout      time.Duration
	MaxBytes     int64
}

// Download 仅访问显式允许的图片主机，每次重定向均重新校验且不携带供应商凭据。
func Download(ctx context.Context, address string, options DownloadOptions) ([]byte, string, error) {
	target, err := url.Parse(address)
	if err != nil || validateURL(target, options) != nil {
		return nil, "", failure("IMAGE_URL_NOT_ALLOWED")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	limit := options.MaxBytes
	if limit <= 0 || limit > MaxImageBytes {
		limit = MaxImageBytes
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", failure("IMAGE_URL_NOT_ALLOWED")
	}
	client := &http.Client{Transport: http.DefaultTransport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 {
			return failure("IMAGE_REDIRECT_LIMIT")
		}
		return validateURL(req.URL, options)
	}}
	response, err := client.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return nil, "", failure("IMAGE_DOWNLOAD_TIMEOUT")
		}
		return nil, "", failure("IMAGE_DOWNLOAD_FAILED")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "", failure("IMAGE_DOWNLOAD_HTTP_ERROR")
	}
	if response.ContentLength > limit {
		return nil, "", failure("IMAGE_SIZE_LIMIT")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, "", failure("IMAGE_DOWNLOAD_FAILED")
	}
	if int64(len(raw)) > limit {
		return nil, "", failure("IMAGE_SIZE_LIMIT")
	}
	_, mime, err := Decode(raw)
	return raw, mime, err
}

func validateURL(target *url.URL, options DownloadOptions) error {
	if target == nil || target.User != nil || target.Fragment != "" || target.Hostname() == "" || target.Opaque != "" || target.Scheme != "https" && !(target.Scheme == "http" && options.AllowHTTP) {
		return failure("IMAGE_URL_NOT_ALLOWED")
	}
	for _, allowed := range options.AllowedHosts {
		// 配置使用精确 host[:port]；不接受后缀匹配或通配，避免子域绕过。
		if strings.EqualFold(target.Host, strings.TrimSpace(allowed)) {
			return nil
		}
	}
	return failure("IMAGE_URL_NOT_ALLOWED")
}
