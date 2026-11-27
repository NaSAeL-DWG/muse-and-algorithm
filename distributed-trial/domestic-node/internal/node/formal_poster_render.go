package node

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// renderFormalPoster 保留正式收藏海报的题名、署名、题跋、馆藏号、活动与二维码。
func renderFormalPoster(art, qr image.Image, input FormalPosterInput, parsed *opentype.Font) ([]byte, int, int, error) {
	faces := map[float64]font.Face{}
	defer func() {
		for _, face := range faces {
			_ = face.Close()
		}
	}()
	face := func(size float64) font.Face {
		if faces[size] == nil {
			faces[size], _ = opentype.NewFace(parsed, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		}
		return faces[size]
	}
	lines := func(value string, size float64, width int) []string {
		return posterTextLines(face(size), value, width, 200)
	}
	title := lines(input.Title, 46, 936)
	collection := lines("馆藏编号 "+input.CollectionNumber, 20, 936)
	nickname := lines("署名 · "+input.Nickname, 30, 936)
	inscription := input.Inscription
	if strings.TrimSpace(inscription) == "" {
		inscription = input.Prompt
	}
	prompt := lines(inscription, 28, 936)
	footerWidth := 936
	if qr != nil {
		footerWidth = 700
	}
	activity := lines(input.ActivityName, 24, footerWidth)
	bounds := art.Bounds()
	width := max(1, min(936, 1800*bounds.Dx()/bounds.Dy()))
	height := max(1, bounds.Dy()*width/bounds.Dx())
	imageY := 180 + len(title)*64 + 22
	collectionY := imageY + height + 56
	nicknameY := collectionY + len(collection)*32 + 20
	promptY := nicknameY + max(1, len(nickname))*43 + 25
	footerY := promptY + len(prompt)*48 + 30
	footerHeight := len(activity) * 40
	if input.Source == "FALLBACK" {
		footerHeight += 50
	}
	if qr != nil {
		footerHeight = max(footerHeight, 244)
	}
	canvasHeight := footerY + footerHeight + 72
	if canvasHeight < 1 || canvasHeight > 8192 || int64(canvasHeight)*1080 > 40_000_000 {
		return nil, 0, 0, fail("POSTER_SIZE_LIMIT", "海报内容超出可排版尺寸")
	}
	canvas := image.NewRGBA(image.Rect(0, 0, 1080, canvasHeight))
	fill := func(rect image.Rectangle, ink color.RGBA) {
		draw.Draw(canvas, rect, image.NewUniform(ink), image.Point{}, draw.Src)
	}
	fill(canvas.Bounds(), color.RGBA{R: 252, G: 251, B: 249, A: 255})
	gold := color.RGBA{R: 197, G: 160, B: 89, A: 255}
	fill(image.Rect(30, 30, 1050, 32), gold)
	fill(image.Rect(30, canvasHeight-32, 1050, canvasHeight-30), gold)
	fill(image.Rect(30, 30, 32, canvasHeight-30), gold)
	fill(image.Rect(1048, 30, 1050, canvasHeight-30), gold)
	text := func(values []string, size float64, x, y, step int, ink color.RGBA) {
		drawer := font.Drawer{Dst: canvas, Src: image.NewUniform(ink), Face: face(size)}
		for index, value := range values {
			drawer.Dot = fixed.P(x, y+index*step)
			drawer.DrawString(value)
		}
	}
	text([]string{"MUSE & ALGORITHM"}, 28, 72, 105, 40, color.RGBA{R: 133, G: 104, B: 50, A: 255})
	ink := color.RGBA{R: 38, G: 35, B: 32, A: 255}
	muted := color.RGBA{R: 125, G: 117, B: 109, A: 255}
	text(title, 46, 72, 180, 64, ink)
	draw.CatmullRom.Scale(canvas, image.Rect((1080-width)/2, imageY, (1080+width)/2, imageY+height), art, bounds, draw.Over, nil)
	text(collection, 20, 72, collectionY, 32, ink)
	text(nickname, 30, 72, nicknameY, 43, ink)
	text(prompt, 28, 72, promptY, 48, muted)
	text(activity, 24, 72, footerY, 40, muted)
	if input.Source == "FALLBACK" {
		text([]string{"灵感盲盒 · 题跋来自你的想象"}, 24, 72, footerY+len(activity)*40+10, 40, muted)
	}
	if qr != nil {
		fill(image.Rect(792, footerY-24, 1008, footerY+192), color.RGBA{R: 255, G: 255, B: 255, A: 255})
		draw.NearestNeighbor.Scale(canvas, image.Rect(812, footerY-4, 988, footerY+172), qr, qr.Bounds(), draw.Src, nil)
		text([]string{"扫码了解我们"}, 18, 838, footerY+220, 24, muted)
	}
	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, 0, 0, fail("POSTER_RENDER_FAILED", "海报编码失败")
	}
	if out.Len() > maxImageBytes {
		return nil, 0, 0, fail("POSTER_SIZE_LIMIT", "海报文件超出限制")
	}
	return out.Bytes(), 1080, canvasHeight, nil
}
