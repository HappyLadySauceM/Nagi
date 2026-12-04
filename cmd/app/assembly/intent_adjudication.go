package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

var errContinuationTruncated = errors.New("intent: continuation repair truncated")

func requestContinuationRepair(ctx context.Context, transport http.RoundTripper, endpoint string, resolved models.Resolved, system, user string) (string, intentdomain.SemanticUsage, error) {
	var usage intentdomain.SemanticUsage
	payload, err := json.Marshal(map[string]any{
		"model": resolved.Profile.Model, "max_tokens": 2048, "temperature": 0,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}},
	})
	if err != nil {
		return "", usage, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", usage, err
	}
	req.Header.Set("Content-Type", "application/json")
	if resolved.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+resolved.APIKey)
	}
	resp, err := modelhttp.Client(&http.Client{Transport: transport}, resolved.Profile.HTTPHeaders).Do(req)
	if err != nil {
		return "", usage, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", usage, errors.New("intent: continuation repair upstream unavailable")
	}
	var result struct {
		Choices []struct {
			Message      struct{ Content string }
			FinishReason string `json:"finish_reason"`
		}
		Usage struct {
			Input  *int64 `json:"prompt_tokens"`
			Output *int64 `json:"completion_tokens"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil {
		return "", usage, err
	}
	usage.Responses = 1
	if result.Usage.Input != nil && *result.Usage.Input >= 0 {
		usage.InputTokens, usage.InputResponses = *result.Usage.Input, 1
	}
	if result.Usage.Output != nil && *result.Usage.Output >= 0 {
		usage.OutputTokens, usage.OutputResponses = *result.Usage.Output, 1
	}
	if len(result.Choices) == 1 && result.Choices[0].FinishReason == "length" {
		return "", usage, errContinuationTruncated
	}
	if len(result.Choices) != 1 || result.Choices[0].FinishReason != "stop" || result.Choices[0].Message.Content == "" {
		return "", usage, errors.New("intent: continuation repair response unavailable")
	}
	return result.Choices[0].Message.Content, usage, nil
}
