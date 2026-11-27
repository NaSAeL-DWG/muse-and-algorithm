// probe 用固定安全素材检查供应商能力，只输出脱敏的能力结论。
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"image"
	"image/color"
	"image/png"
	"os"
	"strconv"
	"strings"
	"time"

	"ai-gallery/backend/internal/ai"
)

type result struct {
	Capability   string `json:"capability"`
	Model        string `json:"model"`
	Format       string `json:"format,omitempty"`
	OK           bool   `json:"ok"`
	Verdict      string `json:"verdict,omitempty"`
	Code         string `json:"code,omitempty"`
	HTTPStatus   int    `json:"httpStatus,omitempty"`
	Retryable    bool   `json:"retryable,omitempty"`
	Unknown      bool   `json:"unknown,omitempty"`
	ProviderCode string `json:"providerCode,omitempty"`
	ProviderType string `json:"providerType,omitempty"`
	Reason       string `json:"reason,omitempty"`
	LatencyMS    int64  `json:"latencyMs"`
}

func main() {
	envPath := flag.String("env", "../.env", "仅后端读取的环境文件")
	model := flag.String("model", "gemini-3.5-flash-lite", "实际能力测试模型")
	format := flag.String("format", "JSON_SCHEMA", "明确选择JSON_SCHEMA或JSON_OBJECT")
	imagePath := flag.String("image", "", "可选的原创安全抽象图片路径")
	generation := flag.Bool("generation", true, "执行一次images/generations能力探测")
	only := flag.String("only", "all", "探测范围all、text或vision；generation由独立开关控制")
	flag.Parse()
	values, err := readEnv(*envPath)
	if err != nil {
		emit(result{Capability: "config", Code: "ENV_READ_FAILED"})
		os.Exit(1)
	}
	timeout := 45 * time.Second
	if millis, err := strconv.Atoi(values["VITE_AI_TIMEOUT_MS"]); err == nil && millis > 0 && millis <= 60000 {
		timeout = time.Duration(millis) * time.Millisecond
	}
	cfg := ai.Config{BaseURL: values["VITE_AI_BASE_URL"], APIKey: values["VITE_AI_API_KEY"], Model: *model, Timeout: timeout, ResponseFormat: *format}
	if cfg.BaseURL == "" || cfg.APIKey == "" {
		emit(result{Capability: "config", Code: "ENV_CONFIG_MISSING"})
		os.Exit(1)
	}
	// 模型由显式参数覆盖，环境文件中的默认模型不会改变用户指定的测试目标。
	emit(result{Capability: "config", Model: *model, Format: *format, OK: true})
	started := time.Now()
	var decision ai.Decision
	if *only == "all" || *only == "text" {
		decision, err = ai.Moderate(context.Background(), cfg, "校园图书馆窗边摆着鲜花，夕阳映在书页上。", nil)
		report("text_structured", cfg, started, decision, err)
	}
	raw := sampleImage()
	if *imagePath != "" {
		if raw, err = os.ReadFile(*imagePath); err != nil {
			emit(result{Capability: "vision_structured", Code: "FIXTURE_READ_FAILED"})
			os.Exit(1)
		}
	}
	if *only == "all" || *only == "vision" {
		started = time.Now()
		decision, err = ai.Moderate(context.Background(), cfg, "这是一张自制抽象色块测试图，请检查实际画面。", raw)
		report("vision_structured", cfg, started, decision, err)
	}
	if *generation {
		started = time.Now()
		_, _, err = ai.Generate(context.Background(), cfg, "Create a simple abstract image of teal and gold circles on a cream background. No people, no text.")
		report("images_generation", cfg, started, ai.Decision{}, err)
	}
}

func report(capability string, cfg ai.Config, started time.Time, decision ai.Decision, err error) {
	item := result{Capability: capability, Model: cfg.Model, Format: cfg.ResponseFormat, OK: err == nil, LatencyMS: time.Since(started).Milliseconds(), Verdict: decision.Verdict}
	if err != nil {
		item.Code = "CALL_FAILED"
		var classified *ai.CallError
		if errors.As(err, &classified) {
			item.Code = classified.Code
			item.HTTPStatus = classified.HTTPStatus
			item.Retryable = classified.Retryable
			item.Unknown = classified.Unknown
			item.ProviderCode = classified.ProviderCode
			item.ProviderType = classified.ProviderType
			item.Reason = classified.Detail
		}
	}
	emit(item)
}
func emit(value result) { _ = json.NewEncoder(os.Stdout).Encode(value) }

func readEnv(name string) (map[string]string, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	values := map[string]string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
			value = value[1 : len(value)-1]
		}
		switch key {
		case "VITE_AI_BASE_URL", "VITE_AI_API_KEY", "VITE_AI_TIMEOUT_MS":
			values[key] = value
		}
	}
	return values, scanner.Err()
}
func sampleImage() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			shade := color.NRGBA{R: 247, G: 244, B: 239, A: 255}
			if x > 8 && x < 24 && y > 8 && y < 24 {
				shade = color.NRGBA{R: 30, G: 100, B: 90, A: 255}
			}
			img.SetNRGBA(x, y, shade)
		}
	}
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}
