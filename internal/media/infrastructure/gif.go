package infrastructure

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/draw"
	"image/gif"
	"image/png"
	"slices"
)

// boundedGIF checks block boundaries before DecodeAll allocates frames. Partial
// frames still cost a full canvas when restoring or sampling a display state.
// boundedGIF 在 DecodeAll 分配帧之前核对块边界。局部帧在还原和采样时仍按整幅画布计费。
func boundedGIF(data []byte) bool {
	if len(data) < 13 {
		return false
	}
	w, h := int(binary.LittleEndian.Uint16(data[6:])), int(binary.LittleEndian.Uint16(data[8:]))
	if w == 0 || h == 0 || w > 4096 || h > 4096 || w*h > 4<<20 {
		return false
	}
	table := func(flags byte) int {
		if flags&0x80 == 0 {
			return 0
		}
		return 6 << (flags & 7)
	}
	frames := 0
	for pos := 13 + table(data[10]); pos < len(data); {
		switch data[pos] {
		case 0x3b:
			return frames > 0
		case 0x21:
			pos += 2
		case 0x2c:
			frames++
			if pos+10 > len(data) || frames > 256 || frames > (32<<20)/(w*h) {
				return false
			}
			pos += 11 + table(data[pos+9])
		default:
			return false
		}
		for {
			if pos >= len(data) {
				return false
			}
			n := int(data[pos])
			pos += n + 1
			if n == 0 {
				break
			}
		}
	}
	return false
}

// gifSheet composites before disposal and samples elapsed time in reading order.
// gifSheet 在清除画面前按播放时间采样，按从左到右、从上到下排列。
func gifSheet(ctx context.Context, data []byte) ([]byte, bool) {
	if ctx.Err() != nil || !boundedGIF(data) {
		return nil, false
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	w, h := g.Config.Width, g.Config.Height
	n := len(g.Image)
	var picks []int
	if n <= 4 {
		for i := range n {
			picks = append(picks, i)
		}
	} else {
		total := 0
		for _, d := range g.Delay {
			total += max(d, 1)
		}
		elapsed := 0
		for i, d := range g.Delay {
			elapsed += max(d, 1)
			for len(picks) < 4 && (total-1)*len(picks)/3 < elapsed {
				picks = append(picks, i)
			}
		}
		picks = slices.Compact(picks)
	}
	cols := min(2, len(picks))
	canvas := image.NewRGBA(image.Rect(0, 0, w, h))
	sheet := image.NewRGBA(image.Rect(0, 0, w*cols, h*((len(picks)+cols-1)/cols)))
	for i, frame := range g.Image {
		if ctx.Err() != nil {
			return nil, false
		}
		rect := frame.Bounds()
		var saved *image.RGBA
		if g.Disposal[i] == gif.DisposalPrevious {
			saved = image.NewRGBA(rect)
			draw.Draw(saved, rect, canvas, rect.Min, draw.Src)
		}
		draw.Draw(canvas, rect, frame, rect.Min, draw.Over)
		if k := slices.Index(picks, i); k >= 0 {
			dst := canvas.Bounds().Add(image.Pt(k%cols*w, k/cols*h))
			draw.Draw(sheet, dst, canvas, image.Point{}, draw.Src)
		}
		switch g.Disposal[i] {
		case gif.DisposalBackground:
			draw.Draw(canvas, rect, image.Transparent, image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			draw.Draw(canvas, rect, saved, rect.Min, draw.Src)
		}
	}
	var buf bytes.Buffer
	if png.Encode(&buf, sheet) != nil || buf.Len() > maxImageBytes || ctx.Err() != nil {
		return nil, false
	}
	return buf.Bytes(), n > 1
}
