package application

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
)

type replySearches struct {
	mu    sync.Mutex
	calls map[string]*searchCall
}

type searchCall struct {
	done   chan struct{}
	result string
	err    error
}

type replySearchesKey struct{}

// WithReplySearchReuse keeps a search result within one authorized reply across revisions.
// WithReplySearchReuse 在同一获准回复的各次修订间复用同一项搜索。
func WithReplySearchReuse(ctx context.Context) context.Context {
	return context.WithValue(ctx, replySearchesKey{}, &replySearches{calls: make(map[string]*searchCall)})
}

func invokeReplyTool(ctx context.Context, descriptor contracts.ToolDescriptor, args string, invoke contracts.InvokeFunc) (string, error) {
	memo, _ := ctx.Value(replySearchesKey{}).(*replySearches)
	if memo == nil || !descriptor.ReadOnly || descriptor.ID != "web.search" {
		return invoke(ctx, args)
	}
	var payload map[string]any
	if json.Unmarshal([]byte(args), &payload) != nil {
		return invoke(ctx, args)
	}
	key, _ := json.Marshal(payload)
	memo.mu.Lock()
	if call := memo.calls[string(key)]; call != nil {
		memo.mu.Unlock()
		select {
		case <-call.done:
			return call.result, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &searchCall{done: make(chan struct{})}
	memo.calls[string(key)] = call
	memo.mu.Unlock()
	call.result, call.err = invoke(ctx, args)
	close(call.done)
	return call.result, call.err
}
