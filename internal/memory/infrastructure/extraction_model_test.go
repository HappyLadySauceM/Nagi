package infrastructure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
)

// TestFitExtractionInputCountsLabelsAndTruncates verifies that source labels,
// message ids and sender ids are included in the rune budget, and that an
// oversized message carries an explicit truncation marker.
// TestFitExtractionInputCountsLabelsAndTruncates 验证来源标签、消息 ID 与发送者 ID
// 计入字符预算，超长消息带有明确截断标记。
func TestFitExtractionInputCountsLabelsAndTruncates(t *testing.T) {
	input := extractionInput{
		BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700,
		Messages: []extractionInputMessage{
			{MessageID: 11, SenderID: 22, Text: strings.Repeat("茶", 10000)},
			{MessageID: 12, SenderID: 23, Text: "短消息"},
		},
	}
	fitted, err := fitExtractionInput(input, 500)
	if err != nil {
		t.Fatalf("fit extraction input: %v", err)
	}
	payload, err := json.Marshal(fitted)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(payload)
	if got := utf8.RuneCountInString(text); got > 500 {
		t.Fatalf("serialized extraction input = %d runes, want <= 500", got)
	}
	if !strings.Contains(text, `"message_id":11`) || !strings.Contains(text, `"sender_id":22`) || !strings.Contains(text, `"message_id":12`) {
		t.Fatalf("source labels missing from bounded input: %s", text)
	}
	if !strings.Contains(text, "内容已截断") {
		t.Fatalf("oversized message was truncated without marker: %s", text)
	}
	if !strings.Contains(text, "短消息") {
		t.Fatalf("short message was over-trimmed after the budget was met: %s", text)
	}
}

// TestFitExtractionInputRejectsImpossibleBudget verifies that an input whose
// metadata alone exceeds the budget, or whose text cannot shrink further, is
// rejected instead of being passed to the model over budget.
// TestFitExtractionInputRejectsImpossibleBudget 验证仅元数据已超预算或正文无法继续缩短时
// 返回错误，而不是把超预算输入传给模型。
func TestFitExtractionInputRejectsImpossibleBudget(t *testing.T) {
	cases := []struct {
		name     string
		input    extractionInput
		maxRunes int
	}{
		{
			name: "metadata exceeds budget",
			input: extractionInput{
				BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700,
				Messages: []extractionInputMessage{{MessageID: 11, SenderID: 22, Text: "x"}},
			},
			maxRunes: 10,
		},
		{
			name: "single rune cannot be trimmed",
			input: extractionInput{
				BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700,
				Messages: []extractionInputMessage{{MessageID: 11, SenderID: 22, Text: "茶"}},
			},
			maxRunes: 1,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := fitExtractionInput(testCase.input, testCase.maxRunes)
			if err == nil || !strings.Contains(err.Error(), "rune budget") {
				t.Fatalf("error = %v, want explicit rune budget error", err)
			}
		})
	}
}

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
		MaxRunes: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "rune budget") {
		t.Fatalf("error = %v, want explicit rune budget error", err)
	}
}

func TestExtractionGenerationRecordsFrozenPrompt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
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
	extractor := NewModelExtractor(staticModelResolver{profile: models.Profile{BaseURL: srv.URL, Model: "fixture"}})
	_, err := extractor.Extract(context.Background(), domain.ExtractionRequest{
		Scope:    domain.ExtractionScope{BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700},
		Messages: []domain.ExtractionSourceMessage{{ID: 11, SenderID: 22, Text: "仅本地验收正文"}},
		MaxRunes: 500,
		Prompt: &domain.ExtractionPrompt{
			SystemPrompt: "版本 3 的抽取提示", UserTemplate: "{{messages_json}}",
			Snapshot: domain.PromptSnapshot{FinalHash: "template-v3", RenderedHash: "rendered-v3",
				Layers: []domain.PromptSnapshotLayer{{Layer: "account_default", VersionID: 31, Version: 3, Source: "local", Hash: "layer-v3"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.memory.extract.model" {
			continue
		}
		values := make(map[string]string)
		for _, attr := range span.Attributes() {
			values[string(attr.Key)] = attr.Value.Emit()
			if strings.Contains(attr.Value.Emit(), "仅本地验收正文") {
				t.Fatal("chat content leaked into prompt metadata")
			}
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
		MaxRunes: 600,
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

func TestTopicRetryBudget(t *testing.T) {
	limit := 4096
	for _, tc := range []struct {
		job  domain.ExtractionJob
		want int
	}{
		{domain.ExtractionJob{}, 4096},
		{domain.ExtractionJob{Attempts: 1, LastErrorCode: string(domain.ExtractionModelCallFailed)}, 1024},
		{domain.ExtractionJob{Attempts: 3, ManualRetries: 1}, 256},
		{domain.ExtractionJob{Attempts: 2, LastErrorCode: string(domain.ExtractionModelCallFailed)}, 256},
		{domain.ExtractionJob{}, 256},
	} {
		limit = learningTokenLimit(limit, 4096, tc.job)
		if limit != tc.want {
			t.Fatalf("limit %d, want %d", limit, tc.want)
		}
	}
}
