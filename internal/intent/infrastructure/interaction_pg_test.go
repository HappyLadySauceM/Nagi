//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	auditinfra "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pluginapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	plugin "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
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
			active, err := journal.ActiveInteractions(ctx, contracts.InteractionQuery{BotID: bot, GroupID: group, ConversationID: conv,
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
		got, err := journal.ActiveInteractions(ctx, contracts.InteractionQuery{BotID: bot, GroupID: group, ConversationID: conv, OwnerSenderID: who, CurrentMessageRowID: current.MessageID})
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
	if id == first.outbound || id == conv || id == "" || !got[0].OpenedAt.Equal(got[0].LastActivityAt) || got[0].ExpiresAt.Sub(got[0].LastActivityAt) != 90*time.Second {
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
	exec(`UPDATE intent_interactions SET hard_deadline=clock_timestamp()-interval '1 second' WHERE current_source_message_id=$1`, expired.input.MessageID)
	must(restarted.RecoverInteractions(ctx))
	must(pool.QueryRow(ctx, `SELECT i.state FROM intent_interactions i WHERE i.current_source_message_id=$1`, expired.input.MessageID).Scan(&state))
	if state != "expired" {
		t.Fatalf("hard deadline left interaction %s", state)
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
