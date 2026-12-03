// Jev (TypeSafe SystemOne) HTTP adapter for scene classification.
// 用于场景分类的 Jev（TypeSafe SystemOne）HTTP 适配器。
package infrastructure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// JevConfig configures the Jev HTTP adapter.
// JevConfig 配置 Jev HTTP 适配器。
// ErrDecisionModelUnavailable identifies a server that has no usable native decision model.
// ErrDecisionModelUnavailable 表示服务端没有可用的原生决策模型。
var ErrDecisionModelUnavailable = errors.New("SystemOne服务端未找到指定决策模型，请下载并加载支持决策接口的模型")

// Classification failure codes recorded when the answer is unusable.
// 回答不可用时记录的分类失败码。
const (
	ClassificationInvalidAnswer  = "classification_invalid"
	ClassificationInvalidScene   = "classification_invalid_scene"
	ClassificationInvalidTarget  = "classification_invalid_target"
	ClassificationInvalidState   = "classification_invalid_state"
	ClassificationInvalidControl = "classification_invalid_control"
	ClassificationInvalidNoul    = "classification_invalid_noul"
)

type JevConfig struct {
	HTTPHeaders     map[string]string
	Transport       http.RoundTripper
	MaxOutputTokens int
	Thinking        bool
	ReasoningEffort string
	ContextWindow   int
	Endpoint        string // 形如 https://api.typesafe.ai/v1/systemone
	APIKey          string // Bearer 凭据；来自环境变量
	Model           string
	BotName         string
	Timeout         time.Duration
}

// JevClient calls the Jev SystemOne API; any malformed or out-of-range response
// is an error so the pipeline can degrade to rules-only.
// JevClient 调用 Jev SystemOne API；任何畸形或越界响应都视为错误，
// 让流水线降级为仅规则决策。
type JevClient struct {
	cfg    JevConfig
	client *http.Client
	logger *slog.Logger
}

// NewJevClient builds the client.
// NewJevClient 构建客户端。
func NewJevClient(cfg JevConfig, logger *slog.Logger) (*JevClient, error) {
	if cfg.Endpoint == "" || cfg.Model == "" || logger == nil {
		return nil, fmt.Errorf("intent: jev endpoint and model are required")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Second
	}
	return &JevClient{cfg: cfg, client: &http.Client{Timeout: cfg.Timeout, Transport: cfg.Transport}, logger: logger}, nil
}

// jevQuestion is one question entry of the SystemOne contract.
// jevQuestion 是 SystemOne 契约中的一个提问。
type jevQuestion struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

// classificationSpecs resolves the effective question set. A stored prompt
// snapshot wins only when it matches the fixed contract exactly; the built-in
// contract is the local fallback.
// classificationSpecs 解析生效的问题集。存储的 Prompt 快照必须与固定契约完全一致
// 才能生效；内置契约是本地兜底。
func classificationSpecs(in domain.Input) map[string]domain.PromptQuestion {
	if in.Prompt.SystemOne != nil && domain.MatchesClassificationContract(in.Prompt.SystemOne.Questions) {
		return in.Prompt.SystemOne.Questions
	}
	return domain.ClassificationQuestions()
}

// questionsFromSpecs maps the effective question configuration to the SystemOne
// wire payload.
// questionsFromSpecs 把生效的问题配置映射为 SystemOne 请求载荷。
func questionsFromSpecs(specs map[string]domain.PromptQuestion) map[string]jevQuestion {
	out := make(map[string]jevQuestion, len(specs))
	for name, q := range specs {
		out[name] = jevQuestion{Type: q.Type, Instructions: q.Instructions, Criteria: q.Criteria}
	}
	return out
}

// recordSystemOneQuestions records the actual request order and question hash
// without exporting rendered instructions or the state containing chat content.
// recordSystemOneQuestions 记录实际请求顺序与问题哈希，不导出渲染后的问题文案或聊天状态。
func recordSystemOneQuestions(span trace.Span, wireQuestions map[string]jevQuestion) {
	keys := make([]string, 0, len(wireQuestions))
	for key := range wireQuestions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	wire, _ := json.Marshal(wireQuestions)
	span.SetAttributes(
		attribute.String("langfuse.observation.metadata.systemone_question_hash", domain.PromptTextHash(string(wire))),
		attribute.StringSlice("langfuse.observation.metadata.systemone_request_keys", keys),
	)
}

// Decide builds the state payload, calls the API and parses answers defensively.
// Decide 构建状态负载、调用 API 并防御性地解析回答。
func (c *JevClient) Decide(ctx context.Context, in domain.Input) (domain.Classification, error) {
	specs := classificationSpecs(in)
	wireQuestions := questionsFromSpecs(specs)
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		prompt := in.Prompt
		if prompt.SystemOne == nil {
			prompt = domain.BuiltinPrompt(domain.PromptProviderJev)
		}
		templateHash := prompt.FinalHash
		if templateHash == "" {
			templateHash = domain.PromptFinalHash(prompt)
		}
		layers := make([]map[string]any, 0, len(prompt.Layers))
		for _, layer := range prompt.Layers {
			layers = append(layers, map[string]any{"layer": layer.Layer, "version_id": layer.VersionID, "version": layer.Version, "source": layer.Source, "hash": layer.Hash})
		}
		layerJSON, _ := json.Marshal(layers)
		span.SetAttributes(
			attribute.String("langfuse.observation.metadata.prompt_rendered_hash", prompt.RenderedHash),
			attribute.String("langfuse.observation.metadata.prompt_layers", string(layerJSON)),
			attribute.String("langfuse.observation.type", "generation"),
			attribute.String("langfuse.observation.model.name", c.cfg.Model),
			attribute.String("langfuse.observation.metadata.prompt_source", prompt.Source),
			attribute.Int("langfuse.observation.metadata.prompt_version", prompt.Version),
			attribute.String("langfuse.observation.metadata.prompt_template_hash", templateHash),
		)
		recordSystemOneQuestions(span, wireQuestions)
	}
	state, shape := c.buildState(in)
	payload := map[string]any{
		"model":     c.cfg.Model,
		"state":     state,
		"questions": wireQuestions,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return domain.Classification{}, fmt.Errorf("jev: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return domain.Classification{}, fmt.Errorf("jev: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	req.GetBody = nil
	resp, err := intentMediaClient(c.client, c.cfg.HTTPHeaders).Do(req.WithContext(audit.WithModelMedia(ctx, "intent.media_request", shape)))
	if errors.Is(err, audit.ErrModelMediaStart) {
		return domain.Classification{}, audit.ErrModelMediaStart
	}
	attempt := domain.Classification{ExternalRequests: 1}
	if err != nil {
		return attempt, fmt.Errorf("jev: call: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&failure)
		if failure.Error.Code == "invalidModelIdentifier" {
			return attempt, ErrDecisionModelUnavailable
		}
		c.logger.Warn("jev request failed", "status", resp.StatusCode)
		return attempt, fmt.Errorf("jev: unexpected status %d", resp.StatusCode)
	}
	var parsed struct {
		Answers map[string]json.RawMessage `json:"answers"`
		Usage   json.RawMessage            `json:"usage"`
	}
	if err := decodeSemanticResponse(resp.Body, &parsed, in.FixedBackground); err != nil {
		return attempt, fmt.Errorf("jev: decode response: %w", err)
	}
	attempt.Usage = parseSemanticUsage(parsed.Usage)
	answer, err := parseClassification(parsed.Answers)
	answer.ExternalRequests = attempt.ExternalRequests
	answer.UnknownRequests = attempt.UnknownRequests
	answer.Usage = attempt.Usage
	return answer, err
}

// buildState maps the decision input into the documented state shape.
// buildState 将决策输入映射为文档定义的状态形态。
func (c *JevClient) buildState(in domain.Input) (map[string]any, media.ModelMediaAttempt) {
	history, currentTime := in.HistoryBeforeCurrent()
	if currentTime.IsZero() {
		currentTime = in.Now
	}
	recent := make([]map[string]any, 0, len(history))
	for _, m := range history {
		sender := "bot"
		if !m.IsBot {
			sender = fmt.Sprintf("user_%d", m.SenderID)
		}
		entry := map[string]any{"sender": sender, "text": semanticText(m.Text)}
		if !m.CreatedAt.IsZero() && !currentTime.IsZero() {
			entry["seconds_ago"] = int64(currentTime.Sub(m.CreatedAt).Seconds())
		}
		recent = append(recent, entry)
	}
	sender := "bot"
	if !in.Task.Message.IsBot {
		sender = fmt.Sprintf("user_%d", in.Task.Message.SenderID)
	}
	text, shape := renderIntentMessage(in.Task, true)
	state := map[string]any{
		"channel":                    in.Task.Kind,
		"current_message":            map[string]any{"sender": sender, "text": text},
		"recent_messages":            recent,
		"bot_last_spoke_seconds_ago": in.BotLastSpoke(),
		"mentions_bot":               in.MentionsBot(),
		"replies_to_bot":             in.RepliesToBot(),
	}
	if in.CallIdentity != nil && in.CallIdentity.BotID == in.Task.BotID {
		data, _ := json.Marshal(in.CallNames())
		state["bot_identity"] = json.RawMessage(data)
	} else {
		state["bot_name"] = c.cfg.BotName
	}
	if quoted := quotedMessageText(in); quoted != "" {
		state["quoted_message"] = quoted
	}
	if in.GroupContext != nil {
		delete(state, "recent_messages")
		delete(state, "current_message")
		addGroupState(state, in)
	}
	if in.Task.Kind == "group" {
		addBackgroundState(state, in.Background)
	}
	addWaitDelta(state, in)
	return state, shape
}

// quotedMessageText returns the sanitized text of the message quoted by the
// current message, when it is present in authorized history.
// quotedMessageText 返回当前消息所引用消息的脱敏文本；仅当其出现在
// 授权历史中时提供。
func quotedMessageText(in domain.Input) string {
	var replyID string
	for _, s := range in.Task.Segments {
		if s.Type == ob.SegReply {
			replyID = s.Data["id"]
		}
	}
	if replyID == "" {
		return ""
	}
	for _, m := range in.Recent {
		if itoa64(m.MessageID) == replyID {
			text := []rune(semanticText(m.Text))
			if len(text) > 500 {
				text = text[:500]
			}
			return string(text)
		}
	}
	return ""
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func semanticText(text string) string {
	if !strings.Contains(text, "[CQ:") {
		return text
	}
	var out strings.Builder
	for _, segment := range ob.ParseCQ(text) {
		switch segment.Type {
		case ob.SegText:
			out.WriteString(segment.Data["text"])
		case ob.SegImage:
			out.WriteString("[图片]")
		default:
			fmt.Fprintf(&out, "[%s]", segment.Type)
		}
	}
	return out.String()
}

func intentMediaClient(client *http.Client, headers map[string]string) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	observed := *client
	observed.Transport = audit.ModelMediaTransport{Base: client.Transport}
	return modelhttp.Client(&observed, headers)
}

func renderIntentMessage(task domain.Task, jev bool) (string, media.ModelMediaAttempt) {
	shape := media.ModelMediaAttempt{Shape: media.MediaTextOnly}
	text := task.Message.Text
	if len(task.Segments) > 0 && ob.PlainText(task.Segments) == "" {
		for _, segment := range task.Segments {
			if segment.Type == ob.SegImage {
				// Only bridge fallback text is replaced. A current transcription remains text.
				// 仅替换桥接回退文本。当前语音转写仍保留为文字。
				if allImages(task.Segments) || strings.TrimSpace(text) == "" {
					shape.Shape = media.MediaHint
					return "[图片]", shape
				}
				for _, part := range ob.ParseCQ(text) {
					if part.Type == ob.SegImage {
						shape.Shape = media.MediaHint
						return semanticText(text), shape
					}
				}
				break
			}
		}
	}
	if jev {
		text = semanticText(text)
	}
	return text, shape
}

func allImages(segments []ob.Segment) bool {
	for _, segment := range segments {
		if segment.Type != ob.SegImage {
			return false
		}
	}
	return true
}

// parseClassification extracts the fixed contract answers; missing, malformed
// or out-of-range values make the whole classification unusable.
// parseClassification 提取固定契约的回答；缺失、畸形或越界都会使整个分类不可用。
func parseClassification(answers map[string]json.RawMessage) (domain.Classification, error) {
	out := domain.Unavailable(ClassificationInvalidAnswer, 0, 0)
	if len(answers) == 0 {
		return out, fmt.Errorf("jev: empty answers")
	}
	choice := func(name string, valid func(string) bool, failure string) (string, error) {
		raw, ok := answers[name]
		if !ok {
			return "", fmt.Errorf("jev: answer %s missing", name)
		}
		var v struct {
			Choice   string `json:"choice"`
			Label    string `json:"label"`
			Category string `json:"category"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", fmt.Errorf("jev: answer %s is not a choice value", name)
		}
		for _, value := range []string{v.Choice, v.Label, v.Category} {
			if value != "" {
				if !valid(value) {
					return "", fmt.Errorf("jev: answer %s out of range: %s", name, value)
				}
				return value, nil
			}
		}
		return "", fmt.Errorf("jev: answer %s has no category", name)
	}
	noul := func(name string) (float64, error) {
		raw, ok := answers[name]
		if !ok {
			return 0, fmt.Errorf("jev: answer %s missing", name)
		}
		var v struct {
			Noul *float64 `json:"noul"`
		}
		if err := json.Unmarshal(raw, &v); err != nil || v.Noul == nil {
			return 0, fmt.Errorf("jev: answer %s is not a noul value", name)
		}
		if math.IsNaN(*v.Noul) || *v.Noul < 0 || *v.Noul > 1 {
			return 0, fmt.Errorf("jev: answer %s out of range: %v", name, *v.Noul)
		}
		return *v.Noul, nil
	}
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	scene, err := choice(domain.QuestionSceneKey, func(value string) bool {
		_, ok := domain.SceneByID(value)
		return ok
	}, ClassificationInvalidScene)
	if err != nil {
		fail(err)
	} else {
		out.PrimaryScene = scene
		out.Scenes = []string{scene}
	}
	target, err := choice(domain.QuestionTargetKey, func(value string) bool {
		switch domain.SceneTarget(value) {
		case domain.TargetSelfAgent, domain.TargetOtherAgent, domain.TargetHuman, domain.TargetGroup, domain.TargetUnknown, domain.TargetNone:
			return true
		}
		return false
	}, ClassificationInvalidTarget)
	if err != nil {
		fail(err)
	} else {
		out.Target = domain.SceneTarget(target)
	}
	state, err := choice(domain.QuestionStateKey, func(value string) bool {
		return value == domain.MessageStateComplete || value == domain.MessageStateIncomplete
	}, ClassificationInvalidState)
	if err != nil {
		fail(err)
	} else {
		out.MessageState = state
	}
	control, err := choice(domain.QuestionControlKey, func(value string) bool {
		switch domain.ControlIntent(value) {
		case domain.ControlNone, domain.ControlMuteRequest, domain.ControlUnmuteRequest, domain.ControlStopTask, domain.ControlOverreach:
			return true
		}
		return false
	}, ClassificationInvalidControl)
	if err != nil {
		fail(err)
	} else {
		out.Control = domain.ControlIntent(control)
	}
	resolved, err := noul(domain.QuestionResolvedKey)
	if err != nil {
		fail(err)
	} else {
		out.AlreadyResolved = resolved
	}
	confidence, err := noul(domain.QuestionConfidenceKey)
	if err != nil {
		fail(err)
	} else {
		out.Confidence = confidence
	}
	if firstErr != nil {
		out.FailureCode = ClassificationInvalidAnswer
		return out, firstErr
	}
	out.Available = true
	out.FailureCode = ""
	return out, nil
}
