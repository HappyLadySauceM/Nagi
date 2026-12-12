package application

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func TestGroupParticipationSingleDecision(t *testing.T) {
	type scenario struct {
		name, text, addressee, relation, need, want string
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
		{name: "同条消息真有外部艾特的转向", text: "这个你清楚吗？", addressee: "bot", relation: "continuation", need: "needed", refs: pair, mentions: []string{"member_2"}, want: domain.GroupRelationOther},
		{name: "引用机器人只作背景", text: "小陈，这个测量你看靠谱吗？", addressee: "other", relation: "new", need: "needed", refs: []string{"m4", "m2", "m3"}, quotes: []string{"m2"}, want: domain.GroupRelationOther},
		{name: "点名是新的需求", text: "@你，再说一下月球。", addressee: "bot", relation: "new", need: "needed", refs: trigger, mentions: []string{"agent"}, want: domain.GroupRelationDirected},
		{name: "合法个性化称呼", text: "小查，支持读取 PDF 吗？", addressee: "bot", relation: "new", need: "needed", refs: trigger, prepare: func(in *RelationShadowInput) { in.SelfNames = map[string]string{"call_name": "小查"} }, want: domain.GroupRelationDirected},
		{name: "句末直接称呼", text: "能解释这个吗，Nagi？", addressee: "bot", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationDirected},
		{name: "引用机器人仍然在问别人", text: "Nagi 说过轴承需要换，小黎你怎么看？", addressee: "other", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationOther},
		{name: "开头提到机器人但另有呼语", text: "Nagi，小黎，你能解释一下吗？", addressee: "other", relation: "new", need: "needed", refs: trigger, want: domain.GroupRelationOther},
		{name: "句首称呼不覆盖协议转向证据", text: "Nagi，怎么查转速？", addressee: "other", relation: "new", need: "needed", refs: trigger, mentions: []string{"member_2"}, want: domain.GroupRelationOther},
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
			if err != nil || calls != 1 || !got.Available || p.Relation != tc.want ||
				p.SemanticRelation != tc.relation || p.Addressee != tc.addressee || p.ResponseNeed != tc.need || p.ReplyPath != domain.ReplyPathHistory ||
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

func TestGroupParticipationMaterialMaintainsOrderedEvidenceAndReceipt(t *testing.T) {
	in := participationTestWindow()
	in.WaitingRelation, in.waitingReplyID = domain.GroupRelationDirected, 102
	in.FollowupIDs = []string{"m5"}
	in.Messages = append(in.Messages, RelationShadowMessage{ID: "m5", Sender: "member_1", PlatformMessageID: 105, Text: "完整日志"})
	raw := []byte(`{"material":"delivered","resolution":"unresolved","refs":["m5","m4"]}`)
	answer := ParseGroupParticipation(in, raw)
	p := answer.GroupParticipation
	if !answer.Available || p.Relation != domain.GroupRelationContinuation || !p.CandidateBound || p.CandidateID != "i1" || p.BoundReplyMessageID != 102 {
		t.Fatalf("unexpected resumed relation: %+v", p)
	}
	if !slices.Equal(p.Refs, []string{"m5", "m4", "m1", "m2"}) || !slices.Equal(p.EvidenceMessageIDs, []int64{105, 104, 101, 102}) {
		t.Fatalf("evidence aliases lost alignment: %+v", p)
	}
	in.Interactions = nil
	answer = ParseGroupParticipation(in, raw)
	if answer.Available || answer.FailureCode != domain.ReasonParticipationUncertain {
		t.Fatalf("stale bound receipt was reused: %+v", answer.GroupParticipation)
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
