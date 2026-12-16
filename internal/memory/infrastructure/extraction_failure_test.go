package infrastructure

import (
	"context"
	"fmt"
	upstream "github.com/meguminnnnnnnnn/go-openai"
	"testing"
)

func TestExtractionFailureStage(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{context.DeadlineExceeded, "timeout"},
		{&upstream.APIError{HTTPStatusCode: 429, Message: "secret"}, "rate_limited"},
		{&upstream.RequestError{HTTPStatusCode: 502}, "unavailable"},
		{&upstream.APIError{HTTPStatusCode: 401}, "http_401"},
	} {
		for _, stage := range []string{"extract", "attribution"} {
			got := extractionFailure(stage, fmt.Errorf("private: %w", tc.err))
			if string(got) != stage+"_"+tc.reason {
				t.Fatal(got)
			}
		}
	}
}
