// Table-driven tests for the scene catalog, mandatory rules, scoring and
// scheduling of the response engine.
// 场景目录、强制规则、评分与调度的表驱动测试。
package domain

import (
	"encoding/json"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"testing"
	"time"

	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func TestStoredLegacyTargets(t *testing.T) {
	for _, old := range []string{"other_agent", "other_bot"} {
		var snapshot DecisionSnapshot
		raw := `{"Classification":{"PrimaryScene":"J01","Target":"` + old + `","SemanticV3":{"prediction":{"target":"` + old + `"}}}}`
		if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
			t.Fatal(err)
		}
		cls := snapshot.Classification
		if cls.Target != TargetHuman || cls.SemanticV3 == nil || cls.SemanticV3.Prediction.Target != TargetHuman || cls.Class() != SceneClassJ {
			t.Fatalf("stored classification did not retain its historical scene and user target: %+v", cls)
		}
		if SceneTarget(old).Valid() {
			t.Fatalf("obsolete live target accepted: %q", old)
		}
	}
	if SelectableScene("J01") || ClassificationQuestions()[QuestionSceneKey].Criteria["J01"] != "" {
		t.Fatal("historical scene is model-selectable")
	}
}

func testInput(kind string, policy scopedomain.Policy) Input {
	return Input{
		Task:     Task{Kind: kind},
		Policy:   policy,
		Activity: BotActivity{Known: true},
		Now:      time.Unix(1000000, 0),
	}
}

func testPolicy() scopedomain.Policy {
	return scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeIntentBased}
}

func classified(scene string, mutate func(*Classification)) Classification {
	cls := Classification{
		Available:    true,
		Confidence:   0.85,
		PrimaryScene: scene,
		Target:       TargetUnknown,
		MessageState: MessageStateComplete,
		Control:      ControlNone,
	}
	if mutate != nil {
		mutate(&cls)
	}
	return cls
}

// withEngine attaches an engine config to an input.
// withEngine 把引擎配置挂到输入上。
func withEngine(in Input, cfg EngineConfig) Input {
	in.Engine = cfg
	return in
}

func testEngine() EngineConfig {
	return EngineConfig{
		Mode:           ModeBalanced,
		Thresholds:     ThresholdsForMode(ModeBalanced),
		Wait:           DefaultWaitTiming(),
		AllowProactive: true,
	}
}

// TestSceneCatalogVectors verifies the catalog matches the design document
// vectors for representative scenes and stays internally consistent.
// TestSceneCatalogVectors 验证目录与设计文档中代表性场景的向量一致且内部自洽。
func TestSceneCatalogVectors(t *testing.T) {
	cases := []struct {
		id            string
		class         SceneClass
		a, i, c, v, p int
	}{
		{"A01", SceneClassA, 40, 25, 0, 15, 0},
		{"A03", SceneClassA, 40, 25, 10, 15, 0},
		{"B02", SceneClassB, 30, 20, 15, 15, 0},
		{"C01", SceneClassC, 20, 25, 0, 15, 0},
		{"D01", SceneClassD, 0, 25, 0, 0, 20},
		{"D05", SceneClassD, 0, 5, 0, 0, 40},
		{"E01", SceneClassE, 10, 5, 0, 5, 0},
		{"E02", SceneClassE, 0, 5, 0, 5, 15},
		{"F02", SceneClassF, 20, 25, 15, 20, 0},
		{"G01", SceneClassG, 40, 25, 15, 20, 0},
		{"H01", SceneClassH, 40, 0, 5, 0, 25},
		{"H03", SceneClassH, 30, 0, 5, 0, 25},
		{"I05", SceneClassI, 40, 10, 5, 10, 15},
		{"J01", SceneClassJ, 0, 25, 0, 0, 40},
		{"K03", SceneClassK, 0, 0, 0, 0, 20},
		{"L05", SceneClassL, 40, 10, 5, 10, 15},
		{UnknownSceneID, "U", 0, 10, 0, 5, 10},
	}
	for _, tc := range cases {
		scene, ok := SceneByID(tc.id)
		if !ok {
			t.Fatalf("scene %s missing from catalog", tc.id)
		}
		if scene.Class != tc.class || scene.A != tc.a || scene.I != tc.i || scene.C != tc.c || scene.V != tc.v || scene.P != tc.p {
			t.Fatalf("scene %s = %+v, want class=%s a=%d i=%d c=%d v=%d p=%d", tc.id, scene, tc.class, tc.a, tc.i, tc.c, tc.v, tc.p)
		}
	}
	// Rule-only scenes must not exist in the catalog: control intents are
	// answered by the separate control question, not by scene ids.
	// 纯规则场景不得出现在目录中：控制意图由独立的控制问题回答，而不是场景 ID。
	for _, id := range []string{"K01", "K05", "L01", "L02"} {
		if _, ok := SceneByID(id); ok {
			t.Fatalf("rule-only scene %s must not carry a vector", id)
		}
	}
	for _, scene := range SceneCatalog() {
		if scene.A < 0 || scene.A > 40 || scene.I < 0 || scene.I > 25 || scene.C < 0 || scene.C > 15 || scene.V < 0 || scene.V > 20 || scene.P < 0 || scene.P > 100 {
			t.Fatalf("scene %s vector out of range: %+v", scene.ID, scene)
		}
	}
}

// TestThresholdsForMode verifies the mode presets.
// TestThresholdsForMode 验证模式预设。
func TestThresholdsForMode(t *testing.T) {
	cases := []struct {
		mode                 EngineMode
		reply, wait, observe int
	}{
		{ModePassive, 85, 65, 25},
		{ModeBalanced, 65, 45, 25},
		{ModeActive, 50, 30, 25},
		{EngineMode("unknown"), 65, 45, 25},
	}
	for _, tc := range cases {
		got := ThresholdsForMode(tc.mode)
		if got != (EngineThresholds{Reply: tc.reply, Wait: tc.wait, Observe: tc.observe}) {
			t.Fatalf("mode %s = %+v", tc.mode, got)
		}
	}
}

// TestScoreDecisionBands maps representative scenes to decisions under the
// balanced mode, covering every band edge reachable with catalog vectors.
// TestScoreDecisionBands 在均衡模式下把代表性场景映射为决策，
// 覆盖目录向量可到达的全部档位边界。
func TestScoreDecisionBands(t *testing.T) {
	in := testInput("group", testPolicy())
	in.Engine = testEngine()
	cases := []struct {
		name     string
		scene    string
		mutate   func(*Classification)
		decision Decision
		reason   string
	}{
		{"open_question_waits", "C01", nil, DecisionDefer, ReasonWaitScore},
		{"group_help_reply_edge", "C02", nil, DecisionReply, ReasonScoreReply},
		{"wait_edge_resolved_a05", "A05", func(c *Classification) { c.AlreadyResolved = 0.9 }, DecisionDefer, ReasonWaitScore},
		{"human_directed_ignored", "D01", nil, DecisionSilent, ReasonNoResponseNeeded},
		{"human_thread_ignored", "D05", nil, DecisionSilent, ReasonNoResponseNeeded},
		{"thanks_ignored", "H01", nil, DecisionSilent, ReasonNoResponseNeeded},
		{"ack_observe_edge", "I02", nil, DecisionSilent, ReasonLowScore},
		{"resolved_drops_to_ignore", "I02", func(c *Classification) { c.AlreadyResolved = 0.95 }, DecisionSilent, ReasonNoResponseNeeded},
		{"share_ignored", "I04", nil, DecisionSilent, ReasonNoResponseNeeded},
		{"correction_replies", "H05", nil, DecisionReply, ReasonScoreReply},
		{"task_progress_replies", "G03", nil, DecisionReply, ReasonScoreReply},
		{"scene_target_conflict_clamps", "A01", func(c *Classification) { c.Target = TargetHuman }, DecisionDefer, ReasonWaitScore},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, decision, reason := ScoreDecision(in, classified(tc.scene, tc.mutate), MetadataSignals{})
			if decision != tc.decision || reason != tc.reason {
				t.Fatalf("scene %s = %s/%s, want %s/%s", tc.scene, decision, reason, tc.decision, tc.reason)
			}
		})
	}
}

// TestScoreDecisionPrivate preserves the one-to-one contract: normal messages
// reply, ack/farewell scenes stay silent.
// TestScoreDecisionPrivate 保持一对一契约：正常消息回复，确认/告别场景沉默。
func TestScoreDecisionPrivate(t *testing.T) {
	in := testInput("private", testPolicy())
	in.Engine = testEngine()
	cases := []struct {
		name     string
		scene    string
		decision Decision
		reason   string
	}{
		{"normal_chat_replies", "E01", DecisionReply, ReasonPrivateNormal},
		{"open_share_replies", "I02", DecisionReply, ReasonPrivateNormal},
		{"thanks_silent", "H01", DecisionSilent, ReasonPrivateClosing},
		{"farewell_silent", "H04", DecisionSilent, ReasonPrivateClosing},
		{"self_talk_silent", "E03", DecisionSilent, ReasonPrivateClosing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, decision, reason := ScoreDecision(in, classified(tc.scene, nil), MetadataSignals{})
			if decision != tc.decision || reason != tc.reason {
				t.Fatalf("private scene %s = %s/%s, want %s/%s", tc.scene, decision, reason, tc.decision, tc.reason)
			}
		})
	}
}

// TestScoreDecisionProactiveRate verifies the hard proactive rate limit only
// binds non-directed replies.
// TestScoreDecisionProactiveRate 验证硬性主动频控只约束非定向回复。
func TestScoreDecisionProactiveRate(t *testing.T) {
	policy := testPolicy()
	policy.MaxRepliesPerHour = 3
	in := testInput("group", policy)
	in.Engine = testEngine()
	in.Activity = BotActivity{Known: true, RepliesLastHour: 3}
	if _, decision, reason := ScoreDecision(in, classified("C02", nil), MetadataSignals{}); decision != DecisionDefer || reason != ReasonWaitScore {
		t.Fatalf("soft-penalized proactive = %s/%s, want defer/%s", decision, reason, ReasonWaitScore)
	}
	if _, decision, reason := ScoreDecision(in, classified("G01", nil), MetadataSignals{}); decision != DecisionSilent || reason != ReasonRateLimited {
		t.Fatalf("hard-limited proactive = %s/%s, want silent/%s", decision, reason, ReasonRateLimited)
	}
	meta := MetadataSignals{Explicit: true}
	if _, decision, _ := ScoreDecision(in, classified("G03", func(c *Classification) { c.Target = TargetSelfAgent }), meta); decision != DecisionReply {
		t.Fatalf("directed reply under rate limit = %s, want reply", decision)
	}
}

// TestEvaluateHardRules covers policy gates, control intents, silence,
// proactive gating and mention_only contracts.
// TestEvaluateHardRules 覆盖策略闸门、控制意图、静默、主动发言门与 mention_only 契约。
func TestEvaluateHardRules(t *testing.T) {
	cfg := testEngine()
	cases := []struct {
		name       string
		policy     scopedomain.Policy
		engine     EngineConfig
		cls        Classification
		meta       MetadataSignals
		wantRule   string
		wantAction Decision
		wantReason string
		wantTask   string
	}{
		{
			name: "policy_disabled", policy: scopedomain.Policy{Enabled: false}, cls: classified("A01", nil),
			wantRule: "R01", wantAction: DecisionSilent, wantReason: ReasonPolicyDisabled,
		},
		{
			name: "observe_only", policy: scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeObserveOnly}, cls: classified("A01", nil),
			wantRule: "R01", wantAction: DecisionSilent, wantReason: ReasonObserveOnly,
		},
		{
			name: "duplicate_ignored", policy: testPolicy(), cls: classified("A01", nil), meta: MetadataSignals{Duplicate: true},
			wantRule: "R01", wantAction: DecisionSilent, wantReason: ReasonInvalidEvent,
		},
		{
			name: "bot_sender_ignored", policy: testPolicy(), cls: classified("C04", nil), meta: MetadataSignals{SelfMessage: true},
			wantRule: "R01", wantAction: DecisionSilent, wantReason: ReasonBotSender,
		},
		{
			name: "stop_task_cancels", meta: MetadataSignals{Explicit: true}, policy: testPolicy(), cls: classified("C04", func(c *Classification) { c.Control = ControlStopTask }),
			wantRule: "R03", wantAction: DecisionSilent, wantReason: ReasonStopRequested, wantTask: TaskActionCancelRequest,
		},
		{
			name: "mute_request", meta: MetadataSignals{Explicit: true}, policy: testPolicy(), cls: classified("C04", func(c *Classification) { c.Control = ControlMuteRequest }),
			wantRule: "R04", wantAction: DecisionSilent, wantReason: ReasonMuteRequested, wantTask: TaskActionMute,
		},
		{
			name: "unmute_request", meta: MetadataSignals{Explicit: true}, policy: testPolicy(), cls: classified("C04", func(c *Classification) { c.Control = ControlUnmuteRequest }),
			wantRule: "R04", wantAction: DecisionSilent, wantReason: ReasonUnmuteRequested, wantTask: TaskActionUnmute,
		},
		{
			name: "silenced_explicit", policy: testPolicy(), cls: classified("A01", nil), meta: MetadataSignals{Silenced: true, Explicit: true},
			wantRule: "R05", wantAction: DecisionSilent, wantReason: ReasonSilenced,
		},
		{
			name: "proactive_disabled", policy: testPolicy(),
			engine:   EngineConfig{Mode: ModeBalanced, Thresholds: ThresholdsForMode(ModeBalanced), Wait: DefaultWaitTiming()},
			cls:      classified("C01", nil),
			wantRule: "R12", wantAction: DecisionSilent, wantReason: ReasonProactiveDisabled,
		},
		{
			name: "mention_only_not_addressed", policy: scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeMentionOnly}, cls: classified("C01", nil),
			wantRule: "R07", wantAction: DecisionSilent, wantReason: ReasonNotAddressed,
		},
		{
			name: "mention_only_explicit_replies", policy: scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeMentionOnly}, cls: Classification{}, meta: MetadataSignals{Explicit: true},
			wantRule: "R08", wantAction: DecisionReply, wantReason: ReasonExplicitMention,
		},
		{
			name: "scene_directed_replies", policy: testPolicy(), cls: classified("A01", func(c *Classification) { c.Target = TargetSelfAgent }),
			wantRule: "R08", wantAction: DecisionReply, wantReason: ReasonSceneDirected,
		},
		{
			name: "thread_continuation_replies", policy: testPolicy(), cls: classified("B01", func(c *Classification) { c.Target = TargetSelfAgent }),
			wantRule: "R09", wantAction: DecisionReply, wantReason: ReasonThreadContinuation,
		},
		{
			name: "directed_incomplete_waits", policy: testPolicy(),
			cls: classified("A01", func(c *Classification) {
				c.Target = TargetSelfAgent
				c.MessageState = MessageStateIncomplete
			}),
			wantRule: "R13", wantAction: DecisionDefer, wantReason: ReasonWaitMerge,
		},
		{
			name: "foreign_target_blocks_score", policy: testPolicy(), cls: classified("A01", func(c *Classification) { c.Target = TargetHuman }),
			wantRule: "R09", wantAction: DecisionSilent, wantReason: ReasonTargetOther,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := tc.engine
			if engine.Mode == "" {
				engine = cfg
			}
			in := testInput("group", tc.policy)
			in.Task.BotID, in.Task.TargetID, in.Task.Message.SenderID = 100, 700, 9
			if tc.meta.Explicit {
				in.Task.Segments = []ob.Segment{ob.At(ob.UserID(in.Task.BotID))}
			}
			in.Request = &RequestContext{ID: "test-owned", OriginSenderID: 9}
			got := EvaluateHardRules(withEngine(in, engine), tc.cls, tc.meta)
			if got.RuleID != tc.wantRule || got.Action != tc.wantAction || got.ReasonCode != tc.wantReason || got.TaskAction != tc.wantTask {
				t.Fatalf("rule = %+v, want rule=%s action=%s reason=%s task=%s", got, tc.wantRule, tc.wantAction, tc.wantReason, tc.wantTask)
			}
		})
	}
}

// TestWaitDelayFor verifies merge windows, observation delays and budgets.
// TestWaitDelayFor 验证合并窗口、观察延迟与预算。
func TestWaitDelayFor(t *testing.T) {
	cfg := testEngine()
	now := time.Unix(1000000, 0)
	cases := []struct {
		name     string
		cls      Classification
		state    WaitState
		minDelay time.Duration
		maxDelay time.Duration
		outcome  WaitOutcome
	}{
		{
			name: "merge_window_short",
			cls: classified("A01", func(c *Classification) {
				c.Target = TargetSelfAgent
				c.MessageState = MessageStateIncomplete
			}),
			state: WaitState{StartedAt: now}, minDelay: 2500 * time.Millisecond, maxDelay: 2500 * time.Millisecond, outcome: WaitReschedule,
		},
		{
			name: "merge_hard_deadline", cls: classified("A01", func(c *Classification) { c.MessageState = MessageStateIncomplete }),
			state: WaitState{StartedAt: now.Add(-7 * time.Second)}, minDelay: time.Second, maxDelay: time.Second, outcome: WaitReschedule,
		},
		{
			name: "open_question_observes", cls: classified("C01", nil),
			state: WaitState{StartedAt: now}, minDelay: 10 * time.Second, maxDelay: 10 * time.Second, outcome: WaitReschedule,
		},
		{
			name: "budget_caps_delay", cls: classified("C01", nil),
			state: WaitState{StartedAt: now.Add(-55 * time.Second)}, minDelay: 5 * time.Second, maxDelay: 5 * time.Second, outcome: WaitReschedule,
		},
		{
			name: "expired_exhausted", cls: classified("C01", nil),
			state: WaitState{StartedAt: now.Add(-61 * time.Second)}, outcome: WaitExhausted,
		},
		{
			name: "reeval_budget_exhausted", cls: classified("C01", nil),
			state: WaitState{StartedAt: now, Reevaluations: 3}, outcome: WaitExhausted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			delay, outcome := WaitDelayFor(withEngine(testInput("group", testPolicy()), cfg), tc.cls, tc.state, now)
			if outcome != tc.outcome {
				t.Fatalf("outcome = %s, want %s", outcome, tc.outcome)
			}
			if tc.outcome == WaitReschedule && (delay < tc.minDelay || delay > tc.maxDelay) {
				t.Fatalf("delay = %s, want within [%s, %s]", delay, tc.minDelay, tc.maxDelay)
			}
		})
	}
}

// TestMatchesClassificationContract rejects any stored question drift.
// TestMatchesClassificationContract 拒绝任何存储问题集的漂移。
func TestMatchesClassificationContract(t *testing.T) {
	if !MatchesClassificationContract(ClassificationQuestions()) {
		t.Fatal("the fixed contract must match itself")
	}
	drifted := ClassificationQuestions()
	question := drifted[QuestionTargetKey]
	question.Criteria["bogus"] = "extra"
	drifted[QuestionTargetKey] = question
	if MatchesClassificationContract(drifted) {
		t.Fatal("extra criteria must fail the contract")
	}
	if MatchesClassificationContract(ClassificationQuestionsMinus(QuestionResolvedKey)) {
		t.Fatal("missing keys must fail the contract")
	}
}

// ClassificationQuestionsMinus removes one key for the contract test.
// ClassificationQuestionsMinus 为契约测试删除一个键。
func ClassificationQuestionsMinus(key string) map[string]PromptQuestion {
	out := ClassificationQuestions()
	delete(out, key)
	return out
}
