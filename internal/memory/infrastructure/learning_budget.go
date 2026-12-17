package infrastructure

import (
	"encoding/json"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

const chatFramingTokens = 16

// Reserve reasoning and answer tokens together, leaving room for learning input.
// 推理与正文共享输出额度，同时给学习输入留出空间。
func learningOutput(p models.Profile) int {
	output := 4096
	if p.MaxOutputTokens > 0 {
		output = p.MaxOutputTokens
	}
	return min(output, max(1, contextbudget.Window(0, p.ContextWindow)/2))
}

// Both the claim and the model call measure the rendered prompt, including JSON escaping.
// 认领和发送共用渲染后的提示词计量，包含 JSON 转义开销。
type learningInput struct {
	meter            contextbudget.Meter
	system, template string
	fixed, limit     int
}

func newLearningInput(model string, prompt domain.ExtractionPrompt, social bool, limit int) learningInput {
	if prompt.UserTemplate == "" {
		prompt.UserTemplate = "聊天消息：\n{{messages_json}}"
	}
	if prompt.SystemPrompt == "" {
		prompt.SystemPrompt = extractionSystemPrompt
	}
	instructions := learningInstructions + topicInstructions()
	if social {
		instructions = topicInstructions() + "\n本次只补充互动观察和共同经历。仅输出 observe、episode，candidates 固定为空数组。不要输出推理或解释。"
	}
	system := prompt.SystemPrompt + instructions
	meter := contextbudget.For(model)
	// Reserve framing for the two chat messages and assistant prefix.
	// 为两条聊天消息及回复前缀预留封装开销。
	return learningInput{meter: meter, system: system, template: prompt.UserTemplate, fixed: meter.Count(system) + chatFramingTokens, limit: limit}
}

func sourceInput(scope domain.ExtractionScope) extractionInput {
	return extractionInput{BotID: scope.BotID, ConversationID: scope.ConversationID, ScopeType: scope.ScopeType, ScopeID: scope.ScopeID, Messages: []extractionInputMessage{}}
}

func inputMessage(m domain.ExtractionSourceMessage) extractionInputMessage {
	var at int64
	if !m.CreatedAt.IsZero() {
		at = m.CreatedAt.Unix()
	}
	return extractionInputMessage{At: at, PlatformID: m.PlatformID, References: m.References, Visual: m.Visual, MessageID: m.ID, SenderID: m.SenderID, Text: m.Text, ProfileLearning: m.ProfileLearning}
}

func (p learningInput) render(input extractionInput) ([]byte, string, int) {
	raw, _ := json.Marshal(input)
	user := strings.ReplaceAll(p.template, "{{messages_json}}", string(raw))
	return raw, user, p.fixed + p.meter.Count(user)
}

func (p learningInput) count(input extractionInput) int {
	_, _, tokens := p.render(input)
	return tokens
}

// Only a single oversized source can be shortened. Never acknowledge unseen batch members.
// 仅裁剪单条超长正文，不把未发送的批次成员记为已完成。
func (p learningInput) fit(input extractionInput, background []domain.TopicLine) (extractionInput, error) {
	if p.count(input) > p.limit {
		if len(input.Messages) != 1 {
			return input, domain.ExtractionOutputTruncated
		}
		text := []rune(input.Messages[0].Text)
		n := fittingPrefix(len(text), func(n int) bool {
			input.Messages[0].Text = string(text[:n]) + extractionTruncationMarker
			return p.count(input) <= p.limit
		})
		if n == 0 {
			return input, domain.ExtractionFailure("extract_budget_too_small")
		}
		input.Messages[0].Text = string(text[:n]) + extractionTruncationMarker
	}
	n := fittingPrefix(len(background), func(n int) bool {
		input.Background = background[:n]
		return p.count(input) <= p.limit
	})
	input.Background = background[:n]
	return input, nil
}

func fittingPrefix(n int, fits func(int) bool) int {
	lo, hi := 0, min(1, n)
	for hi < n && fits(hi) {
		lo, hi = hi, min(n, 2*hi)
	}
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}
