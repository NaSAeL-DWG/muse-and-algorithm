// Package media 管理私有图片、派生图和经过检查的本地图片池。
package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	MaxImageBytes     = 20 << 20
	MaxImagePixels    = 40_000_000
	MaxImageDimension = 8192
)

// Error 仅暴露稳定错误码，避免本机路径和远端签名 URL 进入响应。
type Error struct{ Code string }

func (e *Error) Error() string  { return e.Code }
func failure(code string) error { return &Error{Code: code} }

// Asset 的路径均为相对 Root 的存储 key；访问权限由业务层判定。
type Asset struct {
	RemoteID       string          `json:"remoteId,omitempty"`
	RemoteManifest json.RawMessage `json:"remoteManifest,omitempty"`
	ID             string          `json:"id"`
	OriginalPath   string          `json:"originalPath"`
	DisplayPath    string          `json:"displayPath"`
	ThumbnailPath  string          `json:"thumbnailPath"`
	SHA256         string          `json:"sha256"`
	Width          int             `json:"width"`
	Height         int             `json:"height"`
	MIME           string          `json:"mime"`
	CreatedAt      time.Time       `json:"createdAt"`
}

type Service struct{ Root string }

// FileExtension 按实际媒体类型提供下载扩展名。
func FileExtension(mime string) string {
	switch mime {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	default:
		return "bin"
	}
}

// Decode 在分配像素内存之前验证字节数、格式、长宽与像素总量。
func Decode(raw []byte) (image.Image, string, error) {
	if len(raw) == 0 || len(raw) > MaxImageBytes {
		return nil, "", failure("IMAGE_SIZE_LIMIT")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", failure("INVALID_IMAGE")
	}
	if format != "jpeg" && format != "png" && format != "webp" {
		return nil, "", failure("UNSUPPORTED_IMAGE")
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxImageDimension || cfg.Height > MaxImageDimension || int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return nil, "", failure("IMAGE_DIMENSION_LIMIT")
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(raw))
	if err != nil || decodedFormat != format {
		return nil, "", failure("INVALID_IMAGE")
	}
	if format == "jpeg" {
		img = orient(img, exifOrientation(raw))
	}
	return img, "image/" + format, nil
}

// Save 将完整图片集原子转入私有 assets 目录，失败的暂存集保留待归档。
func (s Service) Save(ctx context.Context, raw []byte) (asset Asset, err error) {
	if err = ctx.Err(); err != nil {
		return asset, err
	}
	img, mime, err := Decode(raw)
	if err != nil {
		return asset, err
	}
	id := rand.Text()
	ext := strings.TrimPrefix(mime, "image/")
	if ext == "jpeg" {
		ext = "jpg"
	}
	derivativeExt := "jpg"
	if hasAlpha(img) {
		derivativeExt = "png"
	}
	hash := sha256.Sum256(raw)
	asset = Asset{
		ID:            id,
		OriginalPath:  path.Join("assets", id, "original."+ext),
		DisplayPath:   path.Join("assets", id, "display."+derivativeExt),
		ThumbnailPath: path.Join("assets", id, "thumbnail."+derivativeExt),
		SHA256:        hex.EncodeToString(hash[:]),
		Width:         img.Bounds().Dx(),
		Height:        img.Bounds().Dy(),
		MIME:          mime,
		CreatedAt:     time.Now().UTC(),
	}
	stage := filepath.Join(s.Root, "staging", id)
	if err = os.MkdirAll(stage, 0700); err != nil {
		return asset, failure("MEDIA_WRITE_FAILED")
	}
	defer func() {
		if err != nil {
			// 保留失败集合的标识，归档任务据此定位未关联的媒体。
			_ = writeJSON(filepath.Join(stage, "failure.json"), map[string]string{"assetId": id, "code": "MEDIA_WRITE_FAILED", "createdAt": asset.CreatedAt.Format(time.RFC3339Nano)})
		}
	}()
	if err = writeFile(filepath.Join(stage, "original."+ext), raw); err != nil {
		return asset, err
	}
	for _, item := range []struct {
		name string
		edge int
	}{{"display", 1600}, {"thumbnail", 480}} {
		if err = ctx.Err(); err != nil {
			return asset, err
		}
		var out bytes.Buffer
		resized := resize(img, item.edge)
		if derivativeExt == "png" {
			err = png.Encode(&out, resized)
		} else {
			err = jpeg.Encode(&out, resized, &jpeg.Options{Quality: 90})
		}
		if err != nil {
			return asset, failure("IMAGE_ENCODE_FAILED")
		}
		if err = writeFile(filepath.Join(stage, item.name+"."+derivativeExt), out.Bytes()); err != nil {
			return asset, err
		}
	}
	if err = writeJSON(filepath.Join(stage, "asset.json"), asset); err != nil {
		return asset, err
	}
	if err = os.MkdirAll(filepath.Join(s.Root, "assets"), 0700); err != nil {
		return asset, failure("MEDIA_WRITE_FAILED")
	}
	if err = os.Rename(stage, filepath.Join(s.Root, "assets", id)); err != nil {
		return asset, failure("MEDIA_WRITE_FAILED")
	}
	return asset, nil
}

// Path 校验业务层已授权的 key，并拒绝穿越、平台分隔符和符号链接。
func (s Service) Path(key string) (string, error) {
	parts := strings.Split(key, "/")
	if strings.ContainsAny(key, "\\\x00:") || path.Clean(key) != key {
		return "", failure("INVALID_STORAGE_KEY")
	}
	validLayout := len(parts) == 3 && parts[0] == "assets" || len(parts) == 5 && parts[0] == "archive" || len(parts) == 6 && parts[0] == "archive" && parts[3] == "retired"
	if !validLayout {
		return "", failure("INVALID_STORAGE_KEY")
	}
	for _, part := range parts[1 : len(parts)-1] {
		if !safeID(part) {
			return "", failure("INVALID_STORAGE_KEY")
		}
	}
	switch parts[len(parts)-1] {
	case "original.jpg", "original.png", "original.webp", "display.jpg", "display.png", "thumbnail.jpg", "thumbnail.png", "asset.json":
	default:
		return "", failure("INVALID_STORAGE_KEY")
	}
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return "", failure("INVALID_STORAGE_KEY")
	}
	resolved := root
	for _, part := range parts {
		resolved = filepath.Join(resolved, part)
		info, err := os.Lstat(resolved)
		if err != nil {
			return "", failure("MEDIA_NOT_FOUND")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", failure("INVALID_STORAGE_KEY")
		}
	}
	return resolved, nil
}

func safeID(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// Read 读取已授权的私有存储 key，业务层仍需校验活动和作品状态。
func (s Service) Read(ctx context.Context, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	resolved, err := s.Path(key)
	if err != nil {
		return nil, "", err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, "", failure("MEDIA_READ_FAILED")
	}
	_, mime, err := Decode(raw)
	return raw, mime, err
}

type PoolReview struct {
	Allowed       bool      `json:"allowed"`
	CheckedBy     string    `json:"checkedBy"`
	Method        string    `json:"method"`
	PolicyVersion string    `json:"policyVersion"`
	Reason        string    `json:"reason"`
	CheckedAt     time.Time `json:"checkedAt"`
}
type PoolItem struct {
	Asset  Asset      `json:"asset"`
	Review PoolReview `json:"review"`
}

// RegisterPool 保存图片并登记其预先检查结果，只有明确通过的素材进入抽样池。
func (s Service) RegisterPool(ctx context.Context, raw []byte, review PoolReview) (Asset, error) {
	if err := validateReview(review); err != nil {
		return Asset{}, err
	}
	asset, err := s.Save(ctx, raw)
	if err != nil {
		return asset, err
	}
	return asset, s.AddToPool(ctx, asset, review)
}

func validateReview(review PoolReview) error {
	if !review.Allowed || strings.TrimSpace(review.CheckedBy) == "" || strings.TrimSpace(review.Method) == "" || strings.TrimSpace(review.PolicyVersion) == "" || strings.TrimSpace(review.Reason) == "" || review.CheckedAt.IsZero() {
		return failure("POOL_REVIEW_REQUIRED")
	}
	return nil
}

// AddToPool 登记已有私有素材，同时核对清单和原图摘要。
func (s Service) AddToPool(ctx context.Context, asset Asset, review PoolReview) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateReview(review); err != nil {
		return err
	}
	stored, err := s.loadAsset(asset.ID)
	if err != nil {
		return err
	}
	if stored.SHA256 != asset.SHA256 {
		return failure("MEDIA_HASH_MISMATCH")
	}
	raw, _, err := s.Read(ctx, stored.OriginalPath)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(raw)
	if hex.EncodeToString(hash[:]) != stored.SHA256 {
		return failure("MEDIA_HASH_MISMATCH")
	}
	if err := os.MkdirAll(filepath.Join(s.Root, "pool"), 0700); err != nil {
		return failure("MEDIA_WRITE_FAILED")
	}
	// 素材检查记录保持不可变，新的检查使用新的素材条目。
	return writeJSON(filepath.Join(s.Root, "pool", asset.ID+".json"), PoolItem{Asset: stored, Review: review})
}

func (s Service) loadAsset(id string) (Asset, error) {
	if !safeID(id) {
		return Asset{}, failure("INVALID_STORAGE_KEY")
	}
	resolved, err := s.Path(path.Join("assets", id, "asset.json"))
	if err != nil {
		return Asset{}, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return Asset{}, failure("MEDIA_READ_FAILED")
	}
	var asset Asset
	if json.Unmarshal(raw, &asset) != nil || asset.ID != id {
		return Asset{}, failure("INVALID_ASSET_MANIFEST")
	}
	return asset, nil
}

// ListPool 仅列出具有完整通过记录且仍与私有清单一致的素材。
func (s Service) ListPool(ctx context.Context) ([]PoolItem, error) {
	items := []PoolItem{}
	entries, err := os.ReadDir(filepath.Join(s.Root, "pool"))
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, failure("MEDIA_READ_FAILED")
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.Root, "pool", entry.Name()))
		if err != nil {
			return nil, failure("MEDIA_READ_FAILED")
		}
		var item PoolItem
		if json.Unmarshal(raw, &item) != nil || validateReview(item.Review) != nil || item.Asset.ID+".json" != entry.Name() {
			return nil, failure("INVALID_POOL_MANIFEST")
		}
		stored, err := s.loadAsset(item.Asset.ID)
		if err != nil || stored.SHA256 != item.Asset.SHA256 {
			return nil, failure("INVALID_POOL_MANIFEST")
		}
		item.Asset = stored
		items = append(items, item)
	}
	return items, nil
}

// Pick 使用系统随机源抽取已检查图片，读取时再次核对原图摘要。
func (s Service) Pick(ctx context.Context) ([]byte, string, error) {
	items, err := s.ListPool(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(items) == 0 {
		return nil, "", failure("POOL_EMPTY")
	}
	index, err := rand.Int(rand.Reader, big.NewInt(int64(len(items))))
	if err != nil {
		return nil, "", failure("RANDOM_FAILED")
	}
	item := items[index.Int64()]
	raw, mime, err := s.Read(ctx, item.Asset.OriginalPath)
	if err != nil {
		return nil, "", err
	}
	hash := sha256.Sum256(raw)
	if hex.EncodeToString(hash[:]) != item.Asset.SHA256 {
		return nil, "", failure("MEDIA_HASH_MISMATCH")
	}
	return raw, mime, nil
}

func writeFile(name string, raw []byte) error {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return failure("MEDIA_WRITE_FAILED")
	}
	_, writeErr := file.Write(raw)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return failure("MEDIA_WRITE_FAILED")
	}
	return nil
}
func writeJSON(name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return failure("INVALID_MEDIA_MANIFEST")
	}
	return writeFile(name, append(raw, '\n'))
}

func hasAlpha(img image.Image) bool {
	if opaque, ok := img.(interface{ Opaque() bool }); ok {
		return !opaque.Opaque()
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			_, _, _, a := img.At(x, y).RGBA()
			if a != 65535 {
				return true
			}
		}
	}
	return false
}
func resize(img image.Image, edge int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= edge && h <= edge {
		return img
	}
	if w >= h {
		h = max(1, h*edge/w)
		w = edge
	} else {
		w = max(1, w*edge/h)
		h = edge
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(out, out.Bounds(), img, b, draw.Src, nil)
	return out
}

func orient(img image.Image, orientation uint16) image.Image {
	if orientation < 2 || orientation > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	ow, oh := w, h
	if orientation >= 5 {
		ow, oh = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, ow, oh))
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			var sx, sy int
			switch orientation {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			out.Set(x, y, color.NRGBAModel.Convert(img.At(b.Min.X+sx, b.Min.Y+sy)))
		}
	}
	return out
}

// 校验每个 APP1/TIFF 偏移后读取 EXIF Orientation；其余元数据不进入派生图。
func exifOrientation(raw []byte) uint16 {
	if len(raw) < 4 || raw[0] != 0xff || raw[1] != 0xd8 {
		return 1
	}
	for p := 2; p+4 <= len(raw); {
		if raw[p] != 0xff {
			return 1
		}
		marker := raw[p+1]
		p += 2
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker == 0x00 || marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		n := int(raw[p])<<8 | int(raw[p+1])
		if n < 2 || p+n > len(raw) {
			return 1
		}
		segment := raw[p+2 : p+n]
		p += n
		if marker != 0xe1 || len(segment) < 14 || string(segment[:6]) != "Exif\x00\x00" {
			continue
		}
		tiff := segment[6:]
		little := string(tiff[:2]) == "II"
		if !little && string(tiff[:2]) != "MM" {
			return 1
		}
		u16 := func(i int) uint16 {
			if little {
				return uint16(tiff[i]) | uint16(tiff[i+1])<<8
			}
			return uint16(tiff[i])<<8 | uint16(tiff[i+1])
		}
		u32 := func(i int) uint32 {
			if little {
				return uint32(tiff[i]) | uint32(tiff[i+1])<<8 | uint32(tiff[i+2])<<16 | uint32(tiff[i+3])<<24
			}
			return uint32(tiff[i])<<24 | uint32(tiff[i+1])<<16 | uint32(tiff[i+2])<<8 | uint32(tiff[i+3])
		}
		if u16(2) != 42 {
			return 1
		}
		off := uint64(u32(4))
		if off+2 > uint64(len(tiff)) {
			return 1
		}
		count := int(u16(int(off)))
		for i := 0; i < count; i++ {
			pos := int(off) + 2 + i*12
			if pos+12 > len(tiff) {
				return 1
			}
			if u16(pos) == 0x0112 && u16(pos+2) == 3 && u32(pos+4) == 1 {
				return u16(pos + 8)
			}
		}
	}
	return 1
}
