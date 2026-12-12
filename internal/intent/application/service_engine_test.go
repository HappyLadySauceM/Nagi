// Scene-engine decision tests driven by a scripted classifier, covering the
// design document's single-agent acceptance cases.
// 由脚本化分类器驱动的场景引擎决策测试，覆盖设计文档的单 Agent 验收用例。
package application

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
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

type fakeRequests struct {
	quiet     domain.Classification
	waitReads int
	mu        sync.Mutex
	open      map[string]domain.RequestRecord
	created   []domain.RequestRecord
	merged    []string
	threads   map[int64]string
	messages  map[string][]domain.Message
	finished  map[string]string
}

func newFakeRequests() *fakeRequests {
	return &fakeRequests{open: map[string]domain.RequestRecord{}, finished: map[string]string{}, threads: map[int64]string{}, messages: map[string][]domain.Message{}}
}

func (f *fakeRequests) OpenRequest(_ context.Context, botID int64, kind string, scopeID int64, threadKey string, senderID int64) (domain.RequestRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, found := f.findOpen(botID, kind, scopeID, threadKey, senderID)
	return r, found, nil
}

func (f *fakeRequests) findOpen(botID int64, kind string, scopeID int64, threadKey string, senderID int64) (domain.RequestRecord, bool) {
	for _, record := range f.open {
		if record.BotID == botID && record.Kind == kind && record.ScopeID == scopeID && record.ThreadKey == threadKey && record.OriginSenderID == senderID && record.Open() {
			return record, true
		}
	}
	return domain.RequestRecord{}, false
}

func (f *fakeRequests) OriginRequest(_ context.Context, jobID int64) (domain.RequestRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, record := range f.open {
		if record.OriginJobID == jobID {
			return record, true, nil
		}
	}
	return domain.RequestRecord{}, false, nil
}

func (f *fakeRequests) LookupThreadKey(_ context.Context, task domain.Task) (string, error) {
	return f.threadKey(task.Message), nil
}

func (f *fakeRequests) threadKey(msg domain.Message) string {
	if key := f.threads[msg.RowID]; key != "" {
		return key
	}
	return "sender:" + strconv.FormatInt(msg.SenderID, 10)
}

func (f *fakeRequests) WaitMessages(_ context.Context, record domain.RequestRecord, afterRow int64, asOf time.Time, limit int) ([]domain.Message, error) {
	f.waitReads++
	var delta []domain.Message
	for _, msg := range f.messages[record.ConversationID] {
		if !msg.CreatedAt.After(asOf) && msg.RowID > afterRow && f.threadKey(msg) == record.ThreadKey {
			delta = append(delta, msg)
		}
	}
	return delta[max(0, len(delta)-limit):], nil
}

func (f *fakeRequests) QuietObservation(_ context.Context, _ domain.RequestRecord, _ time.Time) (domain.Classification, error) {
	return f.quiet, nil
}

func (f *fakeRequests) CreateRequest(_ context.Context, record domain.RequestRecord, waitExpiresAt time.Time, _ ...string) (domain.RequestRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if existing, found := f.findOpen(record.BotID, record.Kind, record.ScopeID, record.ThreadKey, record.OriginSenderID); found {
		return existing, true, nil
	}
	record.ID = "req-" + strconv.Itoa(len(f.created)+1)
	record.State = domain.RequestStateOpen
	record.WaitExpiresAt = waitExpiresAt
	record.CreatedAt = time.Now()
	f.open[record.ID] = record
	f.created = append(f.created, record)
	return record, true, nil
}

func (f *fakeRequests) MergeMessage(_ context.Context, requestID string, messageID int64, waitExpiresAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	record, ok := f.open[requestID]
	if !ok || !record.Open() {
		return errors.New("request closed")
	}
	record.MergedMessageIDs = append(record.MergedMessageIDs, messageID)
	record.LastMessageID = messageID
	record.WaitExpiresAt = waitExpiresAt
	f.open[requestID] = record
	f.merged = append(f.merged, requestID)
	return nil
}

func (f *fakeRequests) RescheduleRequest(_ context.Context, requestID string, reevaluations int, waitExpiresAt time.Time, cursor int64, reason domain.WaitReason) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	record, ok := f.open[requestID]
	if !ok || !record.Open() {
		return errors.New("request closed")
	}
	record.ReasonCode = string(reason)
	record.EvidenceCursor = cursor
	record.Reevaluations = reevaluations
	record.WaitExpiresAt = waitExpiresAt
	f.open[requestID] = record

	return nil
}

func (f *fakeRequests) FinishRequest(_ context.Context, requestID, state, reasonCode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	record, ok := f.open[requestID]
	if !ok {
		return errors.New("request missing")
	}
	record.State = state
	record.ReasonCode = reasonCode
	f.open[requestID] = record
	f.finished[requestID] = state + ":" + reasonCode
	return nil
}

func (f *fakeRequests) CancelStaleForScope(context.Context, int64, string, int64) (bool, error) {
	return false, nil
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
	requests  *fakeRequests
	mu        sync.Mutex
	decisions []domain.FinalDecision
}

func (r *recordingRecorder) Record(ctx context.Context, _ int64, decision domain.FinalDecision, _ ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f := decision.WaitFinish; f != nil {
		if err := r.requests.FinishRequest(ctx, f.RequestID, f.State, f.Reason); err != nil {
			return err
		}
	}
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
	requests   *fakeRequests
	silences   *fakeSilences
	recorder   *recordingRecorder
	activity   *fakeActivity
}

func newEngineHarness(t *testing.T) *engineHarness {
	t.Helper()
	h := &engineHarness{
		classifier: &fakeClassifier{},
		requests:   newFakeRequests(),
		silences:   &fakeSilences{active: map[int64]bool{}},
		recorder:   &recordingRecorder{},
		activity:   &fakeActivity{},
	}
	h.recorder.requests = h.requests
	decider, err := NewDecider(Options{
		Logger: testLogger(), Scopes: &fakeAuthorizer{allowHistoryRead: true}, Recorder: h.recorder,
		Semantic: h.classifier, Requests: h.requests, Silences: h.silences, Activity: h.activity,
		Engine: domain.EngineConfig{
			Mode: domain.ModeBalanced, Thresholds: domain.ThresholdsForMode(domain.ModeBalanced),
			Wait: domain.DefaultWaitTiming(), AllowProactive: true,
		},
		HistoryLimit: 10, Provider: "jev", Model: "fixture",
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
	allowReply       bool
}

func (f *fakeAuthorizer) Resolve(_ context.Context, _ int64, scopeType scopedomain.ScopeType, _ int64) (scopedomain.Policy, error) {
	return scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeIntentBased, AllowHistoryRead: f.allowHistoryRead, StoreMessages: true,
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

// T01: an explicit question replies through the scene gate.
// T01：明确提问经场景闸门后回复。
func TestEngineExplicitQuestionReplies(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(1)
	task.Segments = atSegment(100)
	h.classifier.answer = []domain.Classification{sceneAnswer("A01", func(c *domain.Classification) { c.Target = domain.TargetSelfAgent })}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || last.ReasonCode != domain.ReasonSceneDirected || last.SceneID != "A01" {
		t.Fatalf("decision = %+v", last)
	}
}

func TestEngineAtTargetConflict(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mentions   []int64
		text       string
		scene      string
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
		{name: "incomplete", mentions: []int64{100}, incomplete: true, want: domain.DecisionDefer, reason: domain.ReasonWaitMerge},
		{name: "stop", mentions: []int64{100}, control: domain.ControlStopTask, want: domain.DecisionSilent, reason: domain.ReasonNoOwnedRequest},
		{name: "QQ plain text", text: "@TestGroupCard \n看看这个视频 https://example.test/video", want: domain.DecisionSilent, reason: domain.ReasonTargetOther},
		{name: "longer name", text: "@TestGroupCard2 看看这个视频", want: domain.DecisionSilent, reason: domain.ReasonTargetOther},
		{name: "shortened name", text: "@TestGroup 看看这个视频", want: domain.DecisionSilent, reason: domain.ReasonTargetOther},
		{name: "no request", text: "@TestGroupCard", want: domain.DecisionSilent, reason: domain.ReasonTargetOther},
		{name: "thanks", text: "@TestGroupCard 谢谢", scene: "H01", want: domain.DecisionSilent, reason: domain.ReasonTargetOther},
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
			scene := tc.scene
			if scene == "" {
				scene = "D01"
			}
			h.classifier.answer = []domain.Classification{sceneAnswer(scene, func(c *domain.Classification) {
				c.Target = domain.TargetHuman
				if tc.incomplete {
					c.MessageState = domain.MessageStateIncomplete
				}
				if tc.control != "" {
					c.Control = tc.control
				}
			})}
			err := h.decider.ProcessTask(context.Background(), task)
			if tc.incomplete {
				if !isWait(err) {
					t.Fatalf("expected merge wait, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("process: %v", err)
			}
			last := h.recorder.decisions[len(h.recorder.decisions)-1]
			if last.Decision != tc.want || last.ReasonCode != tc.reason || last.SceneID != scene {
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
	h.classifier.answer = []domain.Classification{sceneAnswer("H01", func(c *domain.Classification) { c.Target = domain.TargetSelfAgent })}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || last.ScoreBreakdown.Total != 20 {
		t.Fatalf("decision = %+v", last)
	}
}

// T04: a message directed at another human stays silent.
// T04：指向其他人类成员的消息保持沉默。
func TestEngineDirectedAtHumanStaysSilent(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.answer = []domain.Classification{sceneAnswer("D01", func(c *domain.Classification) { c.Target = domain.TargetHuman })}
	if err := h.decider.ProcessTask(context.Background(), groupTask(4)); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent {
		t.Fatalf("decision = %+v", last)
	}
}

// T09: a group-open question waits and creates a request.
// T09：群体开放问题进入等待并创建请求。
func TestEngineOpenQuestionWaits(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	err := h.decider.ProcessTask(context.Background(), groupTask(9))
	var wait *conversationdomain.WaitRescheduleError
	if !errors.As(err, &wait) {
		t.Fatalf("expected wait reschedule, got %v", err)
	}
	if wait.Until.IsZero() || len(h.requests.created) != 1 {
		t.Fatalf("wait=%v created=%d", wait.Until, len(h.requests.created))
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionDefer || last.RequestID == "" {
		t.Fatalf("decision = %+v", last)
	}
}

func TestEngineWaitWithoutNewEvidence(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(10)
	h.requests.messages[task.ConversationID] = []domain.Message{task.Message}
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	if err := h.decider.ProcessTask(context.Background(), task); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || last.ReasonCode != "wait_no_new_evidence" || h.classifier.calls != 1 || h.requests.open[h.requests.created[0].ID].Open() {
		t.Fatalf("decision = %+v calls = %d finished = %v", last, h.classifier.calls, h.requests.finished)
	}
}

type staleQuietJournal struct {
	*recordingRecorder
	decisionRunJournal
}

func (*staleQuietJournal) StartDecisionRun(context.Context, domain.Task) (string, bool, error) {
	return "quiet-run", true, nil
}
func (*staleQuietJournal) AppendDecisionStep(context.Context, domain.Task, string, int, string, intentcontracts.LiveDecisionFacts) error {
	return nil
}
func (r *staleQuietJournal) RecordDecisionRun(ctx context.Context, job int64, d domain.FinalDecision, claim string) error {
	d.Decision, d.ReasonCode = domain.DecisionSilent, "wait_observation_stale"
	return r.Record(ctx, job, d, claim)
}
func (r *staleQuietJournal) CommittedDecision(ctx context.Context, job int64, run string) (domain.Decision, string, error) {
	d := r.decisions[len(r.decisions)-1]
	return d.Decision, d.ReasonCode, nil
}

type quietDecisionAudit struct {
	audit.AIRecorder
	output []byte
}

func (r *quietDecisionAudit) RecordEvent(_ context.Context, e auditdomain.AIEvent) (auditdomain.AIEvent, error) {
	e.ID = e.Stage
	return e, nil
}
func (r *quietDecisionAudit) FinishEvent(_ context.Context, id, status, code string, b []byte) error {
	if id == "intent.decision" {
		r.output = b
	}
	return nil
}

func TestQuietObservationReusesOnlyCompleteRequiredAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, resolution, need string
		allow                  bool
		want                   domain.Decision
	}{
		{"unanswered", "unresolved", "required", true, domain.DecisionReply},
		{"stale-at-commit", "unresolved", "required", true, domain.DecisionSilent},
		{"answered", "resolved", "required", true, domain.DecisionSilent},
		{"optional", "unresolved", "optional", true, domain.DecisionSilent},
		{"revoked", "unresolved", "required", false, domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			task := groupTask(10)
			task.Message.Text = "一个开放问题"
			runtime := h.decider.runtimeFor(context.Background())
			runtime.SemanticV3 = true
			runtime.Enabled = true
			runtime.Engine.Thresholds.Reply = 80
			h.decider.dynamic = func() RuntimeConfig { return runtime }
			h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: tc.allow}
			cls := sceneAnswer("C01", func(c *domain.Classification) { c.Target = domain.TargetGroup })
			cls.SemanticV3 = &domain.SemanticV3Result{Status: "complete", Prediction: domain.SemanticV3Prediction{SchemaVersion: domain.SemanticV3Schema, PrimaryScene: "C01", Target: domain.TargetGroup, Control: domain.ControlNone, FocusRelation: domain.FocusRelationNone, SpeechAct: "question", MessageState: domain.MessageStateComplete, ResponseNeed: tc.need, Resolution: tc.resolution, IncrementalValue: "useful", Confidence: &cls.Confidence, EvidenceMessageIDs: []string{"m1"}}}
			cls.SemanticV3Window = &domain.SemanticV3WindowEvidence{SchemaVersion: domain.SemanticV3Schema, Outcome: "answered", TriggerID: "m3", Candidates: []domain.SemanticV3CandidateAlias{{ID: "f1", SourceID: "m1", ReplyID: "m2"}}}
			h.classifier.answer = []domain.Classification{cls}
			h.requests.quiet = cls
			err := h.decider.ProcessTask(context.Background(), task)
			if tc.resolution == "resolved" {
				if err != nil || len(h.requests.created) != 0 || h.recorder.decisions[0].Decision != domain.DecisionSilent {
					t.Fatalf("resolved request should end immediately: %v", err)
				}
				return
			}
			if !isWait(err) {
				t.Fatalf("initial decision = %v", err)
			}
			open := h.requests.created[0]
			open.WaitStartedAt = time.Now().Add(-15 * time.Second)
			open.WaitExpiresAt = time.Now().Add(-time.Second)
			h.requests.open[open.ID] = open
			a := &quietDecisionAudit{}
			ctx := context.Background()
			executor := &focusReplyCapture{}
			if tc.name == "stale-at-commit" {
				h.decider.recorder = &staleQuietJournal{recordingRecorder: h.recorder}
				runtime.AIEnabled = true
				h.decider.executor = executor
				ctx = audit.WithRun(ctx, a, "worker-audit")
			}
			if err := h.decider.ProcessTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			last := h.recorder.decisions[len(h.recorder.decisions)-1]
			if h.recorder.decisions[0].Snapshot.Classification.SemanticV3Window == nil || (last.Snapshot != nil && last.Snapshot.Classification.SemanticV3Window != nil) || h.requests.quiet.SemanticV3Window == nil {
				t.Fatal("quiet observation must omit the reused window without changing the original")
			}
			if tc.name == "stale-at-commit" {
				var output struct {
					Decision struct{ Decision, ReasonCode string }
				}
				if err := json.Unmarshal(a.output, &output); err != nil {
					t.Fatal(err)
				}
				if output.Decision.Decision != string(last.Decision) || output.Decision.ReasonCode != last.ReasonCode || len(executor.turns) != 0 {
					t.Fatalf("stored=%s/%s audit=%+v executor calls=%d", last.Decision, last.ReasonCode, output.Decision, len(executor.turns))
				}
			}
			if last.Decision != tc.want || h.classifier.calls != 1 || (tc.want == domain.DecisionReply && (last.RequestID != open.ID || last.ReasonCode != "wait_unanswered" || last.Snapshot.Classification.ExternalRequests != 0)) {
				t.Fatalf("last=%+v calls=%d", last, h.classifier.calls)
			}
		})
	}
}

func TestEngineWaitHistoryRevoked(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(10)
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	if err := h.decider.ProcessTask(context.Background(), task); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	msg := groupTask(11).Message
	msg.Text = "撤权后的群消息"
	h.requests.messages[task.ConversationID] = []domain.Message{msg}
	h.decider.scopes = &fakeAuthorizer{allowHistoryRead: false}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if h.requests.waitReads != 0 || h.classifier.calls != 1 || last.Decision != domain.DecisionSilent || last.ReasonCode != "wait_no_new_evidence" {
		t.Fatalf("wait reads=%d classifier calls=%d decision=%+v", h.requests.waitReads, h.classifier.calls, last)
	}
}

func TestEngineWaitResolvedByOthers(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(10)
	h.requests.threads[10], h.requests.threads[11] = "topic:first", "topic:first"
	h.classifier.answer = []domain.Classification{sceneAnswer("C01"), sceneAnswer("A01", func(c *domain.Classification) { c.AlreadyResolved = .8; c.Target = domain.TargetSelfAgent })}
	if err := h.decider.ProcessTask(context.Background(), task); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	reply := groupTask(11).Message
	reply.SenderID, reply.Text = 42, "已经解决了[CQ:image,file=private-image-id,url=https://example.test/private-image]"
	reply.Segments = []ob.Segment{
		{Type: ob.SegText, Data: map[string]string{"text": "已经解决了"}},
		{Type: ob.SegImage, Data: map[string]string{"file": "private-image-id", "url": "https://example.test/private-image"}},
	}
	h.requests.messages[task.ConversationID] = []domain.Message{task.Message, reply}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || last.ReasonCode != "resolved_by_others" || h.classifier.calls != 2 || h.requests.open[h.requests.created[0].ID].Open() {
		t.Fatalf("decision = %+v calls = %d finished = %v", last, h.classifier.calls, h.requests.finished)
	}
	request := h.classifier.inputs[1].Request
	if request == nil || len(request.Delta) != 1 || request.Delta[0].RowID != reply.RowID || request.Delta[0].Text != "已经解决了[图片]" || len(request.Delta[0].Segments) != 0 {
		t.Fatalf("classifier request = %+v", request)
	}
}

// T11 budget: repeated WAIT re-evaluations cancel after the cap.
// T11 预算：反复 WAIT 在到达上限后取消。
func TestEngineWaitBudgetExhausts(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.answer = []domain.Classification{
		sceneAnswer("C01"), sceneAnswer("C01"), sceneAnswer("C01"), sceneAnswer("C01"), sceneAnswer("C01"),
	}
	if err := h.decider.ProcessTask(context.Background(), groupTask(11)); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	task := groupTask(11)
	for i := 0; i < 3; i++ {
		msg := groupTask(int64(12 + i)).Message
		msg.Text = "还在讨论"
		h.requests.messages[task.ConversationID] = append(h.requests.messages[task.ConversationID], msg)
		if err := h.decider.ProcessTask(context.Background(), groupTask(11)); !isWait(err) {
			t.Fatalf("reeval %d = %v", i, err)
		}
		request := h.classifier.inputs[i+1].Request
		if request == nil || len(request.Accumulated) != i || len(request.Delta) != 1 || request.Delta[0].RowID != msg.RowID || h.requests.open[h.requests.created[0].ID].EvidenceCursor != msg.RowID {
			t.Fatalf("reeval %d request = %+v records = %+v", i, request, h.requests.open)
		}
		history := replyHistory(h.classifier.inputs[i+1], domain.FinalDecision{Decision: domain.DecisionReply})
		if len(history) < i+1 {
			t.Fatalf("missing merged evidence: %+v", history)
		}
		for j, m := range history[len(history)-i-1:] {
			if m.RowID != int64(12+j) {
				t.Fatalf("out of order reply history: %+v", history)
			}
		}
	}
	// The fourth re-evaluation attempt exceeds the cap and cancels instead.
	// 第四次重评估尝试超出上限，改为取消。
	h.requests.messages[task.ConversationID] = append(h.requests.messages[task.ConversationID], groupTask(15).Message)
	if err := h.decider.ProcessTask(context.Background(), groupTask(11)); err != nil {
		t.Fatalf("final re-evaluation should cancel, got %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.RequestReasonTimeout {
		t.Fatalf("final decision = %+v", last)
	}
}

// T06: a message that arrives while a wait is open merges into the request.
// T06：等待未决时到达的消息并入请求。
func TestEngineMergesIntoOpenRequest(t *testing.T) {
	h := newEngineHarness(t)
	h.requests.threads[6], h.requests.threads[7] = "topic:first", "topic:first"
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	if err := h.decider.ProcessTask(context.Background(), groupTask(6)); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	merged := groupTask(7)
	merged.Message.Text = "补充材料在这里"
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("C01"))
	if err := h.decider.ProcessTask(context.Background(), merged); err != nil {
		t.Fatalf("merge pass: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.RequestReasonMerged || len(h.requests.merged) != 1 {
		t.Fatalf("merge decision = %+v merged=%v", last, h.requests.merged)
	}
	h.requests.messages[merged.ConversationID] = []domain.Message{merged.Message}
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("A01", func(c *domain.Classification) { c.Target = domain.TargetSelfAgent }))
	if err := h.decider.ProcessTask(context.Background(), groupTask(6)); err != nil {
		t.Fatal(err)
	}
	last = h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply || h.requests.finished[h.requests.created[0].ID] != domain.RequestStateDone+":"+domain.RequestReasonReply {
		t.Fatalf("origin decision = %+v finished = %v", last, h.requests.finished)
	}
}

func TestForeignRecipientDoesNotJoinPendingRequest(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cls      domain.Classification
		segments []ob.Segment
		reason   string
	}{
		{"A04 to human", sceneAnswer("A04", func(c *domain.Classification) { c.Target = domain.TargetHuman }), nil, domain.ReasonTargetOther},
		{"model unavailable with unknown quote and self mention", domain.Classification{}, []ob.Segment{ob.At(100), ob.Reply(-931)}, domain.ReasonFocusOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			h.requests.threads[6], h.requests.threads[7] = "topic:first", "topic:first"
			h.classifier.answer = []domain.Classification{sceneAnswer("C01"), tc.cls}
			if err := h.decider.ProcessTask(context.Background(), groupTask(6)); !isWait(err) {
				t.Fatalf("origin wait: %v", err)
			}
			other := groupTask(7)
			other.Segments = tc.segments
			if err := h.decider.ProcessTask(context.Background(), other); err != nil {
				t.Fatal(err)
			}
			last := h.recorder.decisions[len(h.recorder.decisions)-1]
			if last.Decision != domain.DecisionSilent || last.ReasonCode != tc.reason || len(h.requests.merged) != 0 || len(h.requests.finished) != 0 {
				t.Fatalf("decision=%s/%s merged=%v ended=%v", last.Decision, last.ReasonCode, h.requests.merged, h.requests.finished)
			}
		})
	}
}

func TestEngineWaitsOnIndependentThreads(t *testing.T) {
	h := newEngineHarness(t)
	h.requests.threads[41], h.requests.threads[42] = "topic:first", "topic:second"
	h.classifier.answer = []domain.Classification{sceneAnswer("C01"), sceneAnswer("C01")}
	for _, row := range []int64{41, 42} {
		if err := h.decider.ProcessTask(context.Background(), groupTask(row)); !isWait(err) {
			t.Fatalf("row %d = %v", row, err)
		}
	}
	if len(h.requests.created) != 2 || len(h.requests.merged) != 0 || h.classifier.inputs[1].Request != nil {
		t.Fatalf("created=%+v merged=%v", h.requests.created, h.requests.merged)
	}
	for _, r := range h.requests.created {
		if !h.requests.open[r.ID].Open() || r.ThreadKey != h.requests.threads[r.OriginJobID] {
			t.Fatalf("record = %+v", r)
		}
	}
	first, second := groupTask(41), groupTask(42)
	h.requests.messages[first.ConversationID] = []domain.Message{first.Message, second.Message}
	if err := h.decider.ProcessTask(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != "wait_no_new_evidence" || h.classifier.calls != 2 || !h.requests.open[h.requests.created[1].ID].Open() {
		t.Fatalf("first origin = %+v requests=%+v calls=%d", last, h.requests.open, h.classifier.calls)
	}
}

func TestEngineWaitsOnSameThreadPerSender(t *testing.T) {
	h := newEngineHarness(t)
	ctx := context.Background()
	first, second, stop := groupTask(61), groupTask(62), groupTask(63)
	stop.Segments = atSegment(stop.BotID)
	second.Message.SenderID = 42
	for _, task := range []domain.Task{first, second, stop} {
		h.requests.threads[task.Message.RowID] = "topic:shared"
	}
	h.classifier.answer = []domain.Classification{sceneAnswer("C01"), sceneAnswer("C01"), sceneAnswer("C01", func(c *domain.Classification) { c.Control = domain.ControlStopTask })}
	for _, task := range []domain.Task{first, second} {
		if err := h.decider.ProcessTask(ctx, task); !isWait(err) {
			t.Fatalf("sender %d wait = %v", task.Message.SenderID, err)
		}
	}
	if len(h.requests.created) != 2 || h.classifier.inputs[1].Request != nil {
		t.Fatalf("requests = %+v", h.requests.created)
	}
	a, b := h.requests.created[0], h.requests.created[1]
	if !h.requests.open[a.ID].Open() || !h.requests.open[b.ID].Open() || a.OriginSenderID != first.Message.SenderID || b.OriginSenderID != second.Message.SenderID {
		t.Fatalf("open requests = %+v", h.requests.open)
	}
	if err := h.decider.ProcessTask(ctx, stop); err != nil {
		t.Fatal(err)
	}
	if h.requests.finished[a.ID] != domain.RequestStateCancelled+":"+domain.RequestReasonStopped || !h.requests.open[b.ID].Open() {
		t.Fatalf("after stop = %+v", h.requests.open)
	}
}

// T12: an incomplete explicit question parks for a merge window.
// T12：未完整的明确提问进入合并窗口等待。
func TestEngineIncompleteExplicitWaits(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(12)
	task.Segments = atSegment(100)
	h.classifier.answer = []domain.Classification{sceneAnswer("A01", func(c *domain.Classification) {
		c.Target = domain.TargetSelfAgent
		c.MessageState = domain.MessageStateIncomplete
	})}
	err := h.decider.ProcessTask(context.Background(), task)
	if !isWait(err) {
		t.Fatalf("expected merge wait, got %v", err)
	}
}

type participationMaterialFunc func(domain.Input) domain.Classification

func (f participationMaterialFunc) Decide(_ context.Context, in domain.Input) (domain.Classification, error) {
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
		h.decider.semantic = participationMaterialFunc(func(_ domain.Input) domain.Classification {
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
	ack, question := groupTask(57), groupTask(58)
	ack.Message.Text, ack.Message.CreatedAt = "哈哈，我也是这么想的", time.Now().Add(-time.Second)
	question.Message.Text, question.Message.CreatedAt = "那你想不想吃呀？", time.Now()
	h.classifier.answer = []domain.Classification{
		{Available: true, GroupParticipation: &domain.GroupParticipationResult{
			Status: "complete", Relation: domain.GroupRelationNoResponse, ResponseNeed: "none",
			MessageState: domain.MessageStateComplete,
		}},
		{Available: true, GroupParticipationHistory: []domain.Message{ack.Message},
			GroupParticipation: &domain.GroupParticipationResult{
				Status: "complete", Relation: domain.GroupRelationDirected, TaskScope: "new_request", ResponseNeed: "needed",
				MessageState: domain.MessageStateComplete, ReplyPath: domain.ReplyPathHistory,
				HistoricalReplyID: 1056, EvidenceMessageIDs: []int64{ack.Message.MessageID},
			}},
	}
	if err := h.decider.ProcessTask(ctx, ack); err != nil {
		t.Fatal(err)
	}
	if len(h.recorder.decisions) != 1 || h.recorder.decisions[0].Decision != domain.DecisionSilent ||
		h.recorder.decisions[0].ReasonCode != domain.ReasonNoResponseNeeded || len(capture.tasks) != 0 || len(h.requests.created) != 0 {
		t.Fatal("the acknowledgment should stay silent without scheduling a reply or a fragment wait")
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

func TestEngineReevaluationRetainsOriginalGroupRequest(t *testing.T) {
	for _, tc := range []struct {
		name, reply, wireMaterial, resolution string
		sender                                int64
		want                                  domain.Decision
	}{
		{"material delivered", "完整日志：go.mod file not found", "delivered", "unresolved", 0, domain.DecisionReply},
		{"other subject", "周末打算去哪儿？", "unrelated", "unresolved", 0, domain.DecisionDefer},
		{"already answered", "进项目根目录再执行，那里有 go.mod。", "awaiting", "resolved", 42, domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			ctx := context.Background()
			cfg := h.decider.runtimeFor(ctx)
			cfg.GroupParticipation, cfg.Enabled = true, true
			ctx = WithRuntimeConfig(ctx, cfg)
			task := groupTask(12)
			task.Message.CreatedAt = time.Now().Add(-time.Second)
			task.Message.Text = "小助手，下一条贴完整报错，请帮我看看。"
			h.decider.semantic = participationMaterialFunc(func(in domain.Input) domain.Classification {
				window, err := BuildRelationShadowInput(in, nil)
				if err != nil {
					t.Fatal(err)
				}
				if in.Request == nil {
					raw, _ := json.Marshal(GroupParticipationWire{Relation: domain.GroupRelationDirected, ResponseNeed: "needed", RecipientEvidence: "self_address", CandidateID: "none",
						AmbiguityPreference: "none", MessageState: domain.MessageStateIncomplete, Resolution: "unresolved",
						IncrementalValue: "none", Control: "none", Refs: []string{window.TriggerID}})
					return ParseGroupParticipation(window, raw)
				}
				if window.WaitingRelation != domain.GroupRelationDirected || !GroupParticipationRequest(window, false).WaitingForMaterial || len(window.Messages) != 2 {
					t.Fatalf("incorrect re-evaluation projection: %+v", window)
				}
				raw, _ := json.Marshal(map[string]any{"material": tc.wireMaterial, "resolution": tc.resolution, "refs": []string{window.TriggerID, window.Messages[1].ID}})
				return ParseGroupParticipation(window, raw)
			})
			if err := h.decider.ProcessTask(ctx, task); !isWait(err) {
				t.Fatalf("initial request must wait: %v", err)
			}
			if len(h.requests.created) != 1 || h.requests.created[0].Scores["participation_wait_recipient"] != 1 {
				t.Fatalf("original recipient was not saved: %+v", h.requests.created)
			}
			followup := groupTask(13).Message
			if tc.sender != 0 {
				followup.SenderID = tc.sender
			}
			followup.Text = tc.reply
			followup.CreatedAt = time.Now()
			thread := h.requests.created[0].ThreadKey
			h.requests.threads[followup.RowID] = thread
			h.requests.messages[task.ConversationID] = []domain.Message{followup}
			err := h.decider.ProcessTask(ctx, task)
			if (tc.want == domain.DecisionDefer && !isWait(err)) || (tc.want != domain.DecisionDefer && err != nil) {
				t.Fatalf("re-evaluation: %v", err)
			}
			last := h.recorder.decisions[len(h.recorder.decisions)-1]
			if last.Decision != tc.want {
				t.Fatalf("got %s (%s), want %s", last.Decision, last.ReasonCode, tc.want)
			}
		})
	}
}

// Control intents: mute, unmute and stop cancel pending output.
// 控制意图：静默、解除与停止取消待发送输出。
func TestEngineControlIntents(t *testing.T) {
	h := newEngineHarness(t)
	h.requests.threads[20], h.requests.threads[21] = "topic:first", "topic:first"
	// An open wait from another message first.
	// 先建立另一个消息的未决等待。
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	if err := h.decider.ProcessTask(context.Background(), groupTask(20)); !isWait(err) {
		t.Fatalf("setup wait = %v", err)
	}
	stop := groupTask(21)
	stop.Segments = atSegment(100)
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("C01", func(c *domain.Classification) { c.Control = domain.ControlStopTask }))
	if err := h.decider.ProcessTask(context.Background(), stop); err != nil {
		t.Fatalf("stop pass: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ControlTask != domain.TaskActionCancelRequest || last.Decision != domain.DecisionSilent {
		t.Fatalf("stop decision = %+v", last)
	}
	if h.requests.finished[h.requests.created[0].ID] != domain.RequestStateCancelled+":"+domain.RequestReasonStopped {
		t.Fatalf("finished = %v", h.requests.finished)
	}
	if err := h.decider.ProcessTask(context.Background(), groupTask(20)); err != nil {
		t.Fatal(err)
	}
	last = h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || h.classifier.calls != 2 || len(h.requests.created) != 1 {
		t.Fatalf("cancelled origin = %+v calls=%d", last, h.classifier.calls)
	}

	mute := groupTask(22)
	mute.Segments = atSegment(100)
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("C04", func(c *domain.Classification) { c.Control = domain.ControlMuteRequest }))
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
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("A01", func(c *domain.Classification) { c.Target = domain.TargetSelfAgent }))
	if err := h.decider.ProcessTask(context.Background(), silenced); err != nil {
		t.Fatalf("silenced pass: %v", err)
	}
	last = h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.ReasonSilenced {
		t.Fatalf("silenced decision = %+v", last)
	}

	unmute := groupTask(24)
	unmute.Segments = atSegment(100)
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("C04", func(c *domain.Classification) { c.Control = domain.ControlUnmuteRequest }))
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
	private.Kind = "private"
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
	h.classifier.answer = []domain.Classification{sceneAnswer("G03", func(c *domain.Classification) { c.Target = domain.TargetSelfAgent })}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("process: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionReply {
		t.Fatalf("decision = %+v", last)
	}
}

func isWait(err error) bool {
	var wait *conversationdomain.WaitRescheduleError
	return errors.As(err, &wait)
}

func atSegment(botID int64) []ob.Segment {
	return []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": strconv.FormatInt(botID, 10)}}}
}

func TestControlCannotCancelAnotherSenderOrAddress(t *testing.T) {
	for _, tc := range []struct {
		name            string
		sender, mention int64
		wantReason      string
	}{
		{"other owner", 8, 100, domain.ReasonNoOwnedRequest},
		{"addressed to peer", 9, 8, domain.ReasonControlNotAddressed},
		{"unknown recipient", 9, 0, domain.ReasonControlNotAddressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			h.classifier.answer = []domain.Classification{sceneAnswer("C01"), sceneAnswer("C04", func(c *domain.Classification) { c.Target = domain.TargetSelfAgent; c.Control = domain.ControlStopTask })}
			if err := h.decider.ProcessTask(context.Background(), groupTask(401)); !isWait(err) {
				t.Fatalf("initial wait: %v", err)
			}
			task := groupTask(402)
			task.Message.SenderID = tc.sender
			if tc.mention != 0 {
				task.Segments = atSegment(tc.mention)
			}
			if err := h.decider.ProcessTask(context.Background(), task); err != nil {
				t.Fatal(err)
			}
			got := h.recorder.decisions[1]
			if got.ReasonCode != tc.wantReason || got.ControlTask != "" || len(h.requests.finished) != 0 || len(h.requests.merged) != 0 {
				t.Fatalf("reason=%s action=%s finished=%v merged=%v", got.ReasonCode, got.ControlTask, h.requests.finished, h.requests.merged)
			}
		})
	}
}

func TestWaitClassificationSnapshotMatchesInvocation(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	if err := h.decider.ProcessTask(context.Background(), groupTask(410)); !isWait(err) {
		t.Fatalf("wait: %v", err)
	}
	got := h.recorder.decisions[0]
	snap := got.Snapshot
	if h.classifier.calls != 1 || snap == nil || !snap.Input.IntentAsked || snap.Classification.ExternalRequests != 1 || snap.Classification.PrimaryScene != "C01" {
		t.Fatalf("classifier calls=%d snapshot=%+v", h.classifier.calls, snap)
	}
	for _, step := range got.Steps {
		if step.Phase == domain.StepClassify {
			if step.Status != domain.NodeStatusExecuted || step.Detail["ExternalRequests"] != 1 {
				t.Fatalf("step=%+v", step)
			}
			return
		}
	}
	t.Fatal("missing classify step")
}

func TestClassifierSkipReasons(t *testing.T) {
	h := newEngineHarness(t)
	ctx := context.Background()
	in := domain.Input{Task: groupTask(420), Policy: scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeMentionOnly}}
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
			h.decider.focus = focusReaderFunc(func(context.Context, domain.Task) (*domain.FocusTurn, error) {
				return &domain.FocusTurn{SentAt: task.Message.CreatedAt.Add(-time.Second)}, nil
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
				target, relation := tc.answer.ModelEvidence.Target, tc.answer.ModelEvidence.FocusRelation
				if tc.name == "untrusted codes" {
					target, relation = "", ""
				}
				for key, want := range map[string]string{"model_status": tc.status, "background_failure": tc.background, "skip_reason": tc.skip, "failure_code": tc.failure, "target": string(target), "focus_relation": string(relation)} {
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

func TestV3WindowSurvivesLateDisclosureDenial(t *testing.T) {
	h := newEngineHarness(t)
	classifier := &lateDenialClassifier{fakeClassifier: h.classifier}
	h.decider.semantic = classifier
	window := &domain.SemanticV3WindowEvidence{SchemaVersion: domain.SemanticV3Schema, Outcome: "answered", TriggerID: "m1", Candidates: []domain.SemanticV3CandidateAlias{}}
	classifier.answer = []domain.Classification{sceneAnswer("E01", func(c *domain.Classification) {
		c.BackgroundEvidence = &domain.BackgroundEvidence{}
		c.SemanticV3 = &domain.SemanticV3Result{Status: "partial"}
		c.SemanticV3Window = window
	})}
	cfg := h.decider.runtimeFor(context.Background())
	cfg.SemanticV3 = true
	if err := h.decider.ProcessTask(WithRuntimeConfig(context.Background(), cfg), groupTask(7)); err != nil {
		t.Fatal(err)
	}
	if !classifier.checked || len(h.recorder.decisions) != 1 || h.recorder.decisions[0].Snapshot == nil {
		t.Fatal("expected a decision snapshot after the disclosure fence refused the answer")
	}
	got := h.recorder.decisions[0].Snapshot.Classification
	if got.SemanticV3Window != window || got.Available || got.SemanticV3 != nil || got.BackgroundEvidence != nil || got.FailureCode != "background_destination_changed" {
		t.Fatalf("classification after denial = %+v", got)
	}
}

func TestV3QuestionProvenanceReachesDecision(t *testing.T) {
	h := newEngineHarness(t)
	wire := &domain.SystemOneWire{QuestionHash: strings.Repeat("a", 64), CallNamePresent: true}
	h.classifier.answer = []domain.Classification{sceneAnswer("E01", func(c *domain.Classification) {
		c.SemanticV3 = &domain.SemanticV3Result{Status: "partial", SystemOneWire: wire}
	})}
	a := &quietDecisionAudit{}
	ctx := audit.WithRun(context.Background(), a, "worker-audit")
	cfg := h.decider.runtimeFor(ctx)
	cfg.SemanticV3 = true
	if err := h.decider.ProcessTask(WithRuntimeConfig(ctx, cfg), groupTask(7)); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Decision struct{ SystemOneWire *domain.SystemOneWire }
	}
	if err := json.Unmarshal(a.output, &out); err != nil {
		t.Fatal(err)
	}
	snapshot := h.recorder.decisions[0].Snapshot
	if out.Decision.SystemOneWire == nil || *out.Decision.SystemOneWire != *wire || snapshot.Classification.SemanticV3.SystemOneWire == nil || *snapshot.Classification.SemanticV3.SystemOneWire != *wire {
		t.Fatal("lost effective SystemOne question provenance")
	}
}

func TestGroupParticipationObservesOpenQuestion(t *testing.T) {
	for _, tc := range []struct {
		name, resolution string
		revoke, late     bool
		wantReplies      int
	}{
		{name: "quiet reuses decision", wantReplies: 1},
		{name: "resolved", resolution: "resolved"},
		{name: "partial only adds missing information", resolution: "partial", wantReplies: 1},
		{name: "unrelated chatter", resolution: "unresolved", wantReplies: 1},
		{name: "reply grant withdrawn", revoke: true},
		{name: "expired window", late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			cfg := h.decider.runtimeFor(t.Context())
			cfg.Enabled, cfg.AIEnabled, cfg.GroupParticipation = true, true, true
			ctx := WithRuntimeConfig(t.Context(), cfg)
			h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: true}
			capture := &focusReplyCapture{}
			h.decider.executor = capture
			task := groupTask(80)
			task.Message.CreatedAt, task.Message.Text = time.Now().Add(-time.Second), "大家知道怎么安装和运行吗？"
			h.requests.threads[task.Message.RowID] = "topic:80"
			origin := domain.Classification{Available: true, ExternalRequests: 1, GroupParticipation: &domain.GroupParticipationResult{
				Status: "complete", Relation: domain.GroupRelationOpen, Resolution: "unresolved", MessageState: domain.MessageStateComplete,
				IncrementalValue: "useful", ReplyPath: domain.ReplyPathOrdinary, EvidenceMessageIDs: []int64{task.Message.MessageID},
			}}
			calls := 0
			h.decider.semantic = participationMaterialFunc(func(in domain.Input) domain.Classification {
				calls++
				if calls == 1 {
					return origin
				}
				window, err := BuildRelationShadowInput(in, nil)
				if err != nil || !window.ObservingHumanAnswer || len(window.Messages) != 2 {
					t.Fatalf("observation evidence = %+v, err=%v", window, err)
				}
				refs := []string{window.TriggerID}
				if tc.resolution != "unresolved" {
					refs = append(refs, window.Messages[1].ID)
				}
				raw, err := json.Marshal(GroupParticipationWire{Relation: domain.GroupRelationOpen, ResponseNeed: "needed", RecipientEvidence: "group_request", CandidateID: "none", MessageState: "complete",
					AmbiguityPreference: "none", Resolution: tc.resolution, IncrementalValue: "useful", Control: "none", Refs: refs})
				if err != nil {
					t.Fatal(err)
				}
				return ParseGroupParticipation(window, raw)
			})
			var wait *conversationdomain.WaitRescheduleError
			before := time.Now()
			if err := h.decider.ProcessTask(ctx, task); !errors.As(err, &wait) || wait.Until.Before(before.Add(8*time.Second)) ||
				wait.Until.After(time.Now().Add(8*time.Second)) || len(capture.turns) != 0 {
				t.Fatalf("first decision = %v, sends=%d", err, len(capture.turns))
			}
			open := h.requests.created[0]
			if open.ReasonCode != string(domain.WaitObserveHumanAnswer) || open.EvidenceCursor != task.Message.RowID ||
				h.recorder.decisions[0].ReasonCode != domain.ReasonWaitHumanAnswer {
				t.Fatalf("observation not persisted: %+v", open)
			}
			if err := h.decider.ProcessTask(ctx, task); !isWait(err) || calls != 1 {
				t.Fatalf("early claim = %v, semantic calls=%d", err, calls)
			}
			now := time.Now()
			open.WaitStartedAt, open.WaitExpiresAt = now.Add(-9*time.Second), now.Add(-time.Second)
			if tc.late {
				open.WaitStartedAt = now.Add(-21 * time.Second)
			}
			h.requests.open[open.ID] = open
			h.requests.quiet = origin
			latest := groupTask(81).Message
			if tc.resolution != "" {
				latest.SenderID, latest.CreatedAt, latest.Text = 42, now.Add(-100*time.Millisecond), "先用 go install 安装。"
				h.requests.threads[latest.RowID] = open.ThreadKey
				h.requests.messages[task.ConversationID] = []domain.Message{latest}
			}
			if tc.revoke {
				h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: false}
			}
			for range 2 {
				if err := h.decider.ProcessTask(ctx, task); err != nil {
					t.Fatal(err)
				}
			}
			wantCalls := 1
			if tc.resolution != "" {
				wantCalls++
			}
			if calls != wantCalls || len(capture.turns) != tc.wantReplies || h.requests.open[open.ID].Open() {
				t.Fatalf("semantic calls=%d, sends=%d, state=%s", calls, len(capture.turns), h.requests.open[open.ID].State)
			}
			if tc.wantReplies != 0 {
				partial := tc.resolution == "partial"
				if !capture.tasks[0].ObservedGroupQuestion || capture.tasks[0].SupplementGroupAnswer != partial ||
					partial && (len(capture.turns[0]) != 1 || capture.turns[0][0].MessageID != latest.MessageID) {
					t.Fatalf("partial=%v, task=%+v, history=%+v", partial, capture.tasks[0], capture.turns[0])
				}
			}
		})
	}
}

func TestOpenFragmentStartsObservationAfterMaterialArrives(t *testing.T) {
	h := newEngineHarness(t)
	cfg := h.decider.runtimeFor(t.Context())
	cfg.Enabled, cfg.AIEnabled, cfg.GroupParticipation = true, true, true
	ctx := WithRuntimeConfig(t.Context(), cfg)
	h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: true}
	capture := &focusReplyCapture{}
	h.decider.executor = capture
	origin := groupTask(90)
	origin.Message.CreatedAt = time.Now().Add(-time.Second)
	h.requests.threads[origin.Message.RowID] = "topic:90"
	material := groupTask(91).Message
	material.CreatedAt, material.Text = time.Now(), "这是前面要问的具体问题。"
	h.requests.threads[material.RowID] = "topic:90"
	first := domain.Classification{Available: true, MessageState: domain.MessageStateIncomplete, GroupParticipation: &domain.GroupParticipationResult{
		Status: "complete", Relation: domain.GroupRelationOpen, MessageState: domain.MessageStateIncomplete, Resolution: "unresolved",
	}}
	second := domain.Classification{Available: true, MessageState: domain.MessageStateComplete, GroupParticipation: &domain.GroupParticipationResult{
		Status: "complete", Relation: domain.GroupRelationOpen, MessageState: domain.MessageStateComplete, Resolution: "unresolved",
		IncrementalValue: "useful", EvidenceMessageIDs: []int64{origin.Message.MessageID, material.MessageID},
	}}
	h.classifier.answer = []domain.Classification{first, second}
	if err := h.decider.ProcessTask(ctx, origin); !isWait(err) || len(h.requests.created) != 1 {
		t.Fatalf("fragment wait: %v", err)
	}
	record := h.requests.created[0]
	record.WaitStartedAt = time.Now().Add(-3 * time.Second)
	record.MergedMessageIDs = append(record.MergedMessageIDs, material.RowID)
	h.requests.open[record.ID] = record
	h.requests.messages[origin.ConversationID] = []domain.Message{material}
	if err := h.decider.ProcessTask(ctx, origin); !isWait(err) {
		t.Fatalf("completed open question should observe: %v", err)
	}
	record = h.requests.open[record.ID]
	if record.ReasonCode != string(domain.WaitObserveHumanAnswer) || record.EvidenceCursor != material.RowID || len(capture.turns) != 0 {
		t.Fatalf("new observation = %+v, sends=%d", record, len(capture.turns))
	}
	record.WaitExpiresAt = time.Now().Add(-time.Millisecond)
	h.requests.open[record.ID] = record
	h.requests.quiet = second
	if err := h.decider.ProcessTask(ctx, origin); err != nil {
		t.Fatal(err)
	}
	if h.classifier.calls != 2 || len(capture.turns) != 1 || len(capture.turns[0]) != 1 || capture.turns[0][0].MessageID != material.MessageID {
		t.Fatalf("calls=%d, reply history=%+v", h.classifier.calls, capture.turns)
	}
}
