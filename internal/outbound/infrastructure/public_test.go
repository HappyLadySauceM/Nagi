//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	oc "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	pc "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"io/fs"
	"strings"
	"testing"
	"time"

	rt "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	pa "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
)

func TestPublicSendSharesBudgetDeduplicatesAndRecordsTarget(t *testing.T) {
	f := newLedgerFixture(t)
	ctx := context.Background()
	coordinator, _ := application.NewCoordinator(f.repo)
	limits := domain.Limits{MaxMessages: 2, MaxCharsPerMessage: 10, MaxTotalChars: 10, StopAfterFailure: true}
	// Reserve a current reply first: the public tool must share its budget.
	// 先预留当前会话回复，标准工具必须共享这份预算。
	first := f.reserve(t, "a", limits)
	_, err := application.Deliver(ctx, f.repo, first.ID, func(context.Context) (int64, error) { return -1, nil }, f.claim)
	if err != nil {
		t.Fatal(err)
	}
	scope := pa.Scope{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Kind: "group", TargetID: 1, Permissions: map[string]bool{"qq.reply.current": true, "qq.cross_conversation": true, "qq.content.media": true}}
	f.grantScope(t, "private", int64(f.botID+50))
	ctx = pa.WithToolCallID(pa.WithScope(ctx, scope), "public-one")
	c := ob.PublicCommand{Name: ob.ActionSendPrivate, UserID: ob.UserID(f.botID + 50), Segments: []ob.Segment{ob.Text("你好"), {Type: ob.SegImage, Data: map[string]string{"file": "a.jpg"}}}}
	calls := 0
	send := func(context.Context, ob.PublicCommand) (ob.PublicResult, error) {
		calls++
		return ob.PublicResult{Data: map[string]any{"message_id": -22}, MessageID: -22}, nil
	}
	opts := rt.Options{Ledger: coordinator, Limits: limits}
	for i := 0; i < 2; i++ {
		result, err := rt.SendPublic(ctx, opts, c, send)
		if err != nil || result.MessageID != -22 || result.Sequence != 2 || result.Status != "sent" {
			t.Fatalf("send %d: %+v %v", i, result, err)
		}
	}
	if calls != 1 {
		t.Fatalf("duplicate sends: %d", calls)
	}
	var messages, chars int
	if err := f.pool.QueryRow(ctx, "SELECT reserved_messages,reserved_chars FROM agent_run_budgets WHERE job_id=$1", f.jobID).Scan(&messages, &chars); err != nil || messages != 2 || chars != 4 {
		t.Fatalf("budget %d %d %v", messages, chars, err)
	}
	var targetKind, source string
	var targetID int64
	var segments string
	if err := f.pool.QueryRow(ctx, `SELECT c.kind,c.target_id,m.segments::text,o.conversation_id::text FROM messages m JOIN conversations c ON c.id=m.conversation_id JOIN agent_outbound_messages o ON o.id=m.outbound_id WHERE o.job_id=$1 AND o.sequence=2 AND o.tool_call_id LIKE 'explicit:v1:%'`, f.jobID).Scan(&targetKind, &targetID, &segments, &source); err != nil {
		t.Fatal(err)
	}
	if targetKind != "private" || targetID != int64(c.UserID) || source != f.conversationID || !strings.Contains(segments, "image") {
		t.Fatalf("wrong history: %s %d %s %s", targetKind, targetID, source, segments)
	}
	c.UserID++
	if _, err := rt.SendPublic(ctx, opts, c, send); err == nil {
		t.Fatal("same call changed target")
	}
	if _, err := rt.SendPublic(pa.WithToolCallID(ctx, "public-two"), opts, c, send); !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("budget bypass: %v", err)
	}
	if calls != 1 {
		t.Fatal("rejected calls reached platform")
	}
}

func TestPublicAsyncAndTimeoutNeverResend(t *testing.T) {
	for _, async := range []bool{true, false} {
		t.Run(map[bool]string{true: "async", false: "timeout"}[async], func(t *testing.T) {
			f := newLedgerFixture(t)
			coordinator, _ := application.NewCoordinator(f.repo)
			scope := pa.Scope{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Kind: "group", TargetID: 1, Permissions: map[string]bool{"qq.reply.current": true, "qq.cross_conversation": true}}
			ctx := pa.WithToolCallID(pa.WithScope(context.Background(), scope), "call")
			text := "hello"
			c := ob.PublicCommand{Name: ob.ActionSendPrivate, UserID: 22, Text: &text, AutoEscape: true}
			calls := 0
			send := func(context.Context, ob.PublicCommand) (ob.PublicResult, error) {
				calls++
				if async {
					return ob.PublicResult{Async: true, MessageID: 99}, nil
				}
				return ob.PublicResult{}, context.DeadlineExceeded
			}
			opts := rt.Options{Ledger: coordinator, Limits: domain.Limits{MaxMessages: 3, StopAfterFailure: true}}
			for i := 0; i < 2; i++ {
				result, err := rt.SendPublic(ctx, opts, c, send)
				if err != nil || !result.Async {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			}
			if calls != 1 {
				t.Fatalf("retried uncertain delivery: %d", calls)
			}
			rows, err := f.repo.ListByJob(ctx, f.jobID)
			if err != nil || len(rows) != 1 || rows[0].Status != domain.StatusUnknown {
				t.Fatalf("records=%+v err=%v", rows, err)
			}
		})
	}
}

func TestPublicMigrationBackfillsLegacyAndRoundTrips(t *testing.T) {
	f := newLedgerFixture(t)
	ctx := context.Background()
	record := f.reserve(t, "旧记录", domain.Limits{})
	files, err := fs.Glob(migrations.FS, "*public_api_delivery.down.sql")
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	down, _ := fs.ReadFile(migrations.FS, files[0])
	if _, err := f.pool.Exec(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Migrate(context.Background(), f.pool, migrations.FS) })
	for i := 0; i < 2; i++ {
		if _, err := db.Migrate(ctx, f.pool, migrations.FS); err != nil {
			t.Fatal(err)
		}
		var kind, action, payload string
		var target int64
		var chars int
		if err := f.pool.QueryRow(ctx, `SELECT target_kind,target_id,action,payload::text,charge_chars FROM agent_outbound_messages WHERE id=$1`, record.ID).Scan(&kind, &target, &action, &payload, &chars); err != nil {
			t.Fatal(err)
		}
		if kind != "group" || target <= 0 || action != "send_group_msg" || chars != 3 || !strings.Contains(payload, "旧记录") {
			t.Fatalf("backfill %s %d %s %d %s", kind, target, action, chars, payload)
		}
		if i == 0 {
			if _, err := f.pool.Exec(ctx, string(down)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRichPreparedRecoveryRefundsChargedCost(t *testing.T) {
	f := newLedgerFixture(t)
	ctx := context.Background()
	record, err := f.repo.Reserve(ctx, domain.ReserveInput{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Text: "", ChargeChars: 3, Payload: `{"segments":[{"type":"image","data":{"file":"a.jpg"}}]}`, Limits: domain.Limits{MaxMessages: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, "UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.jobID); err != nil {
		t.Fatal(err)
	}
	conversations, _ := conversationinfra.NewRepo(f.pool)
	if err := conversations.RecoverStaleJobs(ctx); err != nil {
		t.Fatal(err)
	}
	var messages, chars int
	var status string
	if err := f.pool.QueryRow(ctx, "SELECT reserved_messages,reserved_chars FROM agent_run_budgets WHERE job_id=$1", f.jobID).Scan(&messages, &chars); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, "SELECT status FROM agent_outbound_messages WHERE id=$1", record.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || chars != 0 || status != "cancelled" {
		t.Fatalf("refund: messages=%d chars=%d status=%s", messages, chars, status)
	}
}

func TestReciprocalCrossConversationSettlement(t *testing.T) {
	f := newLedgerFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var sourceTarget int64
	if err := f.pool.QueryRow(ctx, "SELECT target_id FROM conversations WHERE id=$1", f.conversationID).Scan(&sourceTarget); err != nil {
		t.Fatal(err)
	}
	conversations, _ := conversationinfra.NewRepo(f.pool)
	second, err := conversations.Ingest(ctx, conversationdomain.IngestInput{BotID: f.botID, Kind: conversationdomain.KindGroup, TargetID: sourceTarget + 1, PlatformMessageID: time.Now().UnixNano(), SenderID: f.botID + 1, Text: "second"})
	if err != nil {
		t.Fatal(err)
	}
	defer f.pool.Exec(context.Background(), "DELETE FROM message_jobs WHERE id=$1", second.JobID)
	claim := dbtest.Claim(t, f.pool, second.JobID)
	f.grantScope(t, "group", sourceTarget)
	f.grantScope(t, "group", sourceTarget+1)
	one, err := f.repo.Reserve(ctx, domain.ReserveInput{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Text: "one", TargetKind: "group", TargetID: sourceTarget + 1})
	if err != nil {
		t.Fatal(err)
	}
	two, err := f.repo.Reserve(ctx, domain.ReserveInput{ClaimToken: claim, JobID: second.JobID, BotID: f.botID, ConversationID: second.ConversationID, Text: "two", TargetKind: "group", TargetID: sourceTarget})
	if err != nil {
		t.Fatal(err)
	}
	claimStart := make(chan struct{})
	claimResults := make(chan error, 2)
	for _, record := range []domain.Record{one, two} {
		go func(record domain.Record) {
			<-claimStart
			claimResults <- f.repo.MarkSending(ctx, record.ID, record.ClaimToken)
		}(record)
	}
	close(claimStart)
	for i := 0; i < 2; i++ {
		if err := <-claimResults; err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, record := range []domain.Record{one, two} {
		go func(record domain.Record) {
			<-start
			results <- f.repo.Settle(ctx, record.ID, application.Outcome{Status: domain.StatusSent, PlatformMessageID: -1}, record.ClaimToken)
		}(record)
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE outbound_id IN($1,$2)", one.ID, two.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("history: %d %v", count, err)
	}
}

func TestPublicSendRechecksAuthorizationBeforePlatform(t *testing.T) {
	f := newLedgerFixture(t)
	coordinator, _ := application.NewCoordinator(f.repo)
	scope := pa.Scope{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Kind: "group", TargetID: 1, Permissions: map[string]bool{"qq.reply.current": true, "qq.cross_conversation": true}}
	ctx := pa.WithToolCallID(pa.WithScope(context.Background(), scope), "revoked-call")
	checks, calls := 0, 0
	opts := rt.Options{Ledger: coordinator, Authorize: func(context.Context, pa.Scope) (domain.Limits, error) {
		checks++
		if checks == 2 {
			return domain.Limits{}, pa.Denied("权限已撤销")
		}
		return domain.Limits{MaxMessages: 3}, nil
	}}
	text := "hello"
	_, err := rt.SendPublic(ctx, opts, ob.PublicCommand{Name: ob.ActionSendPrivate, UserID: 22, Text: &text}, func(context.Context, ob.PublicCommand) (ob.PublicResult, error) {
		calls++
		return ob.PublicResult{MessageID: 1}, nil
	})
	if err == nil || checks != 2 || calls != 0 {
		t.Fatalf("checks=%d calls=%d err=%v", checks, calls, err)
	}
	records, err := f.repo.ListByJob(ctx, f.jobID)
	if err != nil || len(records) != 1 || records[0].Status != domain.StatusCancelled {
		t.Fatalf("records=%+v err=%v", records, err)
	}
	var outcome, reason string
	if err := f.pool.QueryRow(ctx, "SELECT COALESCE(delivery_outcome,''),COALESCE(delivery_reason,'') FROM message_jobs WHERE id=$1", f.jobID).Scan(&outcome, &reason); err != nil {
		t.Fatal(err)
	}
	// A refused public send is attributed without blocking the job, so the
	// source conversation can still receive its own reply.
	// 公开发送被拒只记录原因而不阻断任务，来源会话仍可收到自己的回复。
	if outcome != "" || reason != "authorization_revoked" {
		t.Fatalf("refusal not recorded: outcome=%q reason=%q", outcome, reason)
	}
}

// TestSettlementSkipsHistoryForUngovernedTarget keeps outbound text out of a
// target conversation that never enabled history.
// TestSettlementSkipsHistoryForUngovernedTarget 不向未开启留存的目标会话写入出站正文。
func TestSettlementSkipsHistoryForUngovernedTarget(t *testing.T) {
	f := newLedgerFixture(t)
	ctx := context.Background()
	record, err := f.repo.Reserve(ctx, domain.ReserveInput{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Text: "hi", TargetKind: "group", TargetID: 424242, Limits: domain.Limits{MaxMessages: 1, MaxCharsPerMessage: 100, MaxTotalChars: 100}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.MarkSending(ctx, record.ID, f.claim); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Settle(ctx, record.ID, application.Outcome{Status: domain.StatusSent, PlatformMessageID: 7}, f.claim); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE outbound_id=$1", record.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("history written for ungoverned target: %d", count)
	}
}

func TestSendingPermissionMatrixWithLedger(t *testing.T) {
	for _, crossTarget := range []bool{false, true} {
		for _, sending := range []bool{false, true} {
			for _, crossing := range []bool{false, true} {
				t.Run(fmt.Sprintf("targetCross=%v/send=%v/cross=%v", crossTarget, sending, crossing), func(t *testing.T) {
					f := newLedgerFixture(t)
					ctx := context.Background()
					var sourceTarget int64
					if err := f.pool.QueryRow(ctx, "SELECT target_id FROM conversations WHERE id=$1", f.conversationID).Scan(&sourceTarget); err != nil {
						t.Fatal(err)
					}
					coordinator, err := application.NewCoordinator(f.repo)
					if err != nil {
						t.Fatal(err)
					}
					targetKind, targetID := "group", sourceTarget
					if crossTarget {
						targetKind, targetID = "private", f.botID+50
					}
					f.grantScope(t, targetKind, targetID)
					scope := pa.Scope{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Kind: "group", TargetID: sourceTarget, Permissions: map[string]bool{"qq.reply.current": sending, "qq.cross_conversation": crossing}}
					ctx = pa.WithToolCallID(pa.WithScope(ctx, scope), "matrix")
					text := "验证发送权限"
					command := ob.PublicCommand{Name: ob.ActionSendMessage, MessageType: ob.MessageType(targetKind), Text: &text, AutoEscape: true}
					if targetKind == "private" {
						command.UserID = ob.UserID(targetID)
					} else {
						command.GroupID = ob.GroupID(targetID)
					}
					calls := 0
					result, err := rt.SendPublic(ctx, rt.Options{Ledger: coordinator, Limits: domain.Limits{MaxMessages: 3, MaxCharsPerMessage: 100, MaxTotalChars: 300, StopAfterFailure: true}}, command, func(context.Context, ob.PublicCommand) (ob.PublicResult, error) {
						calls++
						return ob.PublicResult{MessageID: 42}, nil
					})
					allowed := sending && (!crossTarget || crossing)
					if (calls == 1) != allowed || (err == nil) != allowed {
						t.Fatalf("allowed=%v calls=%d result=%+v err=%v", allowed, calls, result, err)
					}
					records, err := f.repo.ListByJob(ctx, f.jobID)
					if err != nil {
						t.Fatal(err)
					}
					if allowed {
						if len(records) != 1 || records[0].Status != domain.StatusSent || result.Sequence != 1 {
							t.Fatalf("delivery=%+v receipt=%+v", records, result)
						}
					} else if len(records) != 0 {
						t.Fatal("denied send reserved a delivery")
					}
				})
			}
		}
	}
}

func TestSendToolInteractionFocusMatchesDeliveredText(t *testing.T) {
	f := newLedgerFixture(t)
	ctx := context.Background()
	var target int64
	if err := f.pool.QueryRow(ctx, `SELECT target_id FROM conversations WHERE id=$1`, f.conversationID).Scan(&target); err != nil {
		t.Fatal(err)
	}
	f.grantScope(t, "group", target)
	ledger, err := application.NewCoordinator(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	ctx = pa.WithScope(ctx, pa.Scope{ClaimToken: f.claim, JobID: f.jobID, BotID: f.botID, ConversationID: f.conversationID, Kind: "group", TargetID: target, Permissions: map[string]bool{"qq.reply.current": true}})
	calls := 0
	tools, err := builtin.NewPublicProvider(builtin.PublicOptions{Send: func(call context.Context, command ob.PublicCommand) (pc.SendReceipt, error) {
		return rt.SendPublic(call, rt.Options{Ledger: ledger, Limits: domain.Limits{MaxMessages: 3}}, command, func(_ context.Context, c ob.PublicCommand) (ob.PublicResult, error) {
			calls++
			action, err := c.Action()
			if err != nil {
				t.Fatal(err)
			}
			if _, leaked := action.Params["interaction_focus"]; leaked {
				t.Fatal("metadata sent to platform")
			}
			return ob.PublicResult{MessageID: int64(-10 - calls)}, nil
		})
	}}).Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var send pc.RegisteredTool
	for _, tool := range tools {
		if tool.Descriptor.ID == "qq.send_msg" {
			send = tool
			break
		}
	}
	if _, ok := send.Descriptor.Parameters["interaction_focus"]; !ok {
		t.Fatal("missing model parameter")
	}
	for i, tc := range []struct {
		args, text string
		want       bool
	}{
		{`{"message":[{"type":"text","data":{"text":"请提供日志。"}}],"interaction_focus":{"kind":"material","anchor":"请提供日志。","expected_slots":["日志"]}}`, "请提供日志。", true},
		{`{"message":"你好","interaction_focus":{"kind":"material","anchor":"请提供日志。","expected_slots":["日志"]}}`, "你好", false},
		{`{"message":"早上好"}`, "早上好", false},
	} {
		if _, err := send.Invoke(pa.WithToolCallID(ctx, fmt.Sprint(i)), tc.args); err != nil {
			t.Fatal(err)
		}
		var text string
		var raw []byte
		if err := f.pool.QueryRow(ctx, `SELECT m.text_content,o.payload->'interaction_focus' FROM agent_outbound_messages o JOIN messages m ON m.outbound_id=o.id AND m.platform_message_id=o.platform_message_id WHERE o.job_id=$1 AND o.status='sent' AND o.platform_message_id=$2 AND o.text_content=m.text_content`, f.jobID, -11-i).Scan(&text, &raw); err != nil {
			t.Fatal(err)
		}
		focus, valid := oc.ParseInteractionFocus(raw, text)
		if text != tc.text || valid != tc.want || (!tc.want && raw != nil) || (tc.want && (focus.Kind != "material" || len(focus.ExpectedSlots) != 1 || focus.ExpectedSlots[0] != "日志")) {
			t.Fatalf("text=%q focus=%s", text, json.RawMessage(raw))
		}
	}
	if calls != 3 {
		t.Fatalf("platform sends=%d", calls)
	}
}
