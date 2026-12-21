// Scene-accuracy regression tests: deterministic name-call summon, private
// question protection, and degrade attribution.
// 场景准确性回归测试：确定性名称召唤、私聊提问保护与降级归属。
package application

import (
	"context"
	"errors"
	"strings"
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

// A verified name call skips semantic routing.
// 确认的名称呼叫直接跳过语义判断。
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
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall || last.Snapshot.Input.IntentAsked {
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
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonDirectNameCall || last.Snapshot.Input.IntentAsked {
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

func TestLocalAddressRouting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
		want  domain.Decision
		calls int
	}{
		{"call", []string{
			"nagi",
			"NaGi？",
			"NAGI！",
			"nagi 在嘛？",
			"nagi在嘛？",
			"nagi，睡了没",
			"nagi 干啥呢",
			"nagi 出来一下",
			"nagi 告诉我今天的天气",
			"nagi 你知道我喜欢吃什么嘛？",
			"nagi 今天吃什么？",
			"nagi 我喜欢吃什么？",
			"nagi 帮我查一下天气",
			"nagi，看看这张图片",
			"nagi，分析一下这个文件",
			"你怎么看，nagi？",
			"这个问题，nagi，你怎么看？",
			"nagi，" + strings.Repeat("正文", 350) + "请总结",
		}, domain.DecisionReply, 0},
		{"discussion", []string{
			"大家觉得nagi怎么样？",
			"有人知道nagi是谁吗？",
			"nagi 的模型是什么？",
			"nagi 昨天说了什么？",
			"我刚才问了nagi",
			"我觉得nagi挺好用的",
			"他说“nagi 在嘛？”",
			"> nagi 在嘛？",
			"`nagi 在嘛？`",
			"nagi，这个我还是问小王吧",
			"nagi，大家觉得怎么样？",
			"nagi，你们觉得好用吗？",
			"nagi 各位用过吗？",
			"nagi 用的什么模型？",
			"nagi 这次回答得怎么样？",
			"nagi，谢谢",
			"nagi，" + strings.Repeat("正文", 350) + "。改问小陈",
		}, domain.DecisionSilent, 0},
		{"uncertain", []string{
			"nagi 怎么了？",
			"nagi 今天正常吗？",
			"nagi 怎么又不回复了",
			"nagi 真聪明",
			"nagi 还能用吗？",
			"nagi 怎么一直不回我？",
			"nagi 还活着吗？",
			"nagi 和小王谁更厉害？",
			"nagi 今天又挂了",
			"nagi 这个机器人好用吗？",
			"nagi 怎么用？",
			"nagi 好用吗？",
			"nagi 今天怎么这么慢？",
			"nagios 在嘛？",
			"nagi_test",
			"https://example.com/nagi",
			"nagi@example.com",
			"nagi，停一下",
			"nagi 取消上个任务",
			"nagi，不要回复我",
			"nagi，继续刚才的问题",
		}, domain.DecisionSilent, 1},
	} {
		for i, text := range tc.texts {
			t.Run(tc.name+"/"+string([]rune(text)[:min(len([]rune(text)), 24)]), func(t *testing.T) {
				h := newEngineHarness(t)
				h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "config" }
				h.decider.scopes = &fakeAuthorizer{allowReply: true, allowHistoryRead: true}
				capture := &focusReplyCapture{}
				h.decider.executor = capture
				task := groupTask(int64(500 + i))
				task.Message.CreatedAt = time.Now()
				task.Message.Text = text
				task.Segments = []ob.Segment{ob.Text(text)}
				if err := h.decider.ProcessTask(t.Context(), task); err != nil {
					t.Fatal(err)
				}
				if len(h.recorder.decisions) != 1 || h.classifier.calls != tc.calls {
					t.Fatalf("decisions=%d classifier=%d", len(h.recorder.decisions), h.classifier.calls)
				}
				got := h.recorder.decisions[0]
				if got.Decision != tc.want || got.Snapshot.Input.IntentAsked != (tc.calls > 0) {
					t.Fatalf("outcome=%s reason=%s asked=%t", got.Decision, got.ReasonCode, got.Snapshot.Input.IntentAsked)
				}
				if tc.calls == 0 && (got.Steps[2].Status != domain.NodeStatusSkipped || got.Steps[3].Status != domain.NodeStatusSkipped || got.Snapshot.Classification.ExternalRequests != 0) {
					t.Fatal("unexpected semantic work")
				}
				if tc.want == domain.DecisionReply {
					if len(capture.tasks) != 1 || capture.tasks[0].ReplyPlan == nil || capture.tasks[0].ReplyPlan.ReadOnlyFallback || capture.tasks[0].ReplyPlan.Addressee != "bot" {
						t.Fatalf("expected one normal reply, got %d", len(capture.tasks))
					}
				} else if len(capture.tasks) != 0 {
					t.Fatal("unexpected dispatch")
				}
			})
		}
	}
}

func TestLocalAddressPolicyAndSegments(t *testing.T) {
	h := newEngineHarness(t)
	in := domain.Input{Task: groupTask(600), CallIdentity: &domain.CallIdentity{BotID: 100, CallName: "Nagi"}, Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased}}
	in.Task.Message.Text = "nagi 在嘛？"
	for _, segments := range [][]ob.Segment{
		{ob.Text("na"), {Type: ob.SegImage}, ob.Text("gi 在嘛？")},
		{ob.Text("nagi 在嘛？"), ob.At(55)},
		{ob.Reply(401), ob.Text("nagi 在嘛？")},
		{ob.Text("nagi 在嘛？"), {Type: ob.SegAt, Data: map[string]string{"qq": "all"}}},
	} {
		in.Task.Segments = segments
		if got, _ := h.decider.EvaluateSimulation(t.Context(), in, true); got.Decision != domain.DecisionSilent {
			t.Fatalf("unsafe direct dispatch: %+v", segments)
		}
	}
	if h.classifier.calls != 4 {
		t.Fatalf("missing semantic checks: %d", h.classifier.calls)
	}
	in.Task.Segments = []ob.Segment{ob.Text(in.Task.Message.Text)}
	for _, mode := range []scope.ReplyMode{scope.ModeObserveOnly, scope.ModeMentionOnly, scope.ModeIntentBased} {
		in.Policy.ReplyMode = mode
		h.silences.active[in.Task.Message.SenderID] = mode == scope.ModeIntentBased
		if got, _ := h.decider.EvaluateSimulation(t.Context(), in, true); got.Decision != domain.DecisionSilent {
			t.Fatalf("policy bypass: %s", mode)
		}
	}
	in.GroupParticipation = true
	in.Task.Segments = append(in.Task.Segments, ob.Segment{Type: ob.SegImage})
	p := LocalAddressClassification(in, ParticipationMetadata(in)).GroupParticipation
	if p == nil || !domain.PlanReply(domain.DecisionReply, p).NeedsCapability("media") {
		t.Fatal("lost media capability")
	}
}

func TestLocalMentionGreeting(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(700)
	task.Segments = []ob.Segment{ob.At(100), ob.Text(" 在嘛？")}
	if err := h.decider.ProcessTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if h.classifier.calls != 0 || len(h.recorder.decisions) != 1 || h.recorder.decisions[0].ReasonCode != domain.ReasonExplicitMention {
		t.Fatal("mention greeting did not take the local route")
	}
}

func BenchmarkLocalAddress(b *testing.B) {
	in := domain.Input{Task: groupTask(700), GroupParticipation: true, CallIdentity: &domain.CallIdentity{BotID: 100, CallName: "nagi"}}
	in.Task.Segments = []ob.Segment{ob.Text("nagi 在嘛？")}
	for b.Loop() {
		if ParticipationMetadata(in).LocalReason != domain.ReasonDirectNameCall {
			b.Fatal("missed direct name")
		}
	}
}
