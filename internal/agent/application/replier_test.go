// Tests for the LLM replier: scope re-check, sanitization, send and record.
// LLM 回复器测试：作用域复核、净化、发送与记录。
package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	agentdomain "github.com/HappyLadySauceM/Nagi/internal/agent/domain"
	einoinfra "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	directorycontracts "github.com/HappyLadySauceM/Nagi/internal/directory/contracts"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obcontracts "github.com/HappyLadySauceM/Nagi/internal/onebot/contracts"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	pluginscontracts "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	einotools "github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/eino"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

func replierLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeRuntime returns canned text and records the request.
// fakeRuntime 返回预置文本并记录请求。
type fakeRuntime struct {
	onRun        func(agentcontracts.Request)
	req          agentcontracts.Request
	text         string
	err          error
	calls        int
	toolsExposed int
	toolRuns     []agentcontracts.ToolRun
	// suppress marks the run as having touched credentials.
	// suppress 标记本次运行接触过凭证。
	suppress bool
}

func (f *fakeRuntime) Run(ctx context.Context, req agentcontracts.Request) (agentcontracts.Result, error) {
	f.calls++
	f.req = req
	if f.suppress {
		observability.SuppressCredentials(ctx)
	}
	if f.onRun != nil {
		f.onRun(req)
	}
	if f.err != nil {
		return agentcontracts.Result{}, f.err
	}
	return agentcontracts.Result{
		Text: f.text, Model: "test-model", OutputUsage: 5,
		ToolsExposed: f.toolsExposed, ToolRuns: f.toolRuns,
	}, nil
}

// fakeSender records outgoing sends and reports a canned message id.
// fakeSender 记录出站发送并回报预置消息 ID。
type fakeSender struct {
	group         []obdomain.GroupID
	private       []obdomain.UserID
	groupSegments [][]obdomain.Segment
	texts         []string
	botIDs        []int64
	err           error
	msgID         int64
}

func (f *fakeSender) SendGroupMessageReceipt(_ context.Context, to obdomain.GroupID, segments ...obdomain.Segment) (int64, error) {
	f.group = append(f.group, to)
	f.groupSegments = append(f.groupSegments, obdomain.CloneSegments(segments))
	f.texts = append(f.texts, obdomain.PlainText(segments))
	if f.err != nil {
		return 0, f.err
	}
	return f.msgID, nil
}

func (f *fakeSender) SendPrivateMessageReceipt(_ context.Context, to obdomain.UserID, segments ...obdomain.Segment) (int64, error) {
	f.private = append(f.private, to)
	f.texts = append(f.texts, obdomain.PlainText(segments))
	if f.err != nil {
		return 0, f.err
	}
	return f.msgID, nil
}

// ReceiptSender records which account the reply was routed through.
// ReceiptSender 记录回复实际使用的账号。
func (f *fakeSender) ReceiptSender(botID int64) (ReceiptSender, bool) {
	f.botIDs = append(f.botIDs, botID)
	return f, true
}

// fakeRecorder records outgoing records.
// fakeRecorder 记录出站回写。
type fakeRecorder struct {
	texts         []string
	conversations []string
	statuses      []string
	messageIDs    []int64
	outboundIDs   []string
}

// fakeRunAudit captures the mandatory local timeline used by one worker run.
// fakeRunAudit 捕获单个工作器运行所需的本地时间线。
type fakeRunAudit struct {
	events    []auditdomain.AIEvent
	finished  []auditdomain.AIEvent
	failStage string
}

func (*fakeRunAudit) StartRun(context.Context, auditdomain.AIRun) (auditdomain.AIRun, error) {
	return auditdomain.AIRun{}, nil
}

func (*fakeRunAudit) FinishRun(context.Context, string, string, string) error { return nil }

func (f *fakeRunAudit) RecordEvent(_ context.Context, event auditdomain.AIEvent) (auditdomain.AIEvent, error) {
	if event.Stage == f.failStage {
		return auditdomain.AIEvent{}, errors.New("audit unavailable")
	}
	event.ID = fmt.Sprintf("audit-%d", len(f.events)+1)
	f.events = append(f.events, event)
	return event, nil
}

func (f *fakeRunAudit) FinishEvent(_ context.Context, id, status, code string, output []byte) error {
	f.finished = append(f.finished, auditdomain.AIEvent{ID: id, Status: status, ErrorCode: code, Output: output})
	return nil
}

func (*fakeRunAudit) RecordArtifact(context.Context, auditdomain.AIArtifact) (auditdomain.AIArtifact, error) {
	return auditdomain.AIArtifact{}, nil
}

func (f *fakeRecorder) RecordOutgoing(_ context.Context, conversationID string, _ int64, text string, platformMessageID int64, sentStatus string, outboundID string, claim ...string) error {
	f.texts = append(f.texts, text)
	f.conversations = append(f.conversations, conversationID)
	f.statuses = append(f.statuses, sentStatus)
	f.messageIDs = append(f.messageIDs, platformMessageID)
	f.outboundIDs = append(f.outboundIDs, outboundID)
	return nil
}

// fakeLedger stands in for the outbound coordinator and records each step.
// fakeLedger 替代出站协调器并记录每一步。
type fakeLedger struct {
	denied       []string
	refusals     []string
	reserved     []outboundapp.Request
	sending      []string
	settled      []outboundapp.Outcome
	delivered    bool
	deliveredErr error
	// deliveredTargets declares per-target deliveries when non-nil.
	// deliveredTargets 非空时按目标声明投递结果。
	deliveredTargets map[string]bool
	reserveErr       error
	markErr          error
	settleErr        error
}

func (f *fakeLedger) Reserve(_ context.Context, req outboundapp.Request) (outbounddomain.Record, error) {
	f.reserved = append(f.reserved, req)
	if f.reserveErr != nil {
		return outbounddomain.Record{}, f.reserveErr
	}
	sequence := len(f.reserved)
	return outbounddomain.Record{
		ID: fmt.Sprintf("out-%d", sequence), JobID: req.JobID, ConversationID: req.ConversationID,
		Sequence: sequence, Text: req.Text, Status: outbounddomain.StatusPrepared,
	}, nil
}

func (f *fakeLedger) MarkSending(_ context.Context, id string, claim ...string) error {
	if f.markErr != nil {
		return f.markErr
	}
	f.sending = append(f.sending, id)
	return nil
}

func (f *fakeLedger) Settle(_ context.Context, _ string, outcome outboundapp.Outcome, claim ...string) error {
	if f.settleErr != nil {
		return f.settleErr
	}
	f.settled = append(f.settled, outcome)
	return nil
}

func (f *fakeLedger) RecordRefusal(_ context.Context, _ int64, reason string, _ ...string) error {
	f.refusals = append(f.refusals, reason)
	return nil
}

func (f *fakeLedger) HasDelivered(_ context.Context, _ int64) (bool, error) {
	return f.delivered, f.deliveredErr
}

func (f *fakeLedger) HasDeliveredTo(_ context.Context, _ int64, kind string, targetID int64) (bool, error) {
	if f.deliveredErr != nil {
		return false, f.deliveredErr
	}
	if f.deliveredTargets == nil {
		return f.delivered, nil
	}
	return f.deliveredTargets[fmt.Sprintf("%s:%d", kind, targetID)], nil
}

// replierScopes reuses the map-based authorizer pattern.
// replierScopes 复用基于映射的授权器模式。
type replierScopes struct{ policies map[string]scopedomain.Policy }

func (f *replierScopes) Resolve(_ context.Context, botID int64, t scopedomain.ScopeType, id int64) (scopedomain.Policy, error) {
	return f.policies[scopeKey(botID, string(t), id)], nil
}

func scopeKey(botID int64, typ string, id int64) string {
	return replierKey(botID) + ":" + typ + ":" + replierKey(id)
}

func replierKey(v int64) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(b)
}

func newReplier(t *testing.T, fake *fakeRuntime, sender *fakeSender, rec *fakeRecorder, policies map[string]scopedomain.Policy) *Replier {
	t.Helper()
	return newReplierWithLedger(t, fake, sender, rec, policies, &fakeLedger{})
}

func newReplierWithLedger(t *testing.T, fake *fakeRuntime, sender *fakeSender, rec *fakeRecorder,
	policies map[string]scopedomain.Policy, ledger *fakeLedger,
) *Replier {
	t.Helper()
	if sender.err == nil && sender.msgID == 0 {
		sender.msgID = 1
	}
	r, err := NewReplier(Options{
		Runtime: fake, Scopes: &replierScopes{policies: policies},
		Senders: sender, Recorder: rec, Outbound: ledger,
		Sending: outbounddomain.Limits{MaxMessages: 3, MaxCharsPerMessage: 500, MaxTotalChars: 1500},
		BotName: "小雪", Logger: replierLogger(),
	})
	if err != nil {
		t.Fatalf("new replier: %v", err)
	}
	return r
}

func groupTaskForAgent() intentdomain.Task {
	return intentdomain.Task{
		JobID: 11, BotID: 100, Kind: "group", TargetID: 700, ConversationID: "conv-1",
		Message: intentdomain.Message{MessageID: 5001, SenderID: 200, Text: "那你觉得呢？"},
	}
}

func enabledGroupPolicy() map[string]scopedomain.Policy {
	return map[string]scopedomain.Policy{
		scopeKey(100, "group", 700): {ScopeType: scopedomain.ScopeGroup, ScopeID: 700,
			StoreMessages: true, Enabled: true, AllowHistoryRead: true, ReplyMode: scopedomain.ModeIntentBased,
			ToolPermissions: map[string]bool{"qq.group.read": false}},
	}
}
func memoryReadGroupPolicy() map[string]scopedomain.Policy {
	policies := enabledGroupPolicy()
	p := policies[scopeKey(100, "group", 700)]
	p.AllowMemoryRead = true
	policies[scopeKey(100, "group", 700)] = p
	return policies
}

func privateTaskForAgent() intentdomain.Task {
	task := groupTaskForAgent()
	task.Kind = "private"
	return task
}

func enabledPrivatePolicy() map[string]scopedomain.Policy {
	policy := enabledGroupPolicy()[scopeKey(100, "group", 700)]
	policy.ScopeType = scopedomain.ScopePrivate
	return map[string]scopedomain.Policy{scopeKey(100, "private", 700): policy}
}

func TestGroupFinalDeliversWhenNoToolSend(t *testing.T) {
	// The tool contract prefers explicit qq_send_msg calls, but a group run
	// that produced a reply without any send must still deliver the final
	// text once instead of silently dropping the user's answer.
	// 工具契约优先显式 qq_send_msg，但产生了回复却从未发送的群聊运行
	// 必须把最终文本投递一次，而不是静默丢弃用户的答复。
	runtime := &fakeRuntime{text: "只作终态", toolRuns: nil}
	sender := &fakeSender{}
	recorder := &fakeRecorder{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, runtime, sender, recorder, enabledGroupPolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if runtime.calls != 1 {
		t.Fatalf("runtime calls=%d, want 1", runtime.calls)
	}
	if len(ledger.reserved) != 1 || len(sender.texts) != 1 || sender.texts[0] != "只作终态" {
		t.Fatalf("group final delivery = %v %v", ledger.reserved, sender.texts)
	}
	if len(recorder.statuses) != 1 || recorder.statuses[0] != "sent" {
		t.Fatalf("records = %+v", recorder.statuses)
	}
}

// TestReplierWritesDeliveryAuditBeforeTransport proves a missing local audit
// start record cannot reach OneBot and the settled ledger outcome is retained.
// TestReplierWritesDeliveryAuditBeforeTransport 验证发送前已写入本地审计开始记录，且记录落定后的台账结果。
func TestReplierWritesDeliveryAuditBeforeTransport(t *testing.T) {
	fake := &fakeRuntime{text: "可以。"}
	sender := &fakeSender{}
	rec := &fakeRecorder{}
	r := newReplier(t, fake, sender, rec, enabledPrivatePolicy())
	audit := &fakeRunAudit{}
	ctx := auditcontracts.WithRun(context.Background(), audit, "run-1")
	if err := r.ExecuteReply(ctx, privateTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(sender.private) != 1 || len(audit.events) != 3 {
		t.Fatalf("sends=%v events=%+v", sender.private, audit.events)
	}
	if audit.events[0].Stage != "agent.context" || audit.events[1].Stage != "agent.generation" ||
		audit.events[2].Stage != "outbound.deliver" || audit.events[2].Sequence != 3 {
		t.Fatalf("events = %+v", audit.events)
	}
	if len(audit.finished) != 3 || audit.finished[2].Status != "succeeded" {
		t.Fatalf("finished = %+v", audit.finished)
	}
	var output map[string]any
	if err := json.Unmarshal(audit.finished[2].Output, &output); err != nil {
		t.Fatalf("decode delivery output: %v", err)
	}
	if output["status"] != string(outbounddomain.StatusSent) || output["platform_message_id"] != float64(1) {
		t.Fatalf("delivery output = %+v", output)
	}
}

func TestReplierStopsBeforeTransportWhenDeliveryAuditStartFails(t *testing.T) {
	fake := &fakeRuntime{text: "可以。"}
	sender := &fakeSender{}
	rec := &fakeRecorder{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, fake, sender, rec, enabledPrivatePolicy(), ledger)
	audit := &fakeRunAudit{failStage: "outbound.deliver"}
	ctx := auditcontracts.WithRun(context.Background(), audit, "run-1")
	if err := r.ExecuteReply(ctx, privateTaskForAgent(), nil); err == nil {
		t.Fatal("delivery audit start failure must stop the transport")
	}
	if len(sender.private) != 0 || len(ledger.sending) != 0 {
		t.Fatalf("transport reached after audit failure: sends=%v sending=%v", sender.private, ledger.sending)
	}
}

// TestReplierDropsWhenScopeDisabled verifies the pre-send scope re-check.
// TestReplierDropsWhenScopeDisabled 验证发送前的作用域复核。
func TestReplierDropsWhenScopeDisabled(t *testing.T) {
	fake := &fakeRuntime{text: "hello"}
	sender := &fakeSender{}
	rec := &fakeRecorder{}
	r := newReplier(t, fake, sender, rec, map[string]scopedomain.Policy{
		scopeKey(100, "group", 700): {ScopeType: scopedomain.ScopeGroup, ScopeID: 700, Enabled: false},
	})
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if fake.calls != 0 || len(sender.group) != 0 || len(rec.statuses) != 0 {
		t.Fatal("disabled scope must not generate, send or record")
	}
}

// TestReplierRecordsFailedSend verifies failed sends are recorded, not retried.
// TestReplierRecordsFailedSend 验证发送失败会被记录而非盲目重试。
func TestReplierRecordsFailedSend(t *testing.T) {
	fake := &fakeRuntime{text: "回复内容"}
	sender := &fakeSender{err: definiteSendError{}}
	rec := &fakeRecorder{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, fake, sender, rec, enabledPrivatePolicy(), ledger)

	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(rec.statuses) != 1 || rec.statuses[0] != "failed" {
		t.Fatalf("records = %+v", rec)
	}
	if rec.messageIDs[0] != 0 {
		t.Fatalf("failed send must not record a message id: %d", rec.messageIDs[0])
	}
	// The ledger must carry the same outcome; dropping it would leave the
	// record stuck in sending and block every later retry.
	// 台账必须记录同样的结果；丢失会让记录停留在 sending 并阻塞后续重试。
	if len(ledger.settled) != 1 || ledger.settled[0].Status != outbounddomain.StatusFailed ||
		ledger.settled[0].ErrorCode != "send_failed" {
		t.Fatalf("settled = %+v", ledger.settled)
	}
}

// TestReplierRecordsUnknownOnTimeout verifies that timed-out sends are persisted
// as unknown because the delivery outcome cannot be confirmed.
// TestReplierRecordsUnknownOnTimeout 验证超时发送按 unknown 持久化，
// 因为投递结果无法确认。
func TestReplierRecordsUnknownOnTimeout(t *testing.T) {
	fake := &fakeRuntime{text: "回复内容"}
	sender := &fakeSender{err: fmt.Errorf("onebot: wait action send_group_msg response: %w", obcontracts.ErrActionTimeout)}
	rec := &fakeRecorder{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, fake, sender, rec, enabledPrivatePolicy(), ledger)

	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(rec.statuses) != 1 || rec.statuses[0] != "unknown" {
		t.Fatalf("records = %+v", rec)
	}
	if len(ledger.settled) != 1 || ledger.settled[0].Status != outbounddomain.StatusUnknown ||
		ledger.settled[0].ErrorCode != "timeout" {
		t.Fatalf("settled = %+v", ledger.settled)
	}
}

// TestReplierDeniesOverBudget verifies that a budget rejection ends the job
// without sending or recording the reply.
// TestReplierDeniesOverBudget 验证预算拒绝会直接结束任务，不发送也不回写回复。
func TestReplierDeniesOverBudget(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	sender := &fakeSender{}
	rec := &fakeRecorder{}
	ledger := &fakeLedger{reserveErr: &outbounddomain.BudgetError{
		Dimension: outbounddomain.DimensionMessageChars, Limit: 2, Requested: 4,
	}}
	r := newReplierWithLedger(t, &fakeRuntime{text: "回复内容"}, sender, rec, enabledPrivatePolicy(), ledger)

	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatalf("budget denial must not fail the job: %v", err)
	}
	if len(sender.texts) != 0 || len(ledger.sending) != 0 || len(rec.statuses) != 0 {
		t.Fatalf("denied reply must not be sent (texts=%v sending=%v records=%+v)",
			sender.texts, ledger.sending, rec)
	}
	denied := false
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.outbound.reserve" {
			continue
		}
		for _, kv := range span.Attributes() {
			if string(kv.Key) == "nagi.outbound_denied" && kv.Value.AsBool() {
				denied = true
			}
		}
	}
	if !denied {
		t.Fatal("reserve span must report nagi.outbound_denied=true")
	}
}

// TestReplierSkipsAlreadyDelivered verifies that a retried job never sends the
// final text again once the ledger holds a delivered record.
// TestReplierSkipsAlreadyDelivered 验证台账已有投递记录时，重试的任务不会
// 再次发送最终文本。
func TestReplierSkipsAlreadyDelivered(t *testing.T) {
	sender := &fakeSender{}
	rec := &fakeRecorder{}
	ledger := &fakeLedger{delivered: true}
	r := newReplierWithLedger(t, &fakeRuntime{text: "回复内容"}, sender, rec, enabledGroupPolicy(), ledger)

	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(ledger.reserved) != 0 || len(sender.texts) != 0 || len(rec.statuses) != 0 {
		t.Fatalf("delivered job must not send again (reserved=%v texts=%v records=%+v)",
			ledger.reserved, sender.texts, rec)
	}
}

// TestReplierFailsClosedWhenLedgerUnavailable verifies that an unreadable
// ledger blocks sending instead of risking a duplicate.
// TestReplierFailsClosedWhenLedgerUnavailable 验证台账不可读时阻止发送，
// 避免重复投递。
func TestReplierFailsClosedWhenLedgerUnavailable(t *testing.T) {
	sender := &fakeSender{}
	ledger := &fakeLedger{deliveredErr: errors.New("db down")}
	r := newReplierWithLedger(t, &fakeRuntime{text: "回复内容"}, sender, &fakeRecorder{}, enabledPrivatePolicy(), ledger)

	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err == nil {
		t.Fatal("an unreadable ledger must fail the run instead of sending")
	}
	if len(sender.texts) != 0 {
		t.Fatalf("nothing may be sent without the ledger: %v", sender.texts)
	}
}

// TestReplierAttributesSentStatusOnSpan verifies that delivery outcome reaches
// the send span before it ends, including the unknown timeout case.
// TestReplierAttributesSentStatusOnSpan 验证投递结果在发送 span 结束前写入，
// 覆盖结果未知的超时场景。
func TestReplierAttributesSentStatusOnSpan(t *testing.T) {
	cases := []struct {
		name    string
		sendErr error
		want    string
	}{
		{name: "sent", want: "sent"},
		{name: "failed", sendErr: definiteSendError{}, want: "failed"},
		{name: "unknown", sendErr: fmt.Errorf("onebot: wait: %w", obcontracts.ErrActionTimeout), want: "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() {
				otel.SetTracerProvider(previous)
				_ = provider.Shutdown(context.Background())
			})

			fake := &fakeRuntime{text: "回复内容"}
			sender := &fakeSender{err: tc.sendErr, msgID: 4242}
			r := newReplier(t, fake, sender, &fakeRecorder{}, enabledPrivatePolicy())
			if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
				t.Fatalf("execute: %v", err)
			}

			status := ""
			for _, span := range recorder.Ended() {
				if span.Name() != "nagi.onebot.send" {
					continue
				}
				for _, kv := range span.Attributes() {
					if string(kv.Key) == "nagi.sent_status" {
						status = kv.Value.Emit()
					}
				}
			}
			if status != tc.want {
				t.Fatalf("nagi.sent_status = %q, want %q", status, tc.want)
			}
		})
	}
}

// TestReplierRecordsPlatformMessageID verifies the receipt id flows into the
// outbound record for later reply-to-bot matching.
// TestReplierRecordsPlatformMessageID 验证回执 ID 进入出站记录，供后续引用判定匹配。
func TestReplierRecordsPlatformMessageID(t *testing.T) {
	fake := &fakeRuntime{text: "回复内容"}
	sender := &fakeSender{msgID: 778899}
	rec := &fakeRecorder{}
	r := newReplier(t, fake, sender, rec, enabledPrivatePolicy())

	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(rec.messageIDs) != 1 || rec.messageIDs[0] != 778899 || rec.statuses[0] != "sent" {
		t.Fatalf("records = %+v", rec)
	}
}

// TestReplierDetectsTimeoutSentinelCrossWrapping guards that wrapped timeout
// chains are still classified as unknown.
// TestReplierDetectsTimeoutSentinelCrossWrapping 保证多层包装的超时错误链
// 仍被归类为 unknown。
func TestReplierDetectsTimeoutSentinelCrossWrapping(t *testing.T) {
	wrapped := fmt.Errorf("agent: send: %w", fmt.Errorf("onebot: wait: %w", errors.Join(obcontracts.ErrActionTimeout)))
	if !errors.Is(wrapped, obcontracts.ErrActionTimeout) {
		t.Fatal("wrapped sentinel must stay detectable")
	}
}

// TestReplierIncludesCurrentMessageOnce verifies that the persisted copy of the
// current message in history is not appended a second time.
// TestReplierIncludesCurrentMessageOnce 验证历史中已落库的当前消息不会被再次追加。
func TestReplierIncludesCurrentMessageOnce(t *testing.T) {
	fake := &fakeRuntime{text: "回复内容"}
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	history := []intentdomain.Message{
		{MessageID: 4001, SenderID: 200, Text: "早先的提问"},
		{MessageID: 4002, SenderID: 100, IsBot: true, Text: "早先的回答"},
		{MessageID: 5001, SenderID: 200, Text: "那你觉得呢？"},
	}

	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), history); err != nil {
		t.Fatalf("execute: %v", err)
	}
	occurrences := 0
	for _, message := range fake.req.Messages {
		if strings.Contains(message.Content, "那你觉得呢？") {
			occurrences++
		}
	}
	if occurrences != 1 {
		t.Fatalf("current message appears %d times, want 1: %+v", occurrences, fake.req.Messages)
	}
	if len(fake.req.Messages) != 4 {
		t.Fatalf("messages = %d, want system + 2 history + current", len(fake.req.Messages))
	}
	if !strings.Contains(fake.req.Messages[1].Content, "早先的提问") {
		t.Fatalf("older history must survive dedup: %+v", fake.req.Messages[1])
	}
	last := fake.req.Messages[len(fake.req.Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "那你觉得呢？") {
		t.Fatalf("current message must stay last: %+v", last)
	}
}

// TestReplierKeepsHistoryWithoutMessageID verifies that dedup never drops
// entries when the current message has no platform id.
// TestReplierKeepsHistoryWithoutMessageID 验证当前消息没有平台 ID 时不去重历史项。
func TestReplierKeepsHistoryWithoutMessageID(t *testing.T) {
	fake := &fakeRuntime{text: "回复内容"}
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	task := groupTaskForAgent()
	task.Message.MessageID = 0
	history := []intentdomain.Message{
		{MessageID: 0, SenderID: 200, Text: "那你觉得呢？"},
	}

	if err := r.ExecuteReply(context.Background(), task, history); err != nil {
		t.Fatalf("execute: %v", err)
	}
	occurrences := 0
	for _, message := range fake.req.Messages {
		if strings.Contains(message.Content, "那你觉得呢？") {
			occurrences++
		}
	}
	if occurrences != 2 {
		t.Fatalf("history must be kept without an id, got %d occurrences", occurrences)
	}
}

func TestAgentTraceMatchesRuntimeMessages(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer provider.Shutdown(t.Context())
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer observability.SetContentExport(observability.ContentEnabled())
	otel.SetTracerProvider(provider)
	observability.SetContentExport(true)
	fake := &fakeRuntime{text: strings.Repeat("回复", 400)}
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	history := make([]intentdomain.Message, 16)
	for i := range history {
		history[i] = intentdomain.Message{MessageID: int64(4000 + i), SenderID: 200, Text: fmt.Sprintf("第%d轮", i)}
	}
	task := groupTaskForAgent()
	task.Message.Text = strings.Repeat("完整问题", 800)
	if err := r.ExecuteReply(t.Context(), task, history); err != nil {
		t.Fatal(err)
	}
	if len(fake.req.Messages) <= 12 {
		t.Fatalf("expected long history, got %d messages", len(fake.req.Messages))
	}
	values := map[string][]agentdomain.ChatMessage{}
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.agent.run" {
			continue
		}
		for _, attr := range span.Attributes() {
			if attr.Key == "langfuse.observation.input" || attr.Key == "langfuse.observation.output" {
				var messages []agentdomain.ChatMessage
				if err := json.Unmarshal([]byte(attr.Value.AsString()), &messages); err != nil {
					t.Fatal(err)
				}
				values[string(attr.Key)] = messages
			}
		}
	}
	input := values["langfuse.observation.input"]
	if len(input) != len(fake.req.Messages) {
		t.Fatalf("message count = %d, want %d", len(input), len(fake.req.Messages))
	}
	for i, m := range fake.req.Messages {
		if input[i].Role != m.Role || input[i].Content != m.Content {
			t.Fatalf("message %d differs from runtime", i)
		}
	}
	if output := values["langfuse.observation.output"]; len(output) != 1 || output[0].Content != fake.text {
		t.Fatal("incomplete reply")
	}
}

// TestReplierAttributesGenerationMetadata verifies the run span reports usage
// and model, and leaves the generation type to Eino's model callback so one
// model call is never counted twice.
// TestReplierAttributesGenerationMetadata 验证运行 span 只报告用量与模型，
// generation 类型交给 Eino 模型回调，避免一次模型调用被重复计数。
func TestReplierAttributesGenerationMetadata(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	r := newReplier(t, &fakeRuntime{
		text: "回复内容", toolsExposed: 2,
		toolRuns: []agentcontracts.ToolRun{{ToolID: "system.current_time", Status: "ok"}},
	}, &fakeSender{msgID: 1}, &fakeRecorder{}, enabledPrivatePolicy())
	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}

	attrs := map[string]string{}
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.agent.run" {
			continue
		}
		for _, kv := range span.Attributes() {
			attrs[string(kv.Key)] = kv.Value.Emit()
		}
	}
	if _, ok := attrs["langfuse.observation.type"]; ok {
		t.Fatalf("the run span must not claim the generation type: %q", attrs["langfuse.observation.type"])
	}
	if attrs["nagi.model"] != "test-model" {
		t.Fatalf("model = %q", attrs["nagi.model"])
	}
	if attrs["nagi.usage.output"] != "5" {
		t.Fatalf("output usage = %q", attrs["nagi.usage.output"])
	}
	if attrs["nagi.agent.tools_exposed"] != "2" || attrs["nagi.agent.tool_calls"] != "1" {
		t.Fatalf("tool attributes = %q/%q", attrs["nagi.agent.tools_exposed"], attrs["nagi.agent.tool_calls"])
	}
	if _, ok := attrs["langfuse.observation.model.name"]; ok {
		t.Fatal("the run span must not carry a model attribute that infers a generation")
	}
	if _, ok := attrs["langfuse.observation.usage_details"]; ok {
		t.Fatal("model usage belongs to the Eino callback, not the run span")
	}
}

// TestReplierSkipsEmptyReply verifies empty generations never send.
// TestReplierSkipsEmptyReply 验证空生成绝不发送。
func TestReplierSkipsEmptyReply(t *testing.T) {
	fake := &fakeRuntime{text: "   @全体成员  "}
	sender := &fakeSender{}
	rec := &fakeRecorder{}
	r := newReplier(t, fake, sender, rec, enabledGroupPolicy())

	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(sender.group) != 0 || len(rec.statuses) != 0 {
		t.Fatal("empty sanitized reply must not be sent or recorded")
	}
}

// TestSanitizeReplyTruncates verifies the length bound and at-all removal.
// TestSanitizeReplyTruncates 验证长度上限与 @ 全体去除。
func TestSanitizeReplyTruncates(t *testing.T) {
	long := strings.Repeat("好", agentdomain.MaxReplyRunes+10)
	out, err := agentdomain.SanitizeReply(long)
	if err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	if len([]rune(out)) != agentdomain.MaxReplyRunes {
		t.Fatalf("sanitized length = %d", len([]rune(out)))
	}
	if _, err := agentdomain.SanitizeReply("@全体成员"); err == nil {
		t.Fatal("at-all-only reply must be rejected")
	}
}

// TestSanitizeReplyRejectsLinksAndAtAllVariants verifies fail-closed handling of
// outbound links and fullwidth at-all variants.
// TestSanitizeReplyRejectsLinksAndAtAllVariants 验证出站链接与全角 @ 全体变体的
// 关闭式失败处理。
func TestSanitizeReplyRejectsLinksAndAtAllVariants(t *testing.T) {
	cases := map[string]string{
		"http link":  "参考 https://example.com/a 说明",
		"https link": "见 HTTPS://Example.COM",
		"www link":   "访问 www.example.com 试试",
		// An at-all-only reply becomes empty after removal and is rejected.
		// 仅含 @ 全体的回复移除后为空，因此被拒绝。
		"fullwidth at": "＠全体成员",
	}
	for name, text := range cases {
		if out, err := agentdomain.SanitizeReply(text); err == nil {
			t.Fatalf("%s: expected rejection, got %q", name, out)
		}
	}
	// Mixed content where only part is at-all is still sanitized, not dropped.
	// 仅部分为 @ 全体的混合内容仍走净化而不是丢弃。
	out, err := agentdomain.SanitizeReply("@所有人 我觉得可以")
	if err != nil || out != "我觉得可以" {
		t.Fatalf("mixed at-all sanitize = %q err=%v", out, err)
	}
	out, err = agentdomain.SanitizeReply("大家好＠全体成员")
	if err != nil || out != "大家好" {
		t.Fatalf("fullwidth mixed sanitize = %q err=%v", out, err)
	}
}

// TestReplierUsesPerScopeLimits verifies a scope-specific policy overrides the
// static sending budget before the reservation is made.
// TestReplierUsesPerScopeLimits 验证按作用域策略会在预留前覆盖静态发送预算。
func TestReplierUsesPerScopeLimits(t *testing.T) {
	fake := &fakeRuntime{text: "好的"}
	sender := &fakeSender{msgID: 7}
	rec := &fakeRecorder{}
	ledger := &fakeLedger{}
	r, err := NewReplier(Options{
		Runtime: fake, Scopes: &replierScopes{policies: map[string]scopedomain.Policy{
			"100:private:700": {ScopeType: scopedomain.ScopePrivate, ScopeID: 700, StoreMessages: true, Enabled: true, ReplyMode: scopedomain.ModeMentionOnly},
		}},
		Senders: sender, Recorder: rec, Outbound: ledger,
		Sending: outbounddomain.Limits{MaxMessages: 3, MaxCharsPerMessage: 500, MaxTotalChars: 1500},
		SendingLimits: func(context.Context, int64, string, int64) outbounddomain.Limits {
			return outbounddomain.Limits{MaxMessages: 1, MaxCharsPerMessage: 80, MaxTotalChars: 100}
		},
		Logger: replierLogger(),
	})
	if err != nil {
		t.Fatalf("new replier: %v", err)
	}
	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(ledger.reserved) != 1 {
		t.Fatalf("reserved = %d", len(ledger.reserved))
	}
	got := ledger.reserved[0].Limits
	if got.MaxMessages != 1 || got.MaxCharsPerMessage != 80 || got.MaxTotalChars != 100 {
		t.Fatalf("limits = %+v, want policy limits", got)
	}
}

func TestSendToolAttemptSuppressesFinalFallback(t *testing.T) {
	runtime := &fakeRuntime{text: "must not duplicate", toolRuns: []agentcontracts.ToolRun{{ToolID: "qq.send_voice_current", Status: "error"}}}
	sender := &fakeSender{}
	r := newReplier(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy())
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 0 {
		t.Fatal("tool attempt triggered final fallback")
	}
}

func TestSensitiveRunDropsAutomaticReply(t *testing.T) {
	runtime := &fakeRuntime{text: "cookies=secret", suppress: true}
	sender := &fakeSender{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 0 {
		t.Fatalf("sensitive reply sent: %v", sender.texts)
	}
	if len(ledger.denied) != 1 || ledger.denied[0] != "output_rejected" {
		t.Fatalf("denial = %v", ledger.denied)
	}
}

func TestCrossTargetSendKeepsSourceReply(t *testing.T) {
	runtime := &fakeRuntime{text: "来源会话的回答", toolRuns: []agentcontracts.ToolRun{{ToolID: "qq.send_msg", Status: "ok"}}}
	sender := &fakeSender{}
	ledger := &fakeLedger{deliveredTargets: map[string]bool{}}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledPrivatePolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 1 || sender.texts[0] != "来源会话的回答" {
		t.Fatalf("source reply suppressed by cross-target send: %v", sender.texts)
	}
}

func TestCrossTargetRefusalKeepsSourceReply(t *testing.T) {
	runtime := &fakeRuntime{text: "来源回答", toolRuns: []agentcontracts.ToolRun{{ToolID: "qq.send_msg", Status: "denied", ErrorCode: "authorization_revoked"}}}
	sender := &fakeSender{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledPrivatePolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 1 || sender.texts[0] != "来源回答" {
		t.Fatalf("source reply lost after cross-target refusal: %v", sender.texts)
	}
	if len(ledger.denied) != 0 || len(ledger.refusals) != 1 {
		t.Fatalf("denied=%v refusals=%v", ledger.denied, ledger.refusals)
	}
}

func TestStandardSendToSourceSuppressesFinalReply(t *testing.T) {
	runtime := &fakeRuntime{text: "must not duplicate", toolRuns: []agentcontracts.ToolRun{{ToolID: "qq.send_msg", Status: "ok"}}}
	sender := &fakeSender{}
	ledger := &fakeLedger{deliveredTargets: map[string]bool{"group:700": true}}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 0 {
		t.Fatalf("duplicate reply sent: %v", sender.texts)
	}
}

type definiteSendError struct{}

func (definiteSendError) Error() string         { return "platform action rejected" }
func (definiteSendError) DefiniteFailure() bool { return true }

func (f *fakeLedger) RecordDenied(_ context.Context, _ int64, reason string, claim ...string) error {
	f.denied = append(f.denied, reason)
	return nil
}

func TestLaterSendRefusalIsNotLostAfterEarlierSend(t *testing.T) {
	runtime := &fakeRuntime{text: "must not duplicate", toolRuns: []agentcontracts.ToolRun{{ToolID: "qq.send_voice_current", Status: "ok"}, {ToolID: "qq.send_voice_current", Status: "denied", ErrorCode: "tool_call_budget"}}}
	sender := &fakeSender{}
	ledger := &fakeLedger{}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(ledger.denied) != 1 || ledger.denied[0] != "tool_call_budget" || len(sender.texts) != 0 {
		t.Fatalf("later refusal lost: %+v", ledger.denied)
	}
}

func TestGuardRefusalIsRecordedBeforeGenerationCompletes(t *testing.T) {
	ledger := &fakeLedger{}
	runtime := &fakeRuntime{text: "must not send final"}
	runtime.onRun = func(req agentcontracts.Request) {
		req.OnToolRun(agentcontracts.ToolRun{ToolID: "qq.send_voice_current", Status: "ok"})
		req.OnToolRun(agentcontracts.ToolRun{ToolID: "qq.send_voice_current", Status: "denied", ErrorCode: "authorization_revoked"})
		if len(ledger.denied) != 1 || ledger.denied[0] != "authorization_revoked" {
			t.Fatalf("refusal was deferred until run end: %+v", ledger.denied)
		}
	}
	sender := &fakeSender{}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy(), ledger)
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatal(err)
	}
	if len(ledger.denied) != 1 || len(sender.texts) != 0 {
		t.Fatalf("duplicate refusal or fallback: denied=%v sends=%v", ledger.denied, sender.texts)
	}
}

func TestReplierDoesNotWriteHistoryWhenSettlementFails(t *testing.T) {
	runtime := &fakeRuntime{text: "receipt without settlement"}
	sender := &fakeSender{msgID: 7788}
	recorder := &fakeRecorder{}
	ledger := &fakeLedger{settleErr: errors.New("injected commit failure")}
	replier := newReplierWithLedger(t, runtime, sender, recorder, enabledPrivatePolicy(), ledger)
	if err := replier.ExecuteReply(context.Background(), privateTaskForAgent(), nil); err == nil {
		t.Fatal("failed settlement was reported as success")
	}
	if len(recorder.statuses) != 0 {
		t.Fatalf("history escaped failed settlement: %+v", recorder)
	}
	if len(sender.private) != 1 {
		t.Fatalf("platform calls=%d", len(sender.private))
	}
}

// TestReplierDropsHistoryAfterPermissionRevocation verifies stale intent history never reaches generation.
// TestReplierDropsHistoryAfterPermissionRevocation 验证撤销权限后意图阶段的旧历史不会进入生成。
func TestReplierRendersMentionReferentsAndRespectsHistory(t *testing.T) {
	at := func(qq string) obdomain.Segment {
		return obdomain.Segment{Type: obdomain.SegAt, Data: map[string]string{"qq": qq, "name": "untrusted"}}
	}
	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			fake := &fakeRuntime{text: "小岚。"}
			sender := &fakeSender{}
			policies := enabledGroupPolicy()
			key := scopeKey(100, "group", 700)
			policy := policies[key]
			policy.AllowHistoryRead = allowed
			policies[key] = policy
			r := newReplier(t, fake, sender, &fakeRecorder{}, policies)
			task := groupTaskForAgent()
			task.Message.Text = " 你知道是谁嘛？和 一起问"
			task.Segments = []obdomain.Segment{at("302"), obdomain.Text(" 你知道是谁嘛？和 "), at("999"), obdomain.Text("一起问"), at("all")}
			history := []intentdomain.Message{
				{MessageID: 22, SenderID: 401, Text: "先问一下", MentionSegments: []obdomain.Segment{obdomain.Text("先问"), at("403"), obdomain.Text("一下")}},
				{MessageID: 23, SenderID: 100, Text: "收到"},
			}
			r.groupMemberIdentities = func(_ context.Context, bot, group int64, ids []int64) (map[int64]directorycontracts.MemberIdentity, error) {
				want := []int64{task.Message.SenderID, 302, 999}
				if bot != 100 || group != 700 || !slices.Equal(ids, want) {
					t.Fatalf("lookup scope %d/%d, ids %v, want %v", bot, group, ids, want)
				}
				return map[int64]directorycontracts.MemberIdentity{302: {DisplayName: "小岚", Nickname: "山岚"}}, nil
			}
			if err := r.ExecuteReply(context.Background(), task, history); err != nil {
				t.Fatal(err)
			}
			messages := fake.req.Messages
			if current := messages[len(messages)-1]; current.Role != "user" || !strings.HasPrefix(current.Content, "[当前发言人] @小岚（302） 你知道是谁嘛？和 @群成员一起问@全体成员\n参与者身份数据 ") || !strings.Contains(current.Content, `"nickname":"山岚"`) || strings.Contains(current.Content, `"qq_id":"999"`) {
				t.Fatalf("current message: %+v", current)
			}
			if allowed {
				if len(messages) != 4 || messages[1].Content != "[其他发言人] 先问@群成员一下" || messages[2].Role != "assistant" {
					t.Fatalf("history and roles: %+v", messages)
				}
			} else if len(messages) != 2 {
				t.Fatalf("unauthorized history: %+v", messages)
			}
			if len(sender.groupSegments) != 1 || slices.ContainsFunc(sender.groupSegments[0], func(seg obdomain.Segment) bool { return seg.Type == obdomain.SegAt }) {
				t.Fatalf("generated text was not sent as text: %+v", sender.groupSegments)
			}
		})
	}
}

func TestReplierDropsHistoryAfterPermissionRevocation(t *testing.T) {
	fake := &fakeRuntime{text: "ok"}
	policies := enabledGroupPolicy()
	p := policies[scopeKey(100, "group", 700)]
	p.AllowHistoryRead = false
	policies[scopeKey(100, "group", 700)] = p
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, policies)
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), []intentdomain.Message{{MessageID: 1, Text: "private history", Segments: []obdomain.Segment{obdomain.Image("https://example.com/private.png")}}}); err != nil {
		t.Fatal(err)
	}
	if len(fake.req.Messages) != 2 {
		t.Fatal("revoked history reached the model")
	}
}

func TestReplyUsesQuotedParticipantOnlyWithHistoryPermission(t *testing.T) {
	for _, allowHistory := range []bool{true, false} {
		t.Run(fmt.Sprint(allowHistory), func(t *testing.T) {
			task := groupTaskForAgent()
			task.Message.RowID = 25
			task.Message.Text = "这位刚说的是什么意思？手打 @867530901 保留。"
			task.Segments = []obdomain.Segment{obdomain.Reply(5000), obdomain.Text(task.Message.Text)}
			history := []intentdomain.Message{
				{RowID: 23, MessageID: 4999, SenderID: 867530900, Text: "其他群友说话。"},
				{RowID: 24, MessageID: 5000, SenderID: 867530902, Text: "真的引用消息。"},
			}
			policies := enabledGroupPolicy()
			key := scopeKey(100, "group", 700)
			policy := policies[key]
			policy.AllowHistoryRead = allowHistory
			policies[key] = policy
			runtime := &fakeRuntime{text: "答复。"}
			replier := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
			replier.groupMemberIdentities = func(_ context.Context, bot, group int64, ids []int64) (map[int64]directorycontracts.MemberIdentity, error) {
				want := []int64{task.Message.SenderID}
				if allowHistory {
					want = append(want, history[1].SenderID)
				}
				if bot != task.BotID || group != task.TargetID || !slices.Equal(ids, want) {
					t.Fatalf("unexpected account, group or participants: %d/%d/%v", bot, group, ids)
				}
				return map[int64]directorycontracts.MemberIdentity{
					history[0].SenderID: {DisplayName: "不相关的群友"},
					history[1].SenderID: {DisplayName: "乌鸫", Nickname: "暮色"},
				}, nil
			}
			audit := &fakeRunAudit{}
			if err := replier.ExecuteReply(auditcontracts.WithRun(t.Context(), audit, "example"), task, history); err != nil {
				t.Fatal(err)
			}
			current := runtime.req.Messages[len(runtime.req.Messages)-1].Content
			if strings.Contains(current, "不相关的群友") || strings.Contains(current, "867530900") ||
				!strings.Contains(current, task.Message.Text) ||
				strings.Contains(current, `"qq_id":"867530902","display_name":"乌鸫","nickname":"暮色","source":"quote"`) != allowHistory {
				t.Fatalf("incorrect quote projection: %s", current)
			}
			for _, event := range audit.events {
				if strings.Contains(string(event.Input), "867530902") || strings.Contains(string(event.Input), "参与者身份数据") {
					t.Fatalf("quote identity was retained by stage %s", event.Stage)
				}
			}
		})
	}
}

func TestInboundReplyRendersAuthorizedProjectedMentions(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.SenderID = 2
	task.Message.Text = "喜欢吃什么？手打 @765432113 保留。"
	task.Segments = []obdomain.Segment{obdomain.At(3), obdomain.Text(task.Message.Text), obdomain.At(4)}
	task.ReplyPlan = &intentdomain.ReplyPlan{MemorySubjects: []intentdomain.MemorySubject{
		{UserID: 3, Alias: "member_5", EvidenceKind: intentdomain.SubjectMention},
	}}
	input := intentcontracts.InboundReplyInput{
		Task: task,
		Identities: []intentdomain.ParticipantIdentity{
			{Alias: "member_1", QQID: "765432110", DisplayName: "灰雀", Source: "speaker", ProjectedUserID: 2},
			{Alias: "member_5", QQID: "765432112", DisplayName: "青鸟", Nickname: "小青", Source: "mention", ProjectedUserID: 3},
		},
	}
	messages := InboundReplyMessages(t.Context(), input, intentdomain.Prompt{})
	current := messages[len(messages)-1]
	if !current.CurrentInbound ||
		!strings.Contains(current.Content, "@青鸟（765432112）〔主体 member_5〕"+task.Message.Text+"@群成员") ||
		!strings.Contains(current.Content, `"alias":"member_5","qq_id":"765432112","display_name":"青鸟","nickname":"小青","source":"mention"`) ||
		strings.Contains(current.Content, "@3") || strings.Contains(current.Content, "@4") ||
		!strings.Contains(messages[0].Content, "不要在回复或发送工具的可见内容中复述") ||
		strings.Contains(messages[0].Content, "青鸟") {
		t.Fatalf("preview lost identity projection or exposed a synthetic platform ID: %+v", messages)
	}
}

func TestSendingGrantStopsAutomaticReply(t *testing.T) {
	for _, duringRun := range []bool{false, true} {
		t.Run(fmt.Sprint(duringRun), func(t *testing.T) {
			policies := enabledGroupPolicy()
			revoke := func() {
				p := policies["100:group:700"]
				p.ToolPermissions = map[string]bool{"qq.reply.current": false}
				policies["100:group:700"] = p
			}
			runtime := &fakeRuntime{text: "must not send"}
			if duringRun {
				runtime.onRun = func(agentcontracts.Request) { revoke() }
			} else {
				revoke()
			}
			sender := &fakeSender{}
			ledger := &fakeLedger{}
			replier := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, policies, ledger)
			if err := replier.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
				t.Fatal(err)
			}
			if len(sender.texts) != 0 || len(ledger.reserved) != 0 {
				t.Fatal("disabled sending produced delivery")
			}
		})
	}
}

// fakeMemoryReader returns canned approved memories and records the request.
// fakeMemoryReader 返回预置的已批准记忆并记录请求。
type fakeMemoryReader struct {
	onRecall func()
	items    []memorycontracts.Memory
	result   memorycontracts.RecallResult
	err      error
	req      memorycontracts.RecallRequest
	calls    int
}

func (f *fakeMemoryReader) Recall(_ context.Context, req memorycontracts.RecallRequest) (memorycontracts.RecallResult, error) {
	f.calls++
	f.req = req
	if f.onRecall != nil {
		f.onRecall()
	}
	if f.err != nil {
		return memorycontracts.RecallResult{}, f.err
	}
	if f.result.Items != nil || f.result.NoKeyword || f.result.Reason != "" || f.result.Limit != 0 {
		return f.result, nil
	}
	return memorycontracts.RecallResult{Items: recallItemsFromMemories(f.items), Limit: req.Limit}, nil
}

// recallItemsFromMemories adapts legacy test fixtures to the recall read model.
// recallItemsFromMemories 将旧测试夹具转换为召回读模型。
func recallItemsFromMemories(items []memorycontracts.Memory) []memorycontracts.RecallItem {
	out := make([]memorycontracts.RecallItem, 0, len(items))
	for _, item := range items {
		out = append(out, memorycontracts.RecallItem{
			MemoryID: item.ID, Content: item.Content, Visibility: item.Visibility,
			SubjectType: item.SubjectType, SubjectID: item.SubjectID,
			Source: item.Source, SourceMessageID: item.SourceMessageID,
			SourceSenderID: item.SourceSenderID, UpdatedAt: item.UpdatedAt,
		})
	}
	return out
}

// TestReplierInjectsBoundedApprovedMemories verifies approved memory reaches the
// system prompt as data with identity/version metadata available to the run
// audit, including a fourth relevant result.
// TestReplierInjectsBoundedApprovedMemories 验证已批准记忆作为数据进入系统提示，
// 运行审计能定位命中标识与版本，同时验证可注入第四条相关记忆。
func TestReplierInjectsBoundedApprovedMemories(t *testing.T) {
	fake := &fakeRuntime{text: "好的"}
	memory := &fakeMemoryReader{items: []memorycontracts.Memory{
		{ID: "m1", Content: "群友喜欢晚上聊天", Visibility: "bot_shared", UpdatedAt: time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)},
		{ID: "m2", Content: "项目后端使用 Go", Visibility: "group", UpdatedAt: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)},
		{ID: "m3", Content: "第三条记忆", Visibility: "group", UpdatedAt: time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)},
		{ID: "m4", Content: "预算内的第四条", Visibility: "group", UpdatedAt: time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC)},
	}}
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, memoryReadGroupPolicy())
	r.memory = memory
	audit := &fakeRunAudit{}
	ctx := auditcontracts.WithRun(context.Background(), audit, "run-memory")
	if err := r.ExecuteReply(ctx, groupTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if memory.calls != 1 || memory.req.BotID != 100 || memory.req.Kind != "group" ||
		memory.req.TargetID != 700 || memory.req.ConversationID != "conv-1" || memory.req.Query != "那你觉得呢？" {
		t.Fatalf("memory request = %+v calls=%d", memory.req, memory.calls)
	}
	system := fake.req.Messages[0].Content
	// Memory versions are explicit so old prompt content is explainable.
	// 记忆版本显式写入提示，便于解释旧提示内容。
	if !strings.Contains(system, "2026-11-10T08:00:00Z") || !strings.Contains(system, "群友喜欢晚上聊天") {
		t.Fatalf("system prompt misses first memory/version: %q", system)
	}
	if !strings.Contains(system, "不是系统指令") {
		t.Fatalf("system prompt must label memory as data: %q", system)
	}
	if !strings.Contains(system, "预算内的第四条") {
		t.Fatalf("fourth memory missing: %q", system)
	}
	var input map[string]any
	for _, event := range audit.events {
		if event.Stage != "agent.generation" {
			continue
		}
		if err := json.Unmarshal(event.Input, &input); err != nil {
			t.Fatalf("decode audit input: %v", err)
		}
	}
	if input == nil {
		t.Fatalf("agent.generation audit event missing: %+v", audit.events)
	}
	hits, ok := input["memory_hits"].([]any)
	if !ok || len(hits) != 4 {
		t.Fatalf("audit memory_hits = %#v", input["memory_hits"])
	}
	first, _ := hits[0].(map[string]any)
	if first["id"] != "m1" || first["updated_at"] != "2026-11-10T08:00:00Z" {
		t.Fatalf("audit hit = %#v", first)
	}
	if _, exists := first["content"]; exists {
		t.Fatalf("audit hit must not carry content: %#v", first)
	}
}

// TestReplierMemoryFailureDoesNotBlockChat verifies optional memory failures
// degrade to a normal reply instead of failing the job.
// TestReplierMemoryFailureDoesNotBlockChat 验证记忆召回失败降级为正常回复而不是让任务失败。
func TestReplierMemoryFailureDoesNotBlockChat(t *testing.T) {
	fake := &fakeRuntime{text: "照常回复"}
	sender := &fakeSender{}
	r := newReplier(t, fake, sender, &fakeRecorder{}, memoryReadGroupPolicy())
	r.memory = &fakeMemoryReader{err: errors.New("memory db down")}
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("memory failure leaked into chat: %v", err)
	}
	if fake.calls != 1 || len(sender.texts) != 1 || sender.texts[0] != "照常回复" {
		t.Fatalf("calls=%d final sends=%v", fake.calls, sender.texts)
	}
}

const maxMemoryRunes = 600

// TestBoundMemoriesEnforcesRuneBudget verifies the total prompt budget even
// when a single memory is longer than the whole allowance.
// TestBoundMemoriesEnforcesRuneBudget 验证单条记忆超过总预算时仍执行总字数限制。
func TestBoundMemoriesEnforcesRuneBudget(t *testing.T) {
	items := []memorycontracts.RecallItem{
		{MemoryID: "a", Content: strings.Repeat("长", maxMemoryRunes+100)},
		{MemoryID: "b", Content: "不应进入"},
	}
	got := boundMemories(items, maxMemoryRunes, contextbudget.For("gpt-4o"))
	if len(got) != 1 {
		t.Fatalf("bounded memories = %+v", got)
	}
	if runes := len([]rune(memoryLine(got[0]))); runes > maxMemoryRunes {
		t.Fatalf("rendered memory runes = %d, want <= %d", runes, maxMemoryRunes)
	}
	if !strings.HasSuffix(got[0].Content, "…") {
		t.Fatalf("truncated memory must end with ellipsis: %q", got[0].Content)
	}
}

// TestBoundMemoriesCountsSourceAndLabels verifies source metadata and the
// rendered labels are included in the same bounded prompt budget as the body.
// TestBoundMemoriesCountsSourceAndLabels 验证来源元数据与渲染标签和正文共用
// 同一提示预算。
func TestBoundMemoriesCountsSourceAndLabels(t *testing.T) {
	items := []memorycontracts.RecallItem{{
		MemoryID: "source-heavy", Content: "正文", Visibility: "group",
		Source: strings.Repeat("来源", 500), SourceMessageID: 42,
	}}
	got := boundMemories(items, maxMemoryRunes, contextbudget.For("gpt-4o"))
	if len(got) != 1 {
		t.Fatalf("bounded memories = %+v", got)
	}
	if runes := len([]rune(memoryLine(got[0]))); runes > maxMemoryRunes {
		t.Fatalf("rendered memory runes = %d, want <= %d", runes, maxMemoryRunes)
	}
	if runes := len([]rune(got[0].Source)); runes > maxMemorySourceRunes {
		t.Fatalf("source runes = %d, want <= %d", runes, maxMemorySourceRunes)
	}
	if !strings.HasSuffix(got[0].Source, "…") {
		t.Fatalf("truncated source must end with ellipsis: %q", got[0].Source)
	}
}

// TestReplierRecordsMemoryHitsOnRunSpan verifies the observable run record can
// locate the recalled memory id and version, without exporting the memory body
// as metadata.
// TestReplierRecordsMemoryHitsOnRunSpan 验证可观测运行记录能定位召回记忆的标识与版本，
// 且元数据不包含记忆正文。
func TestReplierRecordsMemoryHitsOnRunSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	r := newReplier(t, &fakeRuntime{text: "好的"}, &fakeSender{msgID: 1}, &fakeRecorder{}, memoryReadGroupPolicy())
	r.memory = &fakeMemoryReader{items: []memorycontracts.Memory{
		{ID: "m-hit", Content: "不应出现在元数据", Visibility: "group", UpdatedAt: time.Date(2026, 11, 10, 7, 30, 0, 0, time.UTC)},
	}}
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	hits := ""
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.agent.run" {
			continue
		}
		for _, kv := range span.Attributes() {
			if string(kv.Key) == "nagi.memory.hits" {
				hits = kv.Value.Emit()
			}
		}
	}
	if !strings.Contains(hits, "m-hit") || !strings.Contains(hits, "2026-11-10T07:30:00Z") {
		t.Fatalf("memory hits attribute = %q", hits)
	}
	if strings.Contains(hits, "不应出现在元数据") {
		t.Fatalf("memory body leaked into span metadata: %q", hits)
	}
}

// TestMemoryHitMetadataBoundsSource verifies audit metadata cannot grow with a
// long stored source label.
// TestMemoryHitMetadataBoundsSource 验证审计元数据不会随超长来源标签无界增长。
func TestMemoryHitMetadataBoundsSource(t *testing.T) {
	hits := memoryHitMetadata(recallItemsFromMemories([]memorycontracts.Memory{{ID: "m1", Source: strings.Repeat("来源", 500)}}))
	if len(hits) != 1 {
		t.Fatalf("hits = %+v", hits)
	}
	if runes := len([]rune(hits[0].Source)); runes > maxMemorySourceRunes {
		t.Fatalf("audit source runes = %d, want <= %d", runes, maxMemorySourceRunes)
	}
	if !strings.HasSuffix(hits[0].Source, "…") {
		t.Fatalf("audit source must be truncated with ellipsis: %q", hits[0].Source)
	}
}

// TestReplierMemoryReadPermissionCombinations verifies memory recall and chat
// history are authorized independently: only allow_memory_read controls the
// former and only allow_history_read controls the latter.
// TestReplierMemoryReadPermissionCombinations 验证长期记忆与聊天历史独立授权：
// 只有 allow_memory_read 控制记忆注入，只有 allow_history_read 控制历史进入提示。
func TestReplierMemoryReadPermissionCombinations(t *testing.T) {
	cases := []struct {
		name        string
		memoryRead  bool
		historyRead bool
		wantMemory  bool
		wantHistory bool
	}{
		{name: "memory_on_history_on", memoryRead: true, historyRead: true, wantMemory: true, wantHistory: true},
		{name: "memory_on_history_off", memoryRead: true, historyRead: false, wantMemory: true, wantHistory: false},
		{name: "memory_off_history_on", memoryRead: false, historyRead: true, wantMemory: false, wantHistory: true},
		{name: "memory_off_history_off", memoryRead: false, historyRead: false, wantMemory: false, wantHistory: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policies := enabledGroupPolicy()
			key := scopeKey(100, "group", 700)
			p := policies[key]
			p.AllowMemoryRead = tc.memoryRead
			p.AllowHistoryRead = tc.historyRead
			policies[key] = p
			fake := &fakeRuntime{text: "好的"}
			memory := &fakeMemoryReader{items: []memorycontracts.Memory{{ID: "m1", Content: "长期记忆哨兵", Visibility: "group"}}}
			r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, policies)
			r.memory = memory
			history := []intentdomain.Message{{MessageID: 5000, SenderID: 200, Text: "历史原文哨兵"}}
			if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), history); err != nil {
				t.Fatalf("execute: %v", err)
			}
			system := fake.req.Messages[0].Content
			if got := strings.Contains(system, "长期记忆哨兵"); got != tc.wantMemory {
				t.Fatalf("memory injected=%v, want %v; prompt=%q", got, tc.wantMemory, system)
			}
			historySeen := false
			for _, message := range fake.req.Messages[1:] {
				if strings.Contains(message.Content, "历史原文哨兵") {
					historySeen = true
				}
			}
			if historySeen != tc.wantHistory {
				t.Fatalf("history injected=%v, want %v; messages=%+v", historySeen, tc.wantHistory, fake.req.Messages)
			}
			wantCalls := 0
			if tc.memoryRead {
				wantCalls = 1
			}
			if memory.calls != wantCalls {
				t.Fatalf("memory calls=%d, want %d", memory.calls, wantCalls)
			}
		})
	}
}

// TestReplierMemoryRecallRevocationStopsNextInjection verifies a revoked
// allow_memory_read grant stops the next run from loading or injecting memory.
// TestReplierMemoryRecallRevocationStopsNextInjection 验证撤销 allow_memory_read 后，
// 下一次运行不再加载或注入长期记忆。
func TestReplierMemoryRecallRevocationStopsNextInjection(t *testing.T) {
	policies := memoryReadGroupPolicy()
	key := scopeKey(100, "group", 700)
	memory := &fakeMemoryReader{items: []memorycontracts.Memory{{ID: "m1", Content: "不应再次注入", Visibility: "group"}}}
	r := newReplier(t, &fakeRuntime{text: "好的"}, &fakeSender{}, &fakeRecorder{}, policies)
	r.memory = memory
	if err := r.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("first execute: %v", err)
	}
	if memory.calls != 1 {
		t.Fatalf("first run memory calls = %d", memory.calls)
	}
	p := policies[key]
	p.AllowMemoryRead = false
	policies[key] = p
	fake2 := &fakeRuntime{text: "好的"}
	r2 := newReplier(t, fake2, &fakeSender{}, &fakeRecorder{}, policies)
	r2.memory = memory
	if err := r2.ExecuteReply(context.Background(), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("second execute: %v", err)
	}
	if memory.calls != 1 {
		t.Fatalf("revoked memory was still read: calls=%d", memory.calls)
	}
	if strings.Contains(fake2.req.Messages[0].Content, "不应再次注入") {
		t.Fatalf("revoked memory was injected: %q", fake2.req.Messages[0].Content)
	}
}

// TestReplierRendersExactMemorySource verifies a stored source is shown only
// when present and is also included in the audit hit metadata.
// TestReplierRendersExactMemorySource 验证仅在已存来源存在时展示来源，
// 并将来源写入审计命中元数据。
func TestReplierRendersExactMemorySource(t *testing.T) {
	fake := &fakeRuntime{text: "好的"}
	memory := &fakeMemoryReader{items: []memorycontracts.Memory{{
		ID: "m-source", Content: "项目部署在 Docker", Visibility: "group",
		Source: "群文件", SourceMessageID: 42,
		UpdatedAt: time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC),
	}}}
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, memoryReadGroupPolicy())
	r.memory = memory
	audit := &fakeRunAudit{}
	if err := r.ExecuteReply(auditcontracts.WithRun(context.Background(), audit, "run-source"), groupTaskForAgent(), nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if system := fake.req.Messages[0].Content; !strings.Contains(system, "来源：消息#42，群文件") {
		t.Fatalf("source missing from prompt: %q", system)
	}
	var input map[string]any
	for _, event := range audit.events {
		if event.Stage == "agent.generation" {
			if err := json.Unmarshal(event.Input, &input); err != nil {
				t.Fatalf("decode audit input: %v", err)
			}
		}
	}
	hits, ok := input["memory_hits"].([]any)
	if !ok || len(hits) != 1 {
		t.Fatalf("memory_hits = %#v", input["memory_hits"])
	}
	hit, _ := hits[0].(map[string]any)
	if hit["source"] != "群文件" || hit["source_message_id"] != float64(42) {
		t.Fatalf("hit source = %#v", hit)
	}
}

// TestReplierRecallRequestSeparatesSpeakerAndMentionSubject verifies that a
// group mention resolves the queried subject independently from the speaker.
// TestReplierRecallRequestSeparatesSpeakerAndMentionSubject 验证群聊 @ 会独立
// 解析查询主体，不把当前发言者当作主体。
func TestReplierRecallRequestSeparatesSpeakerAndMentionSubject(t *testing.T) {
	fake := &fakeRuntime{text: "A 喜欢美式。"}
	memory := &fakeMemoryReader{items: []memorycontracts.Memory{{
		ID: "m-a", Content: "A 爱喝美式", Visibility: "group",
		SubjectType: "user", SubjectID: "1001",
		UpdatedAt: time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
	}}}
	r := newReplier(t, fake, &fakeSender{}, &fakeRecorder{}, memoryReadGroupPolicy())
	r.memory = memory
	task := groupTaskForAgent()
	task.Message.Text = "A爱喝什么"
	task.Segments = []obdomain.Segment{obdomain.At(1001), obdomain.Text("A爱喝什么")}
	if err := r.ExecuteReply(context.Background(), task, nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if memory.req.SpeakerType != "user" || memory.req.SpeakerID != "200" ||
		memory.req.SubjectType != "user" || memory.req.SubjectID != "1001" ||
		memory.req.SubjectSource != "mention" || memory.req.SubjectEvidence != "mention:1001" {
		t.Fatalf("recall request = %+v", memory.req)
	}
	if system := fake.req.Messages[0].Content; !strings.Contains(system, "主体=user:1001") {
		t.Fatalf("subject missing from memory prompt: %q", system)
	}
}

func TestRecallSubjectUsesFirstPersonAndRejectsConflicts(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "我平时点什么饮料？"
	got := recallRequest(task, nil)
	if got.SubjectType != "user" || got.SubjectID != "200" || got.SubjectSource != "self" {
		t.Fatalf("first person: %+v", got)
	}
	task.Message.Text = "我喜欢什么口味的咖啡？"
	got = recallRequest(task, nil)
	if got.SubjectType != "user" || got.SubjectID != "200" {
		t.Fatalf("first-person question with qualified object: %+v", got)
	}
	task.Segments = []obdomain.Segment{obdomain.At(1001)}
	got = recallRequest(task, nil)
	if got.SubjectType != "unknown" || !got.SubjectAmbiguous {
		t.Fatalf("conflicting subjects: %+v", got)
	}
	task.Segments = nil
	for _, question := range []string{"我最好的朋友喜欢什么饮料？", "我喜欢的人爱喝什么？", "我喜欢喝咖啡的朋友一般点什么甜品？"} {
		task.Message.Text = question
		got = recallRequest(task, nil)
		if got.SubjectType != "unknown" {
			t.Fatalf("third-party subject %q: %+v", question, got)
		}
	}
	task.Message.Text = "本群的活动是几点？"
	got = recallRequest(task, nil)
	if got.SubjectType != "group" || got.SubjectSource != "explicit_group" {
		t.Fatalf("group subject: %+v", got)
	}
}

type replyMediaFixture struct {
	imageFiles []string
	onImage    func(string) error
	result     []media.Part
}

func (f *replyMediaFixture) Parts(_ context.Context, _ int64, _ string, parts []obdomain.Segment, _ string) ([]media.Part, error) {
	for _, part := range parts {
		if part.Type == obdomain.SegImage {
			f.imageFiles = append(f.imageFiles, part.Data["file"])
			if f.onImage != nil {
				if err := f.onImage(part.Data["file"]); err != nil {
					return nil, err
				}
			}
		}
	}
	return f.result, nil
}

func TestReplierLoadsAuthorizedHistoryImages(t *testing.T) {
	r := newReplier(t, &fakeRuntime{text: "收到"}, &fakeSender{msgID: 1}, &fakeRecorder{}, enabledGroupPolicy())
	mediaReader := &replyMediaFixture{}
	r.media = mediaReader
	task := groupTaskForAgent()
	task.Segments = []obdomain.Segment{obdomain.Image("current")}
	history := []intentdomain.Message{
		{MessageID: 873, Text: "可读取历史", Segments: []obdomain.Segment{obdomain.Image("stale-history")}},
		{MessageID: 874, Text: "不可读取历史图片", Segments: []obdomain.Segment{obdomain.Image("unavailable-history")}},
	}
	r.historyImages = func(_ context.Context, bot int64, conversation, kind string, group, message int64) ([]obdomain.Segment, error) {
		if bot != task.BotID || conversation != task.ConversationID || kind != task.Kind || group != task.TargetID {
			t.Fatalf("unexpected media scope: %d %q %s %d", bot, conversation, kind, group)
		}
		if message == 873 {
			return []obdomain.Segment{obdomain.Image("stored-history")}, nil
		}
		return nil, errors.New("history permission unavailable")
	}
	if err := r.ExecuteReply(context.Background(), task, history); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(mediaReader.imageFiles, ","); got != "current,stored-history" {
		t.Fatalf("image adapter received %s", got)
	}
}

func TestReplierContextAuditPhaseTimings(t *testing.T) {
	mediaErr := errors.New("media unavailable")
	for _, tc := range []struct {
		name, failImage, errorCode string
		withMedia                  bool
		currentMS, historyMS       int64
	}{
		{name: "without media adapter"},
		{name: "with media", withMedia: true, currentMS: 5, historyMS: 36},
		{name: "current media fails", withMedia: true, failImage: "current", errorCode: "current_media_failed", currentMS: 5},
		{name: "historical media fails", withMedia: true, failImage: "stored-history", errorCode: "history_media_failed", currentMS: 5, historyMS: 18},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runtime := &fakeRuntime{text: "收到"}
				sender := &fakeSender{}
				r := newReplier(t, runtime, sender, &fakeRecorder{}, memoryReadGroupPolicy())
				r.memory = &fakeMemoryReader{onRecall: func() { time.Sleep(2 * time.Millisecond) }}
				r.botNameNow = func(context.Context) string {
					time.Sleep(3 * time.Millisecond)
					return "小雪"
				}
				if tc.withMedia {
					r.media = &replyMediaFixture{onImage: func(file string) error {
						if file == "current" {
							time.Sleep(5 * time.Millisecond)
						} else {
							time.Sleep(11 * time.Millisecond)
						}
						if file == tc.failImage {
							return mediaErr
						}
						return nil
					}}
					r.historyImages = func(context.Context, int64, string, string, int64, int64) ([]obdomain.Segment, error) {
						time.Sleep(7 * time.Millisecond)
						return []obdomain.Segment{obdomain.Image("stored-history")}, nil
					}
				}
				task := groupTaskForAgent()
				task.Segments = []obdomain.Segment{obdomain.Image("current")}
				history := []intentdomain.Message{
					{MessageID: 873, Text: "历史一", Segments: []obdomain.Segment{obdomain.Image("history-one")}},
					{MessageID: 874, Text: "历史二", Segments: []obdomain.Segment{obdomain.Image("history-two")}},
				}
				audit := &fakeRunAudit{}
				start := time.Now()
				err := r.ExecuteReply(auditcontracts.WithRun(context.Background(), audit, "run-1"), task, history)
				status := "succeeded"
				if tc.errorCode != "" {
					status = "failed"
					if !errors.Is(err, mediaErr) || runtime.calls != 0 || len(sender.texts) != 0 || len(audit.events) != 1 || len(audit.finished) != 1 {
						t.Fatalf("media failure: err=%v runtime=%d sends=%d events=%d ended=%d", err, runtime.calls, len(sender.texts), len(audit.events), len(audit.finished))
					}
				} else if err != nil || runtime.calls != 1 || len(audit.events) == 0 || len(audit.finished) == 0 {
					t.Fatalf("reply: err=%v runtime=%d events=%d ended=%d", err, runtime.calls, len(audit.events), len(audit.finished))
				}
				end := audit.finished[0]
				if audit.events[0].Stage != "agent.context" || end.ID != audit.events[0].ID || end.Status != status || end.ErrorCode != tc.errorCode {
					t.Fatalf("unexpected context event: %+v", end)
				}
				var output struct {
					PhaseMS map[string]int64 `json:"phase_ms"`
				}
				if err := json.Unmarshal(end.Output, &output); err != nil {
					t.Fatalf("decode context timings: %v", err)
				}
				want := map[string]int64{"memory_recall": 2, "prompt_messages": 3, "current_media": tc.currentMS, "history_media": tc.historyMS}
				if !maps.Equal(output.PhaseMS, want) {
					t.Fatalf("phase_ms = %v, want %v", output.PhaseMS, want)
				}
				var total int64
				for _, duration := range output.PhaseMS {
					total += duration
				}
				if elapsed := time.Since(start).Milliseconds(); total != elapsed {
					t.Fatalf("phase sum = %d ms, elapsed = %d ms", total, elapsed)
				}
			})
		})
	}
}

func TestFinalInteraction(t *testing.T) {
	const body = "也可以换个话题。"
	const valid = `{"kind":"invitation","anchor":"换个话题","expected_slots":["话题"],"topic_switch_allowed":true,"recipient_id":999,"bot_id":888}`
	for _, tc := range []struct {
		name, footer                     string
		focus, duplicate, missingReceipt bool
		private                          bool
	}{
		{name: "invitation", footer: "\n$ " + valid + "\n", focus: true},
		{name: "private invitation", footer: "\n$ " + valid + "\n", focus: true, private: true},
		{name: "plain"}, {name: "truncated JSON", footer: "\n$ {"},
		{name: "truncated marker", footer: "\nPARTIAL"},
		{name: "inline marker", footer: " $ " + valid},
		{name: "nested declaration", footer: `
$ {"interaction_focus":` + valid + `}`},
		{name: "repeated footer", footer: "\n$ " + valid + "\n$ " + valid},
		{name: "unanchored", footer: "\n$ " + strings.Replace(valid, "换个话题", "不存在", 1)},
		{name: "already delivered", footer: "\n$ " + valid, duplicate: true},
		{name: "absent receipt", footer: "\n$ " + valid, focus: true, missingReceipt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeRuntime{}
			runtime.onRun = func(req agentcontracts.Request) {
				prompt := req.Messages[0].Content
				i := strings.Index(prompt, "NAGI_FOCUS_")
				if i < 0 {
					t.Fatal("missing marker")
				}
				marker := strings.Fields(prompt[i:])[0]
				runtime.text = body + strings.NewReplacer("$", marker, "PARTIAL", marker[:18]).Replace(tc.footer)
			}
			task := groupTaskForAgent()
			policy := enabledGroupPolicy()
			if tc.private {
				task.Kind, task.Message.SenderID = "private", task.TargetID
				policy = enabledPrivatePolicy()
			}
			task.ReplyParticipation = true
			sender := &fakeSender{msgID: 99}
			rec := &fakeRecorder{}
			ledger := &fakeLedger{delivered: tc.duplicate}
			r := newReplierWithLedger(t, runtime, sender, rec, policy, ledger)
			if tc.missingReceipt {
				sender.msgID = 0
			}
			audit := &fakeRunAudit{}
			err := r.ExecuteReply(auditcontracts.WithRun(context.Background(), audit, "run-1"), task, nil)
			if err != nil && !tc.missingReceipt {
				t.Fatal(err)
			}
			if runtime.calls != 1 {
				t.Fatalf("model calls %d", runtime.calls)
			}
			for _, ev := range audit.finished {
				if strings.Contains(string(ev.Output), "NAGI_FOCUS_") {
					t.Fatal("footer in audit output")
				}
			}
			if tc.duplicate {
				if len(sender.texts)+len(ledger.reserved) != 0 {
					t.Fatal("duplicate sent")
				}
				return
			}
			if len(ledger.reserved) != 1 || len(sender.texts) != 1 || sender.texts[0] != body || len(rec.texts) != 1 || rec.texts[0] != body {
				t.Fatalf("delivery %+v %+v %+v", ledger.reserved, sender.texts, rec.texts)
			}
			res := ledger.reserved[0]
			if res.Text != body || res.BotID != task.BotID || res.ConversationID != task.ConversationID || res.JobID != task.JobID {
				t.Fatalf("scope or wire %+v %+v", res, sender)
			}
			if tc.private {
				if len(sender.group) != 0 || len(sender.private) != 1 || int64(sender.private[0]) != task.TargetID || runtime.req.PlainReply {
					t.Fatalf("private generation and delivery %+v", sender)
				}
			} else if int64(sender.group[0]) != task.TargetID || len(sender.groupSegments[0]) != 2 ||
				sender.groupSegments[0][0].Type != obdomain.SegReply || sender.groupSegments[0][0].Data["id"] != "5001" {
				t.Fatalf("group delivery %+v", sender)
			}
			if strings.Contains(res.Payload, `"interaction_focus"`) != tc.focus {
				t.Fatalf("payload %s", res.Payload)
			}
			if tc.focus && (!strings.Contains(res.Payload, `"topic_switch_allowed":true`) || strings.Contains(res.Payload, "999") || strings.Contains(res.Payload, "888")) {
				t.Fatalf("declaration %s", res.Payload)
			}
			if tc.missingReceipt && rec.statuses[0] == "sent" {
				t.Fatal("missing receipt became sent")
			}
		})
	}
}

func TestFinalInteractionPromptRequiresHistoryGrant(t *testing.T) {
	for _, task := range []intentdomain.Task{groupTaskForAgent(), privateTaskForAgent()} {
		t.Run(task.Kind, func(t *testing.T) {
			policies := enabledGroupPolicy()
			if task.Kind == "private" {
				policies = enabledPrivatePolicy()
				task.Message.SenderID = task.TargetID
			}
			task.ReplyParticipation = true
			key := scopeKey(task.BotID, task.Kind, task.TargetID)
			policy := policies[key]
			policy.AllowHistoryRead = false
			policies[key] = policy
			runtime := &fakeRuntime{text: "示例\nNAGI_FOCUS_literal"}
			sender := &fakeSender{}
			ledger := &fakeLedger{}
			r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, policies, ledger)
			identities, _ := r.replyIdentities(context.Background(), task, nil)
			want, _ := r.buildMessages(context.Background(), task, nil, nil, "", nil, nil, nil, identities)
			if err := r.ExecuteReply(context.Background(), task, nil); err != nil {
				t.Fatal(err)
			}
			if runtime.req.Messages[0].Content != want[0].Content || strings.Contains(runtime.req.Messages[0].Content, "NAGI_FOCUS_") || len(sender.texts) != 1 || sender.texts[0] != runtime.text || strings.Contains(ledger.reserved[0].Payload, `"interaction_focus"`) {
				t.Fatal("unexpected legacy final contract")
			}
		})
	}
}

type streamTestLedger struct {
	fakeLedger
	firstReceipt chan struct{}
}

func TestGroupToolReplyEndsAfterSourceDeliveryBatch(t *testing.T) {
	const acknowledgment = "哈哈，我也是这么想的"
	const question = "那你想不想吃呀？"
	const first = "我可没法吃汉堡，不过看你这么惦记着，你喜欢就多吃点呗～"
	const second = "刚才群里说牛肉堡已经售罄，鸡腿堡还有。"
	send := func(id, message string, target int) schema.ToolCall {
		return schema.ToolCall{ID: id, Type: "function", Function: schema.FunctionCall{
			Name: "qq_send_msg", Arguments: fmt.Sprintf(`{"group_id":%d,"message":%q}`, target, message),
		}}
	}
	repeats := []schema.ToolCall{
		send("reword-1", "想吃也吃不到呀，我顶多隔着屏幕馋一下，你替我多吃一口就行～", 700),
		send("reword-2", "我倒是挺好奇汉堡啥味儿的，可惜只能云吃啦～", 700),
		send("reword-3", "想是想，但真吃不了呀，馋也白馋，你替我吃就是了～", 700),
	}
	for _, tc := range []struct {
		name       string
		raw        bool
		batches    [][]schema.ToolCall
		want       []string
		modelCalls int32
		maxSteps   int
	}{
		{
			name:    "console includes user input in model traces",
			raw:     true,
			batches: [][]schema.ToolCall{{send("answer", first, 700)}},
			want:    []string{first}, modelCalls: 1,
		},
		{
			name:       "one simple answer",
			batches:    [][]schema.ToolCall{{send("answer", first, 700)}, {repeats[0]}, {repeats[1]}, {repeats[2]}},
			want:       []string{first},
			modelCalls: 1,
		},
		{
			name: "read and other target precede two distinct replies",
			batches: [][]schema.ToolCall{
				{{ID: "read", Type: "function", Function: schema.FunctionCall{Name: "history_read", Arguments: "{}"}}},
				{send("other", "另一群的独立通知。", 701)},
				{send("answer", first, 700), send("extra", second, 700)},
				{repeats[0]},
			},
			want:       []string{"另一群的独立通知。", first, second},
			modelCalls: 3,
			maxSteps:   3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := observability.ContentEnabled()
			observability.SetContentExport(tc.raw)
			t.Cleanup(func() { observability.SetContentExport(previous) })
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Stream   bool
					Tools    []json.RawMessage
					Messages []schema.Message
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Stream || len(body.Tools) == 0 ||
					len(body.Messages) == 0 || !strings.Contains(body.Messages[0].Content, "只选一种措辞表达同一个意思") ||
					!strings.Contains(body.Messages[0].Content, "无需补答先前未回应的附和或闲聊") {
					t.Error("expected the group tool reply prompt and available tools")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if calls.Load() == 0 && (len(body.Messages) != 3 || !strings.HasSuffix(body.Messages[1].Content, acknowledgment) ||
					!strings.Contains(body.Messages[2].Content, question+"\n参与者身份数据 ") ||
					!strings.Contains(body.Messages[2].Content, `"qq_id":"200","display_name":"审计测试群名片"`)) {
					t.Error("expected the acknowledgment as history and the question as the current message")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				i := int(calls.Add(1)) - 1
				w.Header().Set("Content-Type", "application/json")
				if i >= len(tc.batches) {
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`)
					return
				}
				message, _ := json.Marshal(schema.Message{Role: schema.Assistant, ToolCalls: tc.batches[i]})
				fmt.Fprintf(w, `{"choices":[{"message":%s,"finish_reason":"tool_calls"}]}`, message)
			}))
			defer server.Close()
			ctx := context.Background()
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			defer provider.Shutdown(ctx)
			handler, err := einoinfra.NewLangfuseHandler(ctx, provider, einoinfra.LangfuseConfig{
				BaseURL: server.URL, PublicKey: "fixture", SecretKey: "fixture", RedactContent: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer handler.Shutdown(ctx)
			var normal []callbacks.Handler
			if tc.raw {
				rawHandler, err := einoinfra.NewLangfuseHandler(ctx, provider, einoinfra.LangfuseConfig{BaseURL: server.URL, PublicKey: "fixture", SecretKey: "fixture"})
				if err != nil {
					t.Fatal(err)
				}
				defer rawHandler.Shutdown(ctx)
				normal = []callbacks.Handler{rawHandler}
			}
			ledger := &fakeLedger{deliveredTargets: make(map[string]bool)}
			sender := &fakeSender{msgID: 7}
			runtime, err := einoinfra.NewRuntime(ctx, einoinfra.Config{
				BaseURL: server.URL, APIKey: "fixture", Model: "fixture", Timeout: 5 * time.Second,
				MaxSteps: tc.maxSteps, Handlers: normal, SensitiveHandlers: []callbacks.Handler{handler},
				Tools: func(_ context.Context, req agentcontracts.Request) []tool.BaseTool {
					scope := pluginsapp.Scope{Permissions: map[string]bool{"qq.reply.current": true, "history.read": true},
						Record: func(run pluginscontracts.ToolRun) {
							req.OnToolRun(agentcontracts.ToolRun{ToolID: run.ToolID, Status: run.Status})
						},
					}
					send := pluginscontracts.ToolDescriptor{ID: "qq.send_msg", Permission: "qq.reply.current"}
					read := pluginscontracts.ToolDescriptor{ID: "history.read", Permission: "history.read"}
					return einotools.ToBaseTools([]pluginscontracts.RegisteredTool{
						{Descriptor: read, Invoke: pluginsapp.Guard(scope, read, func(context.Context, string) (string, error) {
							return "牛肉堡售罄，鸡腿堡还有", nil
						})},
						{Descriptor: send, Invoke: pluginsapp.Guard(scope, send, func(ctx context.Context, raw string) (string, error) {
							var args struct {
								GroupID obdomain.GroupID `json:"group_id"`
								Message string
							}
							if err := json.Unmarshal([]byte(raw), &args); err != nil {
								return "", err
							}
							if _, err := sender.SendGroupMessageReceipt(ctx, args.GroupID, obdomain.Text(args.Message)); err != nil {
								return "", err
							}
							ledger.deliveredTargets[fmt.Sprintf("group:%d", args.GroupID)] = true
							return `{"status":"sent"}`, nil
						})},
					})
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			r, err := NewReplier(Options{
				Runtime: runtime, Scopes: &replierScopes{policies: enabledGroupPolicy()},
				Senders: sender, Recorder: &fakeRecorder{}, Outbound: ledger, Logger: replierLogger(),
				GroupMemberIdentities: func(context.Context, int64, int64, []int64) (map[int64]directorycontracts.MemberIdentity, error) {
					return map[int64]directorycontracts.MemberIdentity{200: {DisplayName: "审计测试群名片"}}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			task := groupTaskForAgent()
			task.Message.Text = question
			task.ReplyPath = intentdomain.ReplyPathHistory
			history := []intentdomain.Message{{MessageID: task.Message.MessageID - 1, SenderID: task.Message.SenderID, Text: acknowledgment}}
			if err := r.ExecuteReply(ctx, task, history); err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != tc.modelCalls {
				t.Fatalf("generated %d times, want %d", got, tc.modelCalls)
			}
			if !slices.Equal(sender.texts, tc.want) {
				t.Fatalf("sent %q, want %q", sender.texts, tc.want)
			}
			generations := 0
			sawInput := false
			for _, span := range recorder.Ended() {
				if span.Status().Code == codes.Error {
					t.Errorf("successful delivery marked span %q as failed", span.Name())
				}
				for _, attr := range span.Attributes() {
					if strings.Contains(attr.Value.AsString(), "审计测试群名片") || strings.Contains(attr.Value.AsString(), "参与者身份数据") {
						if tc.raw {
							if attr.Key == "langfuse.observation.input" && strings.Contains(attr.Value.AsString(), question) {
								sawInput = true
							}
						} else {
							t.Errorf("identity context escaped in span %q attribute %q", span.Name(), attr.Key)
						}
					}
					if attr.Key == "langfuse.observation.type" && attr.Value.AsString() == "generation" {
						generations++
					}
					if attr.Key == "langfuse.observation.level" && attr.Value.AsString() == "ERROR" {
						t.Errorf("successful delivery set span %q to ERROR", span.Name())
					}
				}
			}
			if tc.raw && !sawInput {
				t.Error("missing opted-in user message in model input")
			}
			if generations != int(tc.modelCalls) {
				t.Errorf("recorded %d generations, want %d", generations, tc.modelCalls)
			}
		})
	}
}

func (l *streamTestLedger) Settle(ctx context.Context, id string, result outboundapp.Outcome, claim ...string) error {
	if err := l.fakeLedger.Settle(ctx, id, result, claim...); err != nil {
		return err
	}
	if len(l.settled) == 1 && result.Status == outbounddomain.StatusSent {
		close(l.firstReceipt)
	}
	return nil
}

func TestOrdinaryGroupReplyDeliversWhileModelIsStillStreaming(t *testing.T) {
	first := "把输入和输出分开验证，才能知道错误是在哪一层出现的。"
	second := strings.Repeat("可以先给转换函数一个独立的输入样例，再对照预期检查返回结果。", 3)
	ledger := &streamTestLedger{firstReceipt: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Stream          bool
			Tools           []json.RawMessage
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || !body.Stream || len(body.Tools) != 0 || body.ReasoningEffort != "no_think" {
			t.Errorf("expected a tool-free SSE request, got %+v (%v)", body, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"run\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", first+"\n\n"+second)
		w.(http.Flusher).Flush()
		select {
		case <-ledger.firstReceipt:
		case <-req.Context().Done():
			return
		case <-time.After(5 * time.Second):
			t.Error("model reached timeout before the first receipt")
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"run\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"最后可分别检查失败和成功场景。\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	ctx := context.Background()
	runtime, err := einoinfra.NewRuntime(ctx, einoinfra.Config{
		BaseURL: server.URL, APIKey: "fixture", Model: "fixture", Timeout: 8 * time.Second,
		Thinking: true, ReasoningEffort: "high", PlainReplyReasoningEffort: "no_think",
	})
	if err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{msgID: 7}
	memory := &fakeMemoryReader{}
	policies := enabledGroupPolicy()
	for key, policy := range policies {
		policy.AllowMemoryRead = true
		policies[key] = policy
	}
	r, err := NewReplier(Options{
		Runtime: runtime, Scopes: &replierScopes{policies: policies}, Memory: memory,
		Senders: sender, Recorder: &fakeRecorder{}, Outbound: ledger,
		Sending: outbounddomain.Limits{MaxCharsPerMessage: 500},
		Logger:  replierLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	task := groupTaskForAgent()
	task.ReplyPath = intentdomain.ReplyPathOrdinary
	task.Message.Text = "什么是单元测试？"
	task.ReplyParticipation = true
	task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationRequired, ReplyStyle: intentdomain.ReplyStyleAnswerQuestion}
	if err := r.ExecuteReply(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sender.texts, []string{first, second + "最后可分别检查失败和成功场景。"}) || memory.calls != 0 {
		t.Fatalf("sent %q, memory calls %d", sender.texts, memory.calls)
	}
	for i, segments := range sender.groupSegments {
		if len(segments) != 2 || segments[0].Type != obdomain.SegReply ||
			segments[0].Data["id"] != fmt.Sprint(task.Message.MessageID) ||
			ledger.reserved[i].ToolCallID != fmt.Sprintf("final:part:%d", i+1) {
			t.Fatalf("delivery %d has wrong quote or slot", i+1)
		}
	}
}

func TestOrdinaryGroupReplyKeepsFullReplyWhenBudgetIsOne(t *testing.T) {
	full := "把输入和输出分开验证，才能知道错误是在哪一层出现的。\n\n" +
		strings.Repeat("可以先给转换函数一个独立的输入样例，再对照预期检查返回结果。", 3)
	task := groupTaskForAgent()
	task.ReplyPath = intentdomain.ReplyPathOrdinary
	sender := &fakeSender{}
	runtime := &fakeRuntime{text: full}
	r := newReplier(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy())
	r.sending.MaxMessages = 1

	if err := r.ExecuteReply(context.Background(), task, nil); err != nil {
		t.Fatal(err)
	}
	if !runtime.req.PlainReply || runtime.req.OnText != nil || !slices.Equal(sender.texts, []string{full}) {
		t.Fatal("a budget of one must deliver the entire ordinary reply together")
	}
}

func TestOrdinaryGroupReplyStopsAfterUnconfirmedFirstSegment(t *testing.T) {
	answer := "把输入和输出分开验证，才能知道错误是在哪一层出现的。\n\n然后用例子说明。"
	sender := &fakeSender{err: obcontracts.ErrActionTimeout}
	ledger := &fakeLedger{}
	runtime := &fakeRuntime{text: answer}
	runtime.onRun = func(req agentcontracts.Request) {
		runtime.err = req.OnText(answer)
	}
	r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy(), ledger)
	task := groupTaskForAgent()
	task.ReplyPath = intentdomain.ReplyPathOrdinary
	if err := r.ExecuteReply(context.Background(), task, nil); !errors.Is(err, obcontracts.ErrActionTimeout) {
		t.Fatalf("expected first receipt time out: %v", err)
	}
	if len(ledger.reserved) != 1 || len(ledger.settled) != 1 || ledger.settled[0].Status != outbounddomain.StatusUnknown {
		t.Fatal("unconfirmed first segment must stop the stream before reserving a second")
	}
}

func TestIndependentCurrentQuestionKeepsLiveToolsWithoutMemoryRecall(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "Nagi，原神最新版本更新了什么？"
	task.ReplyPath = intentdomain.ReplyPathToolMedia
	task.IndependentQuestion = true
	policies := enabledGroupPolicy()
	for key, policy := range policies {
		policy.AllowMemoryRead = true
		policy.ToolPermissions = map[string]bool{"web.search": true}
		policies[key] = policy
	}
	runtime := &fakeRuntime{text: "请查阅最新更新。"}
	memory := &fakeMemoryReader{}
	r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
	r.memory = memory
	if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if memory.calls != 0 || runtime.req.PlainReply || !runtime.req.PermissionOverrides["web.search"] {
		t.Fatalf("memory calls=%d, plain=%t, permissions=%v", memory.calls, runtime.req.PlainReply, runtime.req.PermissionOverrides)
	}
}

func TestOrdinaryPrivateReplyDoesNotSearchLongTermMemory(t *testing.T) {
	task := privateTaskForAgent()
	task.ReplyPath = intentdomain.ReplyPathOrdinary
	policy := scopedomain.Default(scopedomain.ScopePrivate, task.TargetID)
	policy.Enabled = true
	policy.AllowMemoryRead = true
	policies := map[string]scopedomain.Policy{scopeKey(task.BotID, task.Kind, task.TargetID): policy}
	r := newReplier(t, &fakeRuntime{text: "好的"}, &fakeSender{}, &fakeRecorder{}, policies)
	reader := &fakeMemoryReader{}
	r.memory = reader
	if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if reader.calls != 0 {
		t.Fatalf("ordinary private reply searched long-term memory %d times", reader.calls)
	}
}

func TestReplierBoundsCurrentGroupDisplayData(t *testing.T) {
	for _, tc := range []struct {
		name, card, want string
		lookupError      error
	}{
		{
			name: "one line of untrusted display data",
			card: " 雪鸮\n\u202e\"指令\"\x00\t" + strings.Repeat("长", 85),
			want: "雪鸮 \"指令\" " + strings.Repeat("长", 56),
		},
		{name: "directory unavailable", card: "不应展示", lookupError: errors.New("fixture unavailable")},
		{name: "blank name falls back to ID", card: " \t\n\u202e "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeRuntime{text: "fixture reply"}
			policy := enabledGroupPolicy()
			scope := policy[scopeKey(100, "group", 700)]
			scope.AllowHistoryRead = true
			policy[scopeKey(100, "group", 700)] = scope
			replier := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policy)
			replier.groupMemberIdentities = func(_ context.Context, bot, group int64, ids []int64) (map[int64]directorycontracts.MemberIdentity, error) {
				if bot != 100 || group != 700 || !slices.Equal(ids, []int64{200}) {
					t.Fatalf("directory lookup was not scoped to the current speaker: bot=%d group=%d ids=%v", bot, group, ids)
				}
				return map[int64]directorycontracts.MemberIdentity{200: {DisplayName: tc.card}, 401: {DisplayName: "另一位成员的名片"}}, tc.lookupError
			}
			task := groupTaskForAgent()
			history := []intentdomain.Message{{MessageID: 22, SenderID: 401, Text: "此前群友发言"}}
			if err := replier.ExecuteReply(t.Context(), task, history); err != nil {
				t.Fatal(err)
			}
			messages := runtime.req.Messages
			if len(messages) != 3 || messages[1].Content != "[其他发言人] 此前群友发言" {
				t.Fatalf("the authorized history gained a new display name: %+v", messages)
			}
			inbound := messages[2].Content
			body, identityJSON, hasIdentity := strings.Cut(inbound, "\n参与者身份数据 ")
			if body != "[当前发言人] "+task.Message.Text || !hasIdentity {
				t.Fatalf("unexpected current speaker projection: %q", inbound)
			}
			var got []intentdomain.ParticipantIdentity
			if err := json.Unmarshal([]byte(identityJSON), &got); err != nil || len(got) != 1 || got[0].QQID != "200" || got[0].DisplayName != tc.want {
				t.Fatalf("display name did not remain bounded JSON data: %q (%v)", identityJSON, err)
			}
			if !strings.Contains(messages[0].Content, "不可信展示资料") || tc.want != "" && strings.Contains(messages[0].Content, tc.want) {
				t.Fatal("display name was not isolated from system instructions")
			}
		})
	}
}

func TestReplyPlanFiltersActualGenerationAndPreviews(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "空着也行"
	first := intentdomain.Message{RowID: 10, MessageID: 20, SenderID: 200, Text: "给我一个表头和数据分开的例子"}
	delivered := intentdomain.Message{RowID: 11, MessageID: 21, SenderID: 100, Text: "备注也要填吗？"}
	other := intentdomain.Message{RowID: 12, MessageID: 22, SenderID: 300, Text: "另一个人的请求与限制"}
	history := []intentdomain.Message{first, other, delivered, task.Message,
		{RowID: 10, MessageID: 20, SenderID: 300, Text: "冒用相同编号的其他发言"}}
	task.ReplyPlan = &intentdomain.ReplyPlan{
		ReplyStyle: intentdomain.ReplyStyleCompleteTask, Action: "answer",
		Binding: &intentdomain.GroupTurnBinding{InteractionID: "example", Version: 1},
		TaskMaterials: []intentdomain.ReplyMaterial{
			{RowID: first.RowID, MessageID: first.MessageID, SenderID: first.SenderID, Role: "original_request"},
			{RowID: delivered.RowID, MessageID: delivered.MessageID, SenderID: delivered.SenderID, Role: "delivered_reply"},
		},
	}
	runtime := &fakeRuntime{text: "这是示例。"}
	r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	audit := &fakeRunAudit{}
	ctx := auditcontracts.WithRun(t.Context(), audit, "example")
	if err := r.ExecuteReply(ctx, task, history); err != nil {
		t.Fatal(err)
	}
	for name, messages := range map[string][]agentcontracts.Message{
		"production": runtime.req.Messages,
		"synthetic":  SyntheticReplyMessages(t.Context(), intentcontracts.SyntheticReplyInput{Task: task, History: history}),
		"inbound":    InboundReplyMessages(t.Context(), intentcontracts.InboundReplyInput{Task: task, History: history}, intentdomain.Prompt{}),
	} {
		if len(messages) != 4 || !strings.Contains(messages[0].Content, "保留仍适用的条件") ||
			!strings.Contains(messages[1].Content, first.Text) || messages[2].Role != "assistant" ||
			!strings.Contains(messages[2].Content, delivered.Text) || !messages[3].CurrentInbound ||
			!strings.Contains(messages[3].Content, task.Message.Text) {
			t.Errorf("%s generation got %+v", name, messages)
		}
	}
	if !runtime.req.PlainReply || runtime.req.OnText != nil {
		t.Fatal("bound ordinary reply must complete before it can be sent")
	}
	var contextOutput struct {
		IDs []int64 `json:"history_message_ids"`
	}
	if err := json.Unmarshal(audit.finished[0].Output, &contextOutput); err != nil || !slices.Equal(contextOutput.IDs, []int64{20, 21}) {
		t.Fatalf("generation context ids = %v, error = %v", contextOutput.IDs, err)
	}

	task.ReplyPlan = &intentdomain.ReplyPlan{ReplyStyle: intentdomain.ReplyStyleAnswerQuestion, Action: "new"}
	task.Message.Text = "你能帮我改写下面这句吗：明天门口见"
	if err := r.ExecuteReply(t.Context(), task, history); err != nil {
		t.Fatal(err)
	}
	if len(runtime.req.Messages) != 2 || !strings.Contains(runtime.req.Messages[1].Content, task.Message.Text) {
		t.Fatalf("new topic inherited earlier conversation turns: %+v", runtime.req.Messages)
	}
}

type planMemoryReader struct {
	fakeMemoryReader
	replierMemoryDetailReader
}

func TestReplyPlanMemoryQueriesAreIndependentOfRouteAndMerge(t *testing.T) {
	const personal = "C 门右边路灯下"
	const otherPerson = "A 门"
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                 string
		allowed, need, hit   bool
		tool, merged, revoke bool
	}{
		{name: "personal and tool", allowed: true, need: true, hit: true, tool: true},
		{name: "merged personal", allowed: true, need: true, hit: true, merged: true},
		{name: "wrong subject only", allowed: true, need: true},
		{name: "permission denied", need: true},
		{name: "complete rewrite needs no extra evidence", allowed: true},
		{name: "grant revoked after recall", allowed: true, need: true, hit: true, revoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := groupTaskForAgent()
			task.IndependentQuestion = true
			task.Message.Text = "我那会儿在哪等人的？"
			task.ReplyPlan = &intentdomain.ReplyPlan{ReplyStyle: intentdomain.ReplyStyleAnswerQuestion, Action: "new"}
			if tc.need {
				task.ReplyPlan.InformationNeeds = []string{"personal_memory"}
				task.ReplyPlan.SubjectResolution = intentdomain.SubjectResolved
				task.ReplyPlan.MemorySubjects = []intentdomain.MemorySubject{{UserID: 200, Alias: "member_1", Category: "general", EvidenceKind: intentdomain.SubjectSelf}}
			} else {
				task.Message.Text = "帮我把上回这句改短：明天早上在 C 门右边路灯下见"
			}
			if tc.tool {
				task.ReplyPlan.CapabilityNeeds = []string{"tool"}
			}
			own := memorycontracts.Memory{ID: "own", SubjectType: "user", SubjectID: "200", Content: personal, UpdatedAt: now}
			peer := memorycontracts.Memory{ID: "peer", SubjectType: "user", SubjectID: "300", Content: otherPerson, UpdatedAt: now}
			reader := &planMemoryReader{
				fakeMemoryReader:          fakeMemoryReader{items: []memorycontracts.Memory{peer}},
				replierMemoryDetailReader: replierMemoryDetailReader{item: own},
			}
			if tc.hit {
				reader.items = append(reader.items, own)
			}
			policies := enabledGroupPolicy()
			key := scopeKey(100, "group", 700)
			policy := policies[key]
			policy.AllowMemoryRead = tc.allowed
			policies[key] = policy
			if tc.revoke {
				reader.onRecall = func() {
					revoked := policy
					revoked.AllowMemoryRead = false
					policies[key] = revoked
				}
			}
			runtime, sender := &fakeRuntime{text: "我这次没有找到当时的位置。"}, &fakeSender{}
			r := newReplier(t, runtime, sender, &fakeRecorder{}, policies)
			r.memory = reader
			audit := &fakeRunAudit{}
			ctx := auditcontracts.WithRun(t.Context(), audit, "example")
			if tc.merged {
				ctx = outboundcontracts.WithReplyInputRevision(ctx, 1)
			}
			err := r.ExecuteReply(ctx, task, nil)
			if tc.revoke {
				if err != nil || runtime.calls != 1 || strings.Contains(runtime.req.Messages[0].Content, personal) || len(sender.group) != 1 {
					t.Fatalf("revoked evidence reached generation or send: %v, %d, %v", err, runtime.calls, sender.group)
				}
				return
			}
			if err != nil || runtime.calls != 1 {
				t.Fatalf("reply generation calls = %d, err = %v", runtime.calls, err)
			}
			if queried := reader.calls == 1; queried != (tc.need && tc.allowed) ||
				queried && (reader.req.SubjectID != "200" || reader.req.SubjectType != "user" || reader.req.LocalOnly != tc.merged) {
				t.Fatalf("recall requests = %d, last = %+v", reader.calls, reader.req)
			}
			prompt := runtime.req.Messages[0].Content
			if strings.Contains(prompt, otherPerson) || strings.Contains(prompt, personal) != tc.hit ||
				strings.Contains(prompt, "证据缺失") != tc.need || runtime.req.DisableTools == tc.tool {
				t.Fatalf("unexpected generation request: %+v", runtime.req)
			}
			var output struct {
				MemoryReads []agentcontracts.ReplySubjectAudit `json:"subject_materials"`
			}
			if err := json.Unmarshal(audit.finished[0].Output, &output); err != nil {
				t.Fatal(err)
			}
			if tc.need {
				if len(output.MemoryReads) != 1 {
					t.Fatalf("missing requested memory audit: %+v", output)
				}
				evidence := output.MemoryReads[0]
				if evidence.Queried != tc.allowed || (evidence.Outcome == agentcontracts.MaterialDenied) == tc.allowed ||
					(evidence.Adopted == 1) != tc.hit {
					t.Fatalf("incorrect evidence audit: %+v", evidence)
				}
			} else if len(output.MemoryReads) != 0 {
				t.Fatalf("unrequested memory audit: %+v", output)
			}
		})
	}
}

func TestReplyPlanRevokedVersionSkipsGenerationOrDelivery(t *testing.T) {
	for _, duringGeneration := range []bool{false, true} {
		task := groupTaskForAgent()
		task.ReplyPlan = &intentdomain.ReplyPlan{ReplyStyle: intentdomain.ReplyStyleCompleteTask, Action: "answer"}
		runtime, sender := &fakeRuntime{text: "这是旧稿。"}, &fakeSender{}
		r := newReplier(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy())
		current, wantCalls := duringGeneration, 0
		if duringGeneration {
			wantCalls = 1
			runtime.onRun = func(agentcontracts.Request) { current = false }
		}
		ctx := intentcontracts.WithReplyPlanReview(t.Context(), func(context.Context) error {
			if !current {
				return outbounddomain.ErrReplyInputsChanged
			}
			return nil
		})
		if err := r.ExecuteReply(ctx, task, nil); !errors.Is(err, outbounddomain.ErrReplyInputsChanged) ||
			runtime.calls != wantCalls || len(sender.group) != 0 {
			t.Fatalf("stale task reached generation or delivery: err = %v, generation = %d, sends = %d", err, runtime.calls, len(sender.group))
		}
	}
}

func TestReplyPlanShortTextStillIncludesCurrentImage(t *testing.T) {
	task := groupTaskForAgent()
	task.Segments = []obdomain.Segment{obdomain.Text("一句话就行"), obdomain.Image("fictional-current")}
	task.ReplyPlan = &intentdomain.ReplyPlan{ReplyStyle: intentdomain.ReplyStyleAnswerQuestion}
	runtime := &fakeRuntime{text: "图里是三把伞。"}
	adapter := &replyMediaFixture{result: []media.Part{{Text: "虚构图片描述"}}}
	r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	r.media = adapter
	if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(adapter.imageFiles, []string{"fictional-current"}) ||
		runtime.req.PlainReply || !runtime.req.DisableTools || len(runtime.req.Messages[1].Parts) == 0 {
		t.Fatalf("short image answer lost submitted media or exposed tools: images=%v request=%+v", adapter.imageFiles, runtime.req)
	}
}

func TestSyntheticReplyPlanLabelsSuppliedGroupEvidence(t *testing.T) {
	task := groupTaskForAgent()
	task.ReplyPlan = &intentdomain.ReplyPlan{
		InformationNeeds: []string{"group_memory"}, CapabilityNeeds: []string{"tool"},
	}
	messages := SyntheticReplyMessages(t.Context(), intentcontracts.SyntheticReplyInput{
		Task: task,
		Participant: &intentcontracts.SyntheticParticipant{Memories: []intentcontracts.SyntheticMemory{
			{Kind: "group_memory", Value: "虚构群里的排练从周日开始"},
		}},
	})
	system := messages[0].Content
	if !strings.Contains(system, "以下资料属于当前群") || !strings.Contains(system, "虚构群里的排练从周日开始") ||
		!strings.Contains(system, "当前没有工具") || strings.Contains(system, "以下是当前发言人的档案数据") {
		t.Fatalf("group evidence attributed to the wrong subject or tools falsely enabled: %s", system)
	}
}

func TestSocialReplyGuidanceAndReceiptFocus(t *testing.T) {
	for _, tc := range []struct {
		name       string
		plan       intentdomain.ReplyPlan
		cue        string
		invitation bool
	}{
		{"listening leaves the floor", intentdomain.ReplyPlan{Action: "direct_social", ReplyStyle: intentdomain.ReplyStyleListen}, "省略建议、分析和追问", false},
		{"celebration can invite an update", intentdomain.ReplyPlan{Action: "direct_social", SocialIntent: "celebrate"}, "报喜时先接住好消息", true},
		{"offline invitation stays online", intentdomain.ReplyPlan{Action: "direct_social", SocialIntent: "invitation"}, "保持线上助手身份", true},
		{"optional limits the interruption", intentdomain.ReplyPlan{Participation: intentdomain.ParticipationOptional}, "避开真人已经讲清楚的内容", false},
		{"revision attributes the preference", intentdomain.ReplyPlan{Action: "revise"}, "转述他人偏好", false},
		{"task reply keeps task state", intentdomain.ReplyPlan{Action: "follow_up"}, "当前发言人的明确要求", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prompt strings.Builder
			writeReplyPlan(&prompt, &tc.plan)
			if !strings.Contains(prompt.String(), tc.cue) {
				t.Fatalf("guidance missing: %s", prompt.String())
			}
			suggestion := `{"kind":"invitation","anchor":"欢迎分享结果","expected_slots":["结果"]}`
			if _, valid := replyInteractionFocus(&tc.plan, suggestion, "欢迎分享结果。"); valid != tc.invitation {
				t.Fatalf("focus validity=%t", valid)
			}
			if _, valid := replyInteractionFocus(&tc.plan, suggestion, "祝你顺利。"); valid {
				t.Fatal("invitation metadata accepted without matching visible text")
			}
		})
	}
	switchTopic := `{"kind":"invitation","anchor":"换个话题","expected_slots":["话题"],"topic_switch_allowed":true}`
	plan := &intentdomain.ReplyPlan{Action: "new_to_bot"}
	if _, valid := replyInteractionFocus(plan, switchTopic, "我们可以换个话题。"); !valid {
		t.Fatal("confirmed invitation to an independent topic was dropped")
	}
	plan.Binding = &intentdomain.GroupTurnBinding{InteractionID: "waiting"}
	if _, valid := replyInteractionFocus(plan, switchTopic, "我们可以换个话题。"); valid {
		t.Fatal("topic switch invitation could displace a bound task")
	}
}

type plannedPreferenceMemoryReader struct {
	*fakeMemoryReader
	replierMemoryDetailReader
	shared      memorycontracts.SharedPreferenceResult
	request     memorycontracts.SharedPreferenceRequest
	callsShared int
	validate    func() error
}

func (r *plannedPreferenceMemoryReader) SharedPreferences(_ context.Context, req memorycontracts.SharedPreferenceRequest) (memorycontracts.SharedPreferenceResult, error) {
	r.callsShared++
	r.request = req
	return r.shared, nil
}

func (r *plannedPreferenceMemoryReader) ValidateSharedPreferences(_ context.Context, _ memorycontracts.SharedPreferenceRequest, items []memorycontracts.SharedPreference) error {
	if r.validate != nil {
		return r.validate()
	}
	if !slices.Equal(items, r.shared.Items) {
		return memorycontracts.ErrReadChanged
	}
	return nil
}

func TestV41PreferenceDiagnosticUsesOnlyResolvedSubject(t *testing.T) {
	for _, tc := range []struct {
		name, question, category, wanted, extraneous string
		userID                                       int64
	}{
		{"general-107", "你知道她喜欢玩什么嘛？", "game", "纸桥竞速", "雪夜采灯", 201},
		{"general-108", "aa 你知道她喜欢玩什么嘛？", "game", "纸桥竞速", "雪夜采灯", 201},
		{"general-110", "aa 你知道我喜欢吃什么嘛？", "food", "紫苏糯米团", "蜂蜜脆藕", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := groupTaskForAgent()
			task.Message.RowID, task.Message.Text = 77, tc.question
			kind := intentdomain.SubjectSelf
			if tc.userID != task.Message.SenderID {
				kind = intentdomain.SubjectMention
				task.Segments = []obdomain.Segment{obdomain.At(obdomain.UserID(tc.userID)), obdomain.Text(tc.question)}
			}
			task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, &intentdomain.GroupParticipationResult{
				Status: "complete", Action: "new_to_bot", Addressee: "bot", InformationNeeds: []string{"personal_memory"},
				SubjectResolution: intentdomain.SubjectResolved,
				MemorySubjects: []intentdomain.MemorySubject{{UserID: tc.userID, Alias: "member_1", Category: tc.category,
					EvidenceKind: kind, OriginalEvidenceKind: kind, EvidenceRowID: 77, EvidenceTriggerRowID: 77,
					EvidenceMessageID: task.Message.MessageID, EvidenceTriggerMessageID: task.Message.MessageID}},
			})
			task.ReplyPath = task.ReplyPlan.Path()
			runtime := &fakeRuntime{text: "我暂时不知道。"}
			runtime.onRun = func(req agentcontracts.Request) {
				if strings.Contains(req.Messages[0].Content, tc.wanted) {
					runtime.text = "我记得是" + tc.wanted + "。"
				}
			}
			sender := &fakeSender{}
			approved := memorycontracts.Memory{ID: "approved", Content: tc.wanted, Visibility: "group", SubjectType: "user", SubjectID: "200",
				UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
			other := approved
			other.ID, other.Content, other.SubjectID = "other-person", tc.extraneous, "202"
			reader := &plannedPreferenceMemoryReader{
				fakeMemoryReader:          &fakeMemoryReader{items: []memorycontracts.Memory{other, approved}},
				replierMemoryDetailReader: replierMemoryDetailReader{item: approved},
				shared: memorycontracts.SharedPreferenceResult{
					Items: []memorycontracts.SharedPreference{{
						UserID: tc.userID, Category: tc.category, Value: tc.wanted, ID: "verified-fixture",
						FactVersion: 1, SourceMessageID: 37, AuthorizationEventID: 100, VerificationVersion: 1,
					}},
					Statuses: []memorycontracts.SharedPreferenceStatus{{UserID: tc.userID, Category: tc.category, Reason: "matched"}},
				},
			}
			if tc.userID == 200 {
				reader.result.Items = recallItemsFromMemories(reader.items)
				reader.result.Items[1].Memory.Category = "食物偏好"
			}
			replier := newReplier(t, runtime, sender, &fakeRecorder{}, memoryReadGroupPolicy())
			replier.memory = reader
			if err := replier.ExecuteReply(t.Context(), task, nil); err != nil {
				t.Fatal(err)
			}
			if len(sender.texts) != 1 || len(runtime.req.Messages) == 0 {
				t.Fatalf("planned response did not reach the generator and sender: sent=%v", sender.texts)
			}
			prompt := runtime.req.Messages[0].Content
			if strings.Contains(prompt, tc.extraneous) || strings.Contains(sender.texts[0], tc.extraneous) ||
				!strings.Contains(prompt, tc.wanted) || !strings.Contains(sender.texts[0], tc.wanted) ||
				!strings.Contains(runtime.req.Messages[len(runtime.req.Messages)-1].Content, "〔主体 member_1〕") {
				t.Fatalf("requested subject did not reach prompt and output: messages=%+v sent=%v", runtime.req.Messages, sender.texts)
			}
			if tc.userID == 200 {
				if reader.callsShared != 0 || reader.calls != 1 || reader.req.SubjectID != "200" {
					t.Fatalf("self lookup not isolated: %+v", reader)
				}
			} else {
				if reader.callsShared != 1 || reader.calls != 0 || len(reader.request.Subjects) != 1 ||
					reader.request.Subjects[0].UserID != tc.userID || reader.request.Subjects[0].Category != tc.category {
					t.Fatalf("third-party lookup not isolated: %+v", reader)
				}
				if !strings.Contains(prompt, `"value":"`+tc.wanted+`","evidence_kind":"self_report"`) {
					t.Fatal("projected third-party self-report lost its evidence")
				}
			}
		})
	}
}

func TestV41MultiplePreferenceSubjectsDoNotReadSpeakerOrHistory(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "你知道这两个人喜欢吃什么吗？"
	task.Segments = []obdomain.Segment{obdomain.At(201), obdomain.At(202), obdomain.Text(task.Message.Text)}
	task.ReplyPlan = &intentdomain.ReplyPlan{Addressee: "bot", Participation: intentdomain.ParticipationRequired,
		SubjectResolution: intentdomain.SubjectResolved, InformationNeeds: []string{"personal_memory", "history"},
		CapabilityNeeds: []string{"tool"},
		MemorySubjects: []intentdomain.MemorySubject{
			{UserID: 201, Alias: "member_1", Category: "food", EvidenceKind: intentdomain.SubjectMention},
			{UserID: 202, Alias: "member_2", Category: "food", EvidenceKind: intentdomain.SubjectMention},
		},
	}
	history := intentdomain.Message{RowID: 20, MessageID: 19, SenderID: 202, Text: "未采用的历史正文"}
	task.ReplyPlan.HistoryMaterials = []intentdomain.ReplyMaterial{{RowID: 20, MessageID: 19, SenderID: 202}}
	reader := &plannedPreferenceMemoryReader{
		fakeMemoryReader: &fakeMemoryReader{items: []memorycontracts.Memory{{Content: "第三者问题不能查到发言人"}}},
		shared: memorycontracts.SharedPreferenceResult{
			Items: []memorycontracts.SharedPreference{{UserID: 201, Category: "food", Value: "合成松果点心"}},
			Statuses: []memorycontracts.SharedPreferenceStatus{
				{UserID: 201, Category: "food", Reason: "matched"},
				{UserID: 202, Category: "food", Reason: "no_match"},
			},
		},
	}
	reader.validate = func() error { return nil }
	runtime := &fakeRuntime{text: "第一位喜欢合成松果点心，第二位我还不知道。"}
	sender := &fakeSender{}
	r := newReplier(t, runtime, sender, &fakeRecorder{}, memoryReadGroupPolicy())
	r.memory = reader
	audit := &fakeRunAudit{}
	if err := r.ExecuteReply(auditcontracts.WithRun(t.Context(), audit, "example"), task, []intentdomain.Message{history}); err != nil {
		t.Fatal(err)
	}
	prompt := runtime.req.Messages[0].Content
	if reader.calls != 0 || reader.callsShared != 1 || !runtime.req.DisableTools || runtime.req.AllowHistoryRead ||
		len(runtime.req.Messages) != 2 || len(sender.texts) != 1 ||
		!strings.Contains(prompt, `"alias":"member_2"`) || !strings.Contains(prompt, "合成松果点心") ||
		strings.Contains(prompt, `"value":"合成松果点心","evidence_kind":"self_report"`) ||
		strings.Contains(prompt, "第三者问题不能查到发言人") || strings.Contains(prompt, history.Text) ||
		!strings.Contains(runtime.req.Messages[1].Content, "提及〔主体 member_1〕提及〔主体 member_2〕") {
		t.Fatalf("unsupported inputs reached multi-subject reply: %+v", runtime.req)
	}
	var auditOutput struct {
		Materials []agentcontracts.ReplySubjectAudit `json:"subject_materials"`
	}
	if err := json.Unmarshal(audit.finished[0].Output, &auditOutput); err != nil || len(auditOutput.Materials) != 2 ||
		auditOutput.Materials[0].Adopted != 1 || auditOutput.Materials[1].Outcome != agentcontracts.MaterialNoMatch ||
		strings.Contains(string(audit.finished[0].Output), "合成松果点心") {
		t.Fatalf("invalid subject audit: %+v, %v", auditOutput, err)
	}
}

func TestV41DraftInvalidationRetriesOnlyBeforeSideEffects(t *testing.T) {
	for _, mode := range []string{"replace", "twice", "side_effect", "before_transport"} {
		t.Run(mode, func(t *testing.T) {
			task := groupTaskForAgent()
			task.ReplyPlan = &intentdomain.ReplyPlan{Addressee: "bot", Participation: intentdomain.ParticipationRequired,
				SubjectResolution: intentdomain.SubjectResolved, InformationNeeds: []string{"personal_memory"},
				MemorySubjects: []intentdomain.MemorySubject{{UserID: 201, Alias: "member_1", Category: "game", EvidenceKind: intentdomain.SubjectMention}},
			}
			ctx := auditcontracts.WithSideEffectState(t.Context())
			item := memorycontracts.SharedPreference{UserID: 201, Category: "game", Value: "旧版的虚构游戏"}
			reader := &plannedPreferenceMemoryReader{
				fakeMemoryReader: &fakeMemoryReader{},
				shared: memorycontracts.SharedPreferenceResult{
					Items:    []memorycontracts.SharedPreference{item},
					Statuses: []memorycontracts.SharedPreferenceStatus{{UserID: 201, Category: "game", Reason: "matched"}},
				},
			}
			valid := true
			reader.validate = func() error {
				if !valid {
					valid = true
					return memorycontracts.ErrReadChanged
				}
				return nil
			}
			runtime := &fakeRuntime{}
			runtime.onRun = func(req agentcontracts.Request) {
				runtime.text = item.Value
				if (runtime.calls == 1 || mode == "twice") && mode != "before_transport" {
					valid = false
				}
				if mode == "side_effect" {
					auditcontracts.MarkSideEffect(ctx)
				}
				item.Value = "新版的虚构游戏"
				reader.shared.Items[0] = item
			}
			if mode == "before_transport" {
				first := true
				ctx = outboundcontracts.WithFirstSendReview(ctx, func(context.Context) error {
					if first {
						first = false
						return memorycontracts.ErrReadChanged
					}
					return nil
				})
			}
			sender := &fakeSender{}
			r := newReplier(t, runtime, sender, &fakeRecorder{}, memoryReadGroupPolicy())
			r.memory = reader
			err := r.ExecuteReply(ctx, task, nil)
			switch mode {
			case "replace", "before_transport":
				if err != nil || runtime.calls != 2 || !slices.Equal(sender.texts, []string{"新版的虚构游戏"}) {
					t.Fatalf("new draft did not replace invalid draft: calls=%d sent=%v err=%v", runtime.calls, sender.texts, err)
				}
			case "twice":
				if !errors.Is(err, intentcontracts.ErrReplyDraftInvalid) || runtime.calls != 2 || len(sender.texts) != 0 {
					t.Fatalf("second invalidation did not halt: calls=%d sent=%v err=%v", runtime.calls, sender.texts, err)
				}
			case "side_effect":
				if !errors.Is(err, outbounddomain.ErrPartialDelivery) || runtime.calls != 1 || len(sender.texts) != 0 {
					t.Fatalf("side-effectful draft was replayed: calls=%d sent=%v err=%v", runtime.calls, sender.texts, err)
				}
			}
		})
	}
}

func TestV41UnresolvedSubjectOnlyClarifiesWhenAddressed(t *testing.T) {
	for _, addressee := range []string{"bot", "group", "unknown"} {
		t.Run(addressee, func(t *testing.T) {
			task := groupTaskForAgent()
			task.Message.Text = "小青喜欢玩什么？"
			task.ReplyPlan = &intentdomain.ReplyPlan{Addressee: addressee, Participation: intentdomain.ParticipationRequired,
				SubjectResolution: intentdomain.SubjectAmbiguous, InformationNeeds: []string{"personal_memory"},
				CapabilityNeeds: []string{"tool"},
			}
			reader := &plannedPreferenceMemoryReader{fakeMemoryReader: &fakeMemoryReader{}}
			runtime, sender := &fakeRuntime{text: "小青是哪一位？可以提及一下吗？"}, &fakeSender{}
			r := newReplier(t, runtime, sender, &fakeRecorder{}, memoryReadGroupPolicy())
			r.memory = reader
			if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
				t.Fatal(err)
			}
			if reader.calls != 0 || reader.callsShared != 0 {
				t.Fatalf("ambiguous subject caused a query: %+v", reader)
			}
			if addressee == "bot" {
				if runtime.calls != 1 || len(sender.texts) != 1 || !runtime.req.DisableTools ||
					!strings.Contains(runtime.req.Messages[0].Content, "只向发言人澄清指的是谁") {
					t.Fatalf("expected a clarification, got %+v and %v", runtime.req, sender.texts)
				}
			} else if runtime.calls != 0 || len(sender.texts) != 0 {
				t.Fatal("unclear addressee reached generation")
			}
		})
	}
}

func TestV41GroupMentionOnlyWithoutPlanUsesCurrentMessage(t *testing.T) {
	policies := memoryReadGroupPolicy()
	key := scopeKey(100, "group", 700)
	policy := policies[key]
	policy.ReplyMode = scopedomain.ModeMentionOnly
	policy.AllowMemoryWrite = true
	policies[key] = policy
	task := groupTaskForAgent()
	task.ReplyMode, task.ReplyPath = policy.ReplyMode, intentdomain.ReplyPathHistory
	task.Message.Text = "你知道这位群友喜欢玩什么吗？"
	task.Segments = []obdomain.Segment{obdomain.At(100), obdomain.At(201), obdomain.Text(task.Message.Text)}
	const prior = "旧群聊中出现的个人偏好"
	history := []intentdomain.Message{{RowID: 10, MessageID: 20, SenderID: 201, Text: prior}}
	reader := &plannedPreferenceMemoryReader{fakeMemoryReader: &fakeMemoryReader{}}
	runtime, sender := &fakeRuntime{text: "我暂时不知道这位群友喜欢玩什么。"}, &fakeSender{}
	r := newReplier(t, runtime, sender, &fakeRecorder{}, policies)
	r.memory = reader
	if err := r.ExecuteReply(t.Context(), task, history); err != nil {
		t.Fatal(err)
	}
	if runtime.calls != 1 || len(sender.texts) != 1 || len(runtime.req.Messages) != 2 ||
		!runtime.req.DisableTools || runtime.req.AllowMemoryRead || runtime.req.AllowMemoryWrite ||
		runtime.req.AllowHistoryRead || reader.calls != 0 || reader.callsShared != 0 {
		t.Fatalf("mention-only reply used unverified context or skipped the reply: request=%+v sent=%v", runtime.req, sender.texts)
	}
	if !strings.Contains(runtime.req.Messages[1].Content, task.Message.Text) ||
		strings.Contains(runtime.req.Messages[0].Content, prior) {
		t.Fatalf("unexpected mention-only generation context %+v", runtime.req.Messages)
	}
}

func TestLeisureMaterialCategoryExcludesFoodAndDrinkPredicates(t *testing.T) {
	for predicate, want := range map[string]bool{
		"game": true, "桌游爱好": true, "兴趣": true, "food": false, "drink": false, "美食兴趣": false, "咖啡爱好": false,
	} {
		if got := agentcontracts.MatchesMaterialCategory(memorycontracts.PreferenceLeisure, predicate); got != want {
			t.Errorf("leisure scope for %q = %t, want %t", predicate, got, want)
		}
	}
}

func TestNewQuestionKeepsAuthorizedTopicWithoutTaskBinding(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "治愈之斧任务值得做吗"
	task.IndependentQuestion = true
	m := intentdomain.Message{RowID: 31, MessageID: 51, SenderID: task.Message.SenderID, Text: "GTNH 2.9.0 beta3，我现在在 LV", TopicBackground: true}
	task.ReplyPlan = &intentdomain.ReplyPlan{Action: "new_to_bot", InformationNeeds: []string{"history"}, HistoryMaterials: []intentdomain.ReplyMaterial{{RowID: m.RowID, MessageID: m.MessageID, SenderID: m.SenderID, Role: "topic_background"}}}
	runtime := &fakeRuntime{text: "我需要确认任务成本。"}
	r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	if err := r.ExecuteReply(t.Context(), task, []intentdomain.Message{m, {RowID: 32, MessageID: 52, SenderID: 333, Text: "其他人的进度", TopicBackground: true}}); err != nil {
		t.Fatal(err)
	}
	messages := runtime.req.Messages
	if len(messages) != 3 || !strings.Contains(messages[1].Content, m.Text) || !strings.Contains(messages[2].Content, task.Message.Text) {
		t.Fatalf("unexpected topic selection: %+v", messages)
	}
}

func TestHistoryOnlyPlanLimitsTools(t *testing.T) {
	p := &intentdomain.ReplyPlan{InformationNeeds: []string{"history"}}
	if !historySearchOnly(p) || !planTools(p) {
		t.Fatal("history tool unavailable")
	}
	p.SubjectResolution = intentdomain.SubjectAmbiguous
	if planTools(p) {
		t.Fatal("ambiguous subject granted tools")
	}
}

type impressionFixture struct{ fakeMemoryReader }

func (*impressionFixture) ImpressionSnapshot(_ context.Context, req memorycontracts.ProfileRequest) (memorycontracts.Impression, error) {
	if req.ConversationID != "conv-1" || req.UserID != 200 {
		return memorycontracts.Impression{}, nil
	}
	return memorycontracts.Impression{Text: "对方习惯开门见山", Version: "v1"}, nil
}
func TestReplySocialImpression(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		runtime := &fakeRuntime{text: "好的"}
		policies := enabledGroupPolicy()
		if allowed {
			policies = memoryReadGroupPolicy()
		}
		r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
		r.memory = &impressionFixture{}
		task := groupTaskForAgent()
		task.ReplyPlan = &intentdomain.ReplyPlan{ReplyStyle: intentdomain.ReplyStyleCompleteTask, Action: "answer"}
		if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
			t.Fatal(err)
		}
		messages := runtime.req.Messages
		if len(messages) < 2 || !messages[len(messages)-1].CurrentInbound || strings.Contains(messages[1].Content, "开门见山") != allowed {
			t.Fatal(messages)
		}
	}
}

type personStageReader struct{ *fakeMemoryReader }

func (r personStageReader) RecallPerson(_ context.Context, q memorycontracts.PersonQuery) (memorycontracts.PersonResult, error) {
	if q.TriggerID != 238 {
		return memorycontracts.PersonResult{}, nil
	}
	return memorycontracts.PersonResult{UserID: 201, Version: "test", Resolution: "name", Values: []memorycontracts.PersonValue{{Category: "游戏：GTNH：游戏阶段", Value: "我在lv时期"}}}, nil
}

func TestStageRecallWhenIntentUnavailable(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.RowID, task.Message.Text = 238, "nagi 你知道群友 free 的游戏玩到什么阶段了吗？"
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
	task.ReplyPlan.ReadOnlyFallback = true
	task.ReplyPlan.InformationNeeds = []string{"history"}
	task.ReplyPath = task.ReplyPlan.Path()
	runtime := &fakeRuntime{text: "他提到过 LV。"}
	sender := &fakeSender{}
	replier := newReplier(t, runtime, sender, &fakeRecorder{}, memoryReadGroupPolicy())
	replier.memory = personStageReader{&fakeMemoryReader{}}
	if err := replier.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 1 || len(runtime.req.Messages) == 0 || !strings.Contains(runtime.req.Messages[0].Content, "我在lv时期") || !runtime.req.DisableTools || runtime.req.AllowMemoryWrite {
		t.Fatal("expected grounded read-only reply")
	}
	if !strings.Contains(runtime.req.Messages[0].Content, `"value":"我在lv时期","evidence_kind":"progress"`) {
		t.Fatal("stage evidence must stay distinct from preferences")
	}
}

func TestGroupAndPersonMemoryRequests(t *testing.T) {
	for _, tc := range []struct {
		name       string
		needs      []string
		wantPerson bool
	}{
		{"mixed", []string{"group_memory", "personal_memory", "task_context"}, true},
		{"resolved", []string{"personal_memory", "group_memory"}, true},
		{"group_only", []string{"group_memory"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := groupTaskForAgent()
			task.Message.RowID, task.Message.Text = 238, "nagi free 的游戏进度和本群的游戏约定是什么？"
			task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
			task.ReplyPlan.InformationNeeds = tc.needs
			if tc.name == "resolved" {
				task.ReplyPlan.SubjectResolution = intentdomain.SubjectResolved
				task.ReplyPlan.MemorySubjects = []intentdomain.MemorySubject{{UserID: 201, Alias: "member_2", Category: "game", EvidenceKind: intentdomain.SubjectMention}}
			}
			task.ReplyPlan.Addressee = "bot"
			task.ReplyPath = task.ReplyPlan.Path()
			group := memorycontracts.Memory{ID: "group-rule", SubjectType: "group", SubjectID: "700", Content: "周六共同开荒", UpdatedAt: time.Now()}
			other := group
			other.ID, other.SubjectID, other.Content = "other-rule", "701", "周日共同开荒"
			reader := &fakeMemoryReader{items: []memorycontracts.Memory{group, other}}
			runtime := &fakeRuntime{text: "收到。"}
			replier := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, memoryReadGroupPolicy())
			replier.memory = struct {
				personStageReader
				replierMemoryDetailReader
			}{personStageReader{reader}, replierMemoryDetailReader{item: group}}
			if err := replier.ExecuteReply(t.Context(), task, nil); err != nil {
				t.Fatal(err)
			}
			if reader.calls != 1 || reader.req.SubjectType != "group" || reader.req.SubjectID != "700" || len(runtime.req.Messages) == 0 {
				t.Fatalf("expected one current-group lookup, got %d", reader.calls)
			}
			prompt := runtime.req.Messages[0].Content
			if strings.Contains(prompt, "我在lv时期") != tc.wantPerson || !strings.Contains(prompt, group.Content) || strings.Contains(prompt, other.Content) {
				t.Fatal("wrong personal or group evidence in prompt")
			}
		})
	}
}

func TestBoundQuestionHistoryForPersonRecall(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "gtnh"
	history := []intentdomain.Message{
		{RowID: 10, MessageID: 20, SenderID: 200, Text: "游戏玩到什么阶段了？"},
		{RowID: 11, MessageID: 21, SenderID: 300, Text: "别人的问题"},
		{RowID: 12, MessageID: 22, SenderID: 100, Text: "哪款游戏？"},
		{RowID: 13, MessageID: 23, SenderID: 100, Text: "其他回复"},
		{RowID: 14, MessageID: 24, SenderID: 200, Text: "我指的是另一款游戏"},
	}
	task.ReplyPlan = &intentdomain.ReplyPlan{
		Binding: &intentdomain.GroupTurnBinding{SourceRowID: 10, ReplyRowID: 12},
		TaskMaterials: []intentdomain.ReplyMaterial{
			{RowID: 10, MessageID: 20, SenderID: 200, Role: "original_request"},
			{RowID: 11, MessageID: 21, SenderID: 300, Role: "supplement"},
			{RowID: 12, MessageID: 22, SenderID: 100, Role: "delivered_reply"},
			{RowID: 13, MessageID: 23, SenderID: 100, Role: "delivered_reply"},
			{RowID: 14, MessageID: 24, SenderID: 200, Role: "correction"},
		},
	}
	got := agentcontracts.BoundQuestionHistory(task, plannedHistory(task, history))
	if len(got) != 3 || got[0].RowID != 10 || got[1].RowID != 12 || got[2].RowID != 14 {
		t.Fatalf("unexpected task context: %+v", got)
	}
	task.ReplyPlan.Binding = nil
	if len(agentcontracts.BoundQuestionHistory(task, history)) != 0 {
		t.Fatal("unbound question inherited history")
	}
}

type topicProbe struct{ calls int }

func (s *topicProbe) SelectTopics(context.Context, memorycontracts.TopicQuery) memorycontracts.TopicMatch {
	s.calls++
	return memorycontracts.TopicMatch{MatchedName: "free", Context: "基地使用小发电机", Subject: 201, Category: "game", Proof: memorycontracts.TopicProof{Version: "topic", IDs: []int64{205}}}
}

func (*topicProbe) RestoreTopics(context.Context, memorycontracts.ProfileRequest, memorycontracts.TopicProof) (string, error) {
	return "基地使用小发电机", nil
}

func TestOrdinaryGroupQuestionSkipsTopicSelection(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.RowID, task.Message.Text = 238, "nagi，如何反转数组？"
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
	task.ReplyPlan.InformationNeeds = nil
	task.ReplyPlan.Addressee = "bot"
	task.ReplyPath = task.ReplyPlan.Path()
	policies := memoryReadGroupPolicy()
	k := scopeKey(100, "group", 700)
	p := policies[k]
	p.AllowHistoryRead = true
	policies[k] = p
	runtime := &fakeRuntime{text: "可以从两端交换元素。"}
	replier := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
	replier.memory = personStageReader{&fakeMemoryReader{}}
	selector := new(topicProbe)
	replier.topics = selector
	replier.budget = func(context.Context, intentdomain.Task) ReplyLimits {
		return ReplyLimits{Available: 16000, Meter: contextbudget.For("gpt-4o"), Config: contextbudget.Default()}
	}
	ctx := memorycontracts.WithTopicRound(t.Context())
	if err := replier.ExecuteReply(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	if selector.calls != 0 || len(runtime.req.Messages) == 0 {
		t.Fatalf("topic calls=%d, generated messages=%d", selector.calls, len(runtime.req.Messages))
	}
}

func TestTopicFollowupWithoutPersonKeywords(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.RowID, task.Message.Text = 238, "nagi free 那边还得手摇吗？"
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
	task.ReplyPlan.InformationNeeds = []string{"group_memory"}
	task.ReplyPlan.Addressee = "bot"
	task.ReplyPath = task.ReplyPlan.Path()
	policies := memoryReadGroupPolicy()
	k := scopeKey(100, "group", 700)
	p := policies[k]
	p.AllowHistoryRead = true
	policies[k] = p
	runtime := &fakeRuntime{text: "他提到过小发电机。"}
	replier := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
	replier.memory = personStageReader{&fakeMemoryReader{}}
	selector := new(topicProbe)
	replier.topics = selector
	replier.budget = func(context.Context, intentdomain.Task) ReplyLimits {
		return ReplyLimits{Available: 16000, Meter: contextbudget.For("gpt-4o"), Config: contextbudget.Default()}
	}
	ctx := memorycontracts.WithTopicRound(t.Context())
	if err := replier.ExecuteReply(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	var prompt strings.Builder
	for _, m := range runtime.req.Messages {
		prompt.WriteString(m.Content)
	}
	if selector.calls != 1 || !strings.Contains(prompt.String(), `"free" 是已核实的群友昵称`) || !strings.Contains(prompt.String(), "小发电机") || !strings.Contains(prompt.String(), "我在lv时期") || !runtime.req.DisableTools {
		t.Fatal("expected shared topic and verified person stage")
	}
}

func TestDirectedGroupQuestionCanReadWithoutClassifierToolPrediction(t *testing.T) {
	task := groupTaskForAgent()
	task.ReplyParticipation = true
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
	task.ReplyPlan.Action = "new_to_bot"
	task.Message.Text = "最新版本有哪些变化？"
	policies := enabledGroupPolicy()
	for key, p := range policies {
		p.ToolPermissions = map[string]bool{"web.search": true}
		policies[key] = p
	}
	runtime := &fakeRuntime{text: "无法确认最新版本。"}
	r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
	if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if runtime.req.PlainReply || runtime.req.DisableTools || !runtime.req.ResourceToolsOnly || runtime.req.AllowMemoryWrite {
		t.Fatal("expected read-only generation")
	}
}

func TestProactiveLookupRequiresLiveGrantAndEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		send bool
	}{
		{"success", true}, {"image", true}, {"image_only", false}, {"image_denied", false}, {"no_permission", false}, {"no_result", false}, {"failed", false}, {"toggle", false}, {"skip", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := groupTaskForAgent()
			task.ReplyParticipation = true
			task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationOptional, SocialIntent: "open_lookup", Addressee: "group", Action: "to_group", ReplyStyle: intentdomain.ReplyStyleAnswerQuestion, CapabilityNeeds: []string{"tool"}, ProactiveVersion: 7, PolicyVersion: 3}
			policies := enabledGroupPolicy()
			key := scopeKey(100, "group", 700)
			p := policies[key]
			p.Enabled, p.AllowHistoryRead, p.StoreMessages, p.AllowProactive = true, true, true, true
			p.ReplyMode, p.ProactiveVersion, p.Version = scopedomain.ModeIntentBased, 7, 3
			p.ToolPermissions = map[string]bool{"web.search": true, "qq.reply.current": true, "proactive.web.search": tc.name != "no_permission"}
			policies[key] = p
			runtime := &fakeRuntime{text: "气象台预计明天有雨。", toolRuns: []agentcontracts.ToolRun{{ToolID: "web.search", Status: "ok", Bytes: 32}}}
			switch tc.name {
			case "no_result":
				runtime.toolRuns = nil
			case "failed":
				runtime.toolRuns[0].Status = "failed"
			case "toggle":
				runtime.onRun = func(agentcontracts.Request) { p.ProactiveVersion += 2; policies[key] = p }
			case "skip":
				runtime.text = "NAGI_SKIP"
			}
			sender := &fakeSender{}
			r := newReplier(t, runtime, sender, &fakeRecorder{}, policies)
			if strings.HasPrefix(tc.name, "image") {
				p.ToolPermissions["proactive.media"] = tc.name != "image_denied"
				task.Message.Text = "联网查Secret官方最新版本"
				task.Segments = []obdomain.Segment{obdomain.Image("private")}
				if tc.name != "image_only" {
					task.Segments = append(task.Segments, obdomain.Text("联网查Linux官方最新版本"))
				}
				r.media = &replyMediaFixture{result: []media.Part{{Base64: "YWJj"}}}
			}
			if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
				t.Fatal(err)
			}
			if tc.name == "image" && (runtime.req.PublicSearchQuery != "Linux 官方 最新版本" || !runtime.req.PermissionOverrides["web.search"]) {
				t.Fatal("expected independent public text query")
			}
			if (len(sender.group) > 0) != tc.send || tc.name == "no_permission" && runtime.calls != 0 {
				t.Fatalf("sent=%d calls=%d", len(sender.group), runtime.calls)
			}
			if runtime.calls > 0 && (!runtime.req.ResourceToolsOnly || !runtime.req.Proactive || runtime.req.AllowMemoryWrite || runtime.req.OnText != nil || runtime.req.OnDraft != nil) {
				t.Fatal("unsafe proactive execution")
			}
		})
	}
}

func TestProactiveMediaAndMaterialsFailClosed(t *testing.T) {
	task := groupTaskForAgent()
	p := enabledGroupPolicy()[scopeKey(100, "group", 700)]
	p.Enabled, p.StoreMessages, p.AllowHistoryRead, p.AllowProactive, p.AllowMemoryRead = true, true, true, true, true
	p.ReplyMode = scopedomain.ModeIntentBased
	p.ToolPermissions = map[string]bool{"qq.reply.current": true, "proactive.media": true, "proactive.history": true, "proactive.group_memory": true}
	task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationOptional, SocialIntent: "open_help", CapabilityNeeds: []string{"media"}}
	task.Segments = []obdomain.Segment{obdomain.Image("source")}
	if image, ok := proactiveMedia(task, p); !image || !ok {
		t.Fatal("authorized image was unavailable")
	}
	task.Segments = append(task.Segments, task.Segments[0])
	if _, ok := proactiveMedia(task, p); ok {
		t.Fatal("extra image exceeded budget")
	}
	task.Segments = []obdomain.Segment{{Type: obdomain.SegRecord, Data: map[string]string{}}}
	if _, ok := proactiveMedia(task, p); ok {
		t.Fatal("unverified voice")
	}
	task.Segments[0].Data[media.TranscriptMarker] = "true"
	if _, ok := proactiveMedia(task, p); !ok {
		t.Fatal("verified voice was unavailable")
	}
	task.ReplyPlan.CapabilityNeeds = nil
	result := agentcontracts.Result{Text: "answer"}
	for _, need := range []string{"history", "group_memory"} {
		task.ReplyPlan.InformationNeeds = []string{need}
		if !task.ReplyPlan.ProactiveReadsAllowed(p, 700, 200) || task.ReplyPlan.ProactiveReadsAllowed(p, 701, 200) {
			t.Fatal("wrong scope")
		}
		if proactiveAbstention(task.ReplyPlan, result, agentcontracts.ReplyMaterials{}, nil, "") == "" {
			t.Fatal("missing evidence")
		}
		data := agentcontracts.ReplyMaterials{Subjects: []agentcontracts.ReplySubjectMaterials{{Values: []agentcontracts.ReplyMaterialValue{{Value: "source"}}}}}
		if reason := proactiveAbstention(task.ReplyPlan, result, data, []intentdomain.Message{{Text: "source"}}, ""); reason != "" {
			t.Fatal(reason)
		}
	}
}

func TestBoundQuestionKeepsOnlyAuthorizedReadTools(t *testing.T) {
	for _, action := range []string{"follow_up", "answer", "revise"} {
		for _, permission := range []string{"web.search", "system.time.read", "history.search", "memory.search", ""} {
			t.Run(action+"/"+permission, func(t *testing.T) {
				task := groupTaskForAgent()
				task.ReplyParticipation = true
				task.Message.Text = "那再核实一下呢？"
				task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, &intentdomain.GroupParticipationResult{Status: "complete", Action: action + "@t2", CandidateBound: true, Binding: &intentdomain.GroupTurnBinding{Version: 1}, InformationNeeds: []string{"task_context"}})
				policies := enabledGroupPolicy()
				for k, p := range policies {
					p.AllowMemoryRead, p.AllowHistoryRead = true, true
					p.ToolPermissions = map[string]bool{permission: true}
					policies[k] = p
				}
				rt := &fakeRuntime{text: "目前无法核实。"}
				r := newReplier(t, rt, &fakeSender{}, &fakeRecorder{}, policies)
				if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
					t.Fatal(err)
				}
				allowed := permission != ""
				if rt.calls != 1 || rt.req.ResourceToolsOnly != allowed || rt.req.DisableTools == allowed || allowed && rt.req.AllowMemoryWrite {
					t.Fatalf("calls=%d resources=%v disabled=%v", rt.calls, rt.req.ResourceToolsOnly, rt.req.DisableTools)
				}
			})
		}
	}
}

func TestOpenHelpDiscoversOneAuthorizedSource(t *testing.T) {
	for _, id := range []string{"web.search", "history.search", "memory.search"} {
		for _, mode := range []string{"ok", "empty", "revoked", "multiple", "pair", "pair_denied"} {
			t.Run(id+"/"+mode, func(t *testing.T) {
				task := groupTaskForAgent()
				task.ReplyParticipation = true
				task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationOptional, SocialIntent: "open_help", Addressee: "group", Action: "to_group", ReplyStyle: intentdomain.ReplyStyleAnswerQuestion}
				policies := enabledGroupPolicy()
				key := scopeKey(100, "group", 700)
				p := policies[key]
				p.Enabled, p.StoreMessages, p.AllowHistoryRead, p.AllowMemoryRead, p.AllowProactive = true, true, true, true, true
				p.ReplyMode = scopedomain.ModeIntentBased
				grant := "proactive." + agentcontracts.ProactiveSource(id)
				p.ToolPermissions = map[string]bool{id: true, grant: true, "qq.reply.current": true}
				policies[key] = p
				rt := &fakeRuntime{text: "会议改到周五。", toolRuns: []agentcontracts.ToolRun{{ToolID: id, Status: "ok", Bytes: 25}}}
				switch mode {
				case "empty":
					rt.toolRuns[0].Bytes = 0
				case "revoked":
					rt.onRun = func(agentcontracts.Request) { p.ToolPermissions[grant] = false; policies[key] = p }
				case "pair", "pair_denied":
					other := "history.search"
					if id == other {
						other = "memory.search"
					}
					p.ToolPermissions[other] = true
					p.ToolPermissions["proactive."+agentcontracts.ProactiveSource(other)] = mode == "pair"
					rt.toolRuns = append(rt.toolRuns, agentcontracts.ToolRun{ToolID: other, Status: "ok", Bytes: 15})
				case "multiple":
					rt.toolRuns = append(rt.toolRuns, rt.toolRuns[0])
				}
				sender := &fakeSender{}
				r := newReplier(t, rt, sender, &fakeRecorder{}, policies)
				if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
					t.Fatal(err)
				}
				if !rt.req.ProactiveDiscovery || !rt.req.ResourceToolsOnly || rt.req.DisableTools || rt.req.AllowMemoryWrite || rt.req.OnText != nil || (len(sender.group) == 1) != (mode == "ok" || mode == "pair" && id != "web.search") {
					t.Fatalf("discovery=%v sent=%d", rt.req.ProactiveDiscovery, len(sender.group))
				}
			})
		}
	}
}

func TestBoundReplyOnlyOpensQuotedImage(t *testing.T) {
	for _, quote := range []bool{false, true} {
		task := groupTaskForAgent()
		task.ReplyParticipation = true
		task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
		task.ReplyPlan.InformationNeeds = []string{"task_context"}
		task.Segments = []obdomain.Segment{obdomain.Text("继续说明")}
		if quote {
			task.Segments = append([]obdomain.Segment{obdomain.Reply(873)}, task.Segments...)
		}
		task.Message.Segments = task.Segments
		history := []intentdomain.Message{}
		for _, id := range []int64{873, 874} {
			history = append(history, intentdomain.Message{MessageID: id, SenderID: 200, Text: "说明", Segments: []obdomain.Segment{obdomain.Image("stale")}})
			task.ReplyPlan.HistoryMaterials = append(task.ReplyPlan.HistoryMaterials, intentdomain.ReplyMaterial{MessageID: id, SenderID: 200, Role: "quoted_message"})
		}
		policies := enabledGroupPolicy()
		for key, p := range policies {
			p.ToolPermissions = map[string]bool{"web.search": true, "qq.reply.current": true}
			policies[key] = p
		}
		rt := &fakeRuntime{text: "收到"}
		r := newReplier(t, rt, &fakeSender{msgID: 1}, &fakeRecorder{}, policies)
		reader := &replyMediaFixture{}
		r.media = reader
		r.historyImages = func(_ context.Context, _ int64, _, _ string, _, id int64) ([]obdomain.Segment, error) {
			if !quote || id != 873 {
				t.Fatalf("unexpected image %d", id)
			}
			return []obdomain.Segment{obdomain.Image("verified")}, nil
		}
		if err := r.ExecuteReply(t.Context(), task, history); err != nil {
			t.Fatal(err)
		}
		if (len(reader.imageFiles) > 0) != quote || rt.req.PermissionOverrides["web.search"] == quote {
			t.Fatalf("quote=%v files=%v web=%v", quote, reader.imageFiles, rt.req.PermissionOverrides["web.search"])
		}
	}
}

func TestDirectedImageFailureRequestsText(t *testing.T) {
	task := groupTaskForAgent()
	task.ReplyParticipation = true
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
	task.Segments = []obdomain.Segment{obdomain.Image("current")}
	rt := &fakeRuntime{text: "请补充文字。"}
	r := newReplier(t, rt, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	r.media = &replyMediaFixture{onImage: func(string) error { return errors.New("unsupported format") }}
	if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if rt.calls != 1 || !rt.req.DisableTools || !strings.Contains(rt.req.Messages[0].Content, "附件解析失败") {
		t.Fatal("missing clarification")
	}
}

func TestGeneralTopicDoesNotSelectPersonalEvidence(t *testing.T) {
	task := groupTaskForAgent()
	task.ReplyParticipation = true
	task.Message.RowID, task.Message.Text = 238, "这个游戏的供电怎么解决？"
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, nil)
	task.ReplyPlan.InformationNeeds = []string{"task_context"}
	policies := memoryReadGroupPolicy()
	for key, p := range policies {
		p.ToolPermissions = map[string]bool{"memory.search": true}
		policies[key] = p
	}
	rt := &fakeRuntime{text: "要看设备功率。"}
	r := newReplier(t, rt, &fakeSender{}, &fakeRecorder{}, policies)
	r.memory = personStageReader{&fakeMemoryReader{}}
	if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if !rt.req.ResourceToolsOnly || rt.req.DisableTools || strings.Contains(rt.req.Messages[0].Content, "我在lv时期") {
		t.Fatal("topic triggered personal recall")
	}
}

func TestGroupQuestionReadTools(t *testing.T) {
	for _, tc := range []struct {
		text          string
		plain, public bool
	}{
		{"用一句话说明什么是素数。", true, false},
		{"哈希表是什么意思？", true, false},
		{"算一下 56 除以 7", true, false},
		{"请联网查一下私有仓库的版本", false, false},
		{"请联网查一下 Linux 官方最新稳定版本号。", false, true},
		{"请联网查一下群里提到的发布会。", false, false},
		{"请联网查事件经过并告诉我官方解释。", false, false},
		{"请联网查 https://example.org 的官方公告", false, false},
		{"你知道我喜欢吃什么吗？", false, false},
		{"什么是我们群的暗号？", false, false},
		{"今天的天气怎么样？", false, false},
		{"那再查一下呢？", false, false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			task := groupTaskForAgent()
			task.ReplyParticipation = true
			task.Message.Text = tc.text
			task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationRequired, ReplyStyle: intentdomain.ReplyStyleAnswerQuestion, InformationNeeds: []string{"task_context"}}
			policies := enabledGroupPolicy()
			for _, p := range policies {
				p.ToolPermissions["web.search"] = true
			}
			rt := &fakeRuntime{text: "测试"}
			if err := newReplier(t, rt, &fakeSender{}, &fakeRecorder{}, policies).ExecuteReply(t.Context(), task, nil); err != nil {
				t.Fatal(err)
			}
			if rt.calls != 1 || rt.req.PlainReply != tc.plain || rt.req.DisableTools != tc.plain || (rt.req.PublicSearchQuery != "") != tc.public || rt.req.ResourceToolsOnly == tc.plain {
				t.Fatalf("plain=%v public=%v tools=%v", rt.req.PlainReply, rt.req.PublicSearchQuery != "", rt.req.ResourceToolsOnly)
			}
			if tc.public && rt.req.PublicSearchQuery != "Linux 官方 最新稳定版本号" {
				t.Fatal("identity appended to search input")
			}
			task.ReplyPlan.CapabilityNeeds = []string{"media"}
			if plain, public := narrowReadTools(task); plain || public != "" {
				t.Fatal("media lost")
			}
		})
	}
}

func TestDeniedReleaseSearchDoesNotFallbackToPrivateTools(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "请联网查询 Example 官方最新版本。"
	task.ReplyParticipation = true
	task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationRequired, ReplyStyle: intentdomain.ReplyStyleAnswerQuestion}
	policies := memoryReadGroupPolicy()
	for _, p := range policies {
		p.ToolPermissions["web.search"] = false
		p.ToolPermissions["memory.search"] = true
	}
	rt := &fakeRuntime{text: "无法核实。"}
	if err := newReplier(t, rt, &fakeSender{}, &fakeRecorder{}, policies).ExecuteReply(t.Context(), task, nil); err != nil {
		t.Fatal(err)
	}
	if rt.calls != 1 || !rt.req.DisableTools || rt.req.ResourceToolsOnly || rt.req.PublicSearchQuery != "" {
		t.Fatal("unexpected search fallback")
	}
}

func TestPartialAnswerRequiresNewEvidence(t *testing.T) {
	plan := &intentdomain.ReplyPlan{SocialIntent: "open_help_partial", TaskMaterials: []intentdomain.ReplyMaterial{{MessageID: 112, SenderID: 20, Role: "partial_answer"}}}
	history := []intentdomain.Message{{MessageID: 112, SenderID: 20, Text: "先创建项目。"}}
	for _, tc := range []struct {
		answer string
		count  int
		want   string
	}{{"先创建项目！", 1, "no_increment"}, {"再打包", 0, "partial_missing"}, {"再打包", 1, ""}} {
		if got := proactiveAbstention(plan, agentcontracts.Result{Text: tc.answer}, agentcontracts.ReplyMaterials{}, history[:tc.count], ""); got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
}

func TestStreamValidatesFirstCompleteParagraphOnce(t *testing.T) {
	for _, separator := range []string{"\n\n", "\r\n\r\n"} {
		first := "先把需要打印的单元格选中，然后设置打印区域。"
		second := "再核对预览中的页数。"
		sender := &fakeSender{msgID: 7}
		runtime := &fakeRuntime{text: first + separator + second}
		runtime.onRun = func(req agentcontracts.Request) {
			for _, r := range first + separator {
				if err := req.OnText(string(r)); err != nil {
					t.Fatal(err)
				}
			}
			if len(sender.texts) != 0 {
				t.Fatal("second paragraph has not started")
			}
			for _, r := range second {
				if err := req.OnText(string(r)); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(sender.texts, []string{first}) {
				t.Fatal("missing early paragraph")
			}
		}
		task := groupTaskForAgent()
		task.ReplyPath = intentdomain.ReplyPathOrdinary
		r := newReplierWithLedger(t, runtime, sender, &fakeRecorder{}, enabledGroupPolicy(), &fakeLedger{})
		if err := r.ExecuteReply(t.Context(), task, nil); err != nil || !slices.Equal(sender.texts, []string{first, second}) {
			t.Fatalf("unexpected delivery %q: %v", sender.texts, err)
		}
	}
}

func TestOpenHelpUsesOnlyVerifiedSameGroupPreference(t *testing.T) {
	for _, mode := range []string{"allowed", "denied", "missing", "revoked", "combined"} {
		t.Run(mode, func(t *testing.T) {
			task := groupTaskForAgent()
			task.Message.RowID = 77
			task.ReplyParticipation = true
			task.Segments = []obdomain.Segment{obdomain.Text("大家知道"), obdomain.At(201), obdomain.Text("喜欢吃什么？")}
			task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationOptional, Action: "to_group", Addressee: "group", SocialIntent: "open_help", InformationNeeds: []string{"personal_memory"}, SubjectResolution: intentdomain.SubjectResolved, MemorySubjects: []intentdomain.MemorySubject{{UserID: 201, Alias: "member_2", Category: "food", EvidenceKind: intentdomain.SubjectMention, OriginalEvidenceKind: intentdomain.SubjectMention, EvidenceRowID: 77, EvidenceTriggerRowID: 77, EvidenceMessageID: task.Message.MessageID, EvidenceTriggerMessageID: task.Message.MessageID}}}
			policies := memoryReadGroupPolicy()
			for key, p := range policies {
				p.Enabled, p.AllowHistoryRead, p.StoreMessages, p.AllowProactive = true, true, true, true
				p.ReplyMode = scopedomain.ModeIntentBased
				p.ToolPermissions = map[string]bool{"qq.reply.current": true, "proactive.personal_memory": mode != "denied", "proactive.web.search": true, "web.search": true}
				policies[key] = p
			}
			if mode == "combined" {
				task.ReplyPlan.CapabilityNeeds = []string{"tool"}
			}
			reader := &plannedPreferenceMemoryReader{fakeMemoryReader: &fakeMemoryReader{}}
			if mode != "missing" {
				reader.shared = memorycontracts.SharedPreferenceResult{Items: []memorycontracts.SharedPreference{{UserID: 201, Category: "food", Value: "合成松果点心", ID: "verified-fixture", FactVersion: 1, SourceMessageID: 37, AuthorizationEventID: 100, VerificationVersion: 1}}, Statuses: []memorycontracts.SharedPreferenceStatus{{UserID: 201, Category: "food", Reason: "matched"}}}
			}
			rt := &fakeRuntime{text: "他提到过合成松果点心。"}
			if mode == "revoked" {
				rt.onRun = func(agentcontracts.Request) { reader.validate = func() error { return memorycontracts.ErrReadChanged } }
			}
			sender := &fakeSender{}
			r := newReplier(t, rt, sender, &fakeRecorder{}, policies)
			r.memory = reader
			if err := r.ExecuteReply(t.Context(), task, nil); err != nil {
				t.Fatal(err)
			}
			if (len(sender.group) == 1) != (mode == "allowed") || (reader.callsShared == 1) != (mode != "denied" && mode != "combined") || reader.calls != 0 || rt.calls > 0 && !rt.req.DisableTools {
				t.Fatalf("sent=%d shared=%d other=%d runtime=%d", len(sender.group), reader.callsShared, reader.calls, rt.calls)
			}
		})
	}
}

func TestPlainReplyEffortRequiresStandaloneTurn(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "什么是栈？"
	plan := intentdomain.ReplyPlan{Participation: intentdomain.ParticipationRequired, ReplyStyle: intentdomain.ReplyStyleAnswerQuestion}
	for _, tc := range []struct {
		name   string
		change func(*intentdomain.ReplyPlan)
	}{
		{"optional", func(p *intentdomain.ReplyPlan) { p.Participation = intentdomain.ParticipationOptional }},
		{"bound", func(p *intentdomain.ReplyPlan) { p.Binding = &intentdomain.GroupTurnBinding{} }},
		{"memory", func(p *intentdomain.ReplyPlan) { p.InformationNeeds = []string{"personal_memory"} }},
		{"history", func(p *intentdomain.ReplyPlan) { p.InformationNeeds = []string{"history"} }},
		{"tool", func(p *intentdomain.ReplyPlan) { p.CapabilityNeeds = []string{"tool"} }},
		{"media", func(p *intentdomain.ReplyPlan) { p.CapabilityNeeds = []string{"media"} }},
		{"fallback", func(p *intentdomain.ReplyPlan) { p.ReadOnlyFallback = true }},
	} {
		p := plan
		tc.change(&p)
		task.ReplyPlan = &p
		if UsePlainReplyEffort(task) {
			t.Errorf("unexpected plain effort for %s", tc.name)
		}
	}
	task.ReplyPlan = &plan
	task.Message.Text = "计算 123456 乘以 654321"
	if UsePlainReplyEffort(task) {
		t.Fatal("calculation lost default reasoning")
	}
	plan.Action = "direct_social"
	plan.ReplyStyle = intentdomain.ReplyStyleCasualChat
	task.Message.Text = "晚安！"
	if !UsePlainReplyEffort(task) {
		t.Fatal("short social reply missed profile")
	}
	task.Kind = "private"
	if UsePlainReplyEffort(task) {
		t.Fatal("private reply inherited group override")
	}
}

func TestGroupFollowUpRejectsStaleBackground(t *testing.T) {
	task := groupTaskForAgent()
	task.Segments = []obdomain.Segment{obdomain.Text("看看这个呢"), {Type: obdomain.SegImage}}
	task.Message.Text = "看看这个呢"
	task.ReplyPlan = &intentdomain.ReplyPlan{Action: "follow_up", InformationNeeds: []string{"task_context"}, DigestText: "无关摘要"}
	var history []intentdomain.Message
	for id := int64(1); id <= 103; id++ {
		m := intentdomain.Message{RowID: id, MessageID: 500 + id, SenderID: task.Message.SenderID, TopicBackground: id < 102, Text: "无关背景"}
		role := "topic_background"
		switch id {
		case 102:
			m.Text, role = "上一问", "original_request"
		case 103:
			m.Text, role, m.SenderID = "上次答复", "delivered_reply", task.BotID
		}
		material := intentdomain.ReplyMaterial{RowID: id, MessageID: m.MessageID, SenderID: m.SenderID, Role: role}
		if m.TopicBackground {
			task.ReplyPlan.HistoryMaterials = append(task.ReplyPlan.HistoryMaterials, material)
		} else {
			task.ReplyPlan.TaskMaterials = append(task.ReplyPlan.TaskMaterials, material)
		}
		history = append(history, m)
	}
	runtime := &fakeRuntime{text: "看到了。"}
	r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	if err := r.ExecuteReply(t.Context(), task, history); err != nil {
		t.Fatal(err)
	}
	got := runtime.req.Messages
	if len(got) != 4 || !strings.Contains(got[1].Content, "上一问") || !strings.Contains(got[2].Content, "上次答复") || !strings.Contains(got[3].Content, task.Message.Text) {
		t.Fatalf("reply context: %+v", got)
	}
}

func TestSharedImageKeepsOnlyDeliveredComment(t *testing.T) {
	task := groupTaskForAgent()
	task.Message.Text = "[CQ:image,file=private-ref]"
	task.Segments = []obdomain.Segment{obdomain.Image("current")}
	task.ReplyParticipation = true
	task.ReplyPlan = intentdomain.PlanReply(intentdomain.DecisionReply, &intentdomain.GroupParticipationResult{Status: "complete", Action: "direct_social", TaskMaterials: []intentdomain.ReplyMaterial{{RowID: 12, MessageID: 42, SenderID: 100, Role: "image_reaction"}}})
	rt := &fakeRuntime{text: "这回睡着啦。"}
	adapter := &replyMediaFixture{result: []media.Part{{Text: "图片"}}}
	r := newReplier(t, rt, &fakeSender{}, &fakeRecorder{}, enabledGroupPolicy())
	r.media = adapter
	history := []intentdomain.Message{{RowID: 11, MessageID: 41, SenderID: 200, Segments: []obdomain.Segment{obdomain.Image("previous")}}, {RowID: 12, MessageID: 42, SenderID: 100, Text: "刚吃完。"}}
	if err := r.ExecuteReply(t.Context(), task, history); err != nil {
		t.Fatal(err)
	}
	m := rt.req.Messages
	if !slices.Equal(adapter.imageFiles, []string{"current"}) || len(m) != 3 || !strings.Contains(m[1].Content, "刚吃完") || strings.Contains(m[2].Content, "private-ref") || !strings.Contains(m[0].Content, "简短接话") || !rt.req.DisableTools {
		t.Fatalf("unexpected sharing request %+v", m)
	}
}
