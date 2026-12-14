package application

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func TestGroupParticipationSingleDecision(t *testing.T) {
	type scenario struct {
		name, text, addressee, relation, need, want string
		finalAddressee                              string
		refs, mentions, quotes                      []string
		prepare                                     func(*RelationShadowInput)
	}
	pair := []string{"m4", "m1", "m2"}
	trigger := []string{"m4"}
	for _, tc := range []scenario{
		{name: "同人追问真人插话不打断", text: "那它的半径呢？", addressee: "bot", relation: "continuation", need: "needed", refs: pair, want: domain.GroupRelationContinuation},
		{name: "向同一个机器人补条件", text: "再加上大气成分对照，用表格。", addressee: "bot", relation: "supplement", need: "needed", refs: pair, want: domain.GroupRelationContinuation},
		{name: "同人改口", text: "我说的是火星半径，不是直径。", addressee: "bot", relation: "correction", need: "needed", refs: pair, want: domain.GroupRelationContinuation},
		{name: "群友转向优先", text: "小陈，刚才的回答你怎么看？", addressee: "other", relation: "new", need: "needed", refs: pair, want: domain.GroupRelationOther},
		{name: "没有机器人呼语时外部艾特的转向仍有效", text: "这个你清楚吗？", addressee: "bot", finalAddressee: "other", relation: "continuation", need: "needed", refs: pair, mentions: []string{"member_2"}, want: domain.GroupRelationOther},
		{name: "引用机器人只作背景", text: "小陈，这个测量你看靠谱吗？", addressee: "other", relation: "new", need: "needed", refs: []string{"m4", "m2", "m3"}, quotes: []string{"m2"}, want: domain.GroupRelationOther},
		{name: "点名是新的需求", text: "@你，再说一下月球。", addressee: "bot", relation: "new", need: "needed", refs: trigger, mentions: []string{"agent"}, want: domain.GroupRelationDirected},
		{name: "合法个性化称呼", text: "小查，支持读取 PDF 吗？", addressee: "bot", relation: "new", need: "needed", refs: trigger, prepare: func(in *RelationShadowInput) { in.SelfNames = map[string]string{"call_name": "小查"} }, want: domain.GroupRelationDirected},
		{name: "句末直接称呼", text: "能解释这个吗，Nagi？", addressee: "bot", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationDirected},
		{name: "引用机器人仍然在问别人", text: "Nagi 说过轴承需要换，小黎你怎么看？", addressee: "other", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationOther},
		{name: "开头提到机器人但另有呼语", text: "Nagi，小黎，你能解释一下吗？", addressee: "other", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationOther},
		{name: "句首完整呼语覆盖模型和只作讨论对象的艾特", text: "Nagi，怎么查转速？", addressee: "other", finalAddressee: "bot", relation: "new", need: "needed", refs: trigger, mentions: []string{"member_2"}, want: domain.GroupRelationDirected},
		{name: "匹配账号在本群的名片", text: "白鹭姐，可以讲一下光的折射吗？", addressee: "bot", relation: "new", need: "needed", refs: trigger, prepare: func(in *RelationShadowInput) { in.SelfNames = map[string]string{"group_nickname": "白鹭姐"} }, want: domain.GroupRelationDirected},
		{name: "无法核验的陌生称呼", text: "阿墨，支持读取 PDF 吗？", addressee: "bot", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationNoResponse},
		{name: "提及对象只是主题", text: "Nagi，比较一下小陈的观点。", addressee: "bot", relation: "new", need: "needed", refs: trigger, mentions: []string{"member_2"}, want: domain.GroupRelationDirected},
		{name: "带艾特的预告无需回复", text: "我等下发截图。", addressee: "bot", relation: "new", need: "none", refs: trigger, mentions: []string{"agent"}, want: domain.GroupRelationNoResponse},
		{name: "独立问题引用旧答复", text: "你还可以解释这一点吗？", addressee: "bot", relation: "new", need: "needed", refs: []string{"m4", "m2"}, quotes: []string{"m2"}, want: domain.GroupRelationDirected},
		{name: "引用未核对", text: "这个怎么查？", addressee: "bot", relation: "new", need: "needed", refs: trigger, quotes: []string{"outside"}, want: domain.GroupRelationNoResponse},
		{name: "真实回执其他发言者", text: "那另一个呢？", addressee: "bot", relation: "continuation", need: "needed", refs: pair, prepare: func(in *RelationShadowInput) { in.Messages[0].Sender = "member_2" }, want: domain.GroupRelationNoResponse},
		{name: "只引用机器人未带来源", text: "那另一个呢？", addressee: "bot", relation: "continuation", need: "needed", refs: []string{"m4", "m2"}, want: domain.GroupRelationNoResponse},
		{name: "历史断档无法确认回合", text: "再举个例子？", addressee: "bot", relation: "continuation", need: "needed", refs: pair, prepare: func(in *RelationShadowInput) { in.HistoryGap = true }, want: domain.GroupRelationNoResponse},
		{name: "歧义保留静默", text: "是不是这样？", addressee: "unknown", relation: "continuation", need: "needed", refs: pair, want: domain.GroupRelationNoResponse},
		{name: "公开求助能提供实质协助", text: "有谁知道怎样量球体直径？", addressee: "group", relation: "new", need: "can_help", refs: trigger, want: domain.GroupRelationOpen},
		{name: "空泛分享", text: "哇，火星好美！", addressee: "group", relation: "new", need: "none", refs: trigger, want: domain.GroupRelationNoResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			in.Messages[3].Text, in.Messages[3].QQ.Mentions, in.Messages[3].QQ.Replies = tc.text, tc.mentions, tc.quotes
			if tc.prepare != nil {
				tc.prepare(&in)
			}
			raw, err := json.Marshal(GroupParticipationWire{Addressee: tc.addressee, Relation: tc.relation, ResponseNeed: tc.need, ReplyPath: domain.ReplyPathHistory, Control: "none", Refs: tc.refs})
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			got, err := RunGroupParticipation(in, func() ([]byte, error) { calls++; return raw, nil })
			p := got.GroupParticipation
			if tc.finalAddressee == "" {
				tc.finalAddressee = tc.addressee
			}
			if err != nil || calls != 1 || !got.Available || p.Relation != tc.want ||
				p.SemanticRelation != tc.relation || p.ModelAddressee != tc.addressee || p.Addressee != tc.finalAddressee || p.ResponseNeed != tc.need || p.ReplyPath != domain.ReplyPathHistory ||
				p.SemanticControl != domain.ControlNone || !slices.Equal(p.Refs, tc.refs) {
				t.Fatalf("classification=%+v calls=%d err=%v", p, calls, err)
			}
			if tc.want == domain.GroupRelationContinuation &&
				(!p.CandidateBound || p.BoundSourceMessageID != 101 || p.BoundReplyMessageID != 102 ||
					!slices.Equal(p.EvidenceMessageIDs, []int64{104, 101, 102})) {
				t.Fatalf("turn evidence not bound: %+v", p)
			}
		})
	}
}

func TestGroupParticipationChecksNameAgainstCurrentText(t *testing.T) {
	const issueAnswer = `{"addressee":"other","relation":"new","response_need":"needed","reply_path":"ordinary","control":"none","refs":["m1"]}`
	for _, tc := range []struct {
		name, text, model, need, position, reason, addressee string
		segments                                             []ob.Segment
		history, historyAuthorized, image                    bool
		want                                                 domain.Decision
	}{
		{name: "issue #71", text: "nagi 在不在？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "连写的句中呼语", text: "我想问下NaGi你怎么看？", model: "unknown", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "主题后没有停顿", text: "这个报错nagi你怎么看？", model: "group", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "名字后没有空格", text: "nagi这个报错怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "无停顿的句末呼语", text: "你觉得呢nagi", model: "group", position: "end", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "有间隔的主题问句", text: "nagi 这个报错怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "完整名字后承接一般问句", text: "nagi Python 里怎么读文件？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "群名片", text: "你先等下，白鹭姐你怎么看？", model: "other", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "QQ 昵称", text: "能解释一下吗，花海？", model: "other", position: "end", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "引用其他人的发言", text: "nagi 在不在？", model: "other", segments: []ob.Segment{ob.Reply(401), ob.Text("nagi 在不在？")}, history: true, historyAuthorized: true, position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "真实艾特在呼语前", text: "nagi帮我分析一下", model: "other", segments: []ob.Segment{ob.At(55), ob.Text(" nagi帮我分析一下")}, position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "公开谈论", text: "大家知道nagi在不在吗？", model: "bot", position: "middle", reason: domain.AddressReference, addressee: "group", want: domain.DecisionSilent},
		{name: "转述", text: "nagi 昨天说了什么？", model: "bot", position: "start", reason: domain.AddressReference, addressee: "unknown", want: domain.DecisionSilent},
		{name: "转述后另有问句", text: "nagi 已经说了不需要了，你还问我做什么？", model: "other", position: "start", reason: domain.AddressReference, addressee: "other", want: domain.DecisionSilent},
		{name: "引号未闭合仍为转述", text: "群友刚发了一句：“nagi你怎么看？", model: "other", position: "middle", reason: domain.AddressReference, addressee: "other", want: domain.DecisionSilent},
		{name: "第二个真实呼语", text: "nagi，这个我先看看，小陈，你觉得呢？", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "明确改问", text: "nagi不用回答了，我问小陈", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "改问普通全名", text: "nagi，我改问王小明怎么配置？", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "把当前主题交给另一听者", text: "nagi，这个还是问王小明吧，怎么配置？", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "改问真实艾特", text: "nagi，这个我改问怎么配置？", model: "bot", segments: []ob.Segment{ob.Text("nagi，这个我改问"), ob.At(55), ob.Text("怎么配置？")}, position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "真实艾特是方案的作者", text: "nagi，帮我看看 的方案", model: "other", segments: []ob.Segment{ob.Text("nagi，帮我看看"), ob.At(55), ob.Text("的方案")}, position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "改用同一机器人的群名片", text: "nagi，还是问白鹭姐你，这个怎么部署？", model: "other", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "交给我不是改向", text: "nagi，把这个交给我，你看看", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "提问主题不是改问对象", text: "nagi，我问一下这个报错怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "重提问题不是改向", text: "nagi，我再问个问题，这怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "建议问主题不是改向", text: "nagi，还是问下阈值范围怎么设比较好？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "待翻译内容中的第二个称呼", text: "nagi，你觉得下面这句怎么翻译？“先等等，小陈你怎么看？”", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "明天不是改向", text: "nagi，明天，你帮忙看看", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "致谢", text: "nagi谢谢", model: "other", need: "none", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionSilent},
		{name: "单独称呼", text: "nagi", model: "other", need: "none", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionSilent},
		{name: "截断正文", text: "nagi 在不在？" + strings.Repeat("字", 256), model: "other", addressee: "other", want: domain.DecisionSilent},
		{name: "截短昵称", text: "nag在不在？", model: "other", addressee: "other", want: domain.DecisionSilent},
		{name: "引用无历史授权", text: "nagi 在不在？", model: "other", segments: []ob.Segment{ob.Reply(401), ob.Text("nagi 在不在？")}, history: true, addressee: "other", want: domain.DecisionSilent},
		{name: "URL 或复合词", text: "看 https://foo.example/nagi 和 nagios", model: "bot", addressee: "bot", want: domain.DecisionSilent},
		{name: "不能从图片说明提取", text: "看图", model: "bot", image: true, segments: []ob.Segment{ob.Text("看图"), {Type: ob.SegImage}}, addressee: "bot", want: domain.DecisionSilent},
		{name: "不能从历史提取", text: "这个呢？", model: "bot", history: true, historyAuthorized: true, addressee: "bot", want: domain.DecisionSilent},
		{name: "不能拼接跨图片正文片段", text: "nagi 在不在？", model: "other", segments: []ob.Segment{ob.Text("na"), {Type: ob.SegImage}, ob.Text("gi 在不在？")}, addressee: "other", want: domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			in := domain.Input{GroupParticipation: true, Now: now,
				CallIdentity: &domain.CallIdentity{BotID: 22, CallName: "nagi", GroupNickname: "白鹭姐", QQNickname: "花海"},
				Task: domain.Task{BotID: 22, TargetID: 91, Kind: "group", ConversationID: "test-group", Segments: tc.segments,
					Message: domain.Message{RowID: 2, MessageID: 402, SenderID: 44, CreatedAt: now, Text: tc.text}},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: tc.historyAuthorized, ReplyMode: scope.ModeIntentBased},
			}
			if tc.history {
				in.Recent = []domain.Message{{RowID: 1, MessageID: 401, SenderID: 55, CreatedAt: now.Add(-time.Second), Text: "nagi 在不在？"}}
			}
			window, err := BuildRelationShadowInput(in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.image {
				window.CurrentImage = map[string]string{"description": "nagi 在不在？"}
			}
			if tc.need == "" {
				tc.need = "needed"
			}
			raw := strings.NewReplacer(`"other"`, `"`+tc.model+`"`, `"needed"`, `"`+tc.need+`"`, `"m1"`, `"`+window.TriggerID+`"`).Replace(issueAnswer)
			cls := ParseGroupParticipation(window, []byte(raw))
			p := cls.GroupParticipation
			if !cls.Available || p.Addressee != tc.addressee || p.ModelAddressee != tc.model || p.AddressReason != tc.reason || p.NamePosition != tc.position {
				t.Fatalf("收话证据 = %+v, want %s/%s/%s", p, tc.addressee, tc.reason, tc.position)
			}
			if rule := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); rule.Action != tc.want {
				t.Fatalf("回复规则 = %+v, want %s", rule, tc.want)
			}
		})
	}
}

func TestGroupParticipationNameDoesNotGrantControlOrBypassPolicy(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].Text = "我想问下nagi你能不能停一下"
	window.Messages[3].QQ.Mentions = []string{"member_2"}
	input := domain.Input{GroupParticipation: true,
		Task:   domain.Task{Kind: "group", BotID: 22, TargetID: 91, Message: domain.Message{SenderID: 44}, Segments: []ob.Segment{ob.At(55)}},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased}}
	const raw = `{"addressee":"other","relation":"new","response_need":"needed","reply_path":"ordinary","control":"%s","refs":["m4"]}`
	for _, control := range []string{"mute_request", "unmute_request", "stop_task", "overreach_request"} {
		answer := ParseGroupParticipation(window, []byte(strings.Replace(raw, "%s", control, 1)))
		if p := answer.GroupParticipation; p.Addressee != "bot" || p.SemanticControl != domain.ControlIntent(control) || answer.Control != domain.ControlNone {
			t.Fatalf("点名扩大了 %s 的控制权限: %+v / %s", control, p, answer.Control)
		}
		if rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{}); rule.Action != domain.DecisionSilent || rule.TaskAction != "" {
			t.Fatalf("未授权的控制产生回复或副作用: %+v", rule)
		}
	}
	ordinary := []byte(strings.Replace(raw, "%s", "none", 1))
	answer := ParseGroupParticipation(window, ordinary)
	if rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{Silenced: true}); rule.ReasonCode != domain.ReasonSilenced {
		t.Fatalf("静默未生效: %+v", rule)
	}
	mentionOnly := input
	mentionOnly.Policy.ReplyMode = scope.ModeMentionOnly
	mentionOnly.Task.Segments = nil
	if rule := domain.EvaluateHardRules(mentionOnly, answer, domain.MetadataSignals{}); rule.ReasonCode != domain.ReasonNotAddressed {
		t.Fatalf("仅 @ 模式接受了正文成为寻址: %+v", rule)
	}
	window.Messages[3].QQ.Mentions = []string{"all"}
	input.Task.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "all"}}}
	if rule := domain.EvaluateHardRules(input, ParseGroupParticipation(window, ordinary), domain.MetadataSignals{}); rule.Action != domain.DecisionSilent {
		t.Fatalf("@全体消息通过正文获得了定向回复: %+v", rule)
	}
}

func TestVerifiedNameIsFinalForSendReview(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].Text = "我想问下nagi你怎么看"
	answer := ParseGroupParticipation(window, []byte(`{"addressee":"other","relation":"new","response_need":"needed","reply_path":"ordinary","control":"none","refs":["m4"]}`))
	input := domain.Input{Task: domain.Task{Kind: "group", Message: domain.Message{Text: window.Messages[3].Text}}}
	decision := domain.FinalDecision{Decision: domain.DecisionReply, ReasonCode: domain.ReasonSceneDirected}
	if verifyReplyRecipientBeforeSend(input, answer, domain.MetadataSignals{}, decision) {
		t.Fatal("已核验的句中呼语退回到临时收话人检查")
	}
	answer.GroupParticipation.AddressReason = ""
	if !verifyReplyRecipientBeforeSend(input, answer, domain.MetadataSignals{}, decision) {
		t.Fatal("仅出现称呼字符串跳过了收话人检查")
	}
}

func TestLegacyTrailingNameCallWithUnicodeCase(t *testing.T) {
	window := participationTestWindow()
	window.legacyNameAddress = true
	window.SelfNames = map[string]string{"call_name": "Kagi"}
	window.Messages[3].Text = "能解释这个吗，KAGI？"
	answer := ParseGroupParticipation(window, []byte(`{"addressee":"bot","relation":"new","response_need":"needed","reply_path":"ordinary","control":"none","refs":["m4"]}`))
	if p := answer.GroupParticipation; !answer.Available || p.Relation != domain.GroupRelationDirected {
		t.Fatalf("旧句尾称呼的 Unicode 大小写核验失败: %+v", p)
	}
}

func TestGroupParticipationStrictFieldsAndRefs(t *testing.T) {
	in := participationTestWindow()
	base := `"addressee":"bot","relation":"continuation","response_need":"needed","reply_path":"ordinary","control":"none"`
	for _, tc := range []struct{ name, raw string }{
		{"duplicate field", "{" + base + `,"relation":"closure","refs":["m4","m1","m2"]}`},
		{"unknown field", "{" + base + `,"review":"yes","refs":["m4","m1","m2"]}`},
		{"duplicate ref", "{" + base + `,"refs":["m4","m1","m2","m1"]}`},
		{"unknown ref", "{" + base + `,"refs":["m4","external"]}`},
		{"missing trigger", "{" + base + `,"refs":["m1","m2"]}`},
		{"null ref", "{" + base + `,"refs":["m4",null]}`},
		{"invalid path", `{"addressee":"bot","relation":"new","response_need":"needed","reply_path":"unknown","control":"none","refs":["m4"]}`},
		{"missing field", `{"addressee":"bot","relation":"new","response_need":"needed","control":"none","refs":["m4"]}`},
		{"trailing value", "{" + base + `,"refs":["m4","m1","m2"]}{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if output := ParseGroupParticipation(in, []byte(tc.raw)); output.Available {
				t.Fatalf("malformed answer accepted: %+v", output)
			}
		})
	}
	failed := errors.New("upstream unavailable")
	calls := 0
	output, err := RunGroupParticipation(in, func() ([]byte, error) { calls++; return nil, failed })
	if calls != 1 || !errors.Is(err, failed) || output.Available {
		t.Fatalf("unavailable classifier retried: calls=%d output=%+v err=%v", calls, output, err)
	}
}

func TestGroupParticipationClosureUsesCurrentDeliveredTurn(t *testing.T) {
	in := participationTestWindow()
	in.Messages[3].Text = "火星的尺寸说清楚了，不用再查。"
	in.Interactions[0].interactionID, in.Interactions[0].version = "durable-turn", 2
	turn := &in.Interactions[0].Turns[0]
	turn.Current, turn.sourceRowID, turn.replyRowID = true, 1, 2
	raw := []byte(`{"addressee":"bot","relation":"closure","response_need":"none","reply_path":"ordinary","control":"none","refs":["m4","m1","m2"]}`)
	got := ParseGroupParticipation(in, raw)
	if close := got.GroupParticipation.Closure; close == nil || close.InteractionID != "durable-turn" || close.Version != 2 || close.ReplyRowID != 2 {
		t.Fatalf("verified closure missing: %+v", got.GroupParticipation)
	}
	other := []byte(`{"addressee":"other","relation":"closure","response_need":"none","reply_path":"ordinary","control":"none","refs":["m4","m1","m2"]}`)
	if close := ParseGroupParticipation(in, other).GroupParticipation.Closure; close != nil {
		t.Fatalf("a closure addressed to another person changed a delivered turn: %+v", close)
	}
	turn.Current = false
	if close := ParseGroupParticipation(in, raw).GroupParticipation.Closure; close != nil {
		t.Fatalf("superseded turn was closed: %+v", close)
	}
}

func TestGroupParticipationOpenHelpRespectsProactivePolicy(t *testing.T) {
	in := participationTestWindow()
	in.Messages[3].Text = "有人知道怎么量直径吗？"
	raw := []byte(`{"addressee":"group","relation":"new","response_need":"can_help","reply_path":"ordinary","control":"none","refs":["m4"]}`)
	cls := ParseGroupParticipation(in, raw)
	input := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group"},
		Policy: scope.Policy{Enabled: true, ReplyMode: scope.ModeIntentBased, StoreMessages: true, AllowHistoryRead: true}}
	input.Engine.AllowProactive = false
	hard := domain.EvaluateHardRules(input, cls, domain.MetadataSignals{})
	if hard.Action != domain.DecisionSilent || hard.ReasonCode != domain.ReasonProactiveDisabled {
		t.Fatalf("open request bypassed proactive policy: %+v", hard)
	}
}

func participationTestWindow() RelationShadowInput {
	return RelationShadowInput{SelfSender: "agent", SelfNames: map[string]string{"call": "Nagi"}, TriggerID: "m4",
		Messages: []RelationShadowMessage{
			{ID: "m1", Sender: "member_1", PlatformMessageID: 101, Text: "火星有多大？"},
			{ID: "m2", Sender: "agent", PlatformMessageID: 102, Text: "大约 6779 公里。"},
			{ID: "m3", Sender: "member_2", PlatformMessageID: 103, Text: "这个游戏我玩过。"},
			{ID: "m4", Sender: "member_1", PlatformMessageID: 104, Text: "你知道文明6嘛？"},
		}, Interactions: []RelationShadowInteraction{{ID: "i1", Turns: []RelationShadowTurn{{SourceID: "m1", ReplyID: "m2"}}}}}
}
