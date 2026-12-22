package infrastructure

import (
	"context"
	"testing"

	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestJobImageReuseIsBoundToCurrentSource(t *testing.T) {
	ctx := WithCurrentImageReuse(t.Context(), 1, "group")
	seg := ob.Segment{Type: ob.SegImage, Data: map[string]string{"file": "original"}}
	cache := ctx.Value(imageReuseKey{}).(*jobImages)
	cache.remember(0, seg, []byte("\x89PNG\r\n\x1a\n"))
	s := &Service{}
	read := func(c context.Context, bot int64, conv string) bool {
		parts, err := s.Parts(c, bot, conv, []ob.Segment{seg}, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(parts) > 1 && parts[1].Base64 != ""
	}
	if !read(ctx, 1, "group") || read(ctx, 1, "other") || read(ctx, 2, "group") || read(t.Context(), 1, "group") {
		t.Fatal("unexpected reuse across job, group or account")
	}
	history := media.WithHistoryImageCheck(ctx, func(context.Context, int, ob.Segment) bool { return false })
	if read(history, 1, "group") {
		t.Fatal("historical source used current image")
	}
	seg.Data["file"] = "edited"
	if read(ctx, 1, "group") {
		t.Fatal("reused changed source")
	}
}
