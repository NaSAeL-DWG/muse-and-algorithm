package node

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func validateImageTarget(target *url.URL, allowHTTP bool, hosts []string) error {
	if target == nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" || target.Opaque != "" || target.Scheme != "https" && !(allowHTTP && target.Scheme == "http") {
		return fail("IMAGE_URL_NOT_ALLOWED", "图片地址未获授权")
	}
	for _, host := range hosts {
		if strings.EqualFold(strings.TrimSpace(host), target.Host) || strings.EqualFold(strings.TrimSpace(host), target.Hostname()) {
			return nil
		}
	}
	return fail("IMAGE_URL_NOT_ALLOWED", "图片主机未获授权")
}

type imageLookup func(context.Context, string) ([]net.IPAddr, error)
type imageDial func(context.Context, string, string) (net.Conn, error)

func dialImageAddress(ctx context.Context, network, address string, allowHTTP bool, lookup imageLookup, dial imageDial) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := lookup(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("图片主机解析失败")
	}
	for _, address := range addresses {
		ip := address.IP
		if !allowHTTP && (!ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()) {
			return nil, errors.New("图片主机地址受限")
		}
	}
	// 地址全部校验后再建立连接；首地址失败或停滞时继续尝试同次DNS解析结果。
	// 连接始终使用固定IP，HTTP层继续按原主机名验证SNI和TLS证书。
	type outcome struct {
		connection net.Conn
		err        error
	}
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan outcome)
	launch := func(address net.IPAddr) {
		go func() {
			connection, err := dial(dialCtx, network, net.JoinHostPort(address.IP.String(), port))
			select {
			case results <- outcome{connection: connection, err: err}:
			case <-dialCtx.Done():
				if connection != nil {
					_ = connection.Close()
				}
			}
		}()
	}
	launch(addresses[0])
	next, active := 1, 1
	fallback := time.NewTimer(250 * time.Millisecond)
	defer fallback.Stop()
	var lastError error
	for {
		select {
		case <-dialCtx.Done():
			return nil, dialCtx.Err()
		case result := <-results:
			active--
			if result.err == nil {
				return result.connection, nil
			}
			lastError = result.err
			if next < len(addresses) {
				launch(addresses[next])
				next++
				active++
			}
			if active == 0 {
				return nil, lastError
			}
		case <-fallback.C:
			if next < len(addresses) {
				launch(addresses[next])
				next++
				active++
				if next < len(addresses) {
					fallback.Reset(250 * time.Millisecond)
				}
			}
		}
	}
}

// downloadRemoteImage 将DNS校验与连接固定到同一次解析，限制重定向与正文大小。
func downloadRemoteImage(ctx context.Context, address string, allowHTTP bool, hosts []string, timeout time.Duration) ([]byte, error) {
	target, err := url.Parse(address)
	if err != nil || validateImageTarget(target, allowHTTP, hosts) != nil {
		return nil, fail("IMAGE_URL_NOT_ALLOWED", "图片地址未获授权")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return dialImageAddress(ctx, network, address, allowHTTP, net.DefaultResolver.LookupIPAddr, (&net.Dialer{}).DialContext)
	}}
	defer transport.CloseIdleConnections()
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 4 {
			return errors.New("图片重定向超出限制")
		}
		return validateImageTarget(request.URL, allowHTTP, hosts)
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fail("IMAGE_URL_NOT_ALLOWED", "图片地址无效")
	}
	request.Header.Set("User-Agent", "MuseAlgorithmMedia/1.0")
	request.Header.Set("Accept", "image/png, image/jpeg, image/webp")
	response, err := client.Do(request)
	if err != nil {
		return nil, fail("IMAGE_DOWNLOAD_FAILED", "图片下载失败")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxImageBytes {
		return nil, fail("IMAGE_DOWNLOAD_FAILED", "图片响应状态或长度无效")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxImageBytes+1))
	if err != nil {
		return nil, fail("IMAGE_DOWNLOAD_FAILED", "图片正文读取失败")
	}
	if _, _, err = decodeImage(raw); err != nil {
		return nil, err
	}
	return raw, nil
}
