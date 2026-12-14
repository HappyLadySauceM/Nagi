package application

import (
	"context"
	"encoding/json"
	"testing"

	ct "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	d "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

type replyInputDecisionProbe struct {
	recorded []ct.ReplyInputDecision
}

func (p *replyInputDecisionProbe) Record(context.Context, int64, d.FinalDecision, ...string) error {
	return nil
}

func (p *replyInputDecisionProbe) ApplyReplyInputDecision(_ context.Context, _ d.Task, decision ct.ReplyInputDecision) (bool, error) {
	p.recorded = append(p.recorded, decision)
	return false, nil
}

func TestCommittedReplyInputRequiresSameSpeakerAndBothReferences(t *testing.T) {
	const sender = 12
	for _, tc := range []struct {
		name, relation, addressee, control, need string
		refs                                     []string
		originSender                             int64
		segments                                 []ob.Segment
		want                                     ct.ReplyInputAction
	}{
		{"supplement", "supplement", "bot", "none", "needed", []string{"m1", "m2"}, sender, nil, ct.ReplyInputAdd},
		{"group request material", "supplement", "group", "none", "can_help", []string{"m1", "m2"}, sender, nil, ct.ReplyInputAdd},
		{"redirect", "correction", "other", "none", "needed", []string{"m1", "m2"}, sender, nil, ct.ReplyInputCancel},
		{"closure shared with another recipient", "closure", "other", "none", "none", []string{"m1", "m2"}, sender, nil, ct.ReplyInputCancel},
		{"unbound closure", "closure", "other", "none", "none", []string{"m2"}, sender, nil, ct.ReplyInputSeparate},
		{"closure with another possible referent", "closure", "other", "none", "none", []string{"m1", "m2", "m3"}, sender, nil, ct.ReplyInputSeparate},
		{"another sender's closure", "closure", "other", "none", "none", []string{"m1", "m2"}, 99, nil, ""},
		{"ambiguous closure", "closure", "unknown", "none", "none", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"closure with remaining response", "closure", "other", "none", "needed", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"rejected closure control", "closure", "other", "mute_request", "none", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"stop", "closure", "bot", "stop_task", "none", []string{"m1", "m2"}, sender, nil, ct.ReplyInputCancel},
		{"unbound stop", "closure", "bot", "stop_task", "none", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"unaddressed stop", "closure", "bot", "stop_task", "none", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"rejected redirect", "correction", "other", "mute_request", "needed", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"independent question", "new", "bot", "none", "needed", []string{"m1", "m2"}, sender, nil, ct.ReplyInputSeparate},
		{"uncited origin", "correction", "other", "none", "needed", []string{"m2"}, sender, nil, ct.ReplyInputSeparate},
		{"different sender", "supplement", "bot", "none", "needed", []string{"m1", "m2"}, 99, nil, ""},
		{"foreign mention", "supplement", "bot", "none", "needed", []string{"m1", "m2"}, sender, []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "99"}}}, ct.ReplyInputSeparate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := RelationShadowInput{TriggerID: "m2", PendingRequestID: "m1", Messages: []RelationShadowMessage{
				{ID: "m1", Sender: "member_1", rowID: 100, PlatformMessageID: 101, senderID: tc.originSender},
				{ID: "m3", Sender: "member_2", rowID: 105, PlatformMessageID: 105, senderID: 99},
				{ID: "m2", Sender: "member_1", rowID: 110, PlatformMessageID: 111, senderID: sender},
			}}
			freeze := FreezeParticipationWindow(window)
			freeze.PendingReplyInputJobID = 71
			raw, err := json.Marshal(map[string]any{"relation": tc.relation, "addressee": tc.addressee, "control": tc.control, "response_need": tc.need, "reply_path": "tool_or_media", "refs": tc.refs})
			if err != nil {
				t.Fatal(err)
			}
			freeze.First.Response = string(raw)
			freeze.Dialogue = &d.DialogueAudit{FinalStage: "first"}
			probe := &replyInputDecisionProbe{}
			decider := &Decider{recorder: probe}
			task := d.Task{BotID: 1, Message: d.Message{RowID: 110, MessageID: 111, SenderID: sender, Text: "更详细一点"}, Segments: tc.segments}
			final := d.FinalDecision{RunID: "recorded", Snapshot: &d.DecisionSnapshot{
				Input:          d.SnapshotInput{GroupParticipationFreeze: freeze},
				Classification: ParseGroupParticipation(window, raw),
			}}
			if tc.name == "stop" || tc.name == "unbound stop" {
				final.ReasonCode = d.ReasonStopRequested
				final.Snapshot.Classification.GroupParticipation.PendingRequestBound = tc.name == "stop"
			}
			if err := decider.applyCommittedReplyInput(t.Context(), task, final); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(probe.recorded) != 0 {
					t.Fatal("unrelated origin was passed to storage")
				}
				return
			}
			if len(probe.recorded) != 1 || probe.recorded[0].Action != tc.want || probe.recorded[0].OriginRowID != 100 {
				t.Fatalf("persisted result = %+v, action = %s", probe.recorded, tc.want)
			}
		})
	}
}

func TestCommittedReplyInputUsesVerifiedNameWithoutChangingFrozenResponse(t *testing.T) {
	const raw = `{"addressee":"other","relation":"correction","response_need":"needed","reply_path":"ordinary","control":"none","refs":["m2","m1"]}`
	const text = "我想请问nagi你能再详细一点吗？"
	task := d.Task{BotID: 1, Kind: "group", Message: d.Message{RowID: 110, MessageID: 111, SenderID: 12, Text: text}}
	window := RelationShadowInput{SelfSender: "agent", SelfNames: map[string]string{"call_name": "nagi"}, TriggerID: "m2", PendingRequestID: "m1",
		Messages: []RelationShadowMessage{
			{ID: "m1", Sender: "member_1", rowID: 100, PlatformMessageID: 101, senderID: 12},
			{ID: "m2", Sender: "member_1", rowID: 110, PlatformMessageID: 111, senderID: 12, Text: text},
		}}
	name := inspectParticipationName(text, window.SelfNames, true)
	window.NameAddress = &name
	freeze := FreezeParticipationWindow(window)
	freeze.PendingReplyInputJobID, freeze.First.Response = 71, raw
	freeze.Dialogue = &d.DialogueAudit{FinalStage: "first"}
	cls := ParseGroupParticipation(window, []byte(raw))
	if !cls.GroupParticipation.PendingRequestBound || cls.GroupParticipation.Addressee != "bot" {
		t.Fatalf("原请求或最终收话人未绑定: %+v", cls.GroupParticipation)
	}
	decision := d.FinalDecision{RunID: "recorded", Snapshot: &d.DecisionSnapshot{
		Input: d.SnapshotInput{GroupParticipationFreeze: freeze}, Classification: cls,
	}}
	for _, tc := range []struct {
		name     string
		segments []ob.Segment
		want     ct.ReplyInputAction
	}{
		{"文本更正归入原请求", nil, ct.ReplyInputAdd},
		{"艾特别人不放开材料权限", []ob.Segment{ob.At(99)}, ct.ReplyInputSeparate},
		{"引用其他消息不放开材料权限", []ob.Segment{ob.Reply(102)}, ct.ReplyInputSeparate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &replyInputDecisionProbe{}
			decider := &Decider{recorder: probe}
			task.Segments = tc.segments
			if err := decider.applyCommittedReplyInput(t.Context(), task, decision); err != nil {
				t.Fatal(err)
			}
			if len(probe.recorded) != 1 || probe.recorded[0].Action != tc.want || freeze.First.Response != raw {
				t.Fatalf("补充判定 = %+v, 冻结响应 = %q", probe.recorded, freeze.First.Response)
			}
		})
	}
}

func TestCommittedReplyInputDoesNotCancelFromBareForeignMention(t *testing.T) {
	const raw = `{"addressee":"bot","relation":"correction","response_need":"needed","reply_path":"ordinary","control":"none","refs":["m2","m1"]}`
	const text = "更正一下，的环境也报错，版本是 1.2"
	task := d.Task{BotID: 1, Kind: "group", Message: d.Message{RowID: 110, MessageID: 111, SenderID: 12, Text: text},
		Segments: []ob.Segment{ob.Text("更正一下，"), ob.At(99), ob.Text("的环境也报错，版本是 1.2")}}
	window := RelationShadowInput{SelfSender: "agent", SelfNames: map[string]string{"call_name": "nagi"}, TriggerID: "m2", PendingRequestID: "m1",
		Messages: []RelationShadowMessage{
			{ID: "m1", Sender: "member_1", rowID: 100, PlatformMessageID: 101, senderID: 12},
			{ID: "m2", Sender: "member_1", rowID: 110, PlatformMessageID: 111, senderID: 12, Text: text,
				QQ: RelationShadowQQFacts{Mentions: []string{"member_2"}}},
		}}
	freeze := FreezeParticipationWindow(window)
	freeze.PendingReplyInputJobID, freeze.First.Response = 71, raw
	freeze.Dialogue = &d.DialogueAudit{FinalStage: "first"}
	answer := ParseGroupParticipation(window, []byte(raw))
	if p := answer.GroupParticipation; p.Addressee != "other" || p.ModelAddressee != "bot" || !p.PendingRequestBound {
		t.Fatalf("缺少协议寻址与模型的分歧: %+v", p)
	}
	decision := d.FinalDecision{RunID: "recorded", Snapshot: &d.DecisionSnapshot{
		Input: d.SnapshotInput{GroupParticipationFreeze: freeze}, Classification: answer,
	}}
	probe := &replyInputDecisionProbe{}
	decider := &Decider{recorder: probe}
	if err := decider.applyCommittedReplyInput(t.Context(), task, decision); err != nil {
		t.Fatal(err)
	}
	if len(probe.recorded) != 1 || probe.recorded[0].Action != ct.ReplyInputSeparate {
		t.Fatalf("裸艾特触发了原请求撤销: %+v", probe.recorded)
	}
}
