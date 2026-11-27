// 从国内服务器只读检查已生成的测试作品，输出中仅保留脱敏验收事实。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	cos "github.com/tencentyun/cos-go-sdk-v5"
)

type object struct {
	Variant string `json:"variant"`
	Key     string `json:"key"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	MIME    string `json:"mime"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

type manifest struct {
	Bucket  string   `json:"bucket"`
	Region  string   `json:"region"`
	Objects []object `json:"objects"`
}

func headers(h http.Header) map[string]string {
	result := map[string]string{}
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Disposition", "Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers", "Access-Control-Expose-Headers", "Vary", "Server", "X-Cos-Meta-Sha256", "X-Cos-Request-Id"} {
		if value := h.Get(name); value != "" {
			result[name] = value
		}
	}
	return result
}

func tracedContext() (context.Context, *string) {
	remote := ""
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { remote = info.Conn.RemoteAddr().String() }}
	return httptrace.WithClientTrace(context.Background(), trace), &remote
}

func request(client *http.Client, method, address, origin string, preflight bool) (*http.Response, []byte, string, error) {
	ctx, remote := tracedContext()
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return nil, nil, "", errors.New("request construction failed")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if preflight {
		req.Header.Set("Access-Control-Request-Method", "GET")
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, nil, *remote, errors.New("object request failed")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 25<<20))
	if err != nil {
		return nil, nil, *remote, errors.New("object response read failed")
	}
	return response, raw, *remote, nil
}

func digest(raw []byte) string {
	value := sha256.Sum256(raw)
	return hex.EncodeToString(value[:])
}

func errorCode(raw []byte) string {
	var result struct {
		Code string `xml:"Code"`
	}
	_ = xml.Unmarshal(raw, &result)
	return result.Code
}

func run() error {
	if len(os.Args) != 3 {
		return errors.New("usage: verify-cos ENV_FILE JOB_ID")
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		return errors.New("configuration read failed")
	}
	settings := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, found := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if found && !strings.HasPrefix(key, "#") {
			settings[key] = value
		}
	}
	endpoint, err := url.Parse(settings["COS_BUCKET_URL"])
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return errors.New("invalid bucket endpoint")
	}
	// 直接使用服务器 DNS 和 TCP 连接，分别记录实际远端地址。
	transport := &http.Transport{MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	api := func(method, suffix string) ([]byte, error) {
		req, _ := http.NewRequest(method, "http://127.0.0.1:8092/internal/jobs/"+os.Args[2]+suffix, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+settings["TRIAL_NODE_TOKEN"])
		req.Header.Set("Content-Type", "application/json")
		response, callErr := client.Do(req)
		if callErr != nil {
			return nil, errors.New("node API request failed")
		}
		defer response.Body.Close()
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		if readErr != nil || response.StatusCode != 200 {
			return nil, errors.New("node API did not return 200")
		}
		return body, nil
	}
	jobRaw, err := api("GET", "")
	if err != nil {
		return err
	}
	var job struct {
		ID       string   `json:"id"`
		Phase    string   `json:"phase"`
		Manifest manifest `json:"manifest"`
	}
	if json.Unmarshal(jobRaw, &job) != nil || job.Phase != "COMPLETED" || len(job.Manifest.Objects) != 3 {
		return errors.New("test job is not completed with three objects")
	}
	linkRaw, err := api("POST", "/links")
	if err != nil {
		return err
	}
	var links struct {
		URLs map[string]string `json:"urls"`
	}
	if json.Unmarshal(linkRaw, &links) != nil {
		return errors.New("signed link response is invalid")
	}
	sdk := cos.NewClient(&cos.BaseURL{BucketURL: endpoint}, &http.Client{
		Timeout:       30 * time.Second,
		Transport:     &cos.AuthorizationTransport{SecretID: settings["COS_SECRET_ID"], SecretKey: settings["COS_SECRET_KEY"], Transport: transport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	ips, err := net.LookupHost(endpoint.Hostname())
	if err != nil {
		return errors.New("bucket DNS resolution failed")
	}
	report := map[string]any{"checkedAt": time.Now().UTC().Format(time.RFC3339), "jobID": job.ID, "phase": job.Phase, "bucket": job.Manifest.Bucket, "region": job.Manifest.Region, "dns": ips}
	checks := []map[string]any{}
	passed := true
	for _, obj := range job.Manifest.Objects {
		ctx, remote := tracedContext()
		head, headErr := sdk.Object.Head(ctx, obj.Key, nil)
		if headErr != nil || head == nil {
			return errors.New("authenticated object HEAD failed")
		}
		head.Body.Close()
		headOK := head.Header.Get("X-Cos-Meta-Sha256") == obj.SHA256 && head.Header.Get("Content-Length") == strconv.FormatInt(obj.Bytes, 10)
		response, image, getIP, getErr := request(client, "GET", links.URLs[obj.Variant], settings["TRIAL_CORS_ORIGIN"], false)
		if getErr != nil {
			return getErr
		}
		getOK := response.StatusCode == 200 && int64(len(image)) == obj.Bytes && digest(image) == obj.SHA256
		unsigned, _ := url.Parse(links.URLs[obj.Variant])
		unsigned.RawQuery = ""
		denied, deniedRaw, unsignedIP, deniedErr := request(client, "GET", unsigned.String(), "", false)
		if deniedErr != nil {
			return deniedErr
		}
		privateOK := denied.StatusCode == 403
		passed = passed && headOK && getOK && privateOK
		check := map[string]any{"variant": obj.Variant, "bytes": obj.Bytes, "sha256": obj.SHA256, "headStatus": head.StatusCode, "headMetadataMatches": headOK, "headRemote": *remote, "signedGetStatus": response.StatusCode, "signedGetMatches": getOK, "signedGetRemote": getIP, "unsignedGetStatus": denied.StatusCode, "unsignedGetRemote": unsignedIP, "unsignedGetErrorCode": errorCode(deniedRaw), "headers": headers(response.Header)}
		if obj.Variant == "display" {
			preflight, preflightRaw, preflightIP, preflightErr := request(client, "OPTIONS", links.URLs[obj.Variant], settings["TRIAL_CORS_ORIGIN"], true)
			if preflightErr != nil {
				return preflightErr
			}
			check["options"] = map[string]any{"status": preflight.StatusCode, "errorCode": errorCode(preflightRaw), "remote": preflightIP, "headers": headers(preflight.Header)}
		}
		checks = append(checks, check)
	}
	report["objects"] = checks
	manifestKey := path.Dir(job.Manifest.Objects[0].Key) + "/manifest.json"
	ctx, manifestIP := tracedContext()
	stored, err := sdk.Object.Get(ctx, manifestKey, nil)
	if err != nil {
		return errors.New("stored manifest GET failed")
	}
	manifestRaw, err := io.ReadAll(io.LimitReader(stored.Body, 2<<20))
	stored.Body.Close()
	manifestHeadContext, manifestHeadIP := tracedContext()
	manifestHead, headErr := sdk.Object.Head(manifestHeadContext, manifestKey, nil)
	if headErr != nil || manifestHead == nil {
		return errors.New("stored manifest HEAD failed")
	}
	manifestHead.Body.Close()
	var persisted manifest
	manifestOK := err == nil && json.Unmarshal(manifestRaw, &persisted) == nil && reflect.DeepEqual(persisted, job.Manifest) && stored.Header.Get("X-Cos-Meta-Sha256") == digest(manifestRaw) && stored.Header.Get("Content-Length") == strconv.Itoa(len(manifestRaw)) && manifestHead.Header.Get("X-Cos-Meta-Sha256") == digest(manifestRaw) && manifestHead.Header.Get("Content-Length") == strconv.Itoa(len(manifestRaw))
	report["manifest"] = map[string]any{"status": stored.StatusCode, "headStatus": manifestHead.StatusCode, "matches": manifestOK, "bytes": len(manifestRaw), "remote": *manifestIP, "headRemote": *manifestHeadIP}
	passed = passed && manifestOK
	ctx, corsIP := tracedContext()
	corsResult, corsResponse, corsErr := sdk.Bucket.GetCORS(ctx)
	corsReport := map[string]any{"remote": *corsIP}
	if corsResponse != nil {
		corsReport["status"] = corsResponse.StatusCode
		corsReport["headers"] = headers(corsResponse.Header)
	}
	if corsErr == nil {
		corsReport["rules"] = corsResult.Rules
	} else {
		var known *cos.ErrorResponse
		if errors.As(corsErr, &known) {
			corsReport["errorCode"] = known.Code
		}
	}
	report["corsReadOnlyQuery"] = corsReport
	report["storageChecksPassed"] = passed
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		return errors.New("report output failed")
	}
	if !passed {
		return errors.New("one or more storage checks failed")
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		// 原始网络异常可能包含签名 URL，此处仅输出固定诊断语句。
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}
