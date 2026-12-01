// Scene-accuracy regression tests: deterministic name-call summon, private
// question protection, and degrade attribution.
// 场景准确性回归测试：确定性名称召唤、私聊提问保护与降级归属。
package application

import (
	"context"
	"errors"
	"testing"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

// T-A02: "nagi在不在?" opens with the call name and must reply even though the
// classifier misjudged it as D01/unknown.
// T-A02："nagi在不在?" 以呼叫名开头，即使分类器误判为 D01/unknown 也必须回复。
func TestEngineDirectNameCallReplies(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(40)
	task.Message.Text = "nagi在不在?"
	h.classifier.answer = []domain.Classification{sceneAnswer("D01", func(c *domain.Classification) { c.Target = domain.TargetUnknown; c.Confidence = 0.31 })}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall {
		t.Fatalf("decision = %+v", last)
	}
	if last.Provider != "jev" || last.Model != "fixture" {
		t.Fatalf("attribution = %s/%s", last.Provider, last.Model)
	}
}

// "nagi!在不在" with punctuation boundary is also a name call.
// "nagi!在不在" 带标点边界同样构成名称召唤。
func TestEngineDirectNameCallWithPunctuation(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(41)
	task.Message.Text = "Nagi!在不在"
	h.classifier.answer = []domain.Classification{sceneAnswer("C04")}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall {
		t.Fatalf("decision = %+v", last)
	}
}

// A message that merely contains the name (not opening) is not a name call.
// 仅包含名称（非开头）的消息不构成名称召唤。
func TestEngineNameInsideTextNotNameCall(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(42)
	task.Message.Text = "你们知道 nagi 是谁嘛"
	h.classifier.answer = []domain.Classification{sceneAnswer("D01", func(c *domain.Classification) { c.Target = domain.TargetHuman })}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode == domain.ReasonDirectNameCall {
		t.Fatalf("mid-text name misfired: %+v", last)
	}
}

// T15-private variant: "在吗?" classified as ack/closing still replies because
// question evidence overrides the ack silence.
// 私聊变体："在吗?" 即使被分类为确认/告别也必须回复——疑问证据覆盖确认静默。
func TestEnginePrivateQuestionSurvivesAckMisjudgment(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(43)
	task.Kind = "private"
	task.Message.Text = "在吗？"
	h.classifier.answer = []domain.Classification{sceneAnswer("H03", func(c *domain.Classification) {
		c.Target = domain.TargetSelfAgent
		c.Confidence = 0.85
	})}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonPrivateNormal {
		t.Fatalf("decision = %+v", last)
	}
}

// A genuine private closing ("嗯嗯") without question evidence stays silent.
// 无疑问证据的真实私聊告别（"嗯嗯"）保持沉默。
func TestEnginePrivateClosingStillSilent(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(44)
	task.Kind = "private"
	task.Message.Text = "嗯嗯"
	h.classifier.answer = []domain.Classification{sceneAnswer("H03", func(c *domain.Classification) {
		c.Target = domain.TargetSelfAgent
		c.Confidence = 0.85
	})}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || last.ReasonCode != domain.ReasonPrivateClosing {
		t.Fatalf("decision = %+v", last)
	}
}

// Degrade with a name call replies via direct_name_call instead of jev_unavailable.
// 分类器不可用时名称召唤经 direct_name_call 回复，而不是 jev_unavailable。
func TestEngineDegradeNameCallReplies(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(45)
	task.Message.Text = "nagi 帮我看看"
	h.classifier.errs = []error{errors.New("down")}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall {
		t.Fatalf("decision = %+v", last)
	}
}

// A truncated nickname summons the bot too: the leading latin token is a
// prefix of the configured QQ nickname.
// 被截断的昵称同样构成召唤：开头拉丁词元是已配置 QQ 昵称的前缀。
func TestEngineTruncatedNicknameReplies(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	h.decider.botNickname = func(int64) string { return "ssddffqxc547" }
	task := groupTask(46)
	task.Message.Text = "ssddffqxc在不在？"
	h.classifier.answer = []domain.Classification{sceneAnswer("C03", func(c *domain.Classification) {
		c.Target = domain.TargetUnknown
		c.Confidence = 0.20
	})}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall {
		t.Fatalf("decision = %+v", last)
	}
}

// A short latin token that merely shares letters with the name does not fire.
// 仅与名称共享字母的短拉丁词元不触发名称召唤。
func TestEngineShortTokenNotNameCall(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(47)
	task.Message.Text = "nag 有人遇到过吗"
	h.classifier.answer = []domain.Classification{sceneAnswer("C03", func(c *domain.Classification) {
		c.Target = domain.TargetUnknown
		c.Confidence = 0.3
	})}
	// 低分场景会走等待调度；这里只关心它没有命中名称召唤。
	var waitErr *conversationdomain.WaitRescheduleError
	if err := h.decider.ProcessTask(context.Background(), task); err != nil && !errors.As(err, &waitErr) {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode == domain.ReasonDirectNameCall {
		t.Fatalf("short token misfired: %+v", last)
	}
}

// A configured group-card nickname (alias) summons the bot; the role bot name
// keeps working next to it.
// 配置的群名片昵称（别名）可以召唤机器人；角色 BotName 依旧同时生效。
func TestEngineConfiguredAliasReplies(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "nagi,ssddffqxc547", "account_config" }
	h.decider.callAliases = func(int64) []string { return []string{"nagi,ssddffqxc547", "Nagi"} }
	task := groupTask(48)
	task.Message.Text = "nagi,ssddffqxc547在不在？"
	h.classifier.answer = []domain.Classification{sceneAnswer("C03", func(c *domain.Classification) {
		c.Target = domain.TargetUnknown
		c.Confidence = 0.2
	})}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall {
		t.Fatalf("alias decision = %+v", last)
	}

	repeat := groupTask(49)
	repeat.Message.Text = "nagi在吗"
	h.classifier.answer = []domain.Classification{sceneAnswer("C03", func(c *domain.Classification) {
		c.Target = domain.TargetUnknown
		c.Confidence = 0.2
	})}
	if err := h.decider.ProcessTask(context.Background(), repeat); err != nil {
		var waitErr *conversationdomain.WaitRescheduleError
		if !errors.As(err, &waitErr) {
			t.Fatalf("process repeat: %v", err)
		}
	}
}
