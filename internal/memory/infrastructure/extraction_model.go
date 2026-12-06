package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino-ext/components/model/openai"
	einoschema "github.com/cloudwego/eino/schema"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

// ModelExtractor implements Extractor with one OpenAI-compatible chat call.
// ModelExtractor 使用一次 OpenAI 兼容聊天调用实现 Extractor。
type ModelExtractor struct {
	resolver       models.Resolver
	prompts        PromptProvider
	promptResolver *ExtractionPromptResolver
}

// PromptProvider resolves the editable memory.extraction prompt for one scope.
type PromptProvider interface {
	ResolveFor(ctx context.Context, promptID, kind, provider string, botID int64, targetType string, targetID int64, variables map[string]string) intentdomain.Prompt
}

// Resolve returns the immutable extraction prompt and snapshot for one request.
// Resolve 返回单个请求的不可变抽取 Prompt 与快照。
func (e *ModelExtractor) Resolve(ctx context.Context, request domain.ExtractionRequest) (domain.ExtractionPrompt, error) {
	if e == nil || e.promptResolver == nil {
		return domain.ExtractionPrompt{}, fmt.Errorf("memory extraction: prompt snapshot resolver unavailable")
	}
	return e.promptResolver.Resolve(ctx, request)
}

// NewModelExtractor builds an extractor around the live model resolver.
// NewModelExtractor 围绕实时模型解析器构建抽取器。
func NewModelExtractor(resolver models.Resolver, prompts ...PromptProvider) *ModelExtractor {
	e := &ModelExtractor{resolver: resolver}
	if len(prompts) > 0 {
		e.prompts = prompts[0]
		if provider, ok := prompts[0].(ExtractionPromptProvider); ok {
			e.promptResolver = NewExtractionPromptResolver(provider)
		}
	}
	return e
}

const extractionSystemPrompt = `你是长期记忆候选抽取器。请只从给定聊天消息中提取值得长期保存的事实或偏好候选。
只输出一个 JSON 对象，格式为：
{"candidates":[{"content":"候选内容","confidence":0.0,"source_message_id":123,"subject":"sender|group|unknown","subject_label":"可选主体名称","review_reason":"可选取值","fact":{"predicate":"self_name|preferred_address|favorite_tea|preference_like","value":"原话中的原子值","evidence":"该消息中支持事实的完整原话分句"}}]}

规则：
1. source_message_id 必须来自输入消息，不得编造。
2. subject 是记忆事实的主体关系：第一人称或明确关于发送者本人时用 sender；只有明确是群体级事实（如“本群每周五活动”）时才用 group；不要因为来源是群聊就默认使用 group；转述、猜测或无法确定主体时用 unknown。
3. 绝不要把“别人说的事”归到发送者；subject=unknown 时正文保持原意，不要把发送者写进正文。
4. 不提取密码、令牌、验证码、临时聊天、一次性任务或无长期价值内容。
5. content 使用原文语言，最多 500 个字符；confidence 在 0 到 1 之间。
6. 每个候选只包含一项原子事实。自称与称呼偏好分别返回。仅明确且符合列出谓词的本人自述使用 fact，evidence 逐字对应原话完整分句。其他可核对的长期事实省略 fact，content 逐字保留该项原话的完整分句。提问、转述及玩笑不可作本人自述。
7. 没有合适候选时输出 {"candidates":[]}。不要输出 Markdown 代码块。`

const profileExtractionInstructions = `
仅当来源消息标记 profile_learning=true 时，候选可以附带可选的 profile 对象 {"predicate":"address|interest|reply_style","value":"原话中的称呼、爱好或回答风格","evidence":"来源消息中完整的本人原话分句","operation":"learn|forget","scope":"personal|source"}。
只为发送者本人明确表达的稳定称呼、长期兴趣或回答风格提议档案。请给出原话中的短值与逐字证据。若消息以「请记住」等指令开头，证据保留紧随其后的完整自述分句。同一条消息有多项时逐条提议，每条仅引用自己的完整分句。例如「叫我小林，回答尽量简短」拆成 address（value 小林，evidence 叫我小林）和 reply_style（value 简短，evidence 回答尽量简短），两项都可用 learn 和 personal。若整条消息有任何来源或传播限制，相关项用 source。这一字段只用在当事人自己的话；问题、群内经历、群规、推测、引用、他人转述及短期选择都不能提议为档案。若本人明确要求忘掉一项已表达偏好，operation 用 forget，证据为忘记指令后的完整分句。本人直接说不再喜欢某项时，用原话作为 forget 证据。先前喜欢某项的叙述不构成现有偏好。对本人可普遍适用的日常称呼、公开兴趣或回复偏好才填写 personal；限当前群、仅私聊、涉及共同经历、信息敏感或范围不确定时填写 source。`

type extractionInputMessage struct {
	MessageID       int64  `json:"message_id"`
	SenderID        int64  `json:"sender_id"`
	Text            string `json:"text"`
	ProfileLearning bool   `json:"profile_learning,omitempty"`
}

type extractionInput struct {
	BotID          int64                    `json:"bot_id"`
	ConversationID string                   `json:"conversation_id"`
	ScopeType      string                   `json:"scope_type"`
	ScopeID        int64                    `json:"scope_id"`
	Messages       []extractionInputMessage `json:"messages"`
}

type rawExtractionOutput struct {
	Candidates *[]rawExtractionCandidate `json:"candidates"`
}

type rawExtractionCandidate struct {
	Content         string  `json:"content"`
	Confidence      float64 `json:"confidence"`
	SourceMessageID int64   `json:"source_message_id"`
	Subject         string  `json:"subject"`
	SubjectLabel    string  `json:"subject_label"`
	Fact            struct {
		Predicate string `json:"predicate"`
		Value     string `json:"value"`
		Evidence  string `json:"evidence"`
	} `json:"fact"`
	ReviewReason string                  `json:"review_reason"`
	Profile      *domain.ProfileProposal `json:"profile"`
}

// Extract performs one bounded model call and validates the structured result.
// Extract 执行一次有界模型调用并校验结构化结果。
func (e *ModelExtractor) Extract(ctx context.Context, request domain.ExtractionRequest) ([]domain.ExtractionCandidate, error) {
	if e == nil || e.resolver == nil {
		return nil, fmt.Errorf("memory extraction: model resolver unavailable")
	}
	if len(request.Messages) == 0 {
		return nil, fmt.Errorf("memory extraction: messages required")
	}
	input := extractionInput{
		BotID:          request.Scope.BotID,
		ConversationID: request.Scope.ConversationID,
		ScopeType:      request.Scope.ScopeType,
		ScopeID:        request.Scope.ScopeID,
		Messages:       make([]extractionInputMessage, 0, len(request.Messages)),
	}
	for _, message := range request.Messages {
		input.Messages = append(input.Messages, extractionInputMessage{
			MessageID:       message.ID,
			SenderID:        message.SenderID,
			Text:            message.Text,
			ProfileLearning: message.ProfileLearning,
		})
	}
	input, err := fitExtractionInput(input, request.MaxRunes)
	if err != nil {
		return nil, err
	}
	resolved, err := e.resolver.ResolveModel(ctx, "generation", request.Scope.BotID, request.Scope.ScopeType, request.Scope.ScopeID)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("memory extraction: marshal input: %w", err)
	}
	timeout := time.Duration(resolved.Profile.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	profileLearning := slices.ContainsFunc(input.Messages, func(message extractionInputMessage) bool {
		return message.ProfileLearning
	})
	maxTokens := 800
	if profileLearning && resolved.Profile.Thinking {
		maxTokens = 4096
		if configured := resolved.Profile.MaxOutputTokens; configured > 0 {
			maxTokens = min(maxTokens, configured)
		}
	}
	temperature := float32(0.1)
	cfg := &openai.ChatModelConfig{
		BaseURL:     resolved.Profile.BaseURL,
		APIKey:      resolved.APIKey,
		Model:       resolved.Profile.Model,
		Timeout:     timeout,
		HTTPClient:  modelhttp.Client(&http.Client{Timeout: timeout}, resolved.Profile.HTTPHeaders),
		MaxTokens:   &maxTokens,
		Temperature: &temperature,
	}
	if resolved.Profile.Thinking && strings.TrimSpace(resolved.Profile.ReasoningEffort) != "" {
		cfg.ReasoningEffort = openai.ReasoningEffortLevel(resolved.Profile.ReasoningEffort)
	}
	chatModel, err := openai.NewChatModel(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("memory extraction: build model: %w", err)
	}
	var prompt domain.ExtractionPrompt
	switch {
	case request.Prompt != nil:
		prompt = *request.Prompt
	case request.PromptSnapshot != nil:
		if e.promptResolver == nil {
			return nil, fmt.Errorf("memory extraction: prompt snapshot resolver unavailable")
		}
		resolved, resolveErr := e.promptResolver.Resolve(ctx, request)
		if resolveErr != nil {
			return nil, resolveErr
		}
		prompt = resolved
	default:
		prompt = e.resolvePrompt(ctx, request)
	}

	profileSystem := prompt.SystemPrompt
	if profileLearning {
		profileSystem += profileExtractionInstructions
	}
	userMessage := strings.ReplaceAll(prompt.UserTemplate, "{{messages_json}}", string(payload))
	layers, _ := json.Marshal(prompt.Snapshot.Layers)
	ctx, modelSpan := otel.Tracer("github.com/HappyLadySauceM/Nagi/internal/memory").Start(ctx, "nagi.memory.extract.model", trace.WithAttributes(
		attribute.String("langfuse.observation.type", "generation"),
		attribute.String("langfuse.observation.model.name", cfg.Model),
		attribute.String("langfuse.observation.metadata.prompt_template_hash", prompt.Snapshot.FinalHash),
		attribute.String("langfuse.observation.metadata.prompt_rendered_hash", prompt.Snapshot.RenderedHash),
		attribute.String("langfuse.observation.metadata.prompt_layers", string(layers)),
		attribute.String("langfuse.observation.metadata.prompt_system_hash", intentdomain.PromptTextHash(profileSystem)),
	))
	defer modelSpan.End()
	response, err := chatModel.Generate(ctx, []*einoschema.Message{
		einoschema.SystemMessage(profileSystem),
		einoschema.UserMessage(userMessage),
	})
	if err != nil {
		modelSpan.SetStatus(codes.Error, "model call failed")
		return nil, fmt.Errorf("memory extraction: model call: %w", err)
	}
	if response == nil {
		modelSpan.SetStatus(codes.Error, "empty model response")
		return nil, fmt.Errorf("memory extraction: empty model response")
	}
	candidates, err := parseExtractionCandidates(response.Content)
	if err != nil {
		modelSpan.SetStatus(codes.Error, "invalid extraction result")
	}
	return candidates, err
}

func (e *ModelExtractor) resolvePrompt(ctx context.Context, request domain.ExtractionRequest) domain.ExtractionPrompt {
	systemPrompt := extractionSystemPrompt
	userTemplate := "聊天消息：\n{{messages_json}}"
	prompt := intentdomain.BuiltinPromptFor(intentdomain.PromptKindMemoryExtraction, intentdomain.PromptProviderOpenAI)
	if e.prompts != nil {
		prompt = e.prompts.ResolveFor(ctx, intentdomain.PromptIDMemoryExtraction, intentdomain.PromptKindMemoryExtraction, intentdomain.PromptProviderOpenAI, request.Scope.BotID, request.Scope.ScopeType, request.Scope.ScopeID, extractionVariables(request))
	}
	if prompt.OpenAI != nil {
		if strings.TrimSpace(prompt.OpenAI.SystemPrompt) != "" {
			systemPrompt = prompt.OpenAI.SystemPrompt
		}
		if strings.Contains(prompt.OpenAI.UserTemplate, "{{messages_json}}") {
			userTemplate = prompt.OpenAI.UserTemplate
		}
	}
	return domain.ExtractionPrompt{SystemPrompt: systemPrompt, UserTemplate: userTemplate, Snapshot: snapshotFromPrompt(prompt, request.Scope)}
}

func parseExtractionCandidates(raw string) ([]domain.ExtractionCandidate, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil, fmt.Errorf("memory extraction: invalid JSON output")
	}
	var output rawExtractionOutput
	if err := json.Unmarshal([]byte(trimmed), &output); err != nil {
		return nil, fmt.Errorf("memory extraction: decode output: %w", err)
	}
	if output.Candidates == nil {
		return nil, fmt.Errorf("memory extraction: candidates field required")
	}
	out := make([]domain.ExtractionCandidate, 0, len(*output.Candidates))
	for index, item := range *output.Candidates {
		content := strings.TrimSpace(item.Content)
		if content == "" || utf8.RuneCountInString(content) > 500 {
			return nil, fmt.Errorf("memory extraction: candidate %d has invalid content", index)
		}
		if item.Confidence < 0 || item.Confidence > 1 {
			return nil, fmt.Errorf("memory extraction: candidate %d has invalid confidence", index)
		}
		if item.SourceMessageID <= 0 {
			return nil, fmt.Errorf("memory extraction: candidate %d has invalid source_message_id", index)
		}
		subject := strings.ToLower(strings.TrimSpace(item.Subject))
		switch subject {
		case "sender", "user":
			subject = "sender"
		case "group", "unknown":
		case "":
			subject = "unknown"
		default:
			return nil, fmt.Errorf("memory extraction: candidate %d has invalid subject", index)
		}
		out = append(out, domain.ExtractionCandidate{
			Content:         content,
			Confidence:      item.Confidence,
			SourceMessageID: item.SourceMessageID,
			Subject:         subject,
			SubjectLabel:    boundRunes(strings.TrimSpace(item.SubjectLabel), 100),
			Fact:            domain.FactProposal{Predicate: item.Fact.Predicate, Value: item.Fact.Value, Evidence: item.Fact.Evidence},
			ReviewReason:    strings.TrimSpace(item.ReviewReason),
			Profile:         item.Profile,
		})
	}
	return out, nil
}

const extractionTruncationMarker = "\n[内容已截断]"

// fitExtractionInput trims message text until the serialized model input fits
// the configured rune budget. Labels, message ids and sender ids stay in the
// serialized input and therefore count against the budget. If even the
// metadata cannot fit, it returns an explicit error instead of calling the
// model with an over-budget input.
// fitExtractionInput 缩小消息正文直到序列化模型输入满足字符预算；来源标签、
// 消息 ID 与发送者 ID 始终保留并计入预算。若仅元数据就无法满足预算，则返回
// 明确错误，不会带超预算输入调用模型。
func fitExtractionInput(input extractionInput, maxRunes int) (extractionInput, error) {
	if maxRunes <= 0 {
		maxRunes = 4000
	}
	markerRunes := utf8.RuneCountInString(extractionTruncationMarker)
	for {
		payload, err := json.Marshal(input)
		if err != nil {
			return input, fmt.Errorf("memory extraction: marshal bounded input: %w", err)
		}
		excess := utf8.RuneCount(payload) - maxRunes
		if excess <= 0 {
			return input, nil
		}
		// Always trim the longest remaining message first. This keeps short
		// messages intact when one oversized message can absorb the whole cut.
		// 每次优先裁剪最长的消息，避免长消息尚未裁够时误伤短消息。
		longest := -1
		longestLen := 1
		for index := range input.Messages {
			text := strings.TrimSuffix(input.Messages[index].Text, extractionTruncationMarker)
			length := len([]rune(text))
			if length > longestLen {
				longest = index
				longestLen = length
			}
		}
		if longest < 0 {
			payload, err := json.Marshal(input)
			if err != nil {
				return input, fmt.Errorf("memory extraction: marshal bounded input: %w", err)
			}
			return input, fmt.Errorf("memory extraction: serialized input exceeds rune budget (%d > %d)", utf8.RuneCount(payload), maxRunes)
		}
		text := strings.TrimSuffix(input.Messages[longest].Text, extractionTruncationMarker)
		runes := []rune(text)
		cut := excess + markerRunes
		if cut > len(runes)-1 {
			cut = len(runes) - 1
		}
		input.Messages[longest].Text = string(runes[:len(runes)-cut]) + extractionTruncationMarker
	}
}

func boundRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
