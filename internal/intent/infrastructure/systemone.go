// SystemOne HTTP adapter for scene classification.
// 用于场景分类的 SystemOneHTTP 适配器。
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

// SystemOneConfig configures the SystemOne HTTP adapter.
// SystemOneConfig 配置 SystemOne HTTP 适配器。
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

type SystemOneConfig struct {
	CurrentImageReader media.MessageReader
	HTTPHeaders        map[string]string
	Transport          http.RoundTripper
	MaxOutputTokens    int
	Thinking           bool
	ReasoningEffort    string
	ContextWindow      int
	Endpoint           string // 形如 https://api.typesafe.ai/v1/systemone
	APIKey             string // Bearer 凭据；来自环境变量
	Model              string
	BotName            string
	Timeout            time.Duration
}

// SystemOneClient calls the SystemOne API; any malformed or out-of-range response
// is an error so the pipeline can degrade to rules-only.
// SystemOneClient 调用 SystemOne API；任何畸形或越界响应都视为错误，
// 让流水线降级为仅规则决策。
type SystemOneClient struct {
	cfg    SystemOneConfig
	client *http.Client
	logger *slog.Logger
}

// NewSystemOneClient builds the client.
// NewSystemOneClient 构建客户端。
func NewSystemOneClient(cfg SystemOneConfig, logger *slog.Logger) (*SystemOneClient, error) {
	if cfg.Endpoint == "" || cfg.Model == "" || logger == nil {
		return nil, fmt.Errorf("intent: systemone endpoint and model are required")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Second
	}
	return &SystemOneClient{cfg: cfg, client: &http.Client{Timeout: cfg.Timeout, Transport: cfg.Transport}, logger: logger}, nil
}

// systemOneQuestion is one question entry of the SystemOne contract.
// systemOneQuestion 是 SystemOne 契约中的一个提问。
type systemOneQuestion struct {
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
func questionsFromSpecs(specs map[string]domain.PromptQuestion) map[string]systemOneQuestion {
	out := make(map[string]systemOneQuestion, len(specs))
	for name, q := range specs {
		out[name] = systemOneQuestion{Type: q.Type, Instructions: q.Instructions, Criteria: q.Criteria}
	}
	return out
}

// recordSystemOneQuestions records the actual request order and question hash
// without exporting rendered instructions or the state containing chat content.
// recordSystemOneQuestions 记录实际请求顺序与问题哈希，不导出渲染后的问题文案或聊天状态。
func recordSystemOneQuestions(span trace.Span, wireQuestions map[string]systemOneQuestion) {
	keys := make([]string, 0, len(wireQuestions))
	for key := range wireQuestions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	span.SetAttributes(
		attribute.String("langfuse.observation.metadata.systemone_question_hash", systemOneQuestionHash(wireQuestions)),
		attribute.StringSlice("langfuse.observation.metadata.systemone_request_keys", keys),
	)
}

// Decide builds the state payload, calls the API and parses answers defensively.
// Decide 构建状态负载、调用 API 并防御性地解析回答。
func (c *SystemOneClient) Decide(ctx context.Context, in domain.Input) (domain.Classification, error) {
	if in.SemanticV3 {
		return classifyV3(ctx, in, c.cfg.CurrentImageReader, c.DecideV3)
	}
	state, shape := c.buildState(in)
	specs := classificationSpecs(in)
	wireQuestions := questionsFromSpecs(specs)
	if in.IntentImage != nil {
		for key, question := range wireQuestions {
			question.Instructions += " " + domain.IntentImageInstruction
			wireQuestions[key] = question
		}
	}
	if in.ActiveFocus() {
		q := domain.FocusRelationQuestion()
		wireQuestions[domain.QuestionFocusRelationKey] = systemOneQuestion{Type: q.Type, Instructions: q.Instructions, Criteria: q.Criteria}
		target := wireQuestions[domain.QuestionTargetKey]
		target.Instructions += " 群聊是消息的发送渠道。请结合 focus_dialogue 判断最后发言者在跟谁说话。承接机器人上一条提问或邀请时，接收者为 self_agent；明确向大家发问时，接收者为 group；明确向其他人发问时为 human。"
		target.Criteria = map[string]string{"self_agent": "向上一轮发言的机器人提问、回答或继续对话（隐含的你也是机器人）", "human": "当前发言主动点名或转向本机器人之外的具体用户", "group": "当前发言明确面向整个群寻求回应", "none": "当前发言是自言自语", "unknown": "无法从对话判断收件人"}
		wireQuestions[domain.QuestionTargetKey] = target
		relation := wireQuestions[domain.QuestionFocusRelationKey]
		relation.Instructions += " 你是对话中的机器人。阅读 focus_dialogue，判断当前用户相对于机器人上一句发言的回应关系。"
		wireQuestions[domain.QuestionFocusRelationKey] = relation
	}
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		prompt := in.Prompt
		if prompt.SystemOne == nil {
			prompt = domain.BuiltinPrompt(domain.PromptProviderSystemOne)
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
	answers, attempt, err := c.ask(ctx, state, wireQuestions, shape, in.FixedBackground)
	if err != nil {
		return attempt, err
	}
	answer, err := parseClassification(answers, in.ActiveFocus())
	answer.ExternalRequests = attempt.ExternalRequests
	answer.UnknownRequests = attempt.UnknownRequests
	answer.Usage = attempt.Usage
	return answer, err
}

func (c *SystemOneClient) ask(ctx context.Context, state any, wireQuestions map[string]systemOneQuestion, shape media.ModelMediaAttempt, strict bool, images ...map[string]string) (map[string]json.RawMessage, domain.Classification, error) {
	payload := map[string]any{
		"model":     c.cfg.Model,
		"state":     state,
		"questions": wireQuestions,
	}
	if len(images) == 1 {
		payload["image"] = images[0]
	} else if len(images) > 1 {
		payload["images"] = images
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, domain.Classification{}, fmt.Errorf("systemone: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, domain.Classification{}, fmt.Errorf("systemone: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	req.GetBody = nil
	resp, err := intentMediaClient(c.client, c.cfg.HTTPHeaders).Do(req.WithContext(audit.WithModelMedia(ctx, "intent.media_request", shape)))
	if errors.Is(err, audit.ErrModelMediaStart) {
		return nil, domain.Classification{}, audit.ErrModelMediaStart
	}
	attempt := domain.Classification{ExternalRequests: 1}
	if err != nil {
		return nil, attempt, fmt.Errorf("systemone: call: %w", err)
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
			return nil, attempt, ErrDecisionModelUnavailable
		}
		c.logger.Warn("systemone request failed", "status", resp.StatusCode)
		return nil, attempt, fmt.Errorf("systemone: unexpected status %d", resp.StatusCode)
	}
	var parsed struct {
		Answers map[string]json.RawMessage `json:"answers"`
		Usage   json.RawMessage            `json:"usage"`
	}
	if err := decodeSemanticResponse(resp.Body, &parsed, strict); err != nil {
		return nil, attempt, fmt.Errorf("systemone: decode response: %w", err)
	}
	attempt.Usage = parseSemanticUsage(parsed.Usage)
	return parsed.Answers, attempt, nil
}

// buildState maps the decision input into the documented state shape.
// buildState 将决策输入映射为文档定义的状态形态。
func (c *SystemOneClient) buildState(in domain.Input) (map[string]any, media.ModelMediaAttempt) {
	history, currentTime := in.HistoryBeforeCurrent()
	if currentTime.IsZero() {
		currentTime = in.Now
	}
	recent := make([]map[string]any, 0, len(history))
	for _, m := range history {
		sender := "bot"
		if !m.IsSelf(in.Task.BotID) {
			sender = fmt.Sprintf("user_%d", m.SenderID)
		}
		entry := map[string]any{"sender": sender, "text": semanticText(m.Text)}
		if !m.CreatedAt.IsZero() && !currentTime.IsZero() {
			entry["seconds_ago"] = int64(currentTime.Sub(m.CreatedAt).Seconds())
		}
		recent = append(recent, entry)
	}
	sender := "bot"
	if !in.Task.Message.IsSelf(in.Task.BotID) {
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
	if in.IntentImage != nil {
		state[domain.IntentImageStateKey] = in.IntentImage.ModelEvidence()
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
	addFocusState(state, in)
	return state, shape
}

func addFocusState(state map[string]any, in domain.Input) {
	if in.ActiveFocus() {
		current, _ := renderIntentMessage(in.Task, true)
		dialogue := fmt.Sprintf("机器人刚才对当前用户说：%q\n同一用户现在说：%q", semanticText(in.Focus.Text), current)
		if in.Focus.SourceText != "" {
			state["trigger_user_message"] = semanticText(in.Focus.SourceText)
		}
		state["focus_dialogue"] = dialogue
		state["focus_turn"] = map[string]any{"bot_text": semanticText(in.Focus.Text), "for_current_sender": true, "seconds_ago": int64(in.Task.Message.CreatedAt.Sub(in.Focus.SentAt).Seconds())}
	}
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

func renderIntentMessage(task domain.Task, systemOne bool) (string, media.ModelMediaAttempt) {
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
	if systemOne {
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
func parseClassification(answers map[string]json.RawMessage, requireFocus bool) (domain.Classification, error) {
	out := domain.Unavailable(ClassificationInvalidAnswer, 0, 0)
	if len(answers) == 0 {
		return out, fmt.Errorf("systemone: empty answers")
	}
	choice := func(name string, valid func(string) bool, failure string) (string, error) {
		raw, ok := answers[name]
		if !ok {
			return "", fmt.Errorf("systemone: answer %s missing", name)
		}
		var v struct {
			Choice   string `json:"choice"`
			Label    string `json:"label"`
			Category string `json:"category"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", fmt.Errorf("systemone: answer %s is not a choice value", name)
		}
		for _, value := range []string{v.Choice, v.Label, v.Category} {
			if value != "" {
				if !valid(value) {
					return "", fmt.Errorf("systemone: answer %s out of range: %s", name, value)
				}
				return value, nil
			}
		}
		return "", fmt.Errorf("systemone: answer %s has no category", name)
	}
	noul := func(name string) (float64, error) {
		raw, ok := answers[name]
		if !ok {
			return 0, fmt.Errorf("systemone: answer %s missing", name)
		}
		var v struct {
			Noul *float64 `json:"noul"`
		}
		if err := json.Unmarshal(raw, &v); err != nil || v.Noul == nil {
			return 0, fmt.Errorf("systemone: answer %s is not a noul value", name)
		}
		if math.IsNaN(*v.Noul) || *v.Noul < 0 || *v.Noul > 1 {
			return 0, fmt.Errorf("systemone: answer %s out of range: %v", name, *v.Noul)
		}
		return *v.Noul, nil
	}
	invalidFields := 0
	var firstErr error
	fail := func(err error) {
		invalidFields++
		if firstErr == nil {
			firstErr = err
		}
	}
	scene, err := choice(domain.QuestionSceneKey, domain.SelectableScene, ClassificationInvalidScene)
	if err != nil {
		fail(err)
	} else {
		out.PrimaryScene = scene
		out.Scenes = []string{scene}
	}
	target, err := choice(domain.QuestionTargetKey, func(value string) bool {
		return domain.SceneTarget(value).Valid()
	}, ClassificationInvalidTarget)
	if err != nil {
		fail(err)
	} else {
		out.Target = domain.SceneTarget(target)
		out.ModelEvidence.Target = out.Target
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
	if requireFocus {
		relation, err := choice(domain.QuestionFocusRelationKey, func(value string) bool { return domain.FocusRelation(value).Valid() }, ClassificationInvalidAnswer)
		if err != nil {
			fail(err)
		} else {
			out.FocusRelation = domain.FocusRelation(relation)
			out.ModelEvidence.FocusRelation = out.FocusRelation
		}
	}
	if firstErr != nil {
		expected := len(domain.ClassificationQuestionOrder())
		if requireFocus {
			expected++
		}
		out.ModelEvidence.Partial = invalidFields < expected
		out.FailureCode = ClassificationInvalidAnswer
		return out, firstErr
	}
	out.Available = true
	out.FailureCode = ""
	return out, nil
}
