// Scene-engine decision tests driven by a scripted classifier, covering the
// design document's single-agent acceptance cases.
// 由脚本化分类器驱动的场景引擎决策测试，覆盖设计文档的单 Agent 验收用例。
package application

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// fakeClassifier answers with a scripted sequence of classifications.
// fakeClassifier 按脚本顺序返回分类结果。
type fakeClassifier struct {
	mu     sync.Mutex
	answer []domain.Classification
	errs   []error
	inputs []domain.Input
	calls  int
}

func (f *fakeClassifier) Decide(_ context.Context, in domain.Input) (domain.Classification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, in)
	call := f.calls
	f.calls++
	if call < len(f.errs) && f.errs[call] != nil {
		return domain.Unavailable("classification_call_failed", 1, 0), f.errs[call]
	}
	if call >= len(f.answer) {
		return domain.Unavailable("classification_script_exhausted", 1, 0), errors.New("script exhausted")
	}
	answer := f.answer[call]
	answer.ExternalRequests = 1
	return answer, nil
}

type fakeSilences struct {
	active map[int64]bool
	mutes  []int64
	lifts  []int64
	mu     sync.Mutex
}

func (f *fakeSilences) Silence(_ context.Context, _ int64, _ string, _ int64, userID int64, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active[userID] = true
	f.mutes = append(f.mutes, userID)
	return nil
}

func (f *fakeSilences) Lift(_ context.Context, _ int64, _ string, _ int64, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.active, userID)
	f.lifts = append(f.lifts, userID)
	return nil
}

func (f *fakeSilences) Silenced(_ context.Context, _ int64, _ string, _ int64, userID int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active[userID], nil
}

type recordingRecorder struct {
	mu        sync.Mutex
	decisions []domain.FinalDecision
}

func (r *recordingRecorder) Record(_ context.Context, _ int64, decision domain.FinalDecision, _ ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decisions = append(r.decisions, decision)
	return nil
}

type fakeActivity struct {
	lastReplyAt     time.Time
	repliesLastHour int
}

func (f *fakeActivity) BotReplyMeta(context.Context, string) (time.Time, int, error) {
	return f.lastReplyAt, f.repliesLastHour, nil
}

type engineHarness struct {
	decider    *Decider
	classifier *fakeClassifier
	silences   *fakeSilences
	recorder   *recordingRecorder
	activity   *fakeActivity
}

func newEngineHarness(t *testing.T) *engineHarness {
	t.Helper()
	h := &engineHarness{
		classifier: &fakeClassifier{},
		silences:   &fakeSilences{active: map[int64]bool{}},
		recorder:   &recordingRecorder{},
		activity:   &fakeActivity{},
	}
	decider, err := NewDecider(Options{
		Logger: testLogger(), Scopes: &fakeAuthorizer{allowHistoryRead: true}, Recorder: h.recorder,
		Semantic: h.classifier, Silences: h.silences, Activity: h.activity,
		Engine: domain.EngineConfig{
			AllowProactive: true,
		},
		IntentTokens: 10, Provider: "systemone", Model: "fixture",
		CallName:    func(context.Context, int64) (string, string) { return "小助手", "config" },
		BotNickname: func(int64) string { return "群机器人" },
	})
	if err != nil {
		t.Fatalf("new decider: %v", err)
	}
	h.decider = decider
	return h
}

type fakeAuthorizer struct {
	allowHistoryRead bool
	allowProactive   bool
	allowReply       bool
}

func (f *fakeAuthorizer) Resolve(_ context.Context, _ int64, scopeType scopedomain.ScopeType, _ int64) (scopedomain.Policy, error) {
	return scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeIntentBased, AllowHistoryRead: f.allowHistoryRead, AllowProactive: f.allowProactive, StoreMessages: true,
		ToolPermissions: map[string]bool{"qq.reply.current": f.allowReply}, Source: "test", Version: 1, ScopeType: scopeType}, nil
}

func sceneAnswer(scene string, mutate ...func(*domain.Classification)) domain.Classification {
	cls := domain.Unavailable("", 1, 0)
	cls.Available = true
	cls.Confidence = 0.85
	cls.PrimaryScene = scene
	cls.Scenes = []string{scene}
	cls.Target = domain.TargetUnknown
	cls.MessageState = domain.MessageStateComplete
	cls.Control = domain.ControlNone
	for _, apply := range mutate {
		apply(&cls)
	}
	return cls
}

func groupTask(rowID int64) domain.Task {
	return domain.Task{JobID: rowID, ClaimToken: "claim", BotID: 100, Kind: "group", TargetID: 700,
		ConversationID: "conv-engine", Message: domain.Message{RowID: rowID, MessageID: 1000 + rowID, SenderID: 9}}
}

func participationAnswer(relation string, control domain.ControlIntent) domain.Classification {
	participation, action := domain.ParticipationSilent, "to_other"
	if relation == domain.GroupRelationDirected {
		participation, action = domain.ParticipationRequired, "new_to_bot"
	}
	return domain.Classification{Available: true, Control: control, GroupParticipation: &domain.GroupParticipationResult{
		Status: "complete", Relation: relation, MessageState: domain.MessageStateComplete, SemanticControl: control,
		DialogueVersion: domain.DialogueVersion, Action: action, Participation: participation,
	}}
}

func TestEngineAtTargetConflict(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mentions   []int64
		text       string
		trailing   bool
		incomplete bool
		control    domain.ControlIntent
		want       domain.Decision
		reason     string
	}{
		{name: "self", mentions: []int64{100}, want: domain.DecisionReply, reason: domain.ReasonExplicitMention},
		{name: "trailing self mention", mentions: []int64{100}, trailing: true, want: domain.DecisionReply, reason: domain.ReasonExplicitMention},
		{name: "other human", mentions: []int64{200}, want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "ambiguous", mentions: []int64{100, 200}, want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "incomplete", mentions: []int64{100}, incomplete: true, want: domain.DecisionReply, reason: domain.ReasonExplicitMention},
		{name: "stop", mentions: []int64{100}, control: domain.ControlStopTask, want: domain.DecisionSilent, reason: domain.ReasonStopRequested},
		{name: "QQ plain text", text: "@TestGroupCard \n看看这个视频 https://example.test/video", want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "longer name", text: "@TestGroupCard2 看看这个视频", want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "shortened name", text: "@TestGroup 看看这个视频", want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "no request", text: "@TestGroupCard", want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "thanks", text: "@TestGroupCard 谢谢", want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "text stop", text: "@TestGroupCard 停一下", control: domain.ControlStopTask, want: domain.DecisionSilent, reason: domain.ReasonControlNotAddressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			task := groupTask(70)
			task.Message.Text = "看看这个视频 https://example.test/video"
			if tc.text != "" {
				h.decider.groupNickname = func(context.Context, int64, string, int64) string { return "TestGroupCard" }
				task.Message.Text = tc.text
			}
			for _, userID := range tc.mentions {
				task.Segments = append(task.Segments, atSegment(userID)...)
			}
			text := ob.Segment{Type: ob.SegText, Data: map[string]string{"text": task.Message.Text}}
			if tc.trailing {
				task.Segments = append([]ob.Segment{text}, task.Segments...)
			} else {
				task.Segments = append(task.Segments, text)
			}
			relation := domain.GroupRelationOther
			if len(tc.mentions) > 0 && tc.mentions[0] == task.BotID {
				relation = domain.GroupRelationDirected
			}
			answer := participationAnswer(relation, tc.control)
			if tc.incomplete {
				answer.GroupParticipation.MessageState = domain.MessageStateIncomplete
			}
			h.classifier.answer = []domain.Classification{answer}
			err := h.decider.ProcessTask(context.Background(), task)
			if err != nil {
				t.Fatalf("process: %v", err)
			}
			last := h.recorder.decisions[len(h.recorder.decisions)-1]
			if last.Decision != tc.want || last.ReasonCode != tc.reason {
				t.Fatalf("decision = %+v", last)
			}
		})
	}
}

// T02: an explicit thanks stays silent despite the @ metadata.
// T02：即使有 @ 元数据，感谢仍保持沉默。
func TestEngineExplicitThanksStaysSilent(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(2)
	task.Segments = atSegment(100)
	h.classifier.answer = []domain.Classification{participationAnswer(domain.GroupRelationNoResponse, domain.ControlNone)}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || last.ReasonCode != domain.ReasonNoResponseNeeded || len(last.Scores) != 0 {
		t.Fatalf("decision = %+v", last)
	}
}

// T04: a message directed at another human stays silent.
// T04：指向其他人类成员的消息保持沉默。
func TestEngineDirectedAtHumanStaysSilent(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.answer = []domain.Classification{participationAnswer(domain.GroupRelationOther, domain.ControlNone)}
	if err := h.decider.ProcessTask(context.Background(), groupTask(4)); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent {
		t.Fatalf("decision = %+v", last)
	}
}

type participationTestClassifier func(domain.Input) domain.Classification

func (f participationTestClassifier) Decide(_ context.Context, in domain.Input) (domain.Classification, error) {
	return f(in), nil
}

func TestEngineStaleGroupTriggerDoesNotReply(t *testing.T) {
	for _, expiredAtRead := range []bool{false, true} {
		h := newEngineHarness(t)
		ctx := context.Background()
		cfg := h.decider.runtimeFor(ctx)
		cfg.GroupParticipation, cfg.Enabled = true, true
		ctx = WithRuntimeConfig(ctx, cfg)
		task := groupTask(12)
		task.Segments = atSegment(task.BotID)
		task.Message.CreatedAt = time.Now().Add(-domain.GroupParticipationFreshness - time.Second)
		if expiredAtRead {
			task.Message.CreatedAt = time.Now()
		}
		h.decider.semantic = participationTestClassifier(func(_ domain.Input) domain.Classification {
			if !expiredAtRead {
				t.Fatal("stale input reached the classifier")
			}
			return domain.Unavailable(domain.ReasonParticipationTriggerStale, 0, 0)
		})
		if err := h.decider.ProcessTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if len(h.recorder.decisions) != 1 || h.recorder.decisions[0].Decision != domain.DecisionSilent {
			t.Fatalf("stale direct trigger did not stay silent: %+v", h.recorder.decisions)
		}
	}
}

func TestGroupParticipationDispatchesQuestionAfterSilentAcknowledgment(t *testing.T) {
	h := newEngineHarness(t)
	cfg := h.decider.runtimeFor(t.Context())
	cfg.Enabled, cfg.AIEnabled, cfg.GroupParticipation = true, true, true
	ctx := WithRuntimeConfig(t.Context(), cfg)
	capture := &focusReplyCapture{}
	h.decider.executor = capture
	h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: true}
	ack, question := groupTask(57), groupTask(58)
	ack.Message.Text, ack.Message.CreatedAt = "哈哈，我也是这么想的", time.Now().Add(-time.Second)
	question.Message.Text, question.Message.CreatedAt = "那你想不想吃呀？", time.Now()
	h.classifier.answer = []domain.Classification{
		{Available: true, GroupParticipation: &domain.GroupParticipationResult{
			Status: "complete", Relation: domain.GroupRelationNoResponse, ResponseNeed: "none",
			Action: "ack", Participation: domain.ParticipationSilent, MessageState: domain.MessageStateComplete,
		}},
		{Available: true, GroupParticipationHistory: []domain.Message{ack.Message},
			GroupParticipation: &domain.GroupParticipationResult{
				Status: "complete", Relation: domain.GroupRelationDirected, TaskScope: "new_request", ResponseNeed: "needed",
				Action: "new_to_bot", Participation: domain.ParticipationRequired, MessageState: domain.MessageStateComplete, ReplyPath: domain.ReplyPathHistory,
				HistoricalReplyID: 1056, EvidenceMessageIDs: []int64{ack.Message.MessageID},
			}},
	}
	if err := h.decider.ProcessTask(ctx, ack); err != nil {
		t.Fatal(err)
	}
	if len(h.recorder.decisions) != 1 || h.recorder.decisions[0].Decision != domain.DecisionSilent ||
		h.recorder.decisions[0].ReasonCode != domain.ReasonNoResponseNeeded || len(capture.tasks) != 0 {
		t.Fatal("the acknowledgment should stay silent without sending a reply")
	}
	if err := h.decider.ProcessTask(ctx, question); err != nil {
		t.Fatal(err)
	}
	if len(h.recorder.decisions) != 2 || h.recorder.decisions[1].Decision != domain.DecisionReply ||
		h.recorder.decisions[1].HardRule != "R08" || len(capture.tasks) != 1 ||
		capture.tasks[0].Message.Text != question.Message.Text || capture.tasks[0].ReplyPath != domain.ReplyPathHistory {
		t.Fatalf("expected one reply addressed to the question, got %+v", capture.tasks)
	}
	if history := capture.turns[0]; len(history) != 1 || history[0].MessageID != ack.Message.MessageID {
		t.Fatalf("the earlier message should be history only, got %+v", history)
	}
}

// Control intents: mute, unmute and stop cancel pending output.
// 控制意图：静默、解除与停止取消待发送输出。
func TestEngineControlIntents(t *testing.T) {
	h := newEngineHarness(t)
	stop := groupTask(21)
	stop.Segments = atSegment(100)
	h.classifier.answer = []domain.Classification{participationAnswer(domain.GroupRelationNoResponse, domain.ControlStopTask)}
	if err := h.decider.ProcessTask(context.Background(), stop); err != nil {
		t.Fatalf("stop pass: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonStopRequested || last.Decision != domain.DecisionSilent {
		t.Fatalf("stop decision = %+v", last)
	}

	mute := groupTask(22)
	mute.Segments = atSegment(100)
	h.classifier.answer = append(h.classifier.answer, participationAnswer(domain.GroupRelationNoResponse, domain.ControlMuteRequest))
	if err := h.decider.ProcessTask(context.Background(), mute); err != nil {
		t.Fatalf("mute pass: %v", err)
	}
	if !h.silences.active[9] {
		t.Fatal("silence not recorded")
	}
	// T15: a silenced user's explicit mention is suppressed.
	// T15：被静默用户的明确召唤被抑制。
	silenced := groupTask(23)
	silenced.Segments = atSegment(100)
	h.classifier.answer = append(h.classifier.answer, participationAnswer(domain.GroupRelationDirected, domain.ControlNone))
	if err := h.decider.ProcessTask(context.Background(), silenced); err != nil {
		t.Fatalf("silenced pass: %v", err)
	}
	last = h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonSilenced {
		t.Fatalf("silenced decision = %+v", last)
	}

	unmute := groupTask(24)
	unmute.Segments = atSegment(100)
	h.classifier.answer = append(h.classifier.answer, participationAnswer(domain.GroupRelationNoResponse, domain.ControlUnmuteRequest))
	if err := h.decider.ProcessTask(context.Background(), unmute); err != nil {
		t.Fatalf("unmute pass: %v", err)
	}
	if h.silences.active[9] {
		t.Fatal("silence not lifted")
	}
}

// Degradation: an unavailable classifier keeps groups silent but answers
// private chats, and metadata-explicit messages still pass in groups.
// 降级：分类器不可用时群聊保持安静、私聊照常回答，明确指向的群消息仍可通过。
func TestEngineClassifierUnavailableDegrades(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.errs = []error{errors.New("down"), errors.New("down"), errors.New("down")}
	if err := h.decider.ProcessTask(context.Background(), groupTask(30)); err != nil {
		t.Fatalf("group degrade: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonClassifierDown {
		t.Fatalf("group decision = %+v", last)
	}
	explicit := groupTask(31)
	explicit.Segments = atSegment(100)
	if err := h.decider.ProcessTask(context.Background(), explicit); err != nil {
		t.Fatalf("explicit degrade: %v", err)
	}
	last = h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonExplicitMention {
		t.Fatalf("explicit decision = %+v", last)
	}
	private := groupTask(32)
	private.Kind, private.TargetID = "private", private.Message.SenderID
	if err := h.decider.ProcessTask(context.Background(), private); err != nil {
		t.Fatalf("private degrade: %v", err)
	}
	last = h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonPrivateNoAnswer {
		t.Fatalf("private decision = %+v", last)
	}
}

// T23: bot senders never trigger decisions.
// T23：机器人发送者不触发决策。
func TestEngineBotSenderIgnored(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(33)
	task.Message.SenderID = 100 // the bot itself / 机器人自身
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonBotSender {
		t.Fatalf("decision = %+v", last)
	}
}

// T32: the explicit mention under the proactive rate limit still replies.
// T32：主动频控下的明确召唤仍回复。
func TestEngineExplicitBypassesRateLimit(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(34)
	task.Segments = atSegment(100)
	h.activity.lastReplyAt = time.Now()
	h.activity.repliesLastHour = 99
	h.classifier.answer = []domain.Classification{participationAnswer(domain.GroupRelationDirected, domain.ControlNone)}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply {
		t.Fatalf("decision = %+v", last)
	}
}

func atSegment(botID int64) []ob.Segment {
	return []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": strconv.FormatInt(botID, 10)}}}
}

func TestStopRequiresAddress(t *testing.T) {
	for _, tc := range []struct {
		name            string
		sender, mention int64
		wantReason      string
	}{
		{"bot recipient", 8, 100, domain.ReasonStopRequested},
		{"addressed to peer", 9, 8, domain.ReasonControlNotAddressed},
		{"unknown recipient", 9, 0, domain.ReasonControlNotAddressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			h.classifier.answer = []domain.Classification{participationAnswer(domain.GroupRelationNoResponse, domain.ControlStopTask)}
			task := groupTask(402)
			task.Message.SenderID = tc.sender
			if tc.mention != 0 {
				task.Segments = atSegment(tc.mention)
			}
			if err := h.decider.ProcessTask(context.Background(), task); err != nil {
				t.Fatal(err)
			}
			got := h.recorder.decisions[0]
			if got.ReasonCode != tc.wantReason || got.Decision != domain.DecisionSilent {
				t.Fatalf("reason=%s decision=%s", got.ReasonCode, got.Decision)
			}
		})
	}
}

func TestClassifierSkipReasons(t *testing.T) {
	h := newEngineHarness(t)
	ctx := context.Background()
	in := domain.Input{Task: groupTask(420), Policy: scopedomain.Policy{Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeMentionOnly}}
	_, steps := h.decider.EvaluateSimulation(ctx, in, true)
	if h.classifier.calls != 0 || steps[2].ReasonCode != "mention_only" {
		t.Fatalf("calls=%d step=%+v", h.classifier.calls, steps[2])
	}
	in.Policy.ReplyMode = scopedomain.ModeIntentBased
	_, steps = h.decider.EvaluateSimulation(ctx, in, false)
	if h.classifier.calls != 0 || steps[2].ReasonCode != "simulation_rules_only" {
		t.Fatalf("calls=%d step=%+v", h.classifier.calls, steps[2])
	}
}

type traceClassifier func(context.Context, domain.Input) (domain.Classification, error)

func (f traceClassifier) Decide(ctx context.Context, in domain.Input) (domain.Classification, error) {
	return f(ctx, in)
}

func TestClassificationTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	for _, tc := range []struct {
		name, status, skip, failure, background string
		answer                                  domain.Classification
		bot                                     bool
	}{
		{name: "complete", status: "complete", answer: domain.Classification{Available: true, ModelEvidence: domain.ClassificationEvidence{Target: domain.TargetUnknown, FocusRelation: domain.FocusRelationNone}}},
		{name: "partial", status: "partial", failure: "classification_invalid", answer: domain.Classification{FailureCode: "classification_invalid", ModelEvidence: domain.ClassificationEvidence{Target: domain.TargetGroup, Partial: true}}},
		{name: "provider failure", status: "failed", failure: "classification_call_failed", answer: domain.Classification{FailureCode: "classification_invalid", ModelEvidence: domain.ClassificationEvidence{CallFailed: true}}},
		{name: "failed", status: "failed", failure: "classification_call_failed"},
		{name: "denied before send", status: "skipped", skip: "background_history_denied", answer: domain.Classification{BackgroundFailure: "background_history_denied"}},
		{name: "denied after send", status: "failed", background: "background_history_denied", answer: domain.Classification{BackgroundFailure: "background_history_denied", ExternalRequests: 1}},
		{name: "uncertain send", status: "failed", background: "semantic_dispatch_unknown", answer: domain.Classification{BackgroundFailure: "semantic_dispatch_unknown", UnknownRequests: 1}},
		{name: "untrusted codes", status: "failed", answer: domain.Classification{FailureCode: "private-fixture-content", BackgroundFailure: "private-fixture-content", ModelEvidence: domain.ClassificationEvidence{Target: "private-fixture-content", FocusRelation: "private-fixture-content"}}},
		{name: "preprocess", status: "skipped", skip: domain.ReasonBotSender, bot: true},
		{name: "rules only", status: "skipped", skip: "intent_disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			task := groupTask(12345678)
			task.Message.Text = "private-fixture-content"
			task.Message.CreatedAt = time.Now()
			if tc.bot {
				task.Message.SenderID = task.BotID
			}
			calls := 0
			h.decider.semantic = traceClassifier(func(context.Context, domain.Input) (domain.Classification, error) {
				calls++
				if tc.name == "failed" {
					return domain.Unavailable("", 0, 0), errors.New(task.Message.Text)
				}
				return tc.answer, nil
			})
			ctx := context.Background()
			if tc.name == "rules only" {
				cfg := h.decider.runtimeFor(ctx)
				cfg.AIEnabled = false
				ctx = WithRuntimeConfig(ctx, cfg)
			}
			start := len(recorder.Ended())
			if err := h.decider.ProcessTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, span := range recorder.Ended()[start:] {
				if span.Name() != "nagi.intent.classify" {
					continue
				}
				count++
				attrs := map[string]string{}
				for _, attr := range span.Attributes() {
					value := attr.Value.Emit()
					if strings.Contains(value, task.Message.Text) || strings.Contains(value, "12345678") || strings.Contains(value, task.ConversationID) {
						t.Errorf("sensitive attribute %s", attr.Key)
					}
					attrs[strings.TrimPrefix(string(attr.Key), classifyMetadata)] = value
				}
				target := tc.answer.ModelEvidence.Target
				if tc.name == "untrusted codes" {
					target = ""
				}
				for key, want := range map[string]string{"model_status": tc.status, "background_failure": tc.background, "skip_reason": tc.skip, "failure_code": tc.failure, "target": string(target), "focus_relation": ""} {
					if got, ok := attrs[key]; got != want || ok != (want != "") {
						t.Errorf("%s = %q (present=%t), want %q", key, got, ok, want)
					}
				}
			}
			if count != 1 || (calls == 0) != (tc.bot || tc.name == "rules only") {
				t.Fatalf("classify spans=%d, calls=%d", count, calls)
			}
		})
	}
}

type lateDenialClassifier struct {
	*fakeClassifier
	checked bool
}

func (c *lateDenialClassifier) WithSemanticResult(_ context.Context, _ domain.Input, _ domain.Classification, _ func() error) (string, error) {
	c.checked = true
	return "background_destination_changed", nil
}

func TestParticipationRechecksDisclosureBeforeCommit(t *testing.T) {
	for _, control := range []domain.ControlIntent{domain.ControlNone, domain.ControlMuteRequest} {
		h := newEngineHarness(t)
		classifier := &lateDenialClassifier{fakeClassifier: h.classifier}
		h.decider.semantic = classifier
		h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: true}
		capture := &focusReplyCapture{}
		h.decider.executor = capture
		answer := participationAnswer(domain.GroupRelationDirected, control)
		answer.BackgroundEvidence = &domain.BackgroundEvidence{}
		classifier.answer = []domain.Classification{answer}
		task := groupTask(7)
		task.Segments = atSegment(task.BotID)
		if err := h.decider.ProcessTask(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		if !classifier.checked || len(h.recorder.decisions) != 1 || len(capture.tasks) != 0 || len(h.silences.mutes) != 0 {
			t.Fatal("revoked semantic result affected sending or control")
		}
		got := h.recorder.decisions[0]
		if got.Decision != domain.DecisionSilent || got.ReasonCode != "background_destination_changed" ||
			got.Snapshot == nil || got.Snapshot.Classification.Available || got.Snapshot.Classification.BackgroundEvidence != nil {
			t.Fatalf("decision after denial = %+v", got)
		}
	}
}

func TestGroupParticipationActsOnCurrentMessage(t *testing.T) {
	for _, tc := range []struct {
		name, text, addressee, need string
		directed, allowed, atLimit  bool
		want                        domain.Decision
		reason                      string
	}{
		{"open request", "大家有无离线观看 DjVu 的工具推荐？", "group", "needed", false, true, false, domain.DecisionReply, domain.ReasonOpenGroupReply},
		{"open request at limit", "可有人分享一份转录格式的模板？", "group", "can_help", false, true, true, domain.DecisionSilent, domain.ReasonRateLimited},
		{"open request without grant", "群里有人用过离线校验工具吗？", "group", "needed", false, false, false, domain.DecisionSilent, domain.ReasonNoResponseNeeded},
		{"direct need needs clarification", "能帮我解读报错吗？我还没贴具体报错。", "bot", "needed", true, true, false, domain.DecisionReply, domain.ReasonExplicitMention},
		{"preview of later message", "我晚点上传那张截图。", "bot", "none", true, true, false, domain.DecisionSilent, domain.ReasonNoResponseNeeded},
		{"casual share", "新版截图挺好看的。", "group", "none", false, true, false, domain.DecisionSilent, domain.ReasonNoResponseNeeded},
		{"known answer is sufficient", "已经找到自动恢复按钮，帖子里的说明能解决这个问题。", "group", "none", false, true, false, domain.DecisionSilent, domain.ReasonNoResponseNeeded},
		{"per-recipient ambiguity", "这样设置可以吗？", "bot", "needed", false, true, false, domain.DecisionSilent, domain.ReasonParticipationUncertain},
		{"redirect to peer", "鹿角，我还是想听你的建议。", "other", "needed", false, true, false, domain.DecisionSilent, domain.ReasonFocusOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowProactive: !tc.directed, allowReply: tc.allowed}
			h.decider.executor = &focusReplyCapture{}
			cfg := h.decider.runtimeFor(t.Context())
			cfg.Enabled, cfg.AIEnabled, cfg.GroupParticipation = true, true, true
			if tc.atLimit {
				cfg.Engine.ProactiveMinIntervalMS = 60_000
				h.activity.lastReplyAt = time.Now()
			}
			task := groupTask(990)
			task.Message.CreatedAt = time.Now()
			task.Message.Text = tc.text
			task.Segments = []ob.Segment{ob.Text(tc.text)}
			if tc.directed {
				task.Segments = append([]ob.Segment{ob.At(100)}, task.Segments...)
			}
			calls := 0
			h.decider.semantic = participationTestClassifier(func(in domain.Input) domain.Classification {
				calls++
				window, err := BuildRelationShadowInput(in, nil)
				if err != nil {
					t.Fatal(err)
				}
				action := map[string]string{"bot": "new_to_bot", "group": "to_group", "other": "to_other"}[tc.addressee]
				fields := map[string]any{}
				switch {
				case tc.need == "none":
					action = "ack"
				case action == "to_group":
					fields["social_intent"] = "open_help"
				}
				return ParseGroupParticipation(window, v4Answer(window.TriggerID, action, fields))
			})
			if err := h.decider.ProcessTask(WithRuntimeConfig(t.Context(), cfg), task); err != nil {
				t.Fatal(err)
			}
			if len(h.recorder.decisions) != 1 || calls != 1 {
				t.Fatalf("decisions=%d classification calls=%d", len(h.recorder.decisions), calls)
			}
			got := h.recorder.decisions[0]
			if got.Decision != tc.want || got.ReasonCode != tc.reason {
				t.Fatalf("decision=%s/%s; want %s/%s", got.Decision, got.ReasonCode, tc.want, tc.reason)
			}
		})
	}
}

func TestCommittedMemoryActionsCanQueueWhetherReplyOrSilence(t *testing.T) {
	for _, tc := range []struct {
		name, action, addressee, memory string
		silenced                        bool
		want                            domain.Decision
		queued                          bool
	}{
		{"remember request", "new_to_bot", "bot", "remember", false, domain.DecisionReply, true},
		{"correction under reply silence", "new_to_bot", "bot", "correct", true, domain.DecisionSilent, true},
		{"remember request spoken to another person", "to_other", "other", "remember", false, domain.DecisionSilent, false},
		{"personal recall is a read", "new_to_bot", "bot", "recall", false, domain.DecisionReply, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			task := groupTask(900)
			task.Message.Text = "我现在用周五这个安排。"
			h.silences.active[task.Message.SenderID] = tc.silenced
			var queueCalls int
			h.decider.queueLearning = func(_ context.Context, request memorycontracts.LearningRequest) error {
				queueCalls++
				if len(h.recorder.decisions) != 1 || request.JobID != task.JobID || request.UserID != task.Message.SenderID ||
					request.ClaimToken != task.ClaimToken || request.ConversationID != task.ConversationID {
					t.Fatalf("queue did not receive the committed source: %+v", request)
				}
				return nil
			}
			h.decider.semantic = participationTestClassifier(func(_ domain.Input) domain.Classification {
				cls := participationAnswer(domain.GroupRelationDirected, domain.ControlNone)
				p := cls.GroupParticipation
				p.Action, p.Addressee, p.MemoryAction = tc.action, tc.addressee, tc.memory
				if p.Addressee == "other" {
					p.Relation, p.Participation = domain.GroupRelationOther, domain.ParticipationSilent
				}
				return cls
			})
			cfg := h.decider.runtimeFor(t.Context())
			cfg.Enabled = true
			if err := h.decider.ProcessTask(WithRuntimeConfig(t.Context(), cfg), task); err != nil {
				t.Fatal(err)
			}
			if len(h.recorder.decisions) != 1 || h.recorder.decisions[0].Decision != tc.want ||
				(queueCalls == 1) != tc.queued || queueCalls > 1 {
				t.Fatalf("decision=%+v queue calls=%d", h.recorder.decisions, queueCalls)
			}
		})
	}
}

func (*recordingRecorder) WithReplyPlanDisclosure(_ context.Context, _ domain.Task, use func() error) error {
	return use()
}
