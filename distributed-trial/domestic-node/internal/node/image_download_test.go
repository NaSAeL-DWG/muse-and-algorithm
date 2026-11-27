package node

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestImageDownloadUsesApplicationUserAgent(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() == "Go-http-client/1.1" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("blocked by firewall"))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tinyPNG())
	}))
	defer cdn.Close()
	target, _ := url.Parse(cdn.URL)
	raw, err := downloadRemoteImage(context.Background(), cdn.URL+"/qr.png", true, []string{target.Host}, time.Second)
	if err != nil || !bytes.Equal(raw, tinyPNG()) {
		t.Fatalf("CDN拒绝Go默认User-Agent后二维码下载失败: %v", err)
	}
}

func TestImageDialFallsBackToValidatedAddresses(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(map[bool]string{false: "first-unreachable", true: "first-stalled"}[stalled], func(t *testing.T) {
			lookup := func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("2001:4860:4860::8888")}, {IP: net.ParseIP("8.8.8.8")}}, nil
			}
			var attempts []string
			var lock sync.Mutex
			var peer net.Conn
			dial := func(ctx context.Context, network, address string) (net.Conn, error) {
				lock.Lock()
				attempts = append(attempts, address)
				lock.Unlock()
				if strings.HasPrefix(address, "[") {
					if stalled {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return nil, errors.New("IPv6 route unavailable")
				}
				client, server := net.Pipe()
				peer = server
				return client, nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			connection, err := dialImageAddress(ctx, "tcp", "cdn.example:443", false, lookup, dial)
			if connection != nil {
				_ = connection.Close()
			}
			if peer != nil {
				_ = peer.Close()
			}
			if err != nil {
				t.Fatalf("首地址不可达时没有使用已校验的后续地址: %v", err)
			}
			lock.Lock()
			defer lock.Unlock()
			if len(attempts) != 2 || attempts[1] != "8.8.8.8:443" {
				t.Fatalf("连接没有固定到已校验地址: %+v", attempts)
			}
		})
	}
}

func TestImageDialRejectsAnyPrivateDNSAddress(t *testing.T) {
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("127.0.0.1")}}, nil
	}
	calls := 0
	_, err := dialImageAddress(context.Background(), "tcp", "cdn.example:443", false, lookup, func(context.Context, string, string) (net.Conn, error) {
		calls++
		return nil, errors.New("must not connect")
	})
	if err == nil || calls != 0 {
		t.Fatal("混合公私网DNS结果仍建立了连接")
	}
}

func TestImageDownloadDecompressesAndChecksTLS(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		_, _ = writer.Write(tinyPNG())
		_ = writer.Close()
	}))
	defer cdn.Close()
	target, _ := url.Parse(cdn.URL)
	raw, err := downloadRemoteImage(context.Background(), cdn.URL, true, []string{target.Host}, time.Second)
	if err != nil || !bytes.Equal(raw, tinyPNG()) {
		t.Fatalf("压缩响应或实际图片格式校验失败: %v", err)
	}
	untrusted := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(tinyPNG()) }))
	defer untrusted.Close()
	target, _ = url.Parse(untrusted.URL)
	if _, err := downloadRemoteImage(context.Background(), untrusted.URL, true, []string{target.Host}, time.Second); err == nil {
		t.Fatal("图片下载接受了不可信TLS证书")
	}
}

func TestFormalPosterReadsCDNWithoutImport(t *testing.T) {
	s := newTestService(t, posterConfig(t))
	asset := uploadFormalAsset(t, s, "cdn-poster-art", "POOL", "", tinyPNG())
	var downloads atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		if r.UserAgent() != "MuseAlgorithmMedia/1.0" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tinyPNG())
	}))
	defer cdn.Close()
	input := FormalPosterInput{AssetID: asset.ID, ContentVersion: 1, ActivityID: "cdn-activity", ActivityName: "校园沙龙", Title: "植物与光", Nickname: "小缪斯", Prompt: "想象继续生长", CollectionNumber: "ART-CDN-1", Source: "FALLBACK", QRURL: cdn.URL + "/first.png", AllowHTTP: true, QRVersion: "1"}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/cdn-poster-one", input), http.StatusAccepted)
	s.Start(context.Background())
	first := awaitPoster(t, s, "cdn-poster-one", "READY")
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/cdn-poster-one", input), http.StatusAccepted)
	if downloads.Load() != 1 {
		t.Fatal("相同版本海报重复读取了CDN二维码")
	}
	var assets int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM remote_assets`).Scan(&assets); err != nil || assets != 1 {
		t.Fatalf("瞬态CDN二维码创建了独立媒体资产: count=%d err=%v", assets, err)
	}
	input.QRURL = cdn.URL + "/second.png"
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/cdn-poster-one", input), http.StatusConflict)
	if downloads.Load() != 1 {
		t.Fatal("版本冲突海报触发了CDN读取")
	}
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/cdn-poster-two", input), http.StatusAccepted)
	second := awaitPoster(t, s, "cdn-poster-two", "READY")
	if downloads.Load() != 2 || first.Object.Key == second.Object.Key {
		t.Fatal("CDN地址未参与版本化海报身份")
	}
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM remote_assets`).Scan(&assets); err != nil || assets != 1 {
		t.Fatal("海报渲染登记了CDN二维码资产")
	}
	input.AllowHTTP = false
	requireStatus(t, requestHTTP(s, http.MethodPut, "/internal/v1/posters/cdn-plain-http", input), http.StatusBadRequest)
}
