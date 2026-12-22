//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	auditinfra "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	mcpaccess "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pluginapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	plugin "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestConfirmedInteractionProjection(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	jobs, _ := conversationinfra.NewRepo(pool)
	ledger, _ := outboundinfra.NewRepo(pool)
	journal, _ := NewDecisionsRepo(pool)
	bot := time.Now().UnixNano()
	const group, owner, peer = int64(772), int64(773), int64(774)
	var platform int64 = 1000
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, q, args...)
		must(err)
	}
	ingest := func(sender int64, segments ...ob.Segment) conversation.IngestResult {
		t.Helper()
		platform++
		input, err := jobs.Ingest(ctx, conversation.IngestInput{BotID: bot, Kind: conversation.KindGroup, TargetID: group,
			SenderID: sender, PlatformMessageID: platform, Text: "请介绍这个主题", Segments: segments})
		must(err)
		return input
	}
	// Ingest registers the account before policy creation.
	// 先登记账号，再创建作用域策略。
	conv := ingest(peer).ConversationID
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`,
			`DELETE FROM messages WHERE bot_id=$1`, `DELETE FROM conversations WHERE bot_id=$1`,
			`DELETE FROM scope_policies WHERE bot_id=$1`, `DELETE FROM bot_accounts WHERE bot_id=$1`,
		} {
			if _, err := pool.Exec(context.Background(), q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,reply_mode,allow_history_read,store_messages,message_interval_ms) VALUES($1,'group',$2,true,'intent_based',true,true,0)`, bot, group)
	type proof struct {
		input         conversation.IngestResult
		outbound      string
		platform      int64
		extra         string
		extraPlatform int64
	}
	settle := func(input conversation.IngestResult, reason string, status outbound.Status, decisionProof bool, split ...bool) proof {
		t.Helper()
		exec(`INSERT INTO group_topics(id,conversation_id,version,expires_at) VALUES($1,$2,1,clock_timestamp()+interval '1 minute')`, input.MessageID, conv)
		exec(`UPDATE group_topic_routes SET status='resolved' WHERE id=$1`, input.MessageID)
		exec(`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action) VALUES(gen_random_uuid(),$1,$2,1,$2,'opened')`, conv, input.MessageID)
		claim := dbtest.Claim(t, pool, input.JobID)
		task := domain.Task{JobID: input.JobID, ClaimToken: claim, BotID: bot, Kind: "group", ConversationID: conv, TargetID: group, Message: domain.Message{RowID: input.MessageID}}
		if decisionProof {
			run, ok, err := journal.StartDecisionRun(ctx, task)
			if err != nil || !ok {
				t.Fatalf("start run: %v %v", ok, err)
			}
			decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: reason,
				Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, RunID: run, Input: domain.SnapshotInput{Task: task, GenerationEligible: true}}}
			must(journal.RecordDecisionRun(ctx, input.JobID, decision, claim))
			begun, err := journal.BeginDecisionReply(ctx, task, run)
			if err != nil || !begun {
				t.Fatalf("begin reply: %v %v", begun, err)
			}
		}
		divided := len(split) > 0 && split[0]
		slot := "final"
		var firstPayload string
		var sourcePlatform int64
		quoted := func(text string) string {
			t.Helper()
			wire, err := json.Marshal(map[string]any{"message": text,
				"segments": ob.WireSegments([]ob.Segment{ob.Reply(ob.MessageID(sourcePlatform)), ob.Text(text)})})
			must(err)
			return string(wire)
		}
		if divided {
			must(pool.QueryRow(ctx, "SELECT platform_message_id FROM messages WHERE id=$1", input.MessageID).Scan(&sourcePlatform))
			slot, firstPayload = "final:part:1", quoted("答案是三。")
		}
		record, err := ledger.Reserve(ctx, outbound.ReserveInput{BotID: bot, JobID: input.JobID, ClaimToken: claim,
			ConversationID: conv, ToolCallID: slot, Text: "答案是三。", Payload: firstPayload, Limits: outbound.Limits{MaxMessages: 2, MaxCharsPerMessage: 200, MaxTotalChars: 200}})
		must(err)
		must(ledger.MarkSending(ctx, record.ID, claim))
		platform++
		outcome := outboundapp.Outcome{Status: status}
		if status == outbound.StatusSent {
			outcome.PlatformMessageID = platform
		}
		must(ledger.Settle(ctx, record.ID, outcome, claim))
		if status == outbound.StatusSent {
			must(ledger.Settle(ctx, record.ID, outcome, claim))
		}
		var extra string
		var extraPlatform int64
		if divided {
			if wrote, err := journal.ProjectConfirmedInteraction(ctx, record.ID); err != nil || !wrote {
				t.Fatalf("project first segment while job is processing: %v %v", wrote, err)
			}
			firstProbe := ingest(owner, ob.Reply(ob.MessageID(outcome.PlatformMessageID)))
			exec(`UPDATE group_topic_routes SET status='resolved' WHERE id=$1`, firstProbe.MessageID)
			active, err := journal.ActiveInteractions(ctx, contracts.InteractionQuery{BotID: bot, Kind: "group", TargetID: group, ConversationID: conv,
				OwnerSenderID: owner, CurrentMessageRowID: firstProbe.MessageID})
			must(err)
			if len(active) == 0 || len(active[0].CompletedTurns) != 1 || active[0].CompletedTurns[0].OutboundID != record.ID {
				t.Fatalf("first segment unavailable while job still processing: %+v", active)
			}
			part, err := ledger.Reserve(ctx, outbound.ReserveInput{BotID: bot, JobID: input.JobID, ClaimToken: claim,
				ConversationID: conv, ToolCallID: "final:part:2", Text: "这里是第二段。", Payload: quoted("这里是第二段。"), Limits: outbound.Limits{MaxMessages: 2, MaxCharsPerMessage: 200, MaxTotalChars: 200}})
			must(err)
			must(ledger.MarkSending(ctx, part.ID, claim))
			platform++
			must(ledger.Settle(ctx, part.ID, outboundapp.Outcome{Status: outbound.StatusSent, PlatformMessageID: platform}, claim))
			extra, extraPlatform = part.ID, platform
		}
		if status == outbound.StatusSent {
			must(jobs.CompleteJob(ctx, input.JobID, claim))
		} else {
			must(jobs.FailJob(ctx, input.JobID, "delivery_unknown", time.Second, 1, claim))
		}
		return proof{input: input, outbound: record.ID, platform: outcome.PlatformMessageID, extra: extra, extraPlatform: extraPlatform}
	}
	project := func(p proof, want bool) {
		t.Helper()
		if wrote, err := journal.ProjectConfirmedInteraction(ctx, p.outbound); err != nil || wrote != want {
			t.Fatalf("project(%s)=%v/%v want %v", p.outbound, wrote, err, want)
		}
	}
	read := func(current conversation.IngestResult, who int64) []contracts.InteractionSnapshot {
		t.Helper()
		got, err := journal.ActiveInteractions(ctx, contracts.InteractionQuery{BotID: bot, Kind: "group", TargetID: group, ConversationID: conv, OwnerSenderID: who, CurrentMessageRowID: current.MessageID})
		must(err)
		return got
	}
	directed := func(who int64) proof {
		return settle(ingest(who, ob.At(ob.UserID(bot))), domain.ReasonExplicitMention, outbound.StatusSent, true)
	}
	first := directed(owner)
	project(first, true)
	firstProbe := ingest(owner)
	got := read(firstProbe, owner)
	if len(got) != 1 || len(got[0].CompletedTurns) != 1 || got[0].PendingObligations == nil || len(got[0].PendingObligations) != 0 {
		t.Fatalf("ordinary completed turn: %+v", got)
	}
	id := got[0].ID
	if id == first.outbound || id == conv || id == "" || !got[0].OpenedAt.Equal(got[0].LastActivityAt) || got[0].ExpiresAt.Sub(got[0].LastActivityAt) != contracts.InteractionActiveWindow {
		t.Fatalf("independent interaction identity/window: %+v", got[0])
	}
	other := directed(peer)
	project(other, true)
	verifyMentionReferent := func(p proof) {
		t.Helper()
		exec(`UPDATE intent_decision_snapshots s
			SET input=jsonb_set(s.input||'{"GroupParticipation":true,"IntentAsked":true}'::jsonb,
			     '{Task,Message}',jsonb_build_object('RowID',m.id,'SenderID',m.sender_id,'MessageID',m.platform_message_id)),
			    semantic='{"Available":true,"Control":"none","group_participation":{
			        "status":"complete","message_state":"complete","relation":"same_speaker_continuation",
			        "candidate_bound":true,"foreign_mentions_are_referents":true}}'::jsonb
			FROM intent_decisions d JOIN message_jobs j ON j.id=d.job_id JOIN messages m ON m.id=j.incoming_message_id
			WHERE s.decision_id=d.id AND j.id=$1`, p.input.JobID)
	}
	foreign := settle(ingest(peer, ob.Reply(ob.MessageID(first.platform)), ob.At(ob.UserID(owner))), domain.ReasonExplicitMention, outbound.StatusSent, true)
	verifyMentionReferent(foreign)
	project(foreign, false)
	second := settle(ingest(owner, ob.Reply(ob.MessageID(first.platform)), ob.At(ob.UserID(peer))), domain.ReasonExplicitMention, outbound.StatusSent, true)
	project(second, false)
	verifyMentionReferent(second)
	fresh, err := db.Connect(ctx, dbtest.DSN(t), 4)
	must(err)
	t.Cleanup(fresh.Close)
	restarted, _ := NewDecisionsRepo(fresh)
	type result struct {
		wrote bool
		err   error
	}
	results := make(chan result, 8)
	for i := range 8 {
		repo := journal
		if i%2 == 0 {
			repo = restarted
		}
		go func() {
			wrote, err := repo.ProjectConfirmedInteraction(ctx, second.outbound)
			results <- result{wrote, err}
		}()
	}
	writes := 0
	for range 8 {
		r := <-results
		must(r.err)
		if r.wrote {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("concurrent projection writes=%d, want 1", writes)
	}
	project(second, false)
	ownerProbe := ingest(owner)
	got = read(ownerProbe, owner)
	if len(got) != 1 || got[0].ID != id || len(got[0].CompletedTurns) != 2 {
		t.Fatalf("linked different topic: %+v", got)
	}
	for i, want := range []proof{first, second} {
		turn := got[0].CompletedTurns[i]
		if turn.SourceMessageRowID != want.input.MessageID || turn.TopicID == nil || *turn.TopicID != want.input.MessageID ||
			turn.OutboundID != want.outbound || !turn.RepliedAt.After(turn.SourceAt) || turn.ReplyMessageRowID <= turn.SourceMessageRowID {
			t.Fatalf("turn %d: %+v, expected source %d", i, turn, want.input.MessageID)
		}
	}
	if !got[0].LastActivityAt.After(got[0].OpenedAt) || len(read(firstProbe, owner)[0].CompletedTurns) != 1 || len(read(ownerProbe, peer)) != 0 {
		t.Fatal("wrong ordering, future input leakage, or owner impersonation")
	}
	if got := read(ingest(peer), peer); len(got) != 1 || got[0].ID == id || got[0].CompletedTurns[0].OutboundID != other.outbound {
		t.Fatalf("interleaved peer: %+v", got)
	}
	independent := directed(owner)
	project(independent, true)
	got = read(ingest(owner), owner)
	if len(got) != 2 || got[0].ID == id || len(got[0].CompletedTurns) != 1 || got[1].ID != id {
		t.Fatalf("same owner alone joined independent start: %+v", got)
	}
	for _, tc := range []struct {
		name, reason string
		state        outbound.Status
		decision     bool
	}{
		{"unknown", domain.ReasonExplicitMention, outbound.StatusUnknown, true},
		{"no decision proof", domain.ReasonExplicitMention, outbound.StatusSent, false},
		{"ambient reply", "reply_score", outbound.StatusSent, true},
	} {
		p := settle(ingest(owner, ob.At(ob.UserID(bot))), tc.reason, tc.state, tc.decision)
		if wrote, err := journal.ProjectConfirmedInteraction(ctx, p.outbound); wrote || err != nil {
			t.Fatalf("%s: project=%v err=%v", tc.name, wrote, err)
		}
	}
	project(proof{outbound: uuid.NewString()}, false)
	var replyRow int64
	must(pool.QueryRow(ctx, `SELECT id FROM messages WHERE outbound_id=$1`, independent.outbound).Scan(&replyRow))
	exec(`DELETE FROM messages WHERE id=$1`, replyRow)
	project(independent, false)
	if got := read(ingest(owner), owner); len(got) != 1 || got[0].ID != id {
		t.Fatalf("purged reply still visible: %+v", got)
	}
	exec(`UPDATE scope_policies SET allow_history_read=false,version=version+1 WHERE bot_id=$1 AND scope_id=$2`, bot, group)
	if got := read(ownerProbe, owner); len(got) != 0 {
		t.Fatalf("revoked history still visible: %+v", got)
	}
	exec(`UPDATE scope_policies SET allow_history_read=true,version=version+1 WHERE bot_id=$1 AND scope_id=$2`, bot, group)
	if got := read(ownerProbe, owner); len(got) != 0 {
		t.Fatalf("previous policy snapshot revived: %+v", got)
	}

	_, err = observability.Setup(ctx, observability.Config{ExportRawContent: false}, slog.Default())
	must(err)
	audit, err := auditinfra.NewAIRecorder(pool)
	must(err)
	coordinator, err := outboundapp.NewCoordinator(ledger)
	must(err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `DELETE FROM ai_audit_events WHERE run_id IN (SELECT id FROM ai_audit_runs WHERE bot_id=$1)`, bot)
		if err == nil {
			_, err = pool.Exec(context.Background(), `DELETE FROM ai_audit_runs WHERE bot_id=$1`, bot)
		}
		if err != nil {
			t.Error(err)
		}
	})
	var sends int
	sendTool := func(input conversation.IngestResult, reason, toolArgs string) (p proof, runID, eventID string) {
		t.Helper()
		claim := dbtest.Claim(t, pool, input.JobID)
		var senderID, messageID int64
		must(pool.QueryRow(ctx, `SELECT sender_id,platform_message_id FROM messages WHERE id=$1`, input.MessageID).Scan(&senderID, &messageID))
		worker, err := audit.StartRun(ctx, auditdomain.AIRun{OperationID: fmt.Sprintf("job:%d:claim:%s", input.JobID, claim), JobID: input.JobID, BotID: bot, ConversationID: conv})
		must(err)
		root, err := audit.RecordEvent(ctx, auditdomain.AIEvent{RunID: worker.ID, Stage: "worker.process", OperationID: "worker.process",
			Input: []byte(fmt.Sprintf(`{"job_id":%d,"message_id":%d,"conversation_id":%q,"scope_type":"group","target_id":%d,"sender_id":%d}`, input.JobID, input.MessageID, conv, group, senderID))})
		must(err)
		call := auditcontracts.WithRun(ctx, audit, worker.ID)
		task := domain.Task{JobID: input.JobID, ClaimToken: claim, BotID: bot, Kind: "group", ConversationID: conv, TargetID: group,
			Message: domain.Message{RowID: input.MessageID, SenderID: senderID, MessageID: messageID}}
		run, ok, err := journal.StartDecisionRun(call, task)
		if err != nil || !ok {
			t.Fatalf("start run: %v %v", ok, err)
		}
		event, err := auditcontracts.StartEvent(call, "intent.decision", nil)
		must(err)
		snapshot := &domain.DecisionSnapshot{Version: domain.SnapshotVersion, RunID: run,
			Input: domain.SnapshotInput{Task: task, GenerationEligible: true, IntentAsked: true, SemanticV3: true,
				WorkerAuditRunID: worker.ID, CallIdentity: &domain.CallIdentity{BotID: bot, CallName: "Nagi"}},
			Classification: domain.Classification{Available: true, PrimaryScene: "A01", Target: domain.TargetSelfAgent,
				SemanticV3Window: &domain.SemanticV3WindowEvidence{SchemaVersion: domain.SemanticV3Schema, Outcome: "answered", TriggerID: "m1"},
				SemanticV3: &domain.SemanticV3Result{Status: "complete", TriggerEvidenceBound: true,
					Prediction: domain.SemanticV3Prediction{SchemaVersion: domain.SemanticV3Schema, PrimaryScene: "A01", Target: domain.TargetSelfAgent,
						FocusRelation: domain.FocusRelationNone, SpeechAct: "question", ResponseNeed: "required", MessageState: "complete",
						Resolution: "unresolved", Control: domain.ControlNone}}}}
		must(journal.RecordDecisionRun(call, input.JobID, domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: reason, Snapshot: snapshot}, claim))
		must(auditcontracts.FinishEvent(call, event, "succeeded", "", map[string]any{"decision": map[string]string{"RunID": run, "Decision": "reply", "ReasonCode": reason}}))
		begun, err := journal.BeginDecisionReply(call, task, run)
		if err != nil || !begun {
			t.Fatalf("begin reply: %v %v", begun, err)
		}
		platform++
		receipt := -platform
		provider := builtin.NewPublicProvider(builtin.PublicOptions{Send: func(ctx context.Context, command ob.PublicCommand) (plugin.SendReceipt, error) {
			return replytool.SendPublic(ctx, replytool.Options{Ledger: coordinator}, command, func(_ context.Context, sent ob.PublicCommand) (ob.PublicResult, error) {
				if kind, target := replytool.TargetOf(sent); kind != "group" || target != group {
					t.Fatalf("send target %s %d", kind, target)
				}
				sends++
				return ob.PublicResult{MessageID: receipt, Data: map[string]any{"message_id": receipt}}, nil
			})
		}})
		tools, err := provider.Tools(call)
		must(err)
		for _, tool := range tools {
			if tool.Descriptor.ID == replytool.ToolID {
				scope := pluginapp.Scope{BotID: bot, ClaimToken: claim, JobID: input.JobID, ConversationID: conv, Kind: "group", TargetID: group,
					Permissions: map[string]bool{replytool.Permission: true}}
				_, err = pluginapp.Guard(scope, tool.Descriptor, tool.Invoke)(pluginapp.WithToolCallID(call, "fixture-call"), toolArgs)
				must(err)
				break
			}
		}
		must(auditcontracts.FinishEvent(call, &root, "done", "", nil))
		must(audit.FinishRun(call, worker.ID, "done", ""))
		must(jobs.CompleteJob(call, input.JobID, claim))
		var outboundID string
		must(pool.QueryRow(ctx, `SELECT id FROM agent_outbound_messages WHERE job_id=$1 AND status='sent'`, input.JobID).Scan(&outboundID))
		var redactedAndLinked bool
		must(pool.QueryRow(ctx, `SELECT e.id,NOT (e.input ? 'arguments' OR e.output ? 'result') AND e.input->>'outbound_slot'=o.tool_call_id
		  AND e.output->'outbound_receipt' @> jsonb_build_object('sequence',o.sequence,'message_id',o.platform_message_id,'status','sent')
		  FROM ai_audit_events e JOIN agent_outbound_messages o ON o.id=$2 WHERE e.run_id=$1 AND e.stage='tool.execute'`, worker.ID, outboundID).Scan(&eventID, &redactedAndLinked))
		if !redactedAndLinked {
			t.Fatal("redacted audit missing slot/receipt, or exposed raw content")
		}
		return proof{input: input, outbound: outboundID, platform: receipt}, run, eventID
	}
	plain := `{"message":"答案是三。"}`
	askedForMaterial := `{"message":"请提供日志。","interaction_focus":{"kind":"material","anchor":"请提供日志。","expected_slots":["日志"]}}`
	toolRoot, run, event := sendTool(ingest(owner, ob.Text("Nagi，请介绍这个主题")), domain.ReasonSceneDirected, plain)
	var savedInput, savedOutput, savedSemantic string
	must(pool.QueryRow(ctx, `SELECT input::text,output::text FROM ai_audit_events WHERE id=$1`, event).Scan(&savedInput, &savedOutput))
	must(pool.QueryRow(ctx, `SELECT semantic::text FROM intent_decision_snapshots WHERE run_id=$1`, run).Scan(&savedSemantic))
	// A historical raw receipt without a recorded slot is still insufficient.
	exec(`UPDATE ai_audit_events SET input=input-'outbound_slot',output=(output-'outbound_receipt')||jsonb_build_object('result',jsonb_build_object('status','sent','sequence',1,'data',jsonb_build_object('message_id',$2::bigint))::text) WHERE id=$1`, event, toolRoot.platform)
	project(toolRoot, false)
	exec(`UPDATE ai_audit_events SET input=$2::jsonb,output=$3::jsonb||'{"result":"{\"sequence\":1,\"status\":\"unknown\"}"}'::jsonb WHERE id=$1`, event, savedInput, savedOutput)
	project(toolRoot, false)
	exec(`UPDATE ai_audit_events SET output=$2::jsonb WHERE id=$1`, event, savedOutput)
	exec(`INSERT INTO ai_audit_events(id,run_id,operation_id,sequence,stage,input) SELECT gen_random_uuid(),run_id,'extra',99,'tool.execute','{"tool":"qq.send_group_msg"}'::jsonb FROM ai_audit_events WHERE id=$1`, event)
	project(toolRoot, false)
	exec(`DELETE FROM ai_audit_events WHERE operation_id='extra' AND run_id=(SELECT run_id FROM ai_audit_events WHERE id=$1)`, event)
	exec(`UPDATE intent_decision_snapshots SET semantic=semantic #- '{SemanticV3,trigger_evidence_bound}' WHERE run_id=$1`, run)
	project(toolRoot, false)
	exec(`UPDATE intent_decision_snapshots SET semantic=$2::jsonb WHERE run_id=$1`, run, savedSemantic)
	for _, mutation := range []string{
		`input=jsonb_set(input,'{outbound_slot}',to_jsonb('explicit:v1:'||repeat('0',64)))`,
		`output=jsonb_set(output,'{outbound_receipt,sequence}','2')`,
		`output=jsonb_set(output,'{outbound_receipt,message_id}','0')`,
		`output=output-'outbound_receipt'`,
	} {
		exec(`UPDATE ai_audit_events SET `+mutation+` WHERE id=$1`, event)
		project(toolRoot, false)
		exec(`UPDATE ai_audit_events SET input=$2::jsonb,output=$3::jsonb WHERE id=$1`, event, savedInput, savedOutput)
	}
	exec(`UPDATE intent_decision_snapshots SET input=jsonb_set(input,'{CallIdentity,BotID}','0') WHERE run_id=$1`, run)
	project(toolRoot, false)
	exec(`UPDATE intent_decision_snapshots SET input=jsonb_set(input,'{CallIdentity,BotID}',to_jsonb($2::bigint)) WHERE run_id=$1`, run, bot)
	project(toolRoot, true)
	project(toolRoot, false)
	toolReply, _, _ := sendTool(ingest(owner, ob.Reply(ob.MessageID(toolRoot.platform))), domain.ReasonExplicitMention, askedForMaterial)
	project(toolReply, true)
	if got := read(ingest(owner), owner); sends != 2 || len(got) != 1 || len(got[0].CompletedTurns) != 2 ||
		len(got[0].PendingObligations) != 1 || got[0].PendingObligations[0] != "日志" || got[0].ExpiresAt.Sub(got[0].LastActivityAt) != 5*time.Minute || got[0].CompletedTurns[0].OutboundID != toolRoot.outbound || got[0].CompletedTurns[1].OutboundID != toolReply.outbound {
		t.Fatalf("tool interaction (sends=%d): %+v", sends, got)
	}
	split := settle(ingest(owner, ob.At(ob.UserID(bot))), domain.ReasonExplicitMention, outbound.StatusSent, true, true)
	must(restarted.RecoverInteractions(ctx))
	project(proof{outbound: split.extra}, false)
	closedByQuote := settle(ingest(owner, ob.Reply(ob.MessageID(split.extraPlatform))), domain.ReasonExplicitMention, outbound.StatusSent, true)
	project(closedByQuote, true)
	got = read(ingest(owner), owner)
	if len(got) == 0 || len(got[0].CompletedTurns) != 3 || got[0].CompletedTurns[0].SourceMessageRowID != split.input.MessageID ||
		got[0].CompletedTurns[1].SourceMessageRowID != split.input.MessageID || got[0].CompletedTurns[2].OutboundID != closedByQuote.outbound {
		t.Fatalf("second segment failed to bind to the same round: %+v", got)
	}
	var state string
	must(pool.QueryRow(ctx, `SELECT state FROM intent_interaction_turns WHERE source_message_id=$1`, split.input.MessageID).Scan(&state))
	if state != "consumed" {
		t.Fatalf("preceding round state=%s", state)
	}
	var decisionID int64
	must(pool.QueryRow(ctx, `SELECT id FROM intent_decisions WHERE job_id=$1`, closedByQuote.input.JobID).Scan(&decisionID))
	changes, err := restarted.InteractionChanges(ctx, decisionID)
	must(err)
	if len(changes) != 3 || changes[0].State != "claimed" || changes[0].OwnerSenderID != owner ||
		changes[1].State != "consumed" || changes[1].OutboundID != closedByQuote.outbound || changes[2].State != "open" {
		t.Fatalf("decision-specific interaction evidence: %+v", changes)
	}

	failed := settle(ingest(owner, ob.Reply(ob.MessageID(closedByQuote.platform))), domain.ReasonExplicitMention, outbound.StatusFailed, true)
	must(restarted.RecoverInteractions(ctx))
	must(pool.QueryRow(ctx, `SELECT state FROM intent_interaction_turns WHERE source_message_id=$1`, closedByQuote.input.MessageID).Scan(&state))
	if state != "open" {
		t.Fatalf("confirmed failure did not release its claim: state=%s job=%d", state, failed.input.JobID)
	}
	unknown := settle(ingest(owner, ob.Reply(ob.MessageID(closedByQuote.platform))), domain.ReasonExplicitMention, outbound.StatusUnknown, true)
	must(restarted.RecoverInteractions(ctx))
	var claimJob int64
	must(pool.QueryRow(ctx, `SELECT state,claim_job_id FROM intent_interaction_turns WHERE source_message_id=$1`, closedByQuote.input.MessageID).Scan(&state, &claimJob))
	if state != "frozen" || claimJob != unknown.input.JobID {
		t.Fatalf("unknown delivery did not freeze its claim: state=%s job=%d", state, claimJob)
	}

	expired := directed(peer)
	project(expired, true)
	exec(`UPDATE intent_interactions SET last_activity_at=clock_timestamp()-interval '31 minutes' WHERE current_source_message_id=$1`, expired.input.MessageID)
	must(restarted.RecoverInteractions(ctx))
	must(pool.QueryRow(ctx, `SELECT i.state FROM intent_interactions i WHERE i.current_source_message_id=$1`, expired.input.MessageID).Scan(&state))
	if state != "expired" {
		t.Fatalf("inactive task left interaction %s", state)
	}
	stopInput := ingest(owner, ob.At(ob.UserID(bot)), ob.Text("停止"))
	stopClaim := dbtest.Claim(t, pool, stopInput.JobID)
	stopTask := domain.Task{JobID: stopInput.JobID, ClaimToken: stopClaim, BotID: bot, Kind: "group", ConversationID: conv, TargetID: group, Message: domain.Message{RowID: stopInput.MessageID}}
	stopRun, started, err := journal.StartDecisionRun(ctx, stopTask)
	if err != nil || !started {
		t.Fatalf("start stop decision: %v %v", started, err)
	}
	must(journal.RecordDecisionRun(ctx, stopTask.JobID, domain.FinalDecision{RunID: stopRun, Decision: domain.DecisionSilent,
		ReasonCode: domain.ReasonStopRequested, Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, RunID: stopRun,
			Input: domain.SnapshotInput{Task: stopTask}}}, stopClaim))
	must(pool.QueryRow(ctx, `SELECT i.state FROM intent_interactions i WHERE i.current_source_message_id=$1`, closedByQuote.input.MessageID).Scan(&state))
	if state != "closed" {
		t.Fatalf("stop left a frozen interaction %s", state)
	}

}

func TestDialogueReceiptsKeepConversationAndTaskIndependent(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	jobs, _ := conversationinfra.NewRepo(pool)
	ledger, _ := outboundinfra.NewRepo(pool)
	coordinator, _ := outboundapp.NewCoordinator(ledger)
	journal, _ := NewDecisionsRepo(pool)
	ledger.SetInteractionLifecycle(journal.CheckInteractionDelivery, func(ctx context.Context, id string) {
		if _, err := journal.ProjectConfirmedInteraction(ctx, id); err != nil {
			t.Error(err)
		}
	})
	bot := time.Now().UnixNano()
	const group, owner, peer = int64(200), int64(201), int64(202)
	var platform int64 = -1000
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, q, args...)
		must(err)
	}
	exec(`INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`,
			`DELETE FROM messages WHERE bot_id=$1`, `DELETE FROM conversations WHERE bot_id=$1`,
			`DELETE FROM scope_policies WHERE bot_id=$1`, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`,
			`DELETE FROM send_scope_selections WHERE bot_id=$1`, `DELETE FROM bot_accounts WHERE bot_id=$1`,
		} {
			if _, err := pool.Exec(context.Background(), q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,reply_mode,allow_history_read,store_messages,message_interval_ms)
 VALUES($1,'group',$2,true,'intent_based',true,true,0),($1,'private',0,true,'intent_based',true,true,0)`, bot, group)
	ingest := func(kind string, target, sender int64, body string) domain.Task {
		t.Helper()
		platform--
		res, err := jobs.Ingest(ctx, conversation.IngestInput{BotID: bot, Kind: conversation.Kind(kind),
			TargetID: target, SenderID: sender, PlatformMessageID: platform, Text: body, Segments: []ob.Segment{ob.Text(body)}})
		must(err)
		if kind == "group" {
			exec(`UPDATE group_topic_routes SET status='unrelated' WHERE id=$1`, res.MessageID)
		}
		return domain.Task{BotID: bot, ConversationID: res.ConversationID, Kind: kind, TargetID: target, JobID: res.JobID,
			Message: domain.Message{RowID: res.MessageID, MessageID: platform, SenderID: sender}}
	}
	decision := func(task domain.Task, p domain.GroupParticipationResult, action domain.Decision, reason string) (domain.Task, string) {
		t.Helper()
		task.ClaimToken = dbtest.Claim(t, pool, task.JobID)
		run, ok, err := journal.StartDecisionRun(ctx, task)
		if err != nil || !ok {
			t.Fatalf("start decision: %v %v", ok, err)
		}
		p.Status, p.MessageState, p.DialogueVersion = "complete", domain.MessageStateComplete, domain.DialogueVersion
		if p.Addressee == "" {
			p.Addressee = "bot"
		}
		var policyVersion, proactiveVersion int64
		var allowProactive bool
		must(pool.QueryRow(ctx, `SELECT version,proactive_version,allow_proactive FROM scope_policies WHERE bot_id=$1 AND scope_type=$2 AND scope_id IN ($3,0) ORDER BY scope_id DESC LIMIT 1`,
			task.BotID, task.Kind, task.TargetID).Scan(&policyVersion, &proactiveVersion, &allowProactive))
		must(journal.RecordDecisionRun(ctx, task.JobID, domain.FinalDecision{RunID: run, Decision: action, ReasonCode: reason,
			Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, RunID: run,
				Input: domain.SnapshotInput{Task: task, GroupParticipation: true, IntentAsked: true, GenerationEligible: action == domain.DecisionReply,
					Policy: scope.Policy{Version: policyVersion, TemplateVersion: policyVersion, AllowProactive: allowProactive, ProactiveVersion: proactiveVersion}, Engine: domain.EngineConfig{AllowProactive: true}},
				Classification: domain.Classification{Available: true, Control: domain.ControlNone, GroupParticipation: &p},
			}}, task.ClaimToken))
		return task, run
	}
	reserve := func(task domain.Task, slot, body string, focus ...outboundcontracts.InteractionFocus) string {
		t.Helper()
		segments := []ob.Segment{ob.Text(body)}
		if task.Kind == "group" {
			segments = append([]ob.Segment{ob.Reply(ob.MessageID(task.Message.MessageID))}, segments...)
		}
		metadata := map[string]any{"segments": ob.WireSegments(segments)}
		if len(focus) > 0 {
			metadata["interaction_focus"] = focus[0]
		}
		wire, err := json.Marshal(metadata)
		must(err)
		o, err := coordinator.Reserve(ctx, outboundapp.Request{BotID: task.BotID, ConversationID: task.ConversationID,
			JobID: task.JobID, ClaimToken: task.ClaimToken, ToolCallID: slot, Text: body, Payload: string(wire),
			Limits: outbound.Limits{MaxMessages: 2, MaxCharsPerMessage: 500, MaxTotalChars: 1000}})
		must(err)
		return o.ID
	}
	deliver := func(task domain.Task, slot, body string, status outbound.Status, focus ...outboundcontracts.InteractionFocus) (string, int64) {
		t.Helper()
		id := reserve(task, slot, body, focus...)
		must(coordinator.MarkSending(ctx, id, task.ClaimToken))
		receipt := int64(0)
		if status == outbound.StatusSent {
			platform--
			receipt = platform
		}
		must(coordinator.Settle(ctx, id, outboundapp.Outcome{Status: status, PlatformMessageID: receipt}, task.ClaimToken))
		return id, receipt
	}
	read := func(task domain.Task) []contracts.InteractionSnapshot {
		t.Helper()
		_, active, err := journal.ReadGroupParticipationSource(ctx, contracts.InteractionQuery{Kind: task.Kind, TargetID: task.TargetID,
			BotID: task.BotID, ConversationID: task.ConversationID, OwnerSenderID: task.Message.SenderID,
			CurrentMessageRowID: task.Message.RowID}, 10*time.Minute, 25)
		must(err)
		return active
	}
	bind := func(interaction contracts.InteractionSnapshot) *domain.GroupTurnBinding {
		t.Helper()
		turn := interaction.CompletedTurns[0]
		return &domain.GroupTurnBinding{InteractionID: interaction.ID, Version: interaction.Version, SourceRowID: turn.SourceMessageRowID, ReplyRowID: turn.ReplyMessageRowID}
	}
	start := func(task domain.Task, p domain.GroupParticipationResult) domain.Task {
		t.Helper()
		task, run := decision(task, p, domain.DecisionReply, domain.ReasonSceneDirected)
		ok, err := journal.BeginDecisionReply(ctx, task, run)
		if err != nil || !ok {
			t.Fatalf("begin reply: %v %v", ok, err)
		}
		return task
	}

	t.Run("deferred followup retains its claim across recovery", func(t *testing.T) {
		const sender = int64(901)
		root := start(ingest("group", group, sender, "你知道他喜欢什么游戏吗"),
			domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, receipt := deliver(root, "final", "他喜欢推理游戏。", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, root.JobID, root.ClaimToken))
		task := ingest("group", group, sender, "你说的是这个吗")
		window := read(task)
		if len(window) != 1 {
			t.Fatalf("expected one delivered turn: %+v", window)
		}
		binding := bind(window[0])
		task = start(task, domain.GroupParticipationResult{
			Relation: domain.GroupRelationContinuation, TaskScope: "same_request", CandidateBound: true, Action: "follow_up@t1",
			Binding: binding, BoundSourceMessageID: root.Message.MessageID, BoundReplyMessageID: receipt,
		})
		task.MergeBeforeSend = true
		enabled, err := journal.StartReplyInputCheck(ctx, task)
		must(err)
		if !enabled {
			t.Fatal("reply input check disabled")
		}
		next := ingest("group", group, sender, "还有这个")
		deferred, err := journal.DeferReplyInputs(ctx, task)
		must(err)
		if !deferred {
			t.Fatal("followup did not defer")
		}
		restarted, err := NewDecisionsRepo(pool)
		must(err)
		must(restarted.RecoverInteractions(ctx))
		ingress, err := jobs.JobIngress(ctx, bot, task.JobID)
		if err != nil || ingress == nil || ingress.AwaitingJobID != next.JobID {
			t.Fatalf("missing related task on resume: %v", err)
		}
		next, _ = decision(next, domain.GroupParticipationResult{}, domain.DecisionSilent, domain.ReasonNoResponseNeeded)
		must(jobs.CompleteJob(ctx, next.JobID, next.ClaimToken))
		must(restarted.RecoverInteractions(ctx))
		task.ClaimToken = dbtest.Claim(t, pool, task.JobID)
		saved, found, err := restarted.LoadDecisionRecovery(ctx, task)
		must(err)
		if !found {
			t.Fatal("missing decision on resume")
		}
		ok, err := restarted.BeginDecisionReply(ctx, task, saved.RunID)
		must(err)
		if !ok {
			t.Fatal("could not resume decision")
		}
		task.ReplyPlan = &domain.ReplyPlan{Binding: binding, PolicyVersion: 1, TemplateVersion: 1}
		must(restarted.WithReplyPlanDisclosure(ctx, task, func() error { return nil }))
		deliver(task, "final", "是的。", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, task.JobID, task.ClaimToken))
	})

	t.Run("confirmed receipt retains the verified memory subject until evidence is recalled", func(t *testing.T) {
		const subjectGroup = group + 20
		exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,reply_mode,allow_history_read,store_messages,message_interval_ms)
    VALUES($1,'group',$2,true,'intent_based',true,true,0)`, bot, subjectGroup)
		author := ingest("group", subjectGroup, peer, "我通常玩推理游戏")
		task := ingest("group", subjectGroup, owner, "你记得这位群友喜欢玩什么吗")
		segs, err := json.Marshal(ob.WireSegments([]ob.Segment{ob.Reply(ob.MessageID(author.Message.MessageID)), ob.Text("你记得这位群友喜欢玩什么吗")}))
		must(err)
		exec(`UPDATE messages SET segments=$2::jsonb WHERE id=$1`, task.Message.RowID, string(segs))
		subject := domain.MemorySubject{UserID: peer, Alias: "member_2", Role: domain.MentionReferent, Category: "game",
			EvidenceKind: domain.SubjectQuote, OriginalEvidenceKind: domain.SubjectQuote,
			EvidenceRowID: author.Message.RowID, EvidenceMessageID: author.Message.MessageID,
			EvidenceTriggerRowID: task.Message.RowID, EvidenceTriggerMessageID: task.Message.MessageID}
		task = start(task, domain.GroupParticipationResult{
			Action: "new_to_bot", Relation: domain.GroupRelationDirected, TaskScope: "new_request",
			SubjectResolution: domain.SubjectResolved, MemorySubjects: []domain.MemorySubject{subject},
		})
		var policyVersion int64
		must(pool.QueryRow(ctx, `SELECT version FROM scope_policies WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, subjectGroup).Scan(&policyVersion))
		task.ReplyPlan = &domain.ReplyPlan{SubjectResolution: domain.SubjectResolved, MemorySubjects: []domain.MemorySubject{subject}, PolicyVersion: policyVersion}
		must(journal.WithReplyPlanDisclosure(ctx, task, func() error { return nil }))
		follow := ingest("group", subjectGroup, owner, "还有别的吗")
		if got := read(follow); len(got) != 0 {
			t.Fatalf("undelivered decision became a continuation: %+v", got)
		}
		deliver(task, "final:part:1", "偏好是推理游戏", outbound.StatusSent)
		follow = ingest("group", subjectGroup, owner, "还有什么类型呢")
		got := read(follow)
		if len(got) != 1 || len(got[0].CompletedTurns) != 1 || !slices.Equal(got[0].CompletedTurns[0].MemorySubjects, []domain.MemorySubject{subject}) {
			t.Fatalf("confirmed receipt did not carry the verified quote author: %+v", got)
		}
		exec(`UPDATE message_jobs SET source_recalled=true WHERE incoming_message_id=$1`, author.Message.RowID)
		got = read(follow)
		if len(got) != 1 || len(got[0].CompletedTurns[0].MemorySubjects) != 0 {
			t.Fatalf("recalled evidence remained in delivered turn: %+v", got)
		}
		preview := NewInboundPreviewRepo(pool, func() int { return 0 })
		tuple := mcpaccess.Scope{BotID: bot, Kind: "group", TargetID: subjectGroup, SenderID: owner}
		snapshot, err := preview.ReadInbound(ctx, tuple, follow.Message.RowID, true)
		must(err)
		replyRow := got[0].CompletedTurns[0].ReplyMessageRowID
		index := slices.IndexFunc(snapshot.Input.Recent, func(m domain.Message) bool { return m.RowID == replyRow })
		if index < 0 || snapshot.Input.Recent[index].Text != "" || len(snapshot.Input.Recent[index].Segments) != 0 || snapshot.Input.Recent[index].MessageID == 0 {
			t.Fatalf("preview must keep the historical receipt without the shared reply body: %+v", snapshot.Input.Recent)
		}
		if err := journal.WithReplyPlanDisclosure(ctx, task, func() error { return nil }); !errors.Is(err, contracts.ErrReplyInputPolicyChanged) {
			t.Fatalf("recalled subject still passed pre-send check: %v", err)
		}
	})

	t.Run("optional send rechecks intervening events and live limits", func(t *testing.T) {
		const optionalGroup = group + 10
		scopes, err := scopeinfra.NewRepo(pool)
		must(err)
		policy := scope.Default(scope.ScopeGroup, optionalGroup)
		policy.Enabled, policy.AllowHistoryRead, policy.AllowProactive = true, true, true
		policy.ReplyMode, policy.MessageIntervalMS, policy.MinReplyIntervalMS = scope.ModeIntentBased, 0, 0
		must(scopes.Upsert(ctx, bot, policy))
		mute, err := NewSilencesRepo(pool)
		must(err)
		prior := ingest("group", optionalGroup, peer+99, "晚上吃什么？")
		for _, tc := range []struct {
			name   string
			change func(domain.Task)
			want   string
		}{
			{name: "no competing answer"},
			{name: "verified reply to a different human thread", change: func(task domain.Task) {
				platform--
				later, err := jobs.Ingest(ctx, conversation.IngestInput{BotID: bot, Kind: conversation.KindGroup, TargetID: optionalGroup, SenderID: peer, PlatformMessageID: platform, Text: "去食堂吧", Segments: []ob.Segment{ob.Reply(ob.MessageID(prior.Message.MessageID)), ob.At(ob.UserID(prior.Message.SenderID)), ob.Text("去食堂吧")}})
				must(err)
				exec(`UPDATE group_topic_routes SET status='unrelated' WHERE id=$1`, later.MessageID)
			}},
			{name: "human answers while generating", change: func(task domain.Task) {
				ingest("group", optionalGroup, peer, "报修表在宿管室，进去签字就好。")
			}, want: outbound.GateStale},
			{name: "speaker adds a correction", change: func(task domain.Task) {
				ingest("group", optionalGroup, owner, "我已经问到地址了，先不用帮我。")
			}, want: outbound.GateStale},
			{name: "speaker mutes agent", change: func(task domain.Task) {
				must(mute.Silence(ctx, bot, "group", optionalGroup, owner, time.Minute))
			}, want: outbound.GateStale},
			{name: "history authority withdrawn", change: func(task domain.Task) {
				exec(`UPDATE scope_policies SET allow_history_read=false,version=version+1 WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, optionalGroup)
			}, want: outbound.GateStale},
			{name: "proactive disabled during generation", change: func(task domain.Task) {
				disabled := policy
				disabled.AllowProactive = false
				must(scopes.Upsert(ctx, bot, disabled))
			}, want: outbound.GateStale},
			{name: "proactive disabled and reenabled during generation", change: func(task domain.Task) {
				disabled := policy
				disabled.AllowProactive = false
				must(scopes.Upsert(ctx, bot, disabled))
				must(scopes.Upsert(ctx, bot, policy))
			}, want: outbound.GateStale},
			{name: "cooldown changed during generation", change: func(task domain.Task) {
				exec(`UPDATE scope_policies SET min_reply_interval_ms=600000 WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, optionalGroup)
			}, want: outbound.GateStale},
			{name: "hourly limit reached", change: func(task domain.Task) {
				exec(`UPDATE scope_policies SET max_replies_per_hour=1 WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, optionalGroup)
			}, want: "hourly_messages"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				task, run := decision(ingest("group", optionalGroup, owner, "报修表在哪拿？"), domain.GroupParticipationResult{
					Action: "to_group", Relation: domain.GroupRelationOpen, Addressee: "group", Participation: domain.ParticipationOptional,
				}, domain.DecisionReply, domain.ReasonOpenGroupReply)
				ok, err := journal.BeginDecisionReply(ctx, task, run)
				must(err)
				if !ok {
					t.Fatal("optional reply did not start")
				}
				id := reserve(task, "final", "先到宿管室找值班人员。")
				if tc.change != nil {
					tc.change(task)
				}
				task.ReplyPlan = &domain.ReplyPlan{Participation: domain.ParticipationOptional}
				allowed := false
				reviewErr := journal.WithReplyPlanDisclosure(ctx, task, func() error { allowed = true; return nil })
				if allowed != (tc.want == "") || !allowed && !errors.Is(reviewErr, contracts.ErrReplyInputPolicyChanged) {
					t.Fatalf("early review allowed=%v err=%v", allowed, reviewErr)
				}
				err = coordinator.MarkSending(ctx, id, task.ClaimToken)
				if tc.want == "" {
					must(err)
					platform--
					must(coordinator.Settle(ctx, id, outboundapp.Outcome{Status: outbound.StatusSent, PlatformMessageID: platform}, task.ClaimToken))
					must(jobs.CompleteJob(ctx, task.JobID, task.ClaimToken))
				} else {
					var gate *outbound.GateError
					var budget *outbound.BudgetError
					if !(errors.As(err, &gate) && gate.Reason == tc.want || errors.As(err, &budget) && string(budget.Dimension) == tc.want) {
						t.Fatalf("send gate=%v; want %s", err, tc.want)
					}
					must(jobs.FailJob(ctx, task.JobID, tc.want, 0, 1, task.ClaimToken))
					var status string
					must(pool.QueryRow(ctx, `SELECT status FROM agent_outbound_messages WHERE id=$1`, id).Scan(&status))
					if status != string(outbound.StatusCancelled) {
						t.Fatalf("stale draft reached outbound state %q", status)
					}
				}
				must(mute.Lift(ctx, bot, "group", optionalGroup, owner))
				exec(`UPDATE scope_policies SET allow_history_read=true,allow_proactive=true,min_reply_interval_ms=0,max_replies_per_hour=0
				 WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, optionalGroup)
			})
		}
	})

	t.Run("listening proof starts at confirmed delivery", func(t *testing.T) {
		const sender int64 = 217
		p := domain.GroupParticipationResult{Action: "direct_social", Relation: domain.GroupRelationDirected,
			TaskScope: "new_request", SocialIntent: domain.SocialListening}
		first := start(ingest("group", group, sender, "听我讲几句。"), p)
		_, _ = deliver(first, "final", "我听着。", outbound.StatusFailed)
		must(jobs.FailJob(ctx, first.JobID, "send_failed", 0, 1, first.ClaimToken))
		second := ingest("group", group, sender, "我还没说。")
		if window := read(second); len(window) != 0 {
			t.Fatalf("failed delivery created listening proof: %+v", window)
		}
		second = start(second, p)
		_, _ = deliver(second, "final", "我听着。", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, second.JobID, second.ClaimToken))
		window := read(ingest("group", group, sender, "然后他们都走了。"))
		if len(window) != 1 || len(window[0].PendingObligations) != 0 || len(window[0].CompletedTurns) != 1 ||
			window[0].CompletedTurns[0].Kind != "social" || !slices.Equal(window[0].CompletedTurns[0].ExpectedSlots, []string{domain.SocialListening}) {
			t.Fatalf("confirmed listening proof must be social: %+v", window)
		}
	})

	t.Run("a confirmed explicit restart replaces the conversation head without consuming its task", func(t *testing.T) {
		first := start(ingest("group", group, peer, "Nagi，能帮我核对资料吗？"),
			domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, receipt := deliver(first, "final", "可以，请提供日志。", outbound.StatusSent,
			outboundcontracts.InteractionFocus{Kind: "material", Anchor: "请提供日志。", ExpectedSlots: []string{"日志"}})
		must(jobs.CompleteJob(ctx, first.JobID, first.ClaimToken))

		uncertain := ingest("group", group, peer, "Nagi，今天是星期几？")
		before := read(uncertain)
		if len(before) != 1 || before[0].ConversationSuperseded || before[0].CompletedTurns[0].Kind != "material" {
			t.Fatalf("initial confirmed conversation: %+v", before)
		}
		firstID, firstDeadline := before[0].ID, before[0].ConversationValidUntil
		restart := domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request",
			ConversationBinding: bind(before[0]), ConversationRestart: true}
		uncertain = start(uncertain, restart)
		_, _ = deliver(uncertain, "final", "今天是星期一。", outbound.StatusUnknown)
		must(jobs.FailJob(ctx, uncertain.JobID, "delivery_unknown", time.Second, 1, uncertain.ClaimToken))

		second := ingest("group", group, peer, "Nagi，你在不在？")
		before = read(second)
		if len(before) != 1 || before[0].ID != firstID || before[0].ConversationSuperseded {
			t.Fatalf("unconfirmed restart advanced the conversation: %+v", before)
		}
		restart.ConversationBinding = bind(before[0])
		second = start(second, restart)
		_, _ = deliver(second, "final", "在，怎么啦？", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, second.JobID, second.ClaimToken))

		after := read(ingest("group", group, peer, "你知道我喜欢吃什么嘛？"))
		if len(after) != 2 || after[0].ID == firstID || after[0].ConversationSuperseded ||
			after[0].CompletedTurns[0].Kind != "general" || !after[0].ConversationValidUntil.After(firstDeadline) ||
			after[0].ConversationValidUntil.Sub(after[0].OpenedAt) != contracts.InteractionActiveWindow ||
			after[1].ID != firstID || !after[1].Paused || after[1].TaskState != contracts.InteractionAwaitingInput || after[1].State != "open" ||
			!after[1].ConversationValidUntil.Equal(firstDeadline) ||
			!slices.Equal(after[1].PendingObligations, []string{"日志"}) {
			t.Fatalf("confirmed restart should leave one conversation head and both independent tasks: %+v", after)
		}
		followup := start(ingest("group", group, peer, "这是先前说的日志。"), domain.GroupParticipationResult{
			Relation: domain.GroupRelationContinuation, TaskScope: "same_request", CandidateBound: true, Action: "answer@i2",
			Binding: bind(after[1]), BoundSourceMessageID: first.Message.MessageID, BoundReplyMessageID: receipt,
		})
		_, _ = deliver(followup, "final", "我收到了。", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, followup.JobID, followup.ClaimToken))
		var previousConsumed, latestOpen bool
		must(pool.QueryRow(ctx, `SELECT a.state='consumed',b.state='open' FROM intent_interaction_turns a, intent_interaction_turns b
 WHERE a.source_message_id=$1 AND b.source_message_id=$2`, first.Message.RowID, second.Message.RowID).Scan(&previousConsumed, &latestOpen))
		if !previousConsumed || !latestOpen {
			t.Fatalf("an explicit continuation should claim only its selected task: previous=%t latest=%t", previousConsumed, latestOpen)
		}
	})

	t.Run("stop closes only the authorized version and cannot be repeated", func(t *testing.T) {
		const sender = int64(1203)
		old := start(ingest("group", group, sender, "排查问题"), domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, _ = deliver(old, "final", "请提供日志", outbound.StatusSent, outboundcontracts.InteractionFocus{Kind: "material", Anchor: "日志", ExpectedSlots: []string{"日志"}})
		must(jobs.CompleteJob(ctx, old.JobID, old.ClaimToken))
		next := ingest("group", group, sender, "停止这个任务")
		window := read(next)
		if len(window) != 1 {
			t.Fatalf("initial task: %+v", window)
		}
		target := bind(window[0])
		stop := domain.GroupParticipationResult{Action: "ack", Relation: domain.GroupRelationNoResponse, SemanticControl: domain.ControlStopTask,
			PreviousTaskEffect: domain.PreviousTaskEffect{Effect: "cancel", CandidateID: "t1"}, TaskEffectTarget: target, Closure: target}
		_, _ = decision(next, stop, domain.DecisionSilent, domain.ReasonNoResponseNeeded)
		next = ingest("group", group, sender, "停止这个任务")
		if got := read(next); len(got) != 1 || got[0].Expired {
			t.Fatalf("unauthorized stop: %+v", got)
		}
		_, _ = decision(next, stop, domain.DecisionSilent, domain.ReasonStopRequested)
		retry := ingest("group", group, sender, "再停止一次")
		_, _ = decision(retry, stop, domain.DecisionSilent, domain.ReasonStopRequested)
		got := read(ingest("group", group, sender, "接下来呢"))
		if len(got) != 1 || !got[0].Expired || got[0].TaskState != contracts.InteractionCancelled {
			t.Fatalf("after stop: %+v", got)
		}
		var count int
		must(pool.QueryRow(ctx, `SELECT count(*) FROM intent_interaction_turns t,jsonb_array_elements(t.transitions) x WHERE t.source_message_id=$1 AND x->>'Reason'='task_cancelled'`, old.Message.RowID).Scan(&count))
		if count != 1 {
			t.Fatalf("cancel transitions=%d", count)
		}
	})

	t.Run("a transferred task can close while a different request is sent", func(t *testing.T) {
		const sender = int64(203)
		old := start(ingest("group", group, sender, "帮我看看服务为什么报错"),
			domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, _ = deliver(old, "final", "请发一下错误日志。", outbound.StatusSent,
			outboundcontracts.InteractionFocus{Kind: "material", Anchor: "错误日志", ExpectedSlots: []string{"错误日志"}})
		must(jobs.CompleteJob(ctx, old.JobID, old.ClaimToken))

		next := ingest("group", group, sender, "排障交给小林。Nagi，帮我写一条通知")
		window := read(next)
		if len(window) != 1 {
			t.Fatalf("expected the first task: %+v", window)
		}
		target := bind(window[0])
		next = start(next, domain.GroupParticipationResult{Action: "new_to_bot", Relation: domain.GroupRelationDirected,
			TaskScope: "new_request", PreviousTaskEffect: domain.PreviousTaskEffect{Effect: "transfer", CandidateID: "t1"},
			TaskEffectTarget: target})
		_, _ = deliver(next, "final", "请大家今天下午统一更新。", outbound.StatusSent,
			outboundcontracts.InteractionFocus{Kind: "material", Anchor: "实际未发送的追问", ExpectedSlots: []string{"追问"}})
		must(jobs.CompleteJob(ctx, next.JobID, next.ClaimToken))
		window = read(ingest("group", group, sender, "我来补一条"))
		if len(window) != 2 || window[0].CurrentSourceMessageRowID != next.Message.RowID || window[0].State != "open" ||
			window[0].CompletedTurns[0].Kind != "general" ||
			window[1].ID != target.InteractionID || !window[1].Expired || window[1].TaskState != contracts.InteractionTransferred {
			t.Fatalf("unexpected scope of transfer: %+v", window)
		}
	})

	t.Run("a paused task can resume past ten minutes after a versioned decision", func(t *testing.T) {
		const sender = int64(205)
		old := start(ingest("group", group, sender, "帮我排查备份任务"),
			domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, reply := deliver(old, "final", "把失败时间发给我。", outbound.StatusSent,
			outboundcontracts.InteractionFocus{Kind: "material", Anchor: "失败时间", ExpectedSlots: []string{"失败时间"}})
		must(jobs.CompleteJob(ctx, old.JobID, old.ClaimToken))
		exec(`UPDATE messages SET created_at=created_at-interval '11 minutes'
		 WHERE id=$1 OR (conversation_id=$2 AND platform_message_id=$3)`, old.Message.RowID, old.ConversationID, reply)
		exec(`UPDATE intent_interaction_turns SET opened_at=opened_at-interval '11 minutes',replied_at=replied_at-interval '11 minutes'
		 WHERE source_message_id=$1`, old.Message.RowID)
		exec(`UPDATE intent_interactions SET last_activity_at=last_activity_at-interval '11 minutes'
		 WHERE current_source_message_id=$1`, old.Message.RowID)

		unrelated := ingest("group", group, sender, "[图片]")
		before := read(unrelated)
		unrelated, run := decision(unrelated, domain.GroupParticipationResult{Action: "answer@t4", Relation: domain.GroupRelationContinuation, TaskScope: "same_request", CandidateBound: true, Binding: bind(before[0]), BoundSourceMessageID: old.Message.MessageID, BoundReplyMessageID: reply}, domain.DecisionReply, domain.ReasonSceneDirected)
		ok, err := journal.BeginDecisionReply(ctx, unrelated, run)
		must(err)
		if ok {
			t.Fatal("model choice resumed an unrelated paused task")
		}
		must(jobs.CompleteJob(ctx, unrelated.JobID, unrelated.ClaimToken))
		next := ingest("group", group, sender, "刚才备份失败的时间是凌晨三点")
		window := read(next)
		if len(window) != 1 || !window[0].Paused {
			t.Fatalf("unfinished task did not survive in the paused window: %+v", window)
		}
		next = start(next, domain.GroupParticipationResult{Action: "answer@t1", Relation: domain.GroupRelationContinuation,
			TaskScope: "same_request", CandidateBound: true, Binding: bind(window[0]),
			BoundSourceMessageID: old.Message.MessageID, BoundReplyMessageID: reply})
		_, _ = deliver(next, "final", "我来看看三点的日志。", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, next.JobID, next.ClaimToken))
		then := read(ingest("group", group, sender, "接下来呢？"))
		if len(then) != 1 || then[0].ID != window[0].ID || then[0].Paused || then[0].Version <= window[0].Version ||
			then[0].CurrentSourceMessageRowID != next.Message.RowID || then[0].ConversationValidUntil.Sub(then[0].LastActivityAt) != contracts.InteractionActiveWindow {
			t.Fatalf("confirmed continuation did not refresh the same task: %+v", then)
		}
	})

	t.Run("preserves two paused tasks even when there is no active task", func(t *testing.T) {
		const sender = int64(206)
		for _, question := range []string{"先看看备份", "另外看看归档", "最后看看服务重试"} {
			old := start(ingest("group", group, sender, question),
				domain.GroupParticipationResult{Action: "new_to_bot", Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
			_, reply := deliver(old, "final", "请发一下对应日志。", outbound.StatusSent,
				outboundcontracts.InteractionFocus{Kind: "material", Anchor: "对应日志", ExpectedSlots: []string{"日志"}})
			must(jobs.CompleteJob(ctx, old.JobID, old.ClaimToken))
			exec(`UPDATE messages SET created_at=created_at-interval '6 minutes'
			 WHERE id=$1 OR (conversation_id=$2 AND platform_message_id=$3)`, old.Message.RowID, old.ConversationID, reply)
			exec(`UPDATE intent_interaction_turns SET opened_at=opened_at-interval '6 minutes',replied_at=replied_at-interval '6 minutes'
			 WHERE source_message_id=$1`, old.Message.RowID)
			exec(`UPDATE intent_interactions SET last_activity_at=last_activity_at-interval '6 minutes'
			 WHERE current_source_message_id=$1`, old.Message.RowID)
		}

		window := read(ingest("group", group, sender, "我晚点补上"))
		if len(window) != 2 || !window[0].Paused || !window[1].Paused {
			t.Fatalf("the paused candidate limit changed when there was no active task: %+v", window)
		}
	})

	t.Run("social reply consumes its invitation and preserves the waiting task", func(t *testing.T) {
		const sender = int64(204)
		old := start(ingest("group", group, sender, "能帮我核对一下发票吗？"),
			domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, _ = deliver(old, "final", "把发票号码发给我。", outbound.StatusSent,
			outboundcontracts.InteractionFocus{Kind: "material", Anchor: "发票号码", ExpectedSlots: []string{"发票号码"}})
		must(jobs.CompleteJob(ctx, old.JobID, old.ClaimToken))

		invite := start(ingest("group", group, sender, "Nagi，我明天要面试了"),
			domain.GroupParticipationResult{Action: "direct_social", Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
		_, receipt := deliver(invite, "final", "有结果了告诉我。", outbound.StatusSent,
			outboundcontracts.InteractionFocus{Kind: "invitation", Anchor: "有结果了告诉我", ExpectedSlots: []string{"结果"}, TopicSwitchAllowed: true})
		must(jobs.CompleteJob(ctx, invite.JobID, invite.ClaimToken))
		update := ingest("group", group, sender, "我面试通过啦")
		window := read(update)
		invitation := slices.IndexFunc(window, func(turn contracts.InteractionSnapshot) bool {
			return turn.CurrentSourceMessageRowID == invite.Message.RowID
		})
		if len(window) != 2 || invitation < 0 || window[1-invitation].Paused ||
			window[invitation].CompletedTurns[0].Kind != "invitation" {
			t.Fatalf("social invitation displaced the waiting task: %+v", window)
		}
		update = start(update, domain.GroupParticipationResult{Action: "social_return@t1", Relation: domain.GroupRelationContinuation,
			TaskScope: "same_request", CandidateBound: true, Binding: bind(window[invitation]),
			BoundSourceMessageID: invite.Message.MessageID, BoundReplyMessageID: receipt})
		_, _ = deliver(update, "final", "恭喜呀！", outbound.StatusSent)
		must(jobs.CompleteJob(ctx, update.JobID, update.ClaimToken))
		window = read(ingest("group", group, sender, "发票号码是 4321"))
		if len(window) != 2 || window[0].CompletedTurns[len(window[0].CompletedTurns)-1].Kind != "social" ||
			window[1].CurrentSourceMessageRowID != old.Message.RowID || window[1].Paused ||
			window[1].TaskState != contracts.InteractionAwaitingInput {
			t.Fatalf("social reply created or consumed the wrong task: %+v", window)
		}
	})

	opened := start(ingest("group", group, owner, "nagi 在不在？"), domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
	_, firstQQ := deliver(opened, "final", "在，怎么啦？", outbound.StatusSent)
	must(jobs.CompleteJob(ctx, opened.JobID, opened.ClaimToken))
	second := ingest("group", group, owner, "你知道我喜欢吃什么嘛？")
	active := read(second)
	if len(active) != 1 || active[0].ConversationSuperseded || len(active[0].CompletedTurns) != 1 || active[0].CompletedTurns[0].Kind != "general" ||
		active[0].ExpiresAt.Sub(active[0].LastActivityAt) != contracts.InteractionResumeWindow {
		t.Fatalf("ordinary delivered evidence: %+v", active)
	}
	firstID := active[0].ID
	firstDeadline := active[0].ConversationValidUntil
	if firstDeadline.Sub(active[0].OpenedAt) != contracts.InteractionActiveWindow {
		t.Fatalf("conversation activity window was not set from the first receipt: %+v", active[0])
	}
	second = start(second, domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request", ConversationBinding: bind(active[0])})
	_, secondQQ := deliver(second, "final", "你上次说过喜欢面条。", outbound.StatusSent)
	must(jobs.CompleteJob(ctx, second.JobID, second.ClaimToken))
	_ = ingest("group", group, peer, "有人下班了吗？")
	third := ingest("group", group, owner, "那周末去哪里？")
	active = read(third)
	if len(active) != 2 || active[0].ID == firstID || active[0].ConversationSuperseded || !active[0].CompletedTurns[0].Interrupted ||
		active[1].ID != firstID || !active[1].ConversationSuperseded || active[1].State != "open" {
		t.Fatalf("new topic did not leave the original task independently addressable: %+v", active)
	}
	secondID := active[0].ID
	third = start(third, domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request", ConversationBinding: bind(active[0])})
	_, thirdFirstQQ := deliver(third, "final:part:1", "如果想去周边，先告诉我你能接受的路程。", outbound.StatusSent)
	must(coordinator.AttachStreamedFocus(ctx, third.JobID, third.ClaimToken, outboundcontracts.InteractionFocus{
		Kind: "clarification", Anchor: "你能接受的路程", ExpectedSlots: []string{"路程"},
	}))
	_, _ = deliver(third, "final:part:2", "我们也可以先看一下天气。", outbound.StatusSent)
	must(jobs.CompleteJob(ctx, third.JobID, third.ClaimToken))
	fourth := ingest("group", group, owner, "还有一件事")
	active = read(fourth)
	if len(active) != 3 || active[0].ID == firstID || active[0].ID == secondID || active[0].ConversationSuperseded ||
		!active[1].ConversationSuperseded || !active[2].ConversationSuperseded || len(active[0].CompletedTurns) != 2 ||
		active[0].CompletedTurns[0].Kind != "clarification" || active[0].CompletedTurns[1].Kind != "general" ||
		!active[0].ConversationValidUntil.After(firstDeadline) ||
		active[0].ConversationValidUntil.Sub(active[0].LastActivityAt) != contracts.InteractionActiveWindow ||
		active[0].ExpiresAt.Sub(active[0].LastActivityAt) != contracts.InteractionResumeWindow {
		t.Fatalf("conversation did not advance to one verified current head: %+v", active)
	}
	thirdID := active[0].ID
	var boundary time.Time
	must(pool.QueryRow(ctx, `SELECT created_at FROM messages WHERE id=$1`, fourth.Message.RowID).Scan(&boundary))
	probeSource, oldActivity := third.Message.RowID, active[0].LastActivityAt
	exec(`UPDATE intent_interactions SET last_activity_at=$2::timestamptz-interval '5 minutes'
	 WHERE current_source_message_id=$1`, probeSource, boundary)
	exec(`UPDATE messages m SET created_at=$2::timestamptz-interval '5 minutes' FROM (
	 SELECT reply_message_id FROM intent_interaction_turns WHERE source_message_id=$1
	 UNION SELECT reply_message_id FROM intent_interaction_receipts WHERE source_message_id=$1
	 ) receipt WHERE m.id=receipt.reply_message_id`, probeSource, boundary)
	exec(`UPDATE intent_interaction_turns SET opened_at=$2::timestamptz-interval '5 minutes',replied_at=$2::timestamptz-interval '5 minutes'
	 WHERE source_message_id=$1`, probeSource, boundary)
	exec(`UPDATE intent_interaction_receipts SET replied_at=$2::timestamptz-interval '5 minutes'
	 WHERE source_message_id=$1`, probeSource, boundary)
	exec(`UPDATE messages SET created_at=$2::timestamptz-interval '5 minutes 1 second' WHERE id=$1`, probeSource, boundary)
	exec(`UPDATE messages SET segments=segments||jsonb_build_array(
	  jsonb_build_object('type','reply','data',jsonb_build_object('id',$2::bigint::text))) WHERE id=$1`,
		fourth.Message.RowID, thirdFirstQQ)
	query := contracts.InteractionQuery{Kind: fourth.Kind, TargetID: fourth.TargetID, BotID: fourth.BotID,
		ConversationID: fourth.ConversationID, OwnerSenderID: fourth.Message.SenderID, CurrentMessageRowID: fourth.Message.RowID}
	window, atBoundary, err := journal.ReadGroupParticipationSource(ctx, query, 10*time.Minute, 25)
	must(err)
	window.GroupParticipation = true
	projected, err := intentapp.BuildRelationShadowInput(window, atBoundary)
	must(err)
	if !slices.ContainsFunc(atBoundary, func(i contracts.InteractionSnapshot) bool {
		return i.ID == thirdID && i.State == "open" && i.ConversationValidUntil.Equal(boundary) && i.ExpiresAt.After(boundary)
	}) || !slices.ContainsFunc(projected.Interactions, func(i intentapp.RelationShadowInteraction) bool {
		return i.Paused && i.ConversationExpired && i.ValidUntilMS > 0
	}) {
		t.Fatalf("exact conversation deadline should close inference only: %+v", projected.Interactions)
	}
	exec(`UPDATE intent_interactions SET last_activity_at=$2 WHERE current_source_message_id=$1`, probeSource, oldActivity)
	explicit := start(ingest("group", group, owner, "Nagi，再问你一个新问题"), domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
	_, _ = deliver(explicit, "final", "你说。", outbound.StatusSent)
	must(jobs.CompleteJob(ctx, explicit.JobID, explicit.ClaimToken))
	reopened := read(ingest("group", group, owner, "今天会下雨吗？"))
	if len(reopened) == 0 || reopened[0].ConversationSuperseded || reopened[0].ConversationValidUntil.Sub(reopened[0].OpenedAt) != contracts.InteractionActiveWindow ||
		!reopened[0].ConversationValidUntil.After(boundary) {
		t.Fatalf("a new explicit contact did not start its own conversation deadline: %+v", reopened)
	}

	// An explicit follow-up still claims the selected older task and preserves the newer task.
	// 明确接续仍可认领被选中的旧任务，并保留较新的任务。
	old := active[2]
	if old.ID != firstID {
		old = active[1]
	}
	continuation := ingest("group", group, owner, "我来回答你刚才那个问题")
	exec(`UPDATE messages SET segments=jsonb_build_array(jsonb_build_object('type','reply','data',jsonb_build_object('id',$2::bigint)))
	 ||segments WHERE id=$1`, continuation.Message.RowID, firstQQ)
	selected := read(continuation)
	if len(selected) != 3 || !slices.ContainsFunc(selected, func(i contracts.InteractionSnapshot) bool { return i.ID == firstID && i.Paused }) {
		t.Fatalf("explicit quote should preserve the old task within the bounded window: %+v", selected)
	}
	continuation = start(continuation, domain.GroupParticipationResult{Relation: domain.GroupRelationContinuation, TaskScope: "same_request",
		CandidateBound: true, Binding: bind(old), BoundSourceMessageID: opened.Message.MessageID, BoundReplyMessageID: firstQQ})
	_, _ = deliver(continuation, "final", "好的，接着说。", outbound.StatusSent)
	must(jobs.CompleteJob(ctx, continuation.JobID, continuation.ClaimToken))
	var consumed, untouched bool
	must(pool.QueryRow(ctx, `SELECT a.state='consumed',b.state='open' FROM intent_interaction_turns a, intent_interaction_turns b
 WHERE a.source_message_id=$1 AND b.source_message_id=$2`, opened.Message.RowID, second.Message.RowID).Scan(&consumed, &untouched))
	if !consumed || !untouched || firstQQ >= 0 || secondQQ >= 0 {
		t.Fatalf("only the explicitly bound older task should be consumed: %t %t", consumed, untouched)
	}

	private := start(ingest("private", owner, owner, "我们还缺什么？"), domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
	_, _ = deliver(private, "final", "要完成这次核对，请补充日志。", outbound.StatusSent, outboundcontracts.InteractionFocus{
		Kind: "material", Anchor: "请补充日志", ExpectedSlots: []string{"日志"},
	})
	must(jobs.CompleteJob(ctx, private.JobID, private.ClaimToken))
	probe := ingest("private", owner, owner, "你说的是这个吗？")
	active = read(probe)
	if len(active) != 1 || active[0].Kind != "private" || len(active[0].CompletedTurns) != 1 ||
		active[0].CompletedTurns[0].Kind != "material" ||
		len(active[0].PendingObligations) != 1 || active[0].PendingObligations[0] != "日志" ||
		active[0].ExpiresAt.Sub(active[0].CompletedTurns[0].RepliedAt) < 5*time.Minute {
		t.Fatalf("private receipt or confirmed focus unavailable: %+v", active)
	}
	stale := bind(active[0])
	stale.Version++
	_, _ = decision(ingest("private", owner, owner, "谢谢"), domain.GroupParticipationResult{
		Relation: domain.GroupRelationNoResponse, ConversationExit: stale,
	}, domain.DecisionSilent, domain.ReasonPrivateClosing)
	exit := ingest("private", owner, owner, "谢谢")
	active = read(exit)
	if len(active) != 1 || active[0].ConversationSuperseded {
		t.Fatalf("stale exit removed the active conversation: %+v", active)
	}
	_, _ = decision(exit, domain.GroupParticipationResult{
		Relation: domain.GroupRelationNoResponse, ConversationExit: bind(active[0]),
	}, domain.DecisionSilent, domain.ReasonPrivateClosing)
	probe = ingest("private", owner, owner, "关于前面那件事")
	active = read(probe)
	if len(active) != 1 || !active[0].ConversationSuperseded || active[0].State != "open" {
		t.Fatalf("departed conversation changed the independently referenceable task: %+v", active)
	}
	closed := domain.GroupParticipationResult{Relation: domain.GroupRelationNoResponse, Closure: bind(active[0]),
		BoundSourceMessageID: private.Message.MessageID}
	must(pool.QueryRow(ctx, `SELECT platform_message_id FROM messages WHERE id=$1`, active[0].CompletedTurns[0].ReplyMessageRowID).Scan(&closed.BoundReplyMessageID))
	_, _ = decision(probe, closed, domain.DecisionSilent, domain.ReasonTurnClosed)
	if active = read(ingest("private", owner, owner, "再问一件事")); len(active) != 1 || !active[0].Expired {
		t.Fatalf("closed private request must only be historical evidence: %+v", active)
	}
	if active = read(ingest("private", peer, peer, "我来补材料")); len(active) != 0 {
		t.Fatalf("another private peer can see the interaction: %+v", active)
	}

	unknown := start(ingest("private", peer, peer, "请核对一下"), domain.GroupParticipationResult{Relation: domain.GroupRelationDirected, TaskScope: "new_request"})
	_, _ = deliver(unknown, "final", "你想核对哪个文件？", outbound.StatusUnknown)
	if active = read(ingest("private", peer, peer, "是这份")); len(active) != 0 {
		t.Fatalf("unconfirmed delivery appeared as a private interaction: %+v", active)
	}
}
