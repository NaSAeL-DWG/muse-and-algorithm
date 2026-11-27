package node

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func loadPosterFont(file string) (*opentype.Font, error) {
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 64<<20 {
		return nil, fail("POSTER_FONT_UNAVAILABLE", "海报中文字体不可用")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fail("POSTER_FONT_UNAVAILABLE", "海报中文字体不可用")
	}
	parsed, err := opentype.Parse(raw)
	if err != nil {
		return nil, fail("POSTER_FONT_UNAVAILABLE", "海报中文字体格式无效")
	}
	return parsed, nil
}

// renderPoster 以固定1200×1600版式排版，用户提示词最多三行，图片保持完整比例。
func renderPoster(art image.Image, request Request, id string, parsed *opentype.Font) ([]byte, error) {
	canvas := image.NewRGBA(image.Rect(0, 0, 1200, 1600))
	fill := func(rect image.Rectangle, value color.RGBA) {
		draw.Draw(canvas, rect, image.NewUniform(value), image.Point{}, draw.Src)
	}
	fill(canvas.Bounds(), color.RGBA{R: 244, G: 242, B: 233, A: 255})
	fill(image.Rect(0, 0, 1200, 150), color.RGBA{R: 28, G: 68, B: 61, A: 255})
	fill(image.Rect(65, 190, 1135, 1260), color.RGBA{R: 255, G: 255, B: 255, A: 255})
	bounds := art.Bounds()
	width, height := 1000, max(1, bounds.Dy()*1000/bounds.Dx())
	if height > 1000 {
		height = 1000
		width = max(1, bounds.Dx()*1000/bounds.Dy())
	}
	x, y := 100+(1000-width)/2, 225+(1000-height)/2
	draw.CatmullRom.Scale(canvas, image.Rect(x, y, x+width, y+height), art, bounds, draw.Over, nil)
	text := func(value string, size float64, x, baseline, width, lineHeight, maxLines int, ink color.RGBA) error {
		face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		if err != nil {
			return fail("POSTER_RENDER_FAILED", "海报文字排版失败")
		}
		defer face.Close()
		drawer := font.Drawer{Dst: canvas, Src: image.NewUniform(ink), Face: face}
		for index, line := range posterTextLines(face, value, width, maxLines) {
			drawer.Dot = fixed.P(x, baseline+index*lineHeight)
			drawer.DrawString(line)
		}
		return nil
	}
	for _, spec := range []struct {
		value                      string
		size                       float64
		x, y, width, height, lines int
		ink                        color.RGBA
	}{
		{"MUSE & ALGORITHM  /  DISTRIBUTED LAB", 20, 80, 65, 1040, 25, 1, color.RGBA{R: 216, G: 200, B: 155, A: 255}},
		{"缪斯与算法 · 作品实验室", 32, 80, 115, 1040, 40, 1, color.RGBA{R: 255, G: 255, B: 255, A: 255}},
		{request.Prompt, 28, 80, 1320, 1040, 43, 3, color.RGBA{R: 40, G: 75, B: 66, A: 255}},
		{posterSourceLabel(request.Source), 17, 80, 1510, 1040, 23, 1, color.RGBA{R: 123, G: 138, B: 124, A: 255}},
		{id, 17, 80, 1543, 1040, 23, 1, color.RGBA{R: 123, G: 138, B: 124, A: 255}},
	} {
		if err := text(spec.value, spec.size, spec.x, spec.y, spec.width, spec.height, spec.lines, spec.ink); err != nil {
			return nil, err
		}
	}
	fill(image.Rect(80, 1470, 1120, 1472), color.RGBA{R: 212, G: 217, B: 202, A: 255})
	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, fail("POSTER_RENDER_FAILED", "海报PNG编码失败")
	}
	if out.Len() > maxImageBytes {
		return nil, fail("POSTER_SIZE_LIMIT", "海报大小超出限制")
	}
	return out.Bytes(), nil
}

func posterSourceLabel(source string) string {
	if source == "FALLBACK" {
		return "灵感盲盒 / FALLBACK"
	}
	return "AI 创作 / GENERATED"
}

func posterTextLines(face font.Face, value string, width, maximum int) []string {
	value = strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\t", " ")
	runes := []rune(value)
	var lines []string
	var current []rune
	consumed := 0
	for index, character := range runes {
		next := append(append([]rune(nil), current...), character)
		if character == '\n' || font.MeasureString(face, string(next)) > fixed.I(width) {
			lines = append(lines, string(current))
			current = nil
			if len(lines) == maximum {
				break
			}
			if character != '\n' {
				current = append(current, character)
			}
		} else {
			current = next
		}
		consumed = index + 1
	}
	if len(lines) < maximum && len(current) > 0 {
		lines = append(lines, string(current))
	}
	if consumed < len(runes) && len(lines) > 0 {
		last := []rune(lines[len(lines)-1])
		for len(last) > 0 && font.MeasureString(face, string(last)+"…") > fixed.I(width) {
			last = last[:len(last)-1]
		}
		lines[len(lines)-1] = string(last) + "…"
	}
	return lines
}
