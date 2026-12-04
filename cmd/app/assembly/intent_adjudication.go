package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

func continuationAdjudication(ctx context.Context, in intentdomain.Input) (settingsdomain.Settings, *settingsdomain.ContinuationAdjudication) {
	frozen, ok := ctx.Value(runSettingsKey{}).(settingsdomain.Settings)
	c := frozen.ContinuationAdjudication
	t := in.Task
	if !ok || c == nil || t.JobID <= 0 || !in.SemanticV3 || in.FixedBackground || !c.Matches(t.BotID, t.Kind, t.TargetID) {
		return settingsdomain.Settings{}, nil
	}
	return frozen, c
}

func (r *semanticRouter) adjudicateContinuation(ctx context.Context, in intentdomain.Input, primary settingscontracts.IntentDestination, answer *intentdomain.Classification) {
	frozen, config := continuationAdjudication(ctx, in)
	if config == nil || r.adjudication == nil || ctx.Err() != nil {
		return
	}
	first, dest, ok := settingsapp.ContinuationDestinations(frozen, *config)
	if !ok || first != primary {
		return
	}
	repair := intentinfra.PrepareContinuationRepair(in, *answer)
	if repair == nil {
		return
	}
	started := time.Now()
	ctx, span := otel.Tracer("nagi.intent").Start(ctx, "intent.continuation_adjudication")
	defer span.End()
	span.SetAttributes(attribute.String("intent.primary_model", config.PrimaryModel), attribute.String("intent.primary_provider", "jev"),
		attribute.String("intent.primary_destination", primary.Fingerprint), attribute.String("intent.repair_model", config.Model),
		attribute.String("intent.repair_provider", "openai"), attribute.String("intent.repair_destination", dest.Fingerprint))
	ctx, cancel := context.WithTimeout(ctx, intentinfra.ContinuationRepairTimeout)
	defer cancel()
	defer func() {
		answer.ContinuationRepair.Model = config.Model
		answer.ContinuationRepair.ElapsedMS = time.Since(started).Milliseconds()
		span.SetAttributes(attribute.String("intent.repair_outcome", answer.ContinuationRepair.Outcome), attribute.Int64("intent.repair_elapsed_ms", answer.ContinuationRepair.ElapsedMS))
	}()
	answer.ContinuationRepair = &intentdomain.ContinuationRepairEvidence{Outcome: "unavailable"}
	resolved, err := r.adjudication.ResolveModel(settingsapp.WithModelCatalog(ctx, frozen.Models), "generation", config.BotID, "group", config.GroupID)
	if err != nil {
		return
	}
	resolved.Profile.Model = config.Model

	// Use the same first-write guard with a separate destination and no background disclosure.
	// 复用首写守卫，单独绑定复核目的地且不披露背景。
	background := intentapp.IntentBackground{Scopes: r.background.Scopes, Grants: r.adjudication.ContinuationDisclosure(*config, primary, dest)}
	in.Background = intentdomain.SemanticBackground{}
	in.ContinuationRepair = true
	var raw string
	result, err := background.Dispatch(ctx, in, dest, nil, func(run context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		guard := makeGuard(run)
		system, user := repair.Prompt()
		var usage intentdomain.SemanticUsage
		var callErr error
		raw, usage, callErr = requestContinuationRepair(intentinfra.WithRequestGuard(run, guard), r.transport, dest.Endpoint, resolved, system, user)
		return intentdomain.Classification{Available: callErr == nil, Usage: usage}, account(0, guard, usage, callErr)
	})
	answer.ExternalRequests += result.ExternalRequests
	answer.UnknownRequests += result.UnknownRequests
	answer.Attempts = append(answer.Attempts, result.Attempts...)
	answer.Usage.InputTokens += result.Usage.InputTokens
	answer.Usage.OutputTokens += result.Usage.OutputTokens
	answer.Usage.Responses += result.Usage.Responses
	answer.Usage.InputResponses += result.Usage.InputResponses
	answer.Usage.OutputResponses += result.Usage.OutputResponses
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		answer.ContinuationRepair.Outcome = "timeout"
	case errors.Is(err, errContinuationTruncated):
		answer.ContinuationRepair.Outcome = "truncated"
	case errors.Is(err, intentapp.ErrIntentBackgroundDenied):
		answer.ContinuationRepair.Outcome = "denied"
	case err == nil && result.Available:
		answer.ContinuationRepair = nil
		repair.Apply(answer, raw)
		if answer.ContinuationRepair == nil {
			answer.ContinuationRepair = &intentdomain.ContinuationRepairEvidence{Outcome: "rejected"}
		}
	}
}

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
