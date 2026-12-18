package application

import (
	"context"
	"slices"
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

func TestCommittedReplyInputUsesV4ActionAndEffect(t *testing.T) {
	const sender = 12
	for _, tc := range []struct {
		name, action, effect, evidence, control string
		originSender                            int64
		segments                                []ob.Segment
		want                                    ct.ReplyInputAction
	}{
		{"supplement", "answer@pending", "keep", "none", "none", sender, nil, ct.ReplyInputAdd},
		{"correction", "revise@pending", "keep", "none", "none", sender, nil, ct.ReplyInputAdd},
		{"transfer", "to_other", "transfer", "m2", "none", sender, nil, ct.ReplyInputCancel},
		{"complete", "ack", "complete", "m2", "none", sender, nil, ct.ReplyInputCancel},
		{"cancel before new question", "new_to_bot", "cancel", "m2", "none", sender, nil, ct.ReplyInputCancel},
		{"no evidence", "ack", "cancel", "none", "none", sender, nil, ct.ReplyInputSeparate},
		{"rejected control cannot cancel", "ack", "cancel", "m2", "mute_request", sender, nil, ct.ReplyInputSeparate},
		{"another sender", "ack", "cancel", "m2", "none", 99, nil, ""},
		{"independent", "new_to_bot", "keep", "none", "none", sender, nil, ct.ReplyInputSeparate},
		{"foreign mention is not permission", "answer@pending", "keep", "none", "none", sender, []ob.Segment{ob.At(99)}, ct.ReplyInputSeparate},
		{"unrelated quote", "revise@pending", "keep", "none", "none", sender, []ob.Segment{ob.Reply(102)}, ct.ReplyInputSeparate},
		{"authorized stop", "revise@pending", "keep", "none", "stop_task", sender, nil, ct.ReplyInputCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := RelationShadowInput{ConversationKind: "group", HistoryAllowed: true, SelfSender: "agent", TriggerID: "m2", PendingRequestID: "m1",
				Messages: []RelationShadowMessage{
					{ID: "m1", Sender: "member_1", rowID: 100, PlatformMessageID: 101, senderID: tc.originSender, Text: "请解释原因"},
					{ID: "m2", Sender: "member_1", rowID: 110, PlatformMessageID: 111, senderID: sender, Text: "请修改正在做的事", QQ: RelationShadowQQFacts{Mentions: []string{"agent"}}},
				}}
			effect := d.PreviousTaskEffect{Effect: tc.effect}
			if tc.effect != "keep" {
				effect.CandidateID = "pending"
			}
			raw := v4Answer("m2", tc.action, map[string]any{"previous_task_effect": effect, "task_effect_evidence": tc.evidence, "control": tc.control, "capability_needs": []string{"media"}})
			cls, audit, err := RunDialogueParticipation(window, func() ([]byte, error) { return raw, nil }, nil)
			if err != nil || !cls.Available {
				t.Fatalf("classification: %+v %v", cls, err)
			}
			freeze := FreezeParticipationWindow(window)
			freeze.PendingReplyInputJobID, freeze.First.Response, freeze.Dialogue = 71, string(raw), &audit
			probe := &replyInputDecisionProbe{}
			decider := &Decider{recorder: probe}
			task := d.Task{BotID: 1, Message: d.Message{RowID: 110, MessageID: 111, SenderID: sender, Text: "更详细一点"}, Segments: tc.segments}
			final := d.FinalDecision{RunID: "recorded", Snapshot: &d.DecisionSnapshot{
				Input: d.SnapshotInput{GroupParticipationFreeze: freeze}, Classification: cls,
			}}
			if tc.control == "stop_task" {
				final.ReasonCode = d.ReasonStopRequested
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
			if len(probe.recorded) != 1 || probe.recorded[0].Action != tc.want || probe.recorded[0].OriginRowID != 100 ||
				tc.want == ct.ReplyInputAdd && !slices.Contains(probe.recorded[0].Needs.CapabilityNeeds, "media") || freeze.First.Response != string(raw) {
				t.Fatalf("persisted result = %+v, action = %s", probe.recorded, tc.want)
			}
		})
	}
}

func TestImageSupplementRequiresTextOrVisualEvidence(t *testing.T) {
	origin := d.Task{Message: d.Message{SenderID: 12}}
	update := d.Message{MessageID: 20, SenderID: 12, Text: "[CQ:image,file=private]", Segments: []ob.Segment{{Type: ob.SegImage}}}
	for _, evidence := range []*d.IntentImageEvidence{nil, {Status: d.IntentImageUnavailable}, {Status: d.IntentImageRequestFailed}, {Status: d.IntentImageNotConfigured}} {
		if supportedReplyInput(origin, update, evidence) {
			t.Fatalf("unreadable image accepted as text: %+v", evidence)
		}
	}
	if !supportedReplyInput(origin, update, &d.IntentImageEvidence{Status: d.IntentImageDescribed, Description: "报错截图"}) || supplementText(update) != "" {
		t.Fatal("described image should contribute media without raw CQ text")
	}
	update.Segments = append(update.Segments, ob.Text("版本改成二"))
	if !supportedReplyInput(origin, update, nil) || supplementText(update) != "版本改成二" {
		t.Fatal("caption lost when image unavailable")
	}
}
