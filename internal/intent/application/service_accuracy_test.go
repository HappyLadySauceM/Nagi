// Scene-accuracy regression tests: deterministic name-call summon, private
// question protection, and degrade attribution.
// 场景准确性回归测试：确定性名称召唤、私聊提问保护与降级归属。
package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func nameCallAnswer(t *testing.T, addressee string) SemanticDecider {
	t.Helper()
	return participationTestClassifier(func(in domain.Input) domain.Classification {
		window, err := BuildRelationShadowInput(in, nil)
		if err != nil {
			t.Fatal(err)
		}
		action := map[string]string{"bot": "new_to_bot", "group": "to_group", "other": "to_other", "unknown": "uncertain", "ack": "ack"}[addressee]
		answer, _, err := RunDialogueParticipation(window, func() ([]byte, error) {
			return v4Answer(window.TriggerID, action, nil), nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	})
}

// An independently verified name call survives a wrong model addressee.
// 核实的真实点名可纠正模型的收话人误判。
func TestEngineDirectNameCallReplies(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(40)
	task.Message.CreatedAt = time.Now()
	task.Message.Text = "nagi在不在?"
	h.decider.semantic = nameCallAnswer(t, "other")
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonSceneDirected {
		t.Fatalf("decision = %+v", last)
	}
	if last.Provider != "systemone" || last.Model != "fixture" {
		t.Fatalf("attribution = %s/%s", last.Provider, last.Model)
	}
}

// "nagi!在不在" with punctuation boundary is also a name call.
// "nagi!在不在" 带标点边界同样构成名称召唤。
func TestEngineDirectNameCallWithPunctuation(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(41)
	task.Message.CreatedAt = time.Now()
	task.Message.Text = "Nagi!在不在"
	h.decider.semantic = nameCallAnswer(t, "other")
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonSceneDirected {
		t.Fatalf("decision = %+v", last)
	}
}

// A message that merely contains the name (not opening) is not a name call.
// 仅包含名称（非开头）的消息不构成名称召唤。
func TestEngineNameInsideTextNotNameCall(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(42)
	task.Message.CreatedAt = time.Now()
	task.Message.Text = "你们知道 nagi 是谁嘛"
	h.decider.semantic = nameCallAnswer(t, "other")
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent {
		t.Fatalf("mid-text name misfired: %+v", last)
	}
}

func TestPrivateParticipationThroughProcess(t *testing.T) {
	for _, tc := range []struct {
		name, text, action                  string
		mode                                scope.ReplyMode
		control                             domain.ControlIntent
		silent, invalid, mentions, disabled bool
		unavailable, unconfigured           bool
		backgroundFailure                   string
		want                                string
		calls                               int
	}{
		{name: "普通聊天", text: "今天好累啊", action: "direct_social", want: domain.ReasonPrivateNormal, calls: 1},
		{name: "普通分享", text: "我刚到家", action: "direct_social", want: domain.ReasonPrivateNormal, calls: 1},
		{name: "没有问号的请求", text: "帮我查一下资料", action: "new_to_bot", want: domain.ReasonPrivateNormal, calls: 1},
		{name: "问号保护", text: "在吗？", action: "uncertain", want: domain.ReasonPrivateNormal, calls: 1},
		{name: "普通收尾", text: "嗯嗯", action: "ack", want: domain.ReasonPrivateClosing, silent: true, calls: 1},
		{name: "未配置仍回应普通消息", text: "今天好累啊", unconfigured: true, want: domain.ReasonPrivateNoAnswer},
		{name: "服务不可用仍回应问题", text: "这个怎么处理", unavailable: true, want: domain.ReasonPrivateNoAnswer, calls: 1},
		{name: "未配置明确静默", text: "不用回复！", unconfigured: true, silent: true, want: domain.ReasonPrivateClosing},
		{name: "服务不可用纯收尾", text: "谢谢你。", unavailable: true, silent: true, want: domain.ReasonPrivateClosing, calls: 1},
		{name: "控制静默", text: "请不要回复我", action: "new_to_bot", control: domain.ControlMuteRequest, silent: true, want: domain.ReasonMuteRequested, calls: 1},
		{name: "控制解除", text: "可以回复我了", action: "new_to_bot", control: domain.ControlUnmuteRequest, silent: true, want: domain.ReasonUnmuteRequested, calls: 1},
		{name: "存储授权撤销", text: "继续刚才的话题", backgroundFailure: "background_history_denied", silent: true, want: "background_history_denied", calls: 1},
		{name: "投递状态未知", text: "继续刚才的话题", backgroundFailure: "semantic_dispatch_unknown", silent: true, want: "semantic_dispatch_unknown", calls: 1},
		{name: "非法私聊目标", text: "今天好累啊", invalid: true, silent: true, want: domain.ReasonInvalidEvent},
		{name: "未授权的对端", text: "今天好累啊", disabled: true, silent: true, want: domain.ReasonPolicyDisabled},
		{name: "仅观察", mode: scope.ModeObserveOnly, text: "在吗？", silent: true, want: domain.ReasonObserveOnly},
		{name: "仅明确指向普通消息", mode: scope.ModeMentionOnly, text: "今天好累啊", silent: true, want: domain.ReasonNotAddressed},
		{name: "仅明确指向真实协议", mode: scope.ModeMentionOnly, text: "在吗？", mentions: true, want: domain.ReasonExplicitMention},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			capture := &focusReplyCapture{}
			h.decider.executor = capture
			mode := tc.mode
			if mode == "" {
				mode = scope.ModeIntentBased
			}
			h.decider.scopes = focusPolicy{scope.Policy{Enabled: !tc.disabled, StoreMessages: true, ReplyMode: mode}}
			task := groupTask(43)
			task.Kind, task.TargetID = "private", task.Message.SenderID
			if tc.invalid {
				task.TargetID++
			}
			task.Message.Text = tc.text
			task.Segments = []ob.Segment{ob.Text(tc.text)}
			if tc.mentions {
				task.Segments = append(atSegment(task.BotID), task.Segments...)
			}
			switch {
			case tc.unconfigured:
				h.decider.semantic = nil
			case tc.unavailable:
				h.classifier.errs = []error{errors.New("offline model")}
			case tc.backgroundFailure != "":
				h.classifier.answer = []domain.Classification{{BackgroundFailure: tc.backgroundFailure}}
			case tc.action != "":
				task.Message.CreatedAt = time.Now()
				window, err := BuildRelationShadowInput(domain.Input{Task: task, GroupParticipation: true,
					Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: mode}}, nil)
				if err != nil {
					t.Fatal(err)
				}
				fields := map[string]any{}
				if tc.control != "" {
					fields["control"] = string(tc.control)
				}
				answer, _, err := RunDialogueParticipation(window, func() ([]byte, error) {
					return v4Answer(window.TriggerID, tc.action, fields), nil
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				h.classifier.answer = []domain.Classification{answer}
			}

			if err := h.decider.ProcessTask(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			decision := h.recorder.decisions[0]
			if decision.ReasonCode != tc.want || (decision.Decision == domain.DecisionSilent) != tc.silent ||
				h.classifier.calls != tc.calls || (len(capture.tasks) == 0) != tc.silent {
				t.Fatalf("decision=%s/%s calls=%d replies=%d", decision.Decision, decision.ReasonCode, h.classifier.calls, len(capture.tasks))
			}
			if tc.calls > 0 {
				input := h.classifier.inputs[0]
				if !input.GroupParticipation || input.SemanticV3 || input.UseParticipantContext || len(input.Recent) != 0 {
					t.Fatalf("unexpected private decision input %+v", input)
				}
			}
			if len(capture.tasks) != 0 && capture.tasks[0].ReplyParticipation != (mode == scope.ModeIntentBased) {
				t.Fatal("reply lost the committed decision's pipeline")
			}
			if tc.control == domain.ControlMuteRequest && !h.silences.active[task.Message.SenderID] ||
				tc.control == domain.ControlUnmuteRequest && len(h.silences.lifts) != 1 {
				t.Fatal("verified private control did not update the owner's silence")
			}
		})
	}
}

func TestPrivateDispatchRechecksCommittedPolicy(t *testing.T) {
	base := scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased, Version: 1}
	for _, tc := range []struct {
		name   string
		revoke func(*scope.Policy)
	}{
		{"历史授权撤销", func(p *scope.Policy) { p.AllowHistoryRead = false }},
		{"改为仅明确指向", func(p *scope.Policy) { p.ReplyMode = scope.ModeMentionOnly }},
		{"关闭当前会话发送", func(p *scope.Policy) { p.ToolPermissions = map[string]bool{"qq.reply.current": false} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			h.decider.scopes = focusPolicy{base}
			task := groupTask(45)
			task.Kind, task.TargetID = "private", task.Message.SenderID
			task.Message.Text = "这条消息可以直接回答"
			capture := &focusReplyCapture{}
			h.decider.executor = capture
			h.decider.semantic = participationTestClassifier(func(domain.Input) domain.Classification {
				changed := base
				tc.revoke(&changed)
				h.decider.scopes = focusPolicy{changed}
				return participationAnswer(domain.GroupRelationDirected, domain.ControlNone)
			})
			if err := h.decider.ProcessTask(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			if len(h.recorder.decisions) != 1 || h.recorder.decisions[0].Decision != domain.DecisionReply || len(capture.tasks) != 0 {
				t.Fatalf("policy change did not block dispatch: decisions=%d replies=%d", len(h.recorder.decisions), len(capture.tasks))
			}
		})
	}
}

// Degrade with a name call replies via direct_name_call instead of systemone_unavailable.
// 分类器不可用时名称召唤经 direct_name_call 回复，而不是 systemone_unavailable。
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
	task.Message.CreatedAt = time.Now()
	task.Message.Text = "ssddffqxc在不在？"
	h.decider.semantic = nameCallAnswer(t, "bot")
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonSceneDirected {
		t.Fatalf("decision = %+v", last)
	}
}

// A short latin token that merely shares letters with the name does not fire.
// 仅与名称共享字母的短拉丁词元不触发名称召唤。
func TestEngineShortTokenNotNameCall(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
	task := groupTask(47)
	task.Message.CreatedAt = time.Now()
	task.Message.Text = "nag 有人遇到过吗"
	h.decider.semantic = nameCallAnswer(t, "bot")
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent {
		t.Fatalf("short token misfired: %+v", last)
	}
}

// The group-card nickname resolved per conversation counts as a summon name.
// 按会话解析出的群名片昵称同样构成召唤称呼。
func TestEngineGroupCardNicknameReplies(t *testing.T) {
	h := newEngineHarness(t)
	h.decider.groupNickname = func(context.Context, int64, string, int64) string { return "nagi,ssddffqxc547" }
	task := groupTask(48)
	task.Message.CreatedAt = time.Now()
	task.Message.Text = "nagi,ssddffqxc547在不在？"
	h.decider.semantic = nameCallAnswer(t, "bot")
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonSceneDirected {
		t.Fatalf("decision = %+v", last)
	}
}
