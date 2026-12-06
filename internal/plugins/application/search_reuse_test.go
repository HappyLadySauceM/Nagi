package application

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
)

func TestReplySearchReuseSharesOutstandingRequest(t *testing.T) {
	ctx := WithReplySearchReuse(t.Context())
	tool := contracts.ToolDescriptor{ID: "web.search", ReadOnly: true}
	var launches atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	call := func(context.Context, string) (string, error) {
		if launches.Add(1) == 1 {
			close(started)
		}
		<-release
		return "result", nil
	}
	results := make(chan string, 2)
	go func() {
		out, _ := invokeReplyTool(ctx, tool, `{"query":"rural transit","limit":3}`, call)
		results <- out
	}()
	<-started
	go func() {
		out, _ := invokeReplyTool(ctx, tool, `{"limit":3,"query":"rural transit"}`, call)
		results <- out
	}()
	close(release)
	if first, second := <-results, <-results; first != "result" || second != "result" || launches.Load() != 1 {
		t.Fatalf("results %q %q, upstream requests %d", first, second, launches.Load())
	}
}
