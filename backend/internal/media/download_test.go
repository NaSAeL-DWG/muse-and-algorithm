package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDownloadAllowlistRedirectAndLimit(t *testing.T) {
	var blockedCalls atomic.Int32
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { blockedCalls.Add(1); _, _ = w.Write(testPNG(2, 2)) }))
	defer blocked.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, strings.Replace(blocked.URL, "127.0.0.1", "localhost", 1), 302)
		case "/large":
			_, _ = w.Write(make([]byte, 1025))
		default:
			_, _ = w.Write(testPNG(2, 2))
		}
	}))
	defer server.Close()
	parsed, _ := url.Parse(server.URL)
	options := DownloadOptions{AllowedHosts: []string{parsed.Host}, AllowHTTP: true}
	if _, mime, err := Download(context.Background(), server.URL, options); err != nil || mime != "image/png" {
		t.Fatalf("下载失败: %s %v", mime, err)
	}
	if _, _, err := Download(context.Background(), server.URL+"/redirect", options); err == nil || blockedCalls.Load() != 0 {
		t.Fatal("重定向绕过host限制")
	}
	options.MaxBytes = 1024
	if _, _, err := Download(context.Background(), server.URL+"/large", options); err == nil {
		t.Fatal("下载限长失效")
	}
	options.AllowHTTP = false
	if _, _, err := Download(context.Background(), server.URL, options); err == nil {
		t.Fatal("未授权HTTP被允许")
	}
	for _, address := range []string{"file:///secret", "https://allowed.example.evil/image", "https://user:pass@allowed.example/image"} {
		if _, _, err := Download(context.Background(), address, DownloadOptions{AllowedHosts: []string{"allowed.example"}}); err == nil {
			t.Fatalf("非法URL被接受: %s", address)
		}
	}
}
