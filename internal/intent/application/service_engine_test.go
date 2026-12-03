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

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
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
	calls  int
}

func (f *fakeClassifier) Decide(context.Context, domain.Input) (domain.Classification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	mu          sync.Mutex
	open        map[string]domain.RequestRecord
	created     []domain.RequestRecord
	merged      []string
	reschedules map[string]int
	finished    map[string]string
}

func newFakeRequests() *fakeRequests {
	return &fakeRequests{open: map[string]domain.RequestRecord{}, finished: map[string]string{}, reschedules: map[string]int{}}
}

func (f *fakeRequests) OpenRequest(_ context.Context, botID int64, kind string, scopeID int64) (domain.RequestRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, record := range f.open {
		if record.BotID == botID && record.Kind == kind && record.ScopeID == scopeID && record.Open() {
			return record, true, nil
		}
	}
	return domain.RequestRecord{}, false, nil
}

func (f *fakeRequests) CreateRequest(_ context.Context, record domain.RequestRecord, waitExpiresAt time.Time) (domain.RequestRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	record.ID = "req-" + strconvItoa(len(f.created)+1)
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

func (f *fakeRequests) RescheduleRequest(_ context.Context, requestID string, reevaluations int, waitExpiresAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	record, ok := f.open[requestID]
	if !ok || !record.Open() {
		return errors.New("request closed")
	}
	record.Reevaluations = reevaluations
	record.WaitExpiresAt = waitExpiresAt
	f.open[requestID] = record
	f.reschedules[requestID] = reevaluations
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

func strconvItoa(v int) string { return string(rune('0' + v)) }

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
	decider, err := NewDecider(Options{
		Logger: testLogger(), Scopes: &fakeAuthorizer{}, Recorder: h.recorder,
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

type fakeAuthorizer struct{}

func (f *fakeAuthorizer) Resolve(_ context.Context, _ int64, scopeType scopedomain.ScopeType, _ int64) (scopedomain.Policy, error) {
	return scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeIntentBased, AllowHistoryRead: true,
		Source: "test", Version: 1, ScopeType: scopeType}, nil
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
		{name: "other human", mentions: []int64{200}, want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "ambiguous", mentions: []int64{100, 200}, want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "incomplete", mentions: []int64{100}, incomplete: true, want: domain.DecisionDefer, reason: domain.ReasonWaitMerge},
		{name: "stop", mentions: []int64{100}, control: domain.ControlStopTask, want: domain.DecisionSilent, reason: domain.ReasonNoOwnedRequest},
		{name: "QQ plain text", text: "@TestGroupCard \n看看这个视频 https://example.test/video", want: domain.DecisionReply, reason: domain.ReasonExplicitMention},
		{name: "longer name", text: "@TestGroupCard2 看看这个视频", want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "shortened name", text: "@TestGroup 看看这个视频", want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "no request", text: "@TestGroupCard", want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "thanks", text: "@TestGroupCard 谢谢", scene: "H01", want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "text stop", text: "@TestGroupCard 停一下", control: domain.ControlStopTask, want: domain.DecisionSilent, reason: domain.ReasonNoOwnedRequest},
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

// T10/T11: a re-evaluation resolves the wait when humans answered, and cancels
// it when the budget is exhausted.
// T10/T11：重评估在有人回答时解决等待，预算耗尽时取消等待。
func TestEngineWaitReevaluationLifecycle(t *testing.T) {
	h := newEngineHarness(t)
	h.classifier.answer = []domain.Classification{
		sceneAnswer("C01"),
		sceneAnswer("C01", func(c *domain.Classification) { c.AlreadyResolved = 0.95 }),
	}
	if err := h.decider.ProcessTask(context.Background(), groupTask(10)); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	// Re-evaluation pass: same origin job, the request is open.
	// 重评估：同一来源任务，请求未决。
	if err := h.decider.ProcessTask(context.Background(), groupTask(10)); err != nil {
		t.Fatalf("re-evaluation: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.Decision != domain.DecisionSilent || last.ReasonCode != domain.ReasonLowScore {
		// The resolved penalty drops the open question into the observe band.
		// 已解决惩罚把开放问题压入观察档。
		t.Fatalf("resolved decision = %+v", last)
	}
	for _, state := range h.requests.finished {
		if state != domain.RequestStateCancelled+":"+domain.RequestReasonObserved {
			t.Fatalf("finished = %v", h.requests.finished)
		}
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
	for i := 0; i < 3; i++ {
		if err := h.decider.ProcessTask(context.Background(), groupTask(11)); !isWait(err) {
			t.Fatalf("reeval %d = %v", i, err)
		}
	}
	// The fourth re-evaluation attempt exceeds the cap and cancels instead.
	// 第四次重评估尝试超出上限，改为取消。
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
	h.classifier.answer = []domain.Classification{sceneAnswer("C01")}
	if err := h.decider.ProcessTask(context.Background(), groupTask(6)); !isWait(err) {
		t.Fatalf("first pass = %v", err)
	}
	merged := groupTask(7)
	h.classifier.answer = append(h.classifier.answer, sceneAnswer("C01"))
	if err := h.decider.ProcessTask(context.Background(), merged); err != nil {
		t.Fatalf("merge pass: %v", err)
	}
	last := h.recorder.decisions[len(h.recorder.decisions)-1]
	if last.ReasonCode != domain.RequestReasonMerged || len(h.requests.merged) != 1 {
		t.Fatalf("merge decision = %+v merged=%v", last, h.requests.merged)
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

// Control intents: mute, unmute and stop cancel pending output.
// 控制意图：静默、解除与停止取消待发送输出。
func TestEngineControlIntents(t *testing.T) {
	h := newEngineHarness(t)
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
	if len(h.requests.finished) != 1 {
		t.Fatalf("finished = %v", h.requests.finished)
	}
	for _, state := range h.requests.finished {
		if !strings.Contains(state, domain.RequestReasonStopped) {
			t.Fatalf("finished = %v", h.requests.finished)
		}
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
