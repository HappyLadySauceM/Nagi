package application

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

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
	if requests < 32 || requests > 64 || withMemory == 0 || len(result.Results) != 32 || result.Score == nil || result.Score.Total != 32 {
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
					fields = map[string]any{"information_needs": []string{"personal_memory"}, "memory_action": "recall",
						"mention_roles": map[string]string{}, "subject_resolution": "resolved", "memory_category": "general", "memory_subjects": r.Choices["memory_subjects"]}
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
		},
	}}
	provider := syntheticModelStub(func(_ context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
		for _, fact := range sample.State.SyntheticMemories {
			if strings.Contains(string(req.State), fact.Value) {
				t.Fatalf("preference was sent before subject and visibility verification: %s", fact.ID)
			}
		}
		if len(req.Choices["memory_subjects"]) != 2 {
			t.Fatalf("unexpected aliases: %v", req.Choices)
		}
		peer := req.Choices["memory_subjects"][0]
		return v4Answer(req.TriggerID, "new_to_bot", map[string]any{
			"memory_action": "recall", "information_needs": []string{"personal_memory"},
			"memory_subjects": req.Choices["memory_subjects"], "memory_category": "game", "subject_resolution": "resolved",
			"mention_roles": map[string]string{peer: "referent"},
		}), domain.SemanticUsage{}, nil
	})
	preview := NewSyntheticPreview(provider, func(_ context.Context, in contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
		prompt := in.Materials.Prompt()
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
				alias := req.Choices["memory_subjects"][0]
				fields["mention_roles"], fields["memory_subjects"] = map[string]string{alias: "referent"}, []string{alias}
				fields["memory_category"], fields["subject_resolution"], fields["memory_action"] = "game", "resolved", "recall"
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
			if calls != 1 || out.Decision.Review != nil || out.ReplyEvidence.MemoryQueried || len(out.ReplyEvidence.SelectedMemoryIDs) != 0 {
				t.Fatalf("ordinary action used memory or review: %+v", out)
			}
		} else if calls != 2 || out.Decision.First.Addressee != "other" || out.Decision.Review.Addressee != "bot" ||
			!slices.Equal(out.Decision.Review.MemorySubjects, []string{peer}) || !slices.Equal(out.ReplyEvidence.SelectedMemoryIDs, []string{"peer-game"}) {
			t.Fatalf("review or final evidence was lost: %+v", out)
		}
	}
}
