package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/webp"
)

const maxImageBytes = 20 << 20

// decodeImage 完整解码受限图片，原图与派生图都经过此检查。
func decodeImage(raw []byte) (image.Image, string, error) {
	if len(raw) == 0 || len(raw) > maxImageBytes {
		return nil, "", fail("IMAGE_SIZE_LIMIT", "图片大小超出限制")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", fail("INVALID_IMAGE", "图片格式或内容无效")
	}
	if format != "jpeg" && format != "png" && format != "webp" {
		return nil, "", fail("INVALID_IMAGE", "只支持JPEG、PNG和WebP")
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 || int64(cfg.Width)*int64(cfg.Height) > 40_000_000 {
		return nil, "", fail("IMAGE_DIMENSION_LIMIT", "图片尺寸超出限制")
	}
	// 同时校验容器结束标记，拒绝只有可读头部及部分像素的截断文件。
	if format == "jpeg" && (len(raw) < 4 || !bytes.HasSuffix(raw, []byte{0xff, 0xd9})) {
		return nil, "", fail("INVALID_IMAGE", "JPEG图片不完整")
	}
	if format == "png" && (len(raw) < 12 || !bytes.Equal(raw[len(raw)-12:], []byte{0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82})) {
		return nil, "", fail("INVALID_IMAGE", "PNG图片不完整")
	}
	if format == "webp" && (len(raw) < 12 || int64(binary.LittleEndian.Uint32(raw[4:8]))+8 != int64(len(raw))) {
		return nil, "", fail("INVALID_IMAGE", "WebP图片不完整")
	}
	img, decoded, err := image.Decode(bytes.NewReader(raw))
	if err != nil || decoded != format {
		return nil, "", fail("INVALID_IMAGE", "图片解码失败")
	}
	return img, "image/" + format, nil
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

// prepareStage 先持久化整套图片，随后才允许进入可重试上传阶段。
func prepareStage(root string, r *record, s Snapshot, raw []byte) (*Manifest, error) {
	img, mime, err := decodeImage(raw)
	if err != nil {
		return nil, err
	}
	originalBounds := img.Bounds()
	if mime == "image/jpeg" {
		img = applyOrientation(img, exifOrientation(raw))
	}
	ext := strings.TrimPrefix(mime, "image/")
	if ext == "jpeg" {
		ext = "jpg"
	}
	derivedExt := "jpg"
	if hasAlpha(img) {
		derivedExt = "png"
	}
	bucket, region := s.COSBucket, s.COSRegion
	if s.StorageMode == "mock" {
		bucket = "trial-private-mock"
		region = "local-test"
	}
	manifest := &Manifest{Bucket: bucket, Region: region, Objects: []Object{}}
	for _, variant := range []string{"original", "display", "thumbnail"} {
		data := raw
		variantMIME, variantExt := mime, ext
		width, height := originalBounds.Dx(), originalBounds.Dy()
		if variant != "original" {
			edge := 1600
			if variant == "thumbnail" {
				edge = 480
			}
			resized := resize(img, edge)
			var out bytes.Buffer
			variantExt = derivedExt
			if derivedExt == "png" {
				variantMIME = "image/png"
				err = png.Encode(&out, resized)
			} else {
				variantMIME = "image/jpeg"
				err = jpeg.Encode(&out, resized, &jpeg.Options{Quality: 90})
			}
			if err != nil {
				return nil, fail("IMAGE_ENCODE_FAILED", "派生图片编码失败")
			}
			data = out.Bytes()
			width, height = resized.Bounds().Dx(), resized.Bounds().Dy()
		}
		key := path.Join("activities", r.Request.ActivityID, "artworks", r.Job.ID, variant+"."+variantExt)
		file := filepath.Join(root, "staging", filepath.FromSlash(key))
		if err := writeDurable(file, data); err != nil {
			return nil, fail("STAGING_FAILED", "图片暂存失败")
		}
		hash := sha256.Sum256(data)
		manifest.Objects = append(manifest.Objects, Object{Variant: variant, Key: key, SHA256: hex.EncodeToString(hash[:]), Bytes: int64(len(data)), MIME: variantMIME, Width: width, Height: height})
	}
	return manifest, nil
}

func writeDurable(file string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(raw)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// mockImage 的醒目水印明确标识测试素材，不会被误认为真实生图。
func mockImage(seed string) []byte {
	hash := sha256.Sum256([]byte(seed))
	img := image.NewRGBA(image.Rect(0, 0, 960, 640))
	for y := 0; y < 640; y++ {
		for x := 0; x < 960; x++ {
			v := uint8((x/7 + y/9) % 100)
			img.SetRGBA(x, y, color.RGBA{R: 60 + hash[0]%80 + v/3, G: 80 + hash[1]%80 + v/2, B: 100 + hash[2]%90, A: 255})
		}
	}
	draw.Draw(img, image.Rect(0, 240, 960, 400), image.NewUniform(color.RGBA{R: 245, G: 160, B: 50, A: 255}), image.Point{}, draw.Src)
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.Black), Face: basicfont.Face7x13}
	for y := 270; y < 390; y += 26 {
		d.Dot = fixed.P(90, y)
		d.DrawString("MOCK / TEST MATERIAL ONLY - NOT AN AI GENERATED ARTWORK")
	}
	var out bytes.Buffer
	_ = png.Encode(&out, img)
	return out.Bytes()
}

func poolImage(dir, seed string) ([]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fail("POOL_UNAVAILABLE", "图库目录不可用")
	}
	var files []string
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if entry.Type().IsRegular() && (ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp") {
			files = append(files, entry.Name())
		}
	}
	if len(files) == 0 {
		return nil, fail("POOL_EMPTY", "图库目录没有可用图片")
	}
	hash := sha256.Sum256([]byte(seed))
	file := filepath.Join(dir, files[int(binary.BigEndian.Uint32(hash[:4]))%len(files)])
	info, err := os.Stat(file)
	if err != nil || info.Size() > maxImageBytes {
		return nil, fail("POOL_UNAVAILABLE", "图库文件读取失败或超出限制")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fail("POOL_UNAVAILABLE", "图库文件读取失败")
	}
	return raw, nil
}

func applyOrientation(img image.Image, orientation int) image.Image {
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
			sx, sy := x, y
			switch orientation {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			out.Set(x, y, img.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	return out
}

func exifOrientation(raw []byte) int {
	for offset := 2; offset+4 <= len(raw); {
		if raw[offset] != 0xff {
			break
		}
		marker := raw[offset+1]
		offset += 2
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker == 1 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		n := int(binary.BigEndian.Uint16(raw[offset : offset+2]))
		if n < 2 || offset+n > len(raw) {
			break
		}
		segment := raw[offset+2 : offset+n]
		offset += n
		if marker != 0xe1 || len(segment) < 14 || string(segment[:6]) != "Exif\x00\x00" {
			continue
		}
		tiff := segment[6:]
		var order binary.ByteOrder = binary.BigEndian
		if string(tiff[:2]) == "II" {
			order = binary.LittleEndian
		} else if string(tiff[:2]) != "MM" {
			return 1
		}
		if order.Uint16(tiff[2:4]) != 42 {
			return 1
		}
		off := uint64(order.Uint32(tiff[4:8]))
		if off+2 > uint64(len(tiff)) {
			return 1
		}
		count := int(order.Uint16(tiff[off : off+2]))
		for i := 0; i < count; i++ {
			pos := int(off) + 2 + i*12
			if pos+12 > len(tiff) {
				return 1
			}
			if order.Uint16(tiff[pos:pos+2]) == 0x112 && order.Uint16(tiff[pos+2:pos+4]) == 3 && order.Uint32(tiff[pos+4:pos+8]) == 1 {
				return int(order.Uint16(tiff[pos+8 : pos+10]))
			}
		}
	}
	return 1
}
