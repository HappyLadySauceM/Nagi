package infrastructure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type panicResolver struct{}

func (panicResolver) ResolveModel(context.Context, string, int64, string, int64) (models.Resolved, error) {
	panic("model resolver must not be called for an over-budget input")
}

func (panicResolver) BilibiliCredential(context.Context) (string, error) { return "", nil }

// TestModelExtractorRejectsOverBudgetBeforeResolve verifies the budget guard
// runs before model resolution and therefore before any model call.
// TestModelExtractorRejectsOverBudgetBeforeResolve 验证预算校验先于模型解析，
// 因此不会发起模型调用。
func TestModelExtractorRejectsOverBudgetBeforeResolve(t *testing.T) {
	extractor := NewModelExtractor(panicResolver{})
	_, err := extractor.Extract(context.Background(), domain.ExtractionRequest{
		Scope: domain.ExtractionScope{BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700},
		Messages: []domain.ExtractionSourceMessage{
			{ID: 11, SenderID: 22, Text: "茶"},
		},
		TokenBudget: 1,
	})
	if err != domain.ExtractionFailure("extract_budget_too_small") {
		t.Fatalf("error = %v, want explicit token budget error", err)
	}
}

func TestExtractionGenerationRecordsFrozenPrompt(t *testing.T) {
	defer observability.SetContentExport(observability.ContentEnabled())
	observability.SetContentExport(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Reasoning string `json:"reasoning_effort"`
			MaxTokens int    `json:"max_tokens"`
			Messages  []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if request.MaxTokens != 16384 {
			t.Errorf("max_tokens=%d", request.MaxTokens)
		}
		if request.Reasoning != "high" {
			t.Errorf("unexpected reasoning effort %q", request.Reasoning)
		}
		if len(request.Messages) != 2 || request.Messages[0].Content != "版本 3 的抽取提示"+learningInstructions+topicInstructions() ||
			!strings.Contains(request.Messages[1].Content, "仅本地验收正文") {
			t.Errorf("unexpected model input: %v", request.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"candidates\":[]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":7,"total_tokens":22}}`))
	}))
	defer srv.Close()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})
	extractor := NewModelExtractor(staticModelResolver{profile: models.Profile{BaseURL: srv.URL, Model: "fixture", Thinking: true, ReasoningEffort: "high", MaxOutputTokens: 16384}})
	analysis := &domain.TopicAnalysis{}
	_, err := extractor.Extract(context.Background(), domain.ExtractionRequest{
		Scope:       domain.ExtractionScope{BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700},
		Messages:    []domain.ExtractionSourceMessage{{ID: 11, SenderID: 22, Text: "仅本地验收正文"}},
		TokenBudget: 4096, Analysis: analysis,
		Prompt: &domain.ExtractionPrompt{
			SystemPrompt: "版本 3 的抽取提示", UserTemplate: "{{messages_json}}",
			Snapshot: domain.PromptSnapshot{FinalHash: "template-v3", RenderedHash: "rendered-v3",
				Layers: []domain.PromptSnapshotLayer{{Layer: "account_default", VersionID: 31, Version: 3, Source: "local", Hash: "layer-v3"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if analysis.Tokens != 15 {
		t.Errorf("provider tokens = %d", analysis.Tokens)
	}
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.memory.extract.model" {
			continue
		}
		values := make(map[string]string)
		for _, attr := range span.Attributes() {
			values[string(attr.Key)] = attr.Value.Emit()
			if attr.Key != "langfuse.observation.input" && strings.Contains(attr.Value.Emit(), "仅本地验收正文") {
				t.Fatal("chat content leaked into prompt metadata")
			}
		}
		if !strings.Contains(values["langfuse.observation.input"], "仅本地验收正文") || !strings.Contains(values["langfuse.observation.input"], "版本 3 的抽取提示") || !strings.Contains(values["langfuse.observation.output"], "candidates") {
			t.Fatal("incomplete model observation")
		}
		if values["langfuse.observation.metadata.prompt_system_hash"] != intentdomain.PromptTextHash("版本 3 的抽取提示"+learningInstructions+topicInstructions()) ||
			values["langfuse.observation.metadata.prompt_rendered_hash"] != "rendered-v3" ||
			!strings.Contains(values["langfuse.observation.metadata.prompt_layers"], "layer-v3") ||
			values["nagi.memory.extract.finish_reason"] != "stop" || values["gen_ai.usage.input_tokens"] != "15" ||
			values["gen_ai.usage.output_tokens"] != "7" || values["gen_ai.usage.total_tokens"] != "22" {
			t.Fatalf("unexpected extraction prompt metadata: %v", values)
		}
		return
	}
	t.Fatal("missing extraction generation")
}

func TestExtractionRecoversOnlySourceBackedCorrectionPreviousValue(t *testing.T) {
	const proposals = `{"candidates":[
 {"content":"现在偏爱徒步","confidence":0.98,"source_message_id":21,"subject":"sender","learning":{"category":"运动偏好","kind":"self_report","action":"correct","evidence":"我不再喜欢长跑，现在最喜欢徒步","explicit":true}},
 {"content":"现在偏爱游泳","confidence":0.98,"source_message_id":22,"subject":"sender","learning":{"category":"运动偏好","kind":"self_report","action":"correct","evidence":"现在最喜欢游泳","explicit":true}},
 {"content":"长期收集明信片","confidence":0.98,"source_message_id":23,"subject":"sender","learning":{"category":"收藏","kind":"self_report","action":"remember","evidence":"我一直收集明信片"}},
 {"content":"长期修复古籍","confidence":0.98,"source_message_id":24,"subject":"sender","learning":{"category":"活动","kind":"self_report","action":"remember","evidence":"请帮我记下，我一直修复古籍"}}]}`
	const attributions = `{"approved":[{"index":0,"value":"徒步","explicit":false,"previous":"长跑"},{"index":1,"value":"游泳","explicit":true,"previous":"马拉松"},{"index":2,"value":"收集明信片","explicit":true,"request":"帮我记下"},{"index":3,"value":"修复古籍","explicit":true,"request":"请帮我记下"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("invalid verifier request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reply := proposals
		if request.Messages[0].Content == personalAttributionInstructions {
			if !strings.Contains(request.Messages[1].Content, `"action":"correct"`) {
				t.Error("the attribution model did not receive the correction action")
			}
			reply = attributions
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"message": map[string]string{"role": "assistant", "content": reply}, "finish_reason": "stop",
		}}})
	}))
	defer server.Close()
	extractor := NewModelExtractor(staticModelResolver{profile: models.Profile{BaseURL: server.URL, Model: "fixture"}})
	got, err := extractor.Extract(t.Context(), domain.ExtractionRequest{
		Scope: domain.ExtractionScope{BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700},
		Messages: []domain.ExtractionSourceMessage{
			{ID: 21, SenderID: 22, Text: "请更正，我不再喜欢长跑，现在最喜欢徒步。", ProfileLearning: true},
			{ID: 22, SenderID: 23, Text: "请更正，我现在最喜欢游泳。", ProfileLearning: true},
			{ID: 23, SenderID: 24, Text: "我一直收集明信片。", ProfileLearning: true},
			{ID: 24, SenderID: 25, Text: "请帮我记下，我一直修复古籍。", ProfileLearning: true},
		},
		TokenBudget: 4096,
	})
	if err != nil || len(got) != 3 || got[0].Learning.Previous != "长跑" || !got[0].Learning.PreviousQuoted || !got[0].Learning.Verified || got[0].Learning.Explicit {
		t.Fatalf("correction source binding failed: %+v %v", got, err)
	}
	if !got[1].Learning.Verified || got[1].Learning.Explicit || !got[2].Learning.Verified || !got[2].Learning.Explicit {
		t.Fatalf("explicit request did not follow source quotes: %+v %+v", got[1].Learning, got[2].Learning)
	}
}

func TestTopicSeparatesGameStateFromPersonalFacts(t *testing.T) {
	req := domain.ExtractionRequest{Analysis: &domain.TopicAnalysis{}}
	items := []domain.ExtractionCandidate{
		{Subject: "sender", SourceMessageID: 205, Learning: &domain.LearningProposal{Category: "家庭设备"}},
		{Subject: "sender", SourceMessageID: 206},
		{Subject: "sender", SourceMessageID: 147, Learning: &domain.LearningProposal{Category: "游戏偏好"}},
	}
	err := decodeTopic(`{"signals":[{"source":205,"action":"stage","scene":"游戏","topic":"GTNH","trait":"供电","detail":"小发电机"},{"source":147,"action":"scope","scene":"游戏"}]}`, req, &items)
	if err != nil || len(items) != 1 || items[0].SourceMessageID != 147 || len(req.Analysis.Signals) != 2 {
		t.Fatal(items, err)
	}
}

func TestLearningModelOptions(t *testing.T) {
	p := models.Profile{Usage: "generation", ReasoningEffort: "high"}
	if p.EffectiveReasoningEffort() != "none" || p.RequestTimeout().Seconds() != 180 {
		t.Fatal("disabled switch or timeout ignored")
	}
	p.Thinking = true
	p.ReasoningEffort = ""
	p.TimeoutSeconds = 225
	if p.EffectiveReasoningEffort() != "medium" || p.RequestTimeout().Seconds() != 225 {
		t.Fatal("custom timeout or default effort ignored")
	}
	p.ReasoningEffort = "custom"
	p.MaxOutputTokens = 512
	if p.EffectiveReasoningEffort() != "custom" || learningOutput(p) != 512 {
		t.Fatal("custom effort or output cap ignored")
	}
}
