package infrastructure

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"testing"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestGIFModelFrames(t *testing.T) {
	palette := color.Palette{color.Transparent, color.RGBA{R: 255, A: 255}, color.RGBA{B: 255, A: 255}}
	frame := func(x int, c byte) *image.Paletted {
		m := image.NewPaletted(image.Rect(x, 0, 2, 1), palette)
		m.SetColorIndex(x, 0, c)
		return m
	}
	g := &gif.GIF{Image: []*image.Paletted{frame(0, 1), frame(0, 2), frame(1, 2), frame(1, 0)}, Delay: []int{2, 2, 2, 2}, Disposal: []byte{1, 3, 2, 1}}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	seg := ob.Segment{Type: ob.SegImage, Data: map[string]string{"file": "base64://" + base64.StdEncoding.EncodeToString(b.Bytes())}}
	ctx := WithCurrentImageReuse(t.Context(), 1, "group")
	for range 2 {
		parts, err := (&Service{}).Parts(ctx, 1, "group", []ob.Segment{seg}, "")
		if err != nil || len(parts) != 3 {
			t.Fatalf("parts=%d err=%v", len(parts), err)
		}
		p := parts[2]
		if !p.Animated || p.MIME != "image/png" || p.OriginalSHA256 != fmt.Sprintf("%x", sha256.Sum256(b.Bytes())) || *p.PictureSegment != 0 {
			t.Fatal("lost image provenance")
		}
		data, _ := base64.StdEncoding.DecodeString(p.Base64)
		m, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []byte{1, 0, 2, 0, 1, 2, 1, 0} {
			if got := palette.Index(m.At(i%4, i/4)); got != int(want) {
				t.Errorf("pixel %d got %d want %d", i, got, want)
			}
		}
	}
}

func TestGIFBoundsAndSampling(t *testing.T) {
	var g gif.GIF
	for i := range 20 {
		m := image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Gray{Y: uint8(i)}, color.White})
		g.Image = append(g.Image, m)
		g.Delay = append(g.Delay, 1)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &g); err != nil {
		t.Fatal(err)
	}
	data, animated := gifSheet(t.Context(), buf.Bytes())
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || !animated || img.Bounds() != image.Rect(0, 0, 2, 2) {
		t.Fatal("expected four samples")
	}
	for i, v := range []uint8{0, 6, 12, 19} {
		if color.GrayModel.Convert(img.At(i%2, i/2)).(color.Gray).Y != v {
			t.Fatal("unexpected time sample")
		}
	}
	large := bytes.Clone(buf.Bytes())
	large[7], large[9] = 255, 255
	for _, bad := range [][]byte{large, buf.Bytes()[:15], []byte("GIF89a")} {
		if data, _ := gifSheet(t.Context(), bad); data != nil {
			t.Fatal("invalid GIF accepted")
		}
	}
}
