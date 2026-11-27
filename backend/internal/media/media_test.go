package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testPNG(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 80, G: 120, B: 160, A: 255})
		}
	}
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}

func TestSavePrivateDerivativesAndPool(t *testing.T) {
	service := Service{Root: t.TempDir()}
	ctx := context.Background()
	asset, err := service.Save(ctx, testPNG(1800, 600))
	if err != nil {
		t.Fatal(err)
	}
	if asset.Width != 1800 || asset.Height != 600 || len(asset.SHA256) != 64 || filepath.IsAbs(asset.OriginalPath) {
		t.Fatalf("图片元数据: %+v", asset)
	}
	for _, test := range []struct {
		key  string
		w, h int
	}{{asset.DisplayPath, 1600, 533}, {asset.ThumbnailPath, 480, 160}, {asset.OriginalPath, 1800, 600}} {
		raw, _, err := service.Read(ctx, test.key)
		if err != nil {
			t.Fatal(err)
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || cfg.Width != test.w || cfg.Height != test.h {
			t.Fatalf("派生尺寸: %+v %v", cfg, err)
		}
	}
	if _, _, err := service.Pick(ctx); err == nil {
		t.Fatal("未经检查素材进入图片池")
	}
	review := PoolReview{Allowed: true, CheckedBy: "test", Method: "curated", PolicyVersion: "salon-v1", Reason: "原创抽象图形，无人物文字", CheckedAt: time.Now().UTC()}
	if err := service.AddToPool(ctx, asset, review); err != nil {
		t.Fatal(err)
	}
	if _, mime, err := service.Pick(ctx); err != nil || mime != "image/png" {
		t.Fatalf("图片池抽取: %s %v", mime, err)
	}
	resolved, _ := service.Path(asset.OriginalPath)
	if err := os.WriteFile(resolved, testPNG(2, 2), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Pick(ctx); err == nil {
		t.Fatal("未检测图片池原图摘要变化")
	}
}

func TestStorageKeyAndReviewValidation(t *testing.T) {
	service := Service{Root: t.TempDir()}
	for _, key := range []string{"../secret", "assets/../original.png", "assets/a/../../secret", "assets/a/original.png\\..", "C:/secret", "assets/a/nope", "assets/a/original.png/other"} {
		if _, err := service.Path(key); err == nil {
			t.Errorf("接受非法key %q", key)
		}
	}
	if _, err := service.RegisterPool(context.Background(), testPNG(2, 2), PoolReview{Allowed: true}); err == nil {
		t.Fatal("缺失检查记录被接受")
	}
	archiveKey := "archive/activity_1/archive_2026.10.18/asset_1/original.png"
	archiveFile := filepath.Join(service.Root, filepath.FromSlash(archiveKey))
	if err := os.MkdirAll(filepath.Dir(archiveFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archiveFile, testPNG(2, 2), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Read(context.Background(), archiveKey); err != nil {
		t.Fatalf("有效归档存储key被拒绝: %v", err)
	}
}

func TestImageLimitsAndSmallTransparentImages(t *testing.T) {
	if _, _, err := Decode([]byte("not image")); err == nil {
		t.Fatal("非法图片被接受")
	}
	raw := testPNG(2, 2)
	binary.BigEndian.PutUint32(raw[16:20], MaxImageDimension+1)
	binary.BigEndian.PutUint32(raw[29:33], crc32.ChecksumIEEE(raw[12:29]))
	if _, _, err := Decode(raw); err == nil {
		t.Fatal("超长图片被接受")
	}
	if _, _, err := Decode(make([]byte, MaxImageBytes+1)); err == nil {
		t.Fatal("超大字节被接受")
	}
	var transparent bytes.Buffer
	_ = png.Encode(&transparent, image.NewNRGBA(image.Rect(0, 0, 7, 5)))
	service := Service{Root: t.TempDir()}
	asset, err := service.Save(context.Background(), transparent.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(asset.DisplayPath) != ".png" {
		t.Fatal("透明图未保留PNG")
	}
	result, _, err := service.Read(context.Background(), asset.DisplayPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(result))
	if cfg.Width != 7 || cfg.Height != 5 {
		t.Fatal("小图被放大")
	}
}

func TestJPEGEXIFOrientation(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	var original bytes.Buffer
	_ = jpeg.Encode(&original, img, nil)
	// APP1中写入小端TIFF的Orientation=6，表示顺时针旋转90度。
	exif := []byte{'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 0x01, 3, 0, 1, 0, 0, 0, 6, 0, 0, 0, 0, 0, 0, 0}
	segment := []byte{0xff, 0xe1, 0, byte(len(exif) + 2)}
	segment = append(segment, exif...)
	raw := append([]byte{}, original.Bytes()[:2]...)
	raw = append(raw, segment...)
	raw = append(raw, original.Bytes()[2:]...)
	decoded, _, err := Decode(raw)
	if err != nil || decoded.Bounds().Dx() != 2 || decoded.Bounds().Dy() != 3 {
		t.Fatalf("EXIF方向未修正: %v", err)
	}
	if exifOrientation([]byte{0xff, 0xd8, 0xff, 0xe1, 0xff, 0xff}) != 1 {
		t.Fatal("损坏EXIF处理异常")
	}
}
