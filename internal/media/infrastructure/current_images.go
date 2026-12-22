package infrastructure

import (
	"bytes"
	"context"
	"maps"
	"sync"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

type imageReuseKey struct{}
type jobImages struct {
	mu              sync.Mutex
	bot             int64
	conversation    string
	size, sheetSize int
	images          map[int]originalImage
}
type originalImage struct {
	source   map[string]string
	bytes    []byte
	sheet    []byte
	animated bool
}

// WithCurrentImageReuse pins original bytes for one inbound job. It never grants model access.
// WithCurrentImageReuse 只为单条入站任务保留原图字节，不授予模型访问权限。
func WithCurrentImageReuse(ctx context.Context, bot int64, conversation string) context.Context {
	return context.WithValue(ctx, imageReuseKey{}, &jobImages{bot: bot, conversation: conversation, images: make(map[int]originalImage)})
}

func (j *jobImages) lookup(index int, segment ob.Segment) []byte {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item := j.images[index]
	if maps.Equal(item.source, segment.Data) {
		return item.bytes
	}
	return nil
}

func (j *jobImages) remember(index int, segment ob.Segment, data []byte) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.images) >= 4 || j.size+len(data) > maxImageBytes || j.images[index].bytes != nil {
		return
	}
	j.images[index] = originalImage{source: maps.Clone(segment.Data), bytes: data}
	j.size += len(data)
}

func (j *jobImages) gif(ctx context.Context, index int, segment ob.Segment, data []byte) ([]byte, bool) {
	if j == nil {
		return gifSheet(ctx, data)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item := j.images[index]
	if item.bytes == nil || !bytes.Equal(item.bytes, data) || !maps.Equal(item.source, segment.Data) {
		return gifSheet(ctx, data)
	}
	if item.sheet != nil {
		return item.sheet, item.animated
	}
	sheet, animated := gifSheet(ctx, data)
	if sheet != nil && j.sheetSize+len(sheet) <= maxImageBytes {
		item.sheet, item.animated = sheet, animated
		j.images[index] = item
		j.sheetSize += len(sheet)
	}
	return sheet, animated
}
