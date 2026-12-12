//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	rt "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	ac "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	ad "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	ai "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ii "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obd "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	oa "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	od "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pa "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	pc "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/google/uuid"
)

func e4LedgerQuery(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("e4-ledger.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(script)
	sql = sql[strings.Index(sql, "SELECT jsonb_build_object"):strings.LastIndex(sql, ";\nCOMMIT")]
	return strings.ReplaceAll(strings.ReplaceAll(sql, ":'audit_run'", "$1"), ":'decision_run'", "$2")
}

func TestE4LedgerBindsPublicToolReceipt(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cr, err := ci.NewRepo(pool)
	must(err)
	ar, err := ai.NewAIRecorder(pool)
	must(err)
	dr, err := ii.NewDecisionsRepo(pool)
	must(err)
	outbound, err := oi.NewRepo(pool)
	must(err)
	ledger, err := oa.NewCoordinator(outbound)
	must(err)
	_, err = observability.Setup(ctx, observability.Config{ExportRawContent: true}, slog.Default())
	must(err)
	t.Cleanup(func() { _, _ = observability.Setup(ctx, observability.Config{}, slog.Default()) })

	bot, target := int64(7009124), time.Now().UnixNano()%1000000000+1
	created, err := cr.Ingest(ctx, cd.IngestInput{BotID: bot, Kind: cd.KindGroup, TargetID: target, PlatformMessageID: target, SenderID: 11, Text: "fixture"})
	must(err)
	claim := dbtest.Claim(t, pool, created.JobID)
	audit, err := ar.StartRun(ctx, ad.AIRun{OperationID: fmt.Sprintf("job:%d:claim:%s", created.JobID, claim), JobID: created.JobID, BotID: bot, ConversationID: created.ConversationID})
	must(err)
	root, err := ar.RecordEvent(ctx, ad.AIEvent{RunID: audit.ID, OperationID: "worker.process", Stage: "worker.process",
		Input: []byte(fmt.Sprintf(`{"job_id":%d,"conversation_id":%q,"message_id":%d,"scope_type":"group","target_id":%d}`, created.JobID, created.ConversationID, created.MessageID, target))})
	must(err)
	ctx = ac.WithRun(ctx, ar, audit.ID)
	task := id.Task{JobID: created.JobID, BotID: bot, ConversationID: created.ConversationID, ClaimToken: claim}
	run, _, err := dr.StartDecisionRun(ctx, task)
	must(err)
	decision, err := ac.StartEvent(ctx, "intent.decision", nil)
	must(err)
	must(dr.RecordDecisionRun(ctx, task.JobID, id.FinalDecision{Decision: id.DecisionReply, RunID: run, Snapshot: &id.DecisionSnapshot{
		Version: id.SnapshotVersion, RunID: run, Input: id.SnapshotInput{WorkerAuditRunID: audit.ID, IntentAsked: true},
		Classification: id.Classification{SemanticV3: &id.SemanticV3Result{Status: "complete"}},
	}}, claim))
	must(ac.FinishEvent(ctx, decision, "succeeded", "", map[string]any{"decision": map[string]string{"RunID": run, "Decision": "reply"}}))

	permissions := map[string]bool{rt.Permission: true}
	scope := pa.Scope{JobID: task.JobID, BotID: bot, ConversationID: task.ConversationID, ClaimToken: claim, Kind: "group", TargetID: target, Permissions: permissions}
	const receipt = -777
	provider := builtin.NewPublicProvider(builtin.PublicOptions{Send: func(call context.Context, command obd.PublicCommand) (pc.SendReceipt, error) {
		return rt.SendPublic(call, rt.Options{Ledger: ledger, Limits: od.Limits{MaxMessages: 3}}, command, func(_ context.Context, c obd.PublicCommand) (obd.PublicResult, error) {
			if kind, dest := rt.TargetOf(c); kind != "group" || dest != target {
				t.Fatal("tool did not resolve the source target")
			}
			return obd.PublicResult{MessageID: receipt, Data: map[string]any{"message_id": receipt}}, nil
		})
	}})
	tools, err := provider.Tools(ctx)
	must(err)
	var send pc.RegisteredTool
	for _, tool := range tools {
		if tool.Descriptor.ID == rt.ToolID {
			send = tool
			break
		}
	}
	if send.Invoke == nil {
		t.Fatal("public send tool missing")
	}
	_, err = pa.Guard(scope, send.Descriptor, send.Invoke)(pa.WithToolCallID(ctx, "fixture-call"), `{"message":"private-fixture"}`)
	must(err)
	must(ac.FinishEvent(ctx, &root, "done", "", nil))
	must(ar.FinishRun(ctx, audit.ID, "done", ""))
	must(cr.CompleteJob(ctx, task.JobID, claim))

	var eventID string
	must(pool.QueryRow(ctx, `SELECT id FROM ai_audit_events WHERE run_id=$1 AND stage='tool.execute'`, audit.ID).Scan(&eventID))
	sql := e4LedgerQuery(t)
	assertProof := func(want string) {
		t.Helper()
		var encoded string
		must(pool.QueryRow(ctx, sql, audit.ID, run).Scan(&encoded))
		var row struct {
			Outbox []struct{ ToolAuditEventID string }
		}
		must(json.Unmarshal([]byte(encoded), &row))
		if len(row.Outbox) == 0 || row.Outbox[0].ToolAuditEventID != want || strings.Contains(encoded, "private-fixture") {
			t.Fatalf("unexpected receipt proof: %+v", row)
		}
	}
	exec := func(query string, params ...any) { _, err := pool.Exec(ctx, query, params...); must(err) }
	assertProof(eventID)
	for _, tc := range []struct{ name, change, restore string }{
		{"wrong target", `UPDATE agent_outbound_messages SET target_id=target_id+1 WHERE job_id=$1`, `UPDATE agent_outbound_messages SET target_id=target_id-1 WHERE job_id=$1`},
		{"wrong action", `UPDATE agent_outbound_messages SET action='send_group_msg' WHERE job_id=$1`, `UPDATE agent_outbound_messages SET action='send_msg' WHERE job_id=$1`},
		{"wrong claim", `UPDATE agent_outbound_messages SET claim_token=gen_random_uuid() WHERE job_id=$1`, `UPDATE agent_outbound_messages o SET claim_token=r.claim_token FROM intent_decision_runs r WHERE o.job_id=$1 AND r.job_id=o.job_id`},
		{"wrong slot", `UPDATE agent_outbound_messages SET tool_call_id='arbitrary' WHERE job_id=$1`, ""},
		{"unknown outbound", `UPDATE agent_outbound_messages SET status='unknown' WHERE job_id=$1`, `UPDATE agent_outbound_messages SET status='sent' WHERE job_id=$1`},
		{"failed outbound", `UPDATE agent_outbound_messages SET status='failed' WHERE job_id=$1`, `UPDATE agent_outbound_messages SET status='sent' WHERE job_id=$1`},
		{"wrong sequence", `UPDATE agent_outbound_messages SET sequence=2 WHERE job_id=$1`, `UPDATE agent_outbound_messages SET sequence=1 WHERE job_id=$1`},
		{"wrong receipt", `UPDATE agent_outbound_messages SET platform_message_id=-778 WHERE job_id=$1`, `UPDATE agent_outbound_messages SET platform_message_id=-777 WHERE job_id=$1`},
		{"zero receipt", `UPDATE agent_outbound_messages SET platform_message_id=0 WHERE job_id=$1`, `UPDATE agent_outbound_messages SET platform_message_id=-777 WHERE job_id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var slot string
			must(pool.QueryRow(ctx, `SELECT tool_call_id FROM agent_outbound_messages WHERE job_id=$1`, task.JobID).Scan(&slot))
			exec(tc.change, task.JobID)
			assertProof("")
			if tc.restore == "" {
				exec(`UPDATE agent_outbound_messages SET tool_call_id=$2 WHERE job_id=$1`, task.JobID, slot)
			} else {
				exec(tc.restore, task.JobID)
			}
			assertProof(eventID)
		})
	}
	var originalOutput string
	must(pool.QueryRow(ctx, `SELECT output::text FROM ai_audit_events WHERE id=$1`, eventID).Scan(&originalOutput))
	for _, tc := range []struct{ name, change string }{
		{"other tool", `input=jsonb_set(input,'{tool}','"qq.send_group_msg"')`},
		{"failed event", `status='failed'`},
		{"redacted result", `output=output-'result'`},
		{"unknown result", `output=jsonb_set(output,'{result}',to_jsonb('{"sequence":1,"status":"unknown","data":{"message_id":-777}}'::text))`},
		{"ambiguous receipt", `output=jsonb_set(output,'{result}',to_jsonb('{"sequence":2,"sequence":1,"status":"sent","data":{"message_id":-777}}'::text))`},
		{"wrong run", `run_id=gen_random_uuid()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(`UPDATE ai_audit_events SET `+tc.change+` WHERE id=$1`, eventID)
			assertProof("")
			exec(`UPDATE ai_audit_events SET run_id=$2,status='succeeded',input=jsonb_set(input,'{tool}','"qq.send_msg"'),output=$3::jsonb WHERE id=$1`, eventID, audit.ID, originalOutput)
			assertProof(eventID)
		})
	}
	extra, err := ac.StartEvent(ctx, "tool.execute", map[string]string{"tool": "qq.send_msg"})
	must(err)
	assertProof("")
	must(ar.FinishEvent(ctx, extra.ID, "succeeded", "", []byte(originalOutput)))
	assertProof("")
	exec(`DELETE FROM ai_audit_events WHERE id=$1`, extra.ID)
	assertProof(eventID)
	exec(`INSERT INTO agent_outbound_messages(id,job_id,bot_id,conversation_id,claim_token,sequence,text_content,status)
		SELECT gen_random_uuid(),job_id,bot_id,conversation_id,claim_token,2,'fixture','cancelled' FROM agent_outbound_messages WHERE job_id=$1`, task.JobID)
	assertProof("")
}

func TestE4LedgerBindsRealRepositoryRecords(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cr, err := ci.NewRepo(pool)
	must(err)
	const bot int64 = 7009123
	scopeID := time.Now().UnixNano()%1000000000 + 1
	created, err := cr.Ingest(ctx, cd.IngestInput{BotID: bot, Kind: cd.KindGroup, TargetID: scopeID, PlatformMessageID: scopeID, SenderID: 11, Text: "fixture"})
	must(err)
	claim := dbtest.Claim(t, pool, created.JobID)
	task := id.Task{JobID: created.JobID, BotID: bot, ConversationID: created.ConversationID, ClaimToken: claim}
	ar, err := ai.NewAIRecorder(pool)
	must(err)
	trace := strings.ReplaceAll(uuid.NewString(), "-", "")
	audit, err := ar.StartRun(ctx, ad.AIRun{OperationID: uuid.NewString(), JobID: task.JobID, BotID: bot, ConversationID: task.ConversationID, TraceID: trace})
	must(err)
	dr, err := ii.NewDecisionsRepo(pool)
	must(err)
	run, _, err := dr.StartDecisionRun(ctx, task)
	must(err)
	var arrival time.Time
	must(pool.QueryRow(ctx, "SELECT created_at FROM messages WHERE id=$1", created.MessageID).Scan(&arrival))
	task.Kind = "group"
	task.Message = id.Message{RowID: created.MessageID, SenderID: 11, CreatedAt: arrival}
	focus := id.FocusTurn{MessageID: 9, OutboundID: "private-ledger-id", OwnerSenderID: 11, Text: "private-test-content", SentAt: arrival.Add(-time.Minute)}
	snapshot := &id.DecisionSnapshot{Version: id.SnapshotVersion, RunID: run,
		Input: id.SnapshotInput{Task: task, Now: arrival.Add(time.Second), WorkerAuditRunID: audit.ID, IntentAsked: true, SemanticV3: true,
			Policy: sd.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: sd.ModeIntentBased}, Focus: &focus, FocusCandidates: []id.FocusTurn{{}, focus}},
		Classification: id.Classification{Available: true, SemanticV3: &id.SemanticV3Result{Status: "complete", FocusEvidenceBound: true, Prediction: id.SemanticV3Prediction{SchemaVersion: id.SemanticV3Schema, Target: id.TargetSelfAgent, FocusRelation: id.FocusRelationFollowup, FocusCandidateID: "f2"}}}}
	must(dr.RecordDecisionRun(ctx, task.JobID, id.FinalDecision{Decision: id.DecisionReply, RunID: run, Provider: "fixture", Model: "fixture", Snapshot: snapshot}, claim))
	ev, err := ar.RecordEvent(ctx, ad.AIEvent{RunID: audit.ID, OperationID: uuid.NewString(), Stage: "intent.decision"})
	must(err)
	must(ar.FinishEvent(ctx, ev.ID, "succeeded", "", []byte(fmt.Sprintf(`{"decision":{"RunID":%q,"Decision":"reply"}}`, run))))
	ob, err := oi.NewRepo(pool)
	must(err)
	rec, err := ob.Reserve(ctx, od.ReserveInput{JobID: task.JobID, ClaimToken: claim, BotID: bot, ConversationID: task.ConversationID, RunID: fmt.Sprintf("job-%d", task.JobID), ToolCallID: "final", Text: "fixture", Limits: od.Limits{MaxMessages: 3, MaxCharsPerMessage: 100, MaxTotalChars: 300}})
	must(err)
	must(ob.MarkSending(ctx, rec.ID, claim))
	must(ob.Settle(ctx, rec.ID, oa.Outcome{Status: od.StatusSent, PlatformMessageID: 777}, claim))
	must(cr.CompleteJob(ctx, task.JobID, claim))
	sql := e4LedgerQuery(t)
	var encoded string
	must(pool.QueryRow(ctx, sql, audit.ID, run).Scan(&encoded))
	var row struct {
		TraceID, Decision, Target, JobState string
		Outbox                              []struct {
			Status, Slot string
			PlatformID   int64
		}
	}
	must(json.Unmarshal([]byte(encoded), &row))
	if row.TraceID != trace || row.Decision != "reply" || row.Target != "self_agent" || row.JobState != "done" || len(row.Outbox) != 1 || row.Outbox[0].PlatformID != 777 || row.Outbox[0].Status != "sent" || row.Outbox[0].Slot != "final" {
		t.Fatalf("unexpected joined row: %+v", row)
	}
	assertSlots := func(wantRaw, wantBound any) {
		t.Helper()
		must(pool.QueryRow(ctx, sql, audit.ID, run).Scan(&encoded))
		var row map[string]any
		must(json.Unmarshal([]byte(encoded), &row))
		if row["focusCandidateId"] != wantRaw || row["selectedFocusId"] != wantBound || strings.Contains(encoded, "private-") {
			t.Fatalf("got raw=%v selected=%v, want %v/%v", row["focusCandidateId"], row["selectedFocusId"], wantRaw, wantBound)
		}
	}
	patch := func(set string) {
		_, err := pool.Exec(ctx, "UPDATE intent_decision_snapshots SET "+set+" WHERE run_id=$1", run)
		must(err)
	}
	assertSlots("f2", "f2")
	var originalInput, originalSemantic string
	must(pool.QueryRow(ctx, "SELECT input::text, semantic::text FROM intent_decision_snapshots WHERE run_id=$1", run).Scan(&originalInput, &originalSemantic))
	reset := func() {
		_, err := pool.Exec(ctx, "UPDATE intent_decision_snapshots SET input=$2::jsonb, semantic=$3::jsonb WHERE run_id=$1", run, originalInput, originalSemantic)
		must(err)
	}
	jsonTime := func(at time.Time) string { return fmt.Sprintf("'%q'", at.UTC().Format(time.RFC3339Nano)) }
	focusTime := func(field string, at time.Time) string {
		return fmt.Sprintf("input=jsonb_set(jsonb_set(input,'{Focus,%s}',%s),'{FocusCandidates,1,%s}',%s)", field, jsonTime(at), field, jsonTime(at))
	}
	for _, tt := range []struct{ name, set string }{
		{"disabled", `input=jsonb_set(input,'{Policy,Enabled}','false')`},
		{"no storage", `input=jsonb_set(input,'{Policy,StoreMessages}','false')`},
		{"no history", `input=jsonb_set(input,'{Policy,AllowHistoryRead}','false')`},
		{"observe only", `input=jsonb_set(input,'{Policy,ReplyMode}','"observe_only"')`},
		{"mention only", `input=jsonb_set(input,'{Policy,ReplyMode}','"mention_only"')`},
		{"private", `input=jsonb_set(input,'{Task,Kind}','"private"')`},
		{"wrong owner", `input=jsonb_set(jsonb_set(input,'{Focus,OwnerSenderID}','12'),'{FocusCandidates,1,OwnerSenderID}','12')`},
		{"wrong current sender", `input=jsonb_set(input,'{Task,Message,SenderID}','12')`},
		{"wrong current message", `input=jsonb_set(input,'{Task,Message,RowID}','0')`},
		{"wrong current arrival", `input=jsonb_set(input,'{Task,Message,CreatedAt}',` + jsonTime(arrival.Add(-time.Nanosecond)) + `)`},
		{"missing clock", `input=input-'Now'`},
		{"zero clock", `input=jsonb_set(input,'{Now}','"0001-01-01T00:00:00Z"')`},
		{"malformed clock", `input=jsonb_set(input,'{Now}','"2026-02-31T10:00:00Z"')`},
		{"decision before arrival", `input=jsonb_set(input,'{Now}',` + jsonTime(arrival.Add(-time.Nanosecond)) + `)`},
		{"sent after arrival", focusTime("SentAt", arrival.Add(time.Nanosecond))},
		{"outside the focus lifetime", `input=jsonb_set(input,'{Now}',` + jsonTime(focus.SentAt.Add(5*time.Minute+time.Nanosecond)) + `)`},
		{"at expiry", focusTime("ExpiresAt", snapshot.Input.Now)},
		{"at hard deadline", focusTime("HardDeadline", snapshot.Input.Now)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			patch(tt.set)
			assertSlots("f2", nil)
			reset()
		})
	}
	patch(focusTime("HardDeadline", snapshot.Input.Now.Add(10*time.Minute)))
	patch(`input=jsonb_set(input,'{Now}',` + jsonTime(focus.SentAt.Add(10*time.Minute)) + `)`)
	assertSlots("f2", "f2")
	patch(`input=jsonb_set(input,'{Now}',` + jsonTime(focus.SentAt.Add(10*time.Minute+time.Nanosecond)) + `)`)
	assertSlots("f2", nil)
	reset()
	patch(`semantic=jsonb_set(semantic,'{SemanticV3,issues}','[]')`)
	assertSlots("f2", "f2")
	for _, malformed := range []string{`null`, `false`, `"target"`, `{"target":true}`, `["target",1]`, `[["target"]]`, `[null]`} {
		patch(`semantic=jsonb_set(semantic,'{SemanticV3,issues}','` + malformed + `')`)
		assertSlots(nil, nil)
		var observed map[string]any
		must(json.Unmarshal([]byte(encoded), &observed))
		if _, ok := observed["issues"]; ok {
			t.Fatalf("malformed issues %s projected as %v", malformed, observed["issues"])
		}
	}
	reset()
	assertWindow := func(want string) {
		t.Helper()
		must(pool.QueryRow(ctx, sql, audit.ID, run).Scan(&encoded))
		var row map[string]any
		must(json.Unmarshal([]byte(encoded), &row))
		got, exists := row["semanticV3Window"]
		var expected any
		if want != "" {
			must(json.Unmarshal([]byte(want), &expected))
		}
		if exists != (want != "") || exists && !reflect.DeepEqual(got, expected) {
			t.Fatalf("window = %s, want %s", got, want)
		}
	}
	assertWindow("")
	patch(`semantic=jsonb_set(semantic,'{SemanticV3Window}','{"schema_version":"intent-semantic-v3","outcome":"answered","trigger_id":"m5","truncated":false,"text":"private-message","candidates":[{"id":"f2","source_id":"m1","reply_id":"m2","platform_id":"private-id"},{"id":"f3","source_id":"m3","reply_id":"m4"}]}')`)
	assertWindow(`{"outcome": "answered", "truncated": false, "candidates": [{"id": "f2", "reply_id": "m2", "source_id": "m1"}, {"id": "f3", "reply_id": "m4", "source_id": "m3"}], "trigger_id": "m5", "schema_version": "intent-semantic-v3"}`)
	patch(`semantic=jsonb_set(semantic,'{SemanticV3Window,candidates}','[]')`)
	assertWindow(`{"outcome": "answered", "truncated": false, "candidates": [], "trigger_id": "m5", "schema_version": "intent-semantic-v3"}`)
	patch(`semantic=jsonb_set(semantic,'{SemanticV3Window,candidates}','[null]')`)
	assertWindow("")
	patch(`input=input-'IntentAsked', semantic=jsonb_set(jsonb_set(semantic,'{ExternalRequests}','0'),'{SemanticV3Window,candidates}','[]')`)
	assertWindow("")
	assertSlots(nil, "f2")
	var reused map[string]any
	must(json.Unmarshal([]byte(encoded), &reused))
	for _, field := range []string{"target", "focusRelation", "focusCandidateId", "issues"} {
		if _, exists := reused[field]; exists {
			t.Fatalf("reused classification supplied %s", field)
		}
	}
	if reused["semanticStatus"] != "skipped" || reused["lastRequests"] != float64(0) {
		t.Fatalf("unexpected no-dispatch projection: %v", reused)
	}
	reset()
	patch(`input=jsonb_set(input,'{Focus,OutboundID}','"different"')`)
	assertSlots("f2", nil)
	patch(`input=input-'Focus',semantic=semantic#-'{SemanticV3,focus_evidence_bound}'`)
	assertSlots("f2", "")
	patch(`semantic=jsonb_set(semantic#-'{SemanticV3,prediction,focus_candidate_id}','{SemanticV3,prediction,focus_relation}','"none"')`)
	assertSlots("", "")
	patch(`semantic=jsonb_set(jsonb_set(semantic,'{SemanticV3,status}','"partial"'),'{SemanticV3,issues}','["focus_candidate_id"]')`)
	assertSlots(nil, nil)
	patch(`semantic=(semantic#-'{SemanticV3,issues}')#-'{SemanticV3,prediction,schema_version}'`)
	assertSlots(nil, nil)
	if err := pool.QueryRow(ctx, sql, uuid.NewString(), run).Scan(&encoded); err == nil {
		t.Fatal("unrelated audit joined")
	}
}
