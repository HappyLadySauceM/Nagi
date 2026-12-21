package application

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

type syntheticModelStub func(context.Context, contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error)

func (f syntheticModelStub) GroupParticipation(ctx context.Context, request contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	return f(ctx, request)
}

func TestSyntheticRegressionUsesFictionalCasesWithoutLabels(t *testing.T) {
	requests, withMemory := 0, 0
	model := syntheticModelStub(func(ctx context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
		requests++
		state, err := r.ModelState()
		if err != nil {
			return nil, domain.SemanticUsage{}, err
		}
		if bytes.Contains(state, []byte("acceptableActions")) || bytes.Contains(state, []byte("general-93")) {
			t.Fatalf("unexpected evaluation metadata in model state %s", state)
		}
		if bytes.Contains(state, []byte("栗子南瓜汤")) {
			withMemory++
		}
		return v4Answer(r.TriggerID, "to_other", nil), domain.SemanticUsage{}, nil
	})
	preview := NewSyntheticPreview(model, nil, domain.CallIdentity{}, domain.EngineConfig{})
	result, err := preview.Regression(context.Background(), contracts.SyntheticRegressionRequest{Dataset: "dialogue-consistency"})
	if err != nil {
		t.Fatal(err)
	}
	if requests < 32 || requests > 64 || withMemory != 0 || len(result.Results) != 32 || result.Score == nil || result.Score.Total != 32 {
		t.Fatalf("unexpected regression result: requests=%d memory=%d rows=%d score=%+v", requests, withMemory, len(result.Results), result.Score)
	}
	if result.Results[0].FirstCall.InputTokens != nil || result.Results[0].FirstCall.OutputTokens != nil {
		t.Fatal("missing provider usage was reported as known")
	}
}

func TestSyntheticPreviewKeepsToolNeedWithoutExecutingTools(t *testing.T) {
	for _, mention := range []bool{false, true} {
		model := syntheticModelStub(func(_ context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
			return v4Answer(r.TriggerID, "new_to_bot", map[string]any{"capability_needs": []string{"tool"}}), domain.SemanticUsage{}, nil
		})
		generated := false
		preview := NewSyntheticPreview(model, func(_ context.Context, in contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
			generated = true
			if !in.Task.ReplyPlan.NeedsCapability("tool") {
				t.Fatal("preview dropped tool requirement")
			}
			return contracts.SyntheticGenerated{Text: "我还没有核实这条信息。"}, nil
		}, domain.CallIdentity{}, domain.EngineConfig{})
		msg := contracts.SyntheticMessage{ID: "synthetic-trigger", Sender: "speaker", Text: "帮我看看？", AtMS: 1}
		mode := "mention_only"
		if mention {
			msg.Mentions = []string{"bot"}
			mode = "intent_based"
		}
		sample := contracts.SyntheticCase{ID: mode, State: contracts.SyntheticDialogueState{Messages: []contracts.SyntheticMessage{msg}, TriggerID: msg.ID, SelfSender: "bot", DecisionAtMS: 1, ReplyMode: mode}}
		reply, err := preview.ReplyPreview(t.Context(), sample)
		if err != nil || generated != mention || (reply.Generation != nil) != mention || reply.ToolLimit != syntheticToolLimit {
			t.Fatalf("reply %+v, err %v", reply, err)
		}
	}
}

func TestSyntheticGenerationUsesSelectedTaskAndPersonalEvidenceIndependently(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		continuation, memoryAllowed, recall bool
		memory                              []contracts.SyntheticMemory
		wantMessages                        []int64
		wantMemory                          int
	}{
		{name: "ordinary continuation", continuation: true, memoryAllowed: true, wantMessages: []int64{1, 2}},
		{name: "same listener asks new question", memoryAllowed: true},
		{name: "personal evidence exists", memoryAllowed: true, recall: true, memory: []contracts.SyntheticMemory{{Kind: "preference", Value: "带刻度的玻璃杯"}, {Kind: "group", Value: "不同的群体习惯"}}, wantMemory: 1},
		{name: "personal evidence unavailable", memoryAllowed: true, recall: true, memory: []contracts.SyntheticMemory{{Kind: "group", Value: "不同的群体习惯"}}},
		{name: "memory not authorized", recall: true, memory: []contracts.SyntheticMemory{{Kind: "preference", Value: "带刻度的玻璃杯"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := syntheticModelStub(func(_ context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				var fields map[string]any
				action := "new_to_bot"
				if tc.continuation {
					for _, choice := range r.Choices["action"] {
						if strings.HasPrefix(choice, "answer@") {
							action = choice
							break
						}
					}
					if action == "new_to_bot" {
						t.Fatal("delivered question missing from semantic candidates")
					}
				}
				if tc.recall {
					fields = map[string]any{"information_needs": []string{"personal_memory"}, "memory_action": "none",
						"mention_roles": map[string]string{}, "subject_resolution": "resolved", "memory_category": "general", "memory_subjects": fixtureSubjectAliases(r)}
				}
				return v4Answer(r.TriggerID, action, fields), domain.SemanticUsage{}, nil
			})
			preview := NewSyntheticPreview(model, func(_ context.Context, in contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
				var history []int64
				for _, message := range in.History {
					history = append(history, message.MessageID)
				}
				if !slices.Equal(history, tc.wantMessages) {
					t.Fatalf("generation history IDs=%v want %v", history, tc.wantMessages)
				}
				plan := in.Task.ReplyPlan
				if plan.NeedsInformation("personal_memory") != tc.recall || plan.NeedsInformation("task_context") != tc.continuation ||
					plan.Addressee != "bot" || (len(plan.TaskMaterials) > 0) != tc.continuation {
					t.Fatalf("unexpected generation plan: %+v", plan)
				}
				if tc.continuation && (plan.Path() != domain.ReplyPathOrdinary || in.History[0].Text != "画一张两层书架的草图，限宽六十厘米" ||
					in.History[1].Text != "确定横隔板材料后我发给你") {
					t.Fatalf("generation lost original request or delivered question: %+v", in.History)
				}
				var memories []contracts.SyntheticMemory
				if in.Participant != nil {
					memories = in.Participant.Memories
				}
				if len(memories) != tc.wantMemory || len(memories) > 0 && memories[0].Value != "带刻度的玻璃杯" {
					t.Fatalf("unexpected generation memory %v", memories)
				}
				return contracts.SyntheticGenerated{Text: "测试回复"}, nil
			}, domain.CallIdentity{}, domain.EngineConfig{})
			trigger := "改用金属隔板。"
			if tc.recall {
				trigger = "我以前说过自己喜欢什么杯子吗？"
			} else if !tc.continuation {
				trigger = "帮我把这句话改写一下：今天见。"
			}
			sample := contracts.SyntheticCase{ID: tc.name, State: contracts.SyntheticDialogueState{
				SelfSender: "nagi", TriggerID: "trigger", DecisionAtMS: 4, AllowMemoryRead: &tc.memoryAllowed,
				SyntheticParticipant: &contracts.SyntheticParticipant{Memories: tc.memory},
				Messages: []contracts.SyntheticMessage{
					{ID: "task", Sender: "speaker", Text: "画一张两层书架的草图，限宽六十厘米", AtMS: 1},
					{ID: "question", Sender: "nagi", Text: "确定横隔板材料后我发给你", AtMS: 2},
					{ID: "interjection", Sender: "peer", Text: "我的书架是绿色", AtMS: 3},
					{ID: "trigger", Sender: "speaker", Text: trigger, AtMS: 4},
				},
				Candidates: []contracts.SyntheticTurn{{ID: "task", SourceID: "task", ReplyID: "question", InteractionKind: "material"}},
			}}
			reply, err := preview.ReplyPreview(t.Context(), sample)
			if err != nil || reply.Status != "generated" || reply.ReplyEvidence == nil || reply.ReplyEvidence.MemoryHits != tc.wantMemory {
				t.Fatalf("reply=%+v err=%v", reply, err)
			}
		})
	}
}

func TestSyntheticNewRequestKeepsOnlyExplicitQuote(t *testing.T) {
	model := syntheticModelStub(func(_ context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
		roles := map[string]string{}
		for field := range r.Choices {
			if alias, ok := strings.CutPrefix(field, "mention_roles."); ok {
				roles[alias] = "referent"
			}
		}
		return v4Answer(r.TriggerID, "new_to_bot", map[string]any{"mention_roles": roles, "subject_resolution": "none", "memory_category": "general", "memory_subjects": []string{}}), domain.SemanticUsage{}, nil
	})
	preview := NewSyntheticPreview(model, func(_ context.Context, in contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
		if len(in.History) != 1 || in.History[0].MessageID != 3 || in.Task.ReplyPlan.NeedsInformation("history") ||
			len(in.Task.ReplyPlan.HistoryMaterials) != 1 || in.Task.ReplyPlan.HistoryMaterials[0].Role != "quoted_message" {
			t.Fatalf("current quote was dropped or previous task leaked: %+v", in)
		}
		return contracts.SyntheticGenerated{Text: "测试回复"}, nil
	}, domain.CallIdentity{}, domain.EngineConfig{})
	sample := contracts.SyntheticCase{ID: "quote", State: contracts.SyntheticDialogueState{
		SelfSender: "nagi", TriggerID: "trigger", DecisionAtMS: 4,
		Messages: []contracts.SyntheticMessage{
			{ID: "old", Sender: "speaker", AtMS: 1, Text: "帮我查列车时间"},
			{ID: "answer", Sender: "nagi", AtMS: 2, Text: "需要补充车站名称"},
			{ID: "quote", Sender: "peer", AtMS: 3, Text: "周五的分享活动改在九点"},
			{ID: "trigger", Sender: "speaker", AtMS: 4, Text: "Nagi，把这条消息改写为通知", ReplyTo: "quote"},
		},
		Candidates: []contracts.SyntheticTurn{{ID: "old", SourceID: "old", ReplyID: "answer", InteractionKind: "clarification"}},
	}}
	reply, err := preview.ReplyPreview(t.Context(), sample)
	if err != nil || reply.Status != "generated" || !slices.Equal(reply.ReplyEvidence.MessageAliases, []string{"quote"}) {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
}

func TestSyntheticParticipationProjectsPausedTaskAndSeparateInvitation(t *testing.T) {
	const minute = int64(60_000)
	var sample contracts.SyntheticCase
	sample.ID = "task-and-invitation"
	sample.State = contracts.SyntheticDialogueState{SelfSender: "bot", TriggerID: "trigger", DecisionAtMS: 22 * minute,
		Messages: []contracts.SyntheticMessage{
			{ID: "task", Sender: "a", AtMS: minute, Text: "帮我排查"},
			{ID: "request", Sender: "bot", AtMS: 2 * minute, Text: "把最近一段日志发过来"},
			{ID: "social", Sender: "a", AtMS: 19 * minute, Text: "我快要考试了"},
			{ID: "invite", Sender: "bot", AtMS: 20 * minute, Text: "考完告诉我考得怎么样"},
			{ID: "trigger", Sender: "a", AtMS: 22 * minute, Text: "这是刚才说的日志"},
		},
		Candidates: []contracts.SyntheticTurn{
			{ID: "pending-task", SourceID: "task", ReplyID: "request", InteractionKind: "material", ExpectedSlots: []string{"日志"}},
			{ID: "social-invite", SourceID: "social", ReplyID: "invite", InteractionKind: "invitation"},
		},
	}
	prepared, err := PrepareSyntheticParticipation(sample, domain.CallIdentity{}, domain.EngineConfig{})
	if err != nil {
		t.Fatal(err)
	}
	window, err := prepared.Window()
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Activity.RepliesLastHour != 2 || prepared.Activity.LastReplyAt.UnixMilli() != 20*minute {
		t.Fatalf("unstable fictional frequency input: %+v", prepared.Activity)
	}
	frozen, ok := RestoreParticipationWindow(FreezeParticipationWindow(window))
	if !ok || len(frozen.Interactions) != 2 || frozen.Interactions[0].Paused ||
		frozen.Interactions[0].Turns[0].Kind != "invitation" || !frozen.Interactions[1].Paused ||
		frozen.Interactions[1].TaskState != contracts.InteractionAwaitingInput ||
		frozen.Interactions[1].Turns[0].Kind != "material" {
		t.Fatalf("lost task or invitation state during replay: %+v (restored=%t)", frozen.Interactions, ok)
	}
}

func TestSyntheticStructuredMentionsPreservePlacementAndLongAliases(t *testing.T) {
	sample := contracts.SyntheticCase{ID: "mention-placement", State: contracts.SyntheticDialogueState{
		SelfSender: "bot", TriggerID: "question", DecisionAtMS: 1,
		Messages: []contracts.SyntheticMessage{{ID: "question", Sender: "speaker", AtMS: 1,
			Text:     "你听过 @阿梨 和 @阿梨子 的演出吗？@阿梨子同学 @未核实",
			Mentions: []string{"阿梨", "阿梨子", "另一人"}}},
	}}
	in, err := PrepareSyntheticParticipation(sample, domain.CallIdentity{}, domain.EngineConfig{})
	if err != nil {
		t.Fatal(err)
	}
	segs := in.Task.Segments
	if len(segs) != 6 || segs[0].Type != ob.SegAt || segs[1].Data["text"] != "你听过 " ||
		segs[2].Type != ob.SegAt || segs[3].Data["text"] != " 和 " || segs[4].Type != ob.SegAt ||
		segs[5].Data["text"] != " 的演出吗？@阿梨子同学 @未核实" || segs[2].Data["qq"] == segs[4].Data["qq"] {
		t.Fatalf("structured mentions moved, collided with a longer alias, or assigned identity to text alone: %+v", segs)
	}
}

func TestSyntheticUnspacedMentionsKeepTheirTextPositions(t *testing.T) {
	sample := contracts.SyntheticCase{ID: "unspaced-mentions", State: contracts.SyntheticDialogueState{
		SelfSender: "bot", TriggerID: "question", DecisionAtMS: 2,
		Messages: []contracts.SyntheticMessage{
			{ID: "other", Sender: "阿梨子", AtMS: 1, Text: "在这里。"},
			{ID: "question", Sender: "speaker", AtMS: 2,
				Text:     "你听说 @阿梨在主持演出吗？@阿桐的节目呢？@阿梨子还来吗？邮件 @annex 和 @ann也到了。@阿梨早。",
				Mentions: []string{"阿梨", "阿桐", "ann", "另一人"}},
		},
	}}
	in, err := PrepareSyntheticParticipation(sample, domain.CallIdentity{}, domain.EngineConfig{})
	if err != nil {
		t.Fatal(err)
	}
	window, err := in.Window()
	if err != nil {
		t.Fatal(err)
	}
	trigger := window.Messages[len(window.Messages)-1]
	alias := func(name string) string {
		for alias, id := range window.subjectUsers {
			if in.subjectNames[id] == name {
				return alias
			}
		}
		return ""
	}
	want := "你听说 " + alias("阿梨") + "在主持演出吗？" + alias("阿桐") + "的节目呢？@阿梨子还来吗？邮件 @annex 和 " + alias("ann") + "也到了。@阿梨早。"
	if len(trigger.QQ.Mentions) != 4 || !slices.Contains(trigger.QQ.Mentions, alias("另一人")) || trigger.Text != want {
		t.Fatalf("positioned evidence = %+v, want text %q with all four mentions", trigger, want)
	}
}

func TestSyntheticRecipientEvidenceTakesPrecedenceOverDeliveredListener(t *testing.T) {
	for _, tc := range []struct {
		name, text, quote, action string
		mentions                  []string
		want                      domain.Decision
	}{
		{"embedded referent keeps listener", "关于上次的活动，你知道 @阿梨参加哪个项目吗？", "", "to_other", []string{"阿梨"}, domain.DecisionReply},
		{"human vocative overrides old listener", "@阿梨，你参加哪个项目？", "", "new_to_bot", []string{"阿梨"}, domain.DecisionSilent},
		{"human reply overrides old listener", "那 @阿枫后来参加哪个项目？", "human", "new_to_bot", []string{"阿枫"}, domain.DecisionSilent},
		{"direct bot vocative can discuss quoted person", "Nagi，你知道参加哪个项目吗？", "human", "new_to_bot", nil, domain.DecisionReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := contracts.SyntheticCase{ID: "recipient", State: contracts.SyntheticDialogueState{
				SelfSender: "bot", TriggerID: "trigger", DecisionAtMS: 4,
				Messages: []contracts.SyntheticMessage{
					{ID: "source", Sender: "speaker", Text: "Nagi，在吗？", AtMS: 1},
					{ID: "delivered", Sender: "bot", Text: "在呀。", AtMS: 2},
					{ID: "human", Sender: "阿梨", Text: "今天聊一下活动。", AtMS: 3},
					{ID: "trigger", Sender: "speaker", Text: tc.text, AtMS: 4, ReplyTo: tc.quote, Mentions: tc.mentions},
				},
				Candidates: []contracts.SyntheticTurn{{ID: "receipt", SourceID: "source", ReplyID: "delivered"}},
			}}
			model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				aliases := fixtureSubjectAliases(req)
				roles := make(map[string]string)
				for _, alias := range aliases[:len(aliases)-1] {
					roles[alias] = "referent"
				}
				return v4Answer(req.TriggerID, tc.action, map[string]any{
					"mention_roles": roles, "memory_subjects": aliases[:1], "memory_category": "general",
					"memory_action": "none", "information_needs": []string{"personal_memory"},
				}), domain.SemanticUsage{}, nil
			})
			preview := NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
			got, err := preview.Evaluate(t.Context(), sample)
			if err != nil || got.Final == nil || got.Outcome != string(tc.want) {
				t.Fatalf("expected %s, got %+v, %v", tc.want, got, err)
			}
			if tc.want == domain.DecisionSilent && (len(got.MemorySubjects) > 0 || got.Final.Addressee != "other") {
				t.Fatalf("verified human address left recallable subjects or wrong recipient: %+v", got)
			}
		})
	}
}

func TestSyntheticUnspecifiedSubjectDoesNotTriggerReview(t *testing.T) {
	for _, question := range []string{"Nagi，按你记得的，我平时选什么饮料？", "Nagi，帮我找找我上次问过哪些事。"} {
		sample := contracts.SyntheticCase{ID: "missing-subject", State: contracts.SyntheticDialogueState{SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 1, Messages: []contracts.SyntheticMessage{{ID: "ask", Sender: "speaker", Text: question, AtMS: 1}}}}
		calls := 0
		model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
			calls++
			return v4Answer(req.TriggerID, "new_to_bot", nil), domain.SemanticUsage{}, nil
		})
		got, err := NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "Helper", GroupNickname: "Nagi"}, domain.EngineConfig{}).Evaluate(t.Context(), sample)
		if err != nil || calls != 1 || got.Outcome != "reply" || len(got.MemorySubjects) != 0 {
			t.Fatalf("calls=%d result=%+v err=%v", calls, got, err)
		}
	}
}

func TestSyntheticReviewChecksReferencedSubjectsAcrossRecipientConflict(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		initialSubjects, finalCount int
	}{
		{"omitted subject choices are reviewed", 0, 2},
		{"unconfirmed referent is never auto-selected", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := contracts.SyntheticCase{ID: "subject-coverage", State: contracts.SyntheticDialogueState{
				SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 4,
				Messages: []contracts.SyntheticMessage{
					{ID: "source", Sender: "speaker", Text: "Nagi，在吗？", AtMS: 1},
					{ID: "delivered", Sender: "bot", Text: "在呀。", AtMS: 2},
					{ID: "aside", Sender: "onlooker", Text: "白板上有课程表。", AtMS: 3},
					{ID: "ask", Sender: "speaker", Text: "你记得 @甲 和 @乙 各自喜欢哪项运动吗？", AtMS: 4, Mentions: []string{"甲", "乙"}},
				},
				Candidates: []contracts.SyntheticTurn{{ID: "receipt", SourceID: "source", ReplyID: "delivered"}},
			}}
			calls := 0
			model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				calls++
				known := fixtureSubjectAliases(req)[:2]
				action, count := "to_other", tc.initialSubjects
				needs := []string{"history"}
				if count != 0 {
					needs = append(needs, "personal_memory")
				}
				if calls == 2 {
					if !slices.Contains(req.ReviewReasons, DialogueConflictSubject) || !slices.Contains(req.ReviewReasons, DialogueConflictAddress) {
						t.Fatalf("missing subject or address conflict: %v", req.ReviewReasons)
					}
					action, count = "new_to_bot", tc.finalCount
					needs = []string{"personal_memory"}
				}
				return v4Answer(req.TriggerID, action, map[string]any{
					"refs": []string{req.TriggerID, "m3"}, "mention_roles": map[string]string{known[0]: "referent", known[1]: "referent"},
					"information_needs": needs, "memory_subjects": known[:count], "memory_category": "hobby",
				}), domain.SemanticUsage{}, nil
			})
			preview := NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
			got, err := preview.Evaluate(t.Context(), sample)
			if err != nil || calls != 2 || got.Outcome != "reply" || len(got.MemorySubjects) != tc.finalCount {
				t.Fatalf("unexpected scoped review: calls=%d, decision=%+v, err=%v", calls, got, err)
			}
		})
	}
}

func TestSyntheticContinuationRequiresEvidenceToReplaceAnotherPersonWithSpeaker(t *testing.T) {
	for _, tc := range []struct {
		name, text, modelSubject, want string
	}{
		{"unsupported switch", "那还有别的偏好呢？", "speaker", ""},
		{"explicit switch", "那我自己平常还有别的偏好吗？", "speaker", "speaker"},
		{"verified continuity", "那还有别的偏好呢？", "friend", "friend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := contracts.SyntheticCase{ID: "continuation-subject", State: contracts.SyntheticDialogueState{
				SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 3,
				Messages: []contracts.SyntheticMessage{
					{ID: "source", Sender: "speaker", Text: "Nagi，@friend 喜欢哪些户外活动？", Mentions: []string{"friend"}, AtMS: 1},
					{ID: "delivered", Sender: "bot", Text: "我记得对方经常去露营。", AtMS: 2},
					{ID: "ask", Sender: "speaker", Text: tc.text, AtMS: 3},
				},
				Candidates: []contracts.SyntheticTurn{{ID: "receipt", SourceID: "source", ReplyID: "delivered", MemorySubjects: []string{"friend"}}},
			}}
			calls := 0
			model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				calls++
				subjects := []string{}
				if calls > 1 {
					known := fixtureSubjectAliases(req)
					if len(known) != 2 || !slices.Contains(req.ReviewReasons, DialogueConflictSubject) {
						t.Fatalf("continuation evidence missing: choices=%v, reasons=%v", known, req.ReviewReasons)
					}
					selected := known[0]
					if tc.modelSubject == "friend" {
						selected = known[1]
					}
					subjects = append(subjects, selected)
				}
				return v4Answer(req.TriggerID, "follow_up@t2", map[string]any{
					"mention_roles": map[string]string{}, "memory_subjects": subjects,
					"memory_category": "hobby", "memory_action": "none", "information_needs": []string{"personal_memory", "task_context"},
				}), domain.SemanticUsage{}, nil
			})
			preview := NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
			got, err := preview.Evaluate(t.Context(), sample)
			want := []string{}
			if tc.want != "" {
				want = append(want, tc.want)
			}
			if err != nil || calls != 2 || got.Outcome != "reply" || !slices.Equal(got.MemorySubjects, want) {
				t.Fatalf("unexpected continuation: calls=%d, decision=%+v, err=%v", calls, got, err)
			}
		})
	}
}

func TestSyntheticReviewSeparatesOldReceiptFromIndependentProfileQuestion(t *testing.T) {
	for _, tc := range []struct {
		name, question string
		reviewCitesOld bool
	}{
		{"independent question", "你还记得我现在更喜欢什么吗？", false},
		{"dependent question", "刚才说的那几样里面，你还记得我更喜欢哪样吗？", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := contracts.SyntheticCase{ID: "personal-question", State: contracts.SyntheticDialogueState{
				SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 3,
				Messages: []contracts.SyntheticMessage{
					{ID: "source", Sender: "speaker", Text: "Nagi，工作台今天有哪些体验活动？", AtMS: 1},
					{ID: "delivered", Sender: "bot", Text: "可以体验版画、绘图和手编。", AtMS: 2},
					{ID: "ask", Sender: "speaker", Text: tc.question, AtMS: 3},
				},
				Candidates: []contracts.SyntheticTurn{{ID: "receipt", SourceID: "source", ReplyID: "delivered"}},
			}}
			calls := 0
			model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				calls++
				refs := []string{req.TriggerID}
				if calls > 1 {
					if !slices.Contains(req.ReviewReasons, DialogueConflictTaskBinding) || !strings.Contains(req.EvidenceInstructions, "m1、m2") {
						t.Fatalf("did not ask for explicit dependencies: %v, %q", req.ReviewReasons, req.EvidenceInstructions)
					}
					if tc.reviewCitesOld {
						refs = append(refs, "m2")
					}
				}
				return v4Answer(req.TriggerID, "follow_up@t2", map[string]any{
					"refs": refs, "mention_roles": map[string]string{}, "memory_subjects": fixtureSubjectAliases(req),
					"memory_action": "none", "memory_category": "general", "information_needs": []string{"personal_memory", "task_context"},
				}), domain.SemanticUsage{}, nil
			})
			preview := NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
			got, err := preview.Evaluate(t.Context(), sample)
			if err != nil || calls != 2 || got.Outcome != "reply" || !slices.Equal(got.MemorySubjects, []string{"speaker"}) ||
				(got.BoundSourceID == "source" && got.BoundReplyID == "delivered") != tc.reviewCitesOld {
				t.Fatalf("unexpected task material: calls=%d, decision=%+v, err=%v", calls, got, err)
			}
		})
	}
}

func TestSyntheticOpenLeisureRecallUsesOnlyRelatedCategories(t *testing.T) {
	for _, tc := range []struct {
		question, category string
		want               []string
	}{
		{"Nagi，@peer 有空时喜欢参加哪些消遣活动？", "leisure", []string{"game", "hobby"}},
		{"Nagi，@peer 推荐过哪种合作类电子游戏？", "game", []string{"game"}},
		{"Nagi，上回提到的 @peer 喜欢什么户外消遣？", "hobby", []string{"hobby"}},
	} {
		t.Run(tc.question, func(t *testing.T) {
			sample := contracts.SyntheticCase{ID: "leisure-scope", State: contracts.SyntheticDialogueState{
				SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 1,
				Messages: []contracts.SyntheticMessage{{ID: "ask", Sender: "speaker", Text: tc.question, AtMS: 1, Mentions: []string{"peer"}}},
				SyntheticMemories: []contracts.SyntheticSubjectMemory{
					{ID: "game", Subject: "peer", Kind: "game", Value: "模拟经营", Visibility: "conversation"},
					{ID: "hobby", Subject: "peer", Kind: "hobby", Value: "徒步", Visibility: "conversation"},
					{ID: "food", Subject: "peer", Kind: "food", Value: "姜汁汤圆", Visibility: "conversation"},
					{ID: "denied", Subject: "peer", Kind: "hobby", Value: "海钓", Visibility: "self"},
				},
			}}
			model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				peer := fixtureSubjectAliases(req)[0]
				return v4Answer(req.TriggerID, "new_to_bot", map[string]any{
					"mention_roles": map[string]string{peer: "referent"}, "memory_subjects": []string{peer},
					"memory_action": "none", "memory_category": tc.category, "information_needs": []string{"personal_memory"},
				}), domain.SemanticUsage{}, nil
			})
			generator := func(_ context.Context, in contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
				if len(in.Materials.Subjects) != 1 || len(in.Materials.Subjects[0].Values) != len(tc.want) {
					t.Fatalf("unexpected scoped materials: %+v", in.Materials)
				}
				return contracts.SyntheticGenerated{Text: "我找到了相关记录。"}, nil
			}
			preview := NewSyntheticPreview(model, generator, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
			got, err := preview.ReplyPreview(t.Context(), sample)
			if err != nil || got.Status != "generated" || !slices.Equal(got.ReplyEvidence.SelectedMemoryIDs, tc.want) {
				t.Fatalf("expected %v, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestSyntheticSubjectMemoryUsesAliasCategoryAndVisibility(t *testing.T) {
	sample := contracts.SyntheticCase{ID: "shared-subjects", State: contracts.SyntheticDialogueState{
		SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 20,
		Messages: []contracts.SyntheticMessage{{ID: "ask", Sender: "sender", Text: "Nagi，你知道 @peer 和我喜欢什么游戏吗？", AtMS: 20, Mentions: []string{"peer"}}},
		SyntheticMemories: []contracts.SyntheticSubjectMemory{
			{ID: "own", Subject: "sender", Kind: "game", Value: "推理游戏", Visibility: "self"},
			{ID: "peer-visible", Subject: "peer", Kind: "game", Value: "轻策略游戏", Visibility: "conversation"},
			{ID: "other-category", Subject: "peer", Kind: "food", Value: "海盐曲奇", Visibility: "conversation"},
			{ID: "denied", Subject: "peer", Kind: "game", Value: "冒险游戏", Visibility: "denied"},
			{ID: "private", Subject: "peer", Kind: "game", Value: "竞速游戏", Visibility: "private"},
			{ID: "self-only", Subject: "peer", Kind: "game", Value: "运动游戏", Visibility: "self"},
			{ID: "unseen-namesake", Subject: "same-display-name", Kind: "game", Value: "滑雪竞速", Visibility: "conversation"},
		},
	}}
	provider := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
		for _, fact := range sample.State.SyntheticMemories {
			if strings.Contains(string(req.State), fact.Value) {
				t.Fatalf("preference was sent before subject and visibility verification: %s", fact.ID)
			}
		}
		if len(fixtureSubjectAliases(req)) != 2 {
			t.Fatalf("unexpected aliases: %v", req.Choices)
		}
		peer := fixtureSubjectAliases(req)[0]
		return v4Answer(req.TriggerID, "new_to_bot", map[string]any{
			"memory_action": "none", "information_needs": []string{"personal_memory"},
			"memory_subjects": fixtureSubjectAliases(req), "memory_category": "game", "subject_resolution": "resolved",
			"mention_roles": map[string]string{peer: "referent"},
		}), domain.SemanticUsage{}, nil
	})
	preview := NewSyntheticPreview(provider, func(ctx context.Context, in contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
		messages := agentapp.SyntheticReplyMessages(ctx, in)
		prompt := messages[0].Content
		current := messages[len(messages)-1].Content
		for _, subject := range in.Materials.Subjects {
			if !strings.Contains(current, "〔主体 "+subject.Alias+"〕") {
				t.Fatalf("generation material alias %q missing from current message %q", subject.Alias, current)
			}
		}
		if !strings.Contains(prompt, "推理游戏") || !strings.Contains(prompt, "轻策略游戏") {
			t.Fatalf("lookup lost grouped memory: %s", prompt)
		}
		for _, fact := range sample.State.SyntheticMemories[2:] {
			if strings.Contains(prompt, fact.Value) {
				t.Fatalf("disallowed preference reached generation: %s", fact.ID)
			}
		}
		return contracts.SyntheticGenerated{Text: "你喜欢推理游戏，peer 喜欢轻策略游戏。"}, nil
	}, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
	result, err := preview.ReplyPreview(t.Context(), sample)
	if err != nil || result.Status != "generated" || result.Decision.SubjectResolution != "resolved" ||
		!slices.Equal(result.Decision.MemorySubjects, []string{"peer", "sender"}) || result.Decision.MentionRoles["peer"] != domain.MentionReferent ||
		!slices.Equal(result.ReplyEvidence.SelectedMemoryIDs, []string{"peer-visible", "own"}) || result.ReplyEvidence.MemoryHits != 2 {
		t.Fatalf("reply=%+v err=%v", result, err)
	}
	for i, audit := range result.ReplyEvidence.SubjectMaterials {
		if audit.Alias != result.Decision.MemorySubjects[i] {
			t.Fatalf("public evidence uses an internal alias: %+v", audit)
		}
	}
}

func TestSyntheticMemoryReviewAndOrdinaryPreviewKeepIndependentEvidence(t *testing.T) {
	const speaker = "speaker"
	const peer = "peer"
	for _, ordinary := range []bool{false, true} {
		calls := 0
		trigger := contracts.SyntheticMessage{ID: "ask", Sender: speaker, AtMS: 20, Text: "你知道 @peer 平常玩什么吗？", Mentions: []string{peer}}
		if ordinary {
			trigger.Text, trigger.Mentions = "Nagi，把这个问题写得更清楚。", nil
		}
		sample := contracts.SyntheticCase{ID: "evidence", State: contracts.SyntheticDialogueState{
			SelfSender: "bot", TriggerID: "ask", DecisionAtMS: 20,
			Messages: []contracts.SyntheticMessage{
				{ID: "hello", Sender: speaker, Text: "Nagi，在吗？", AtMS: 1},
				{ID: "ready", Sender: "bot", Text: "在的，需要我做什么？", AtMS: 2},
				trigger,
			},
			Candidates:        []contracts.SyntheticTurn{{ID: "presence", SourceID: "hello", ReplyID: "ready"}},
			SyntheticMemories: []contracts.SyntheticSubjectMemory{{ID: "peer-game", Subject: peer, Kind: "game", Value: "沙盒建造", Visibility: "conversation"}},
		}}
		if ordinary {
			sample.State.Messages[0].Mentions = []string{peer}
		}
		model := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
			calls++
			fields := map[string]any{"mention_roles": map[string]string{}, "memory_subjects": []string{}, "memory_category": "general", "subject_resolution": "none"}
			action := "new_to_bot"
			if !ordinary {
				alias := fixtureSubjectAliases(req)[0]
				fields["mention_roles"], fields["memory_subjects"] = map[string]string{alias: "referent"}, []string{alias}
				fields["memory_category"], fields["subject_resolution"], fields["memory_action"] = "game", "resolved", "none"
				fields["information_needs"] = []string{"personal_memory"}
				if calls == 1 {
					action = "to_other"
				}
			}
			return v4Answer(req.TriggerID, action, fields), domain.SemanticUsage{}, nil
		})
		preview := NewSyntheticPreview(model, func(_ context.Context, input contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
			if strings.Contains(input.Materials.Prompt(), "沙盒建造") == ordinary {
				t.Fatalf("material disclosure disagrees with the accepted action: %+v", input.Materials)
			}
			return contracts.SyntheticGenerated{Text: "预览测试"}, nil
		}, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
		out, err := preview.ReplyPreview(t.Context(), sample)
		if err != nil || out.Status != "generated" {
			t.Fatalf("ordinary=%v reply=%+v err=%v", ordinary, out, err)
		}
		if ordinary {
			if calls != 0 || out.Decision.DecisionSource != "local_address" || out.Decision.Review != nil || out.ReplyEvidence.MemoryQueried || len(out.ReplyEvidence.SelectedMemoryIDs) != 0 {
				t.Fatalf("ordinary action used memory or review: %+v", out)
			}
		} else if calls != 2 || out.Decision.First.Addressee != "other" || out.Decision.Review.Addressee != "bot" ||
			!slices.Equal(out.Decision.Review.MemorySubjects, []string{peer}) || !slices.Equal(out.ReplyEvidence.SelectedMemoryIDs, []string{"peer-game"}) {
			t.Fatalf("review or final evidence was lost: %+v", out)
		}
	}
}

func fixtureSubjectAliases(req contracts.GroupParticipationRequest) []string {
	var state struct {
		Subjects []subjectIdentity        `json:"subject_candidates"`
		Turns    []participationCandidate `json:"action_candidates"`
	}
	if json.Unmarshal(req.State, &state) != nil {
		return nil
	}
	var out []string
	for _, s := range state.Subjects {
		out = append(out, s.Alias)
	}
	for _, turn := range state.Turns {
		for _, alias := range turn.ContinuationSubjects {
			if !slices.Contains(out, alias) {
				out = append(out, alias)
			}
		}
	}
	return out
}

func TestSyntheticProactiveAbstentionKeepsGenerationCost(t *testing.T) {
	model := syntheticModelStub(func(_ context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
		return v4Answer(r.TriggerID, "to_group", map[string]any{"social_intent": "open_help"}), domain.SemanticUsage{}, nil
	})
	preview := NewSyntheticPreview(model, func(context.Context, contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
		return contracts.SyntheticGenerated{Text: "NAGI_SKIP"}, nil
	}, domain.CallIdentity{}, domain.EngineConfig{})
	msg := contracts.SyntheticMessage{ID: "question", Sender: "speaker", Text: "有人能补充步骤吗？", AtMS: 1}
	sample := contracts.SyntheticCase{ID: "silent", State: contracts.SyntheticDialogueState{Messages: []contracts.SyntheticMessage{msg}, TriggerID: msg.ID, SelfSender: "bot", DecisionAtMS: 1, ReplyMode: "intent_based", AllowProactive: true}}
	reply, err := preview.ReplyPreview(t.Context(), sample)
	if err != nil || reply.Generation == nil || reply.Status != "silent" || reply.Text != "" {
		t.Fatalf("reply %+v, err %v", reply, err)
	}
}
