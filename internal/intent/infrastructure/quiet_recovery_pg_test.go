//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestQuietRecoveryRechecksObservation(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	jobs, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, window := range []string{"quiet", "answer-before-commit", "expired-before-recovery", "answer-before-recovery", "revoke-history-before-recovery", "answer-after-commit", "pending-with-candidate", "pending-no-candidate", "expired-route", "same-topic", "other-topic", "participation-quiet", "participation-history-revoked-at-send", "participation-answer-at-send", "participation-topic-from-open-question", "participation-plain-human-partial"} {
		t.Run(window, func(t *testing.T) {
			participation := strings.HasPrefix(window, "participation-")
			newTopic := window == "participation-topic-from-open-question" || window == "participation-plain-human-partial"
			now := time.Now().UTC().Truncate(time.Microsecond)
			started := now.Add(-12 * time.Second)
			group := now.UnixNano()
			const bot = int64(981021)
			const sender = int64(981022)
			ingest := func(who, id int64, text string) conversation.IngestResult {
				t.Helper()
				result, err := jobs.Ingest(ctx, conversation.IngestInput{BotID: bot, Kind: conversation.KindGroup, TargetID: group, SenderID: who, PlatformMessageID: id, Text: text})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			origin := ingest(sender, group, "这个问题有人知道吗？")
			row, job, conv := origin.MessageID, origin.JobID, origin.ConversationID
			t.Cleanup(func() {
				_, err := pool.Exec(context.Background(), `DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE conversation_id=$1)`, conv)
				if err != nil {
					t.Error(err)
				}
			})
			exec(`UPDATE messages SET created_at=$2 WHERE id=$1`, row, started)
			exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,reply_mode,allow_history_read,store_messages,message_interval_ms) VALUES($1,'group',$2,true,'intent_based',true,true,0)`, bot, group)
			claim := dbtest.Claim(t, pool, job)
			thread := fmt.Sprintf("topic:%d", job)
			if newTopic {
				exec(`UPDATE group_topic_routes SET status='unrelated' WHERE id=$1 AND conversation_id=$2`, row, conv)
				thread = fmt.Sprintf("sender:%d", sender)
			} else {
				exec(`INSERT INTO group_topics(id,conversation_id,version,expires_at) VALUES($1,$2,1,$3)`, job, conv, now.Add(time.Minute))
				exec(`UPDATE group_topic_routes SET deadline=$3,status='resolved' WHERE id=$1 AND conversation_id=$2`, row, conv, started)
				exec(`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action) VALUES(gen_random_uuid(),$1,$2,1,$3,'opened')`, conv, job, row)
			}
			cls := domain.Classification{Available: true, PrimaryScene: "C01", Target: domain.TargetGroup, Confidence: .95, SemanticV3: &domain.SemanticV3Result{Status: "complete", Prediction: domain.SemanticV3Prediction{SchemaVersion: domain.SemanticV3Schema, PrimaryScene: "C01", Target: domain.TargetGroup, Control: domain.ControlNone, FocusRelation: domain.FocusRelationNone, SpeechAct: "question", MessageState: domain.MessageStateComplete, ResponseNeed: "required", Resolution: "unresolved", IncrementalValue: "useful", EvidenceMessageIDs: []string{"m1"}}}}
			cls.SemanticV3.Prediction.Confidence = &cls.Confidence
			deferReason := domain.ReasonWaitScore
			var scores map[string]int
			if participation {
				cls.SemanticV3 = nil
				cls.GroupParticipation = &domain.GroupParticipationResult{Status: "complete", Relation: domain.GroupRelationOpen,
					MessageState: domain.MessageStateComplete, Resolution: "unresolved", IncrementalValue: "useful", EvidenceMessageIDs: []int64{group}}
				deferReason = domain.ReasonWaitHumanAnswer
				scores = map[string]int{"participation_wait_observe": 1}
			}
			wire, err := json.Marshal(cls)
			if err != nil {
				t.Fatal(err)
			}
			exec(`WITH d AS (INSERT INTO intent_decisions(job_id,provider,decision,reason_code) VALUES($1,'fixture','defer',$3) RETURNING id) INSERT INTO intent_decision_snapshots(decision_id,semantic) SELECT id,$2::jsonb FROM d`, job, wire, deferReason)
			record := domain.RequestRecord{OriginJobID: job, BotID: bot, ConversationID: conv, OriginSenderID: sender, Kind: "group", ScopeID: group, ThreadKey: thread, EvidenceCursor: row, Scores: scores, MergedMessageIDs: []int64{row}, LastMessageID: row, ReasonCode: string(domain.WaitObserveHumanAnswer)}
			if newTopic {
				if _, created, err := requests.CreateRequest(ctx, record, started.Add(10*time.Second), "00112233-4455-6677-8899-aabbccddeeff"); err == nil || created {
					t.Fatalf("obsolete claim created=%v err=%v", created, err)
				}
			}
			req, ok, err := requests.CreateRequest(ctx, record, started.Add(10*time.Second), claim)
			if err != nil || !ok {
				t.Fatalf("create request: %v %v", ok, err)
			}
			exec(`UPDATE intent_requests SET wait_started_at=$2 WHERE id=$1`, req.ID, started)
			if cls, err := requests.QuietObservation(ctx, req, now); err != nil || !cls.Available {
				t.Fatalf("initial observation unavailable: %v", err)
			}
			if req.ThreadKey != fmt.Sprintf("topic:%d", job) {
				t.Fatalf("persisted topic=%s", req.ThreadKey)
			}
			task := domain.Task{JobID: job, ClaimToken: claim, BotID: bot, ConversationID: conv, Kind: "group", TargetID: group, Message: domain.Message{RowID: row, MessageID: group, SenderID: sender, Text: "这个问题有人知道吗？", CreatedAt: started}}
			run, ok, err := journal.StartDecisionRun(ctx, task)
			if err != nil || !ok {
				t.Fatalf("start run: %v %v", ok, err)
			}
			if err := journal.AppendDecisionStep(ctx, task, run, 4, "classify", contracts.LiveDecisionFacts{}); err != nil {
				t.Fatal(err)
			}
			input := domain.SnapshotInput{Task: task, Now: now, SemanticV3: !participation, GroupParticipation: participation, GenerationEligible: true, Activity: domain.BotActivity{Known: true}, Engine: domain.EngineConfig{AllowProactive: true, Wait: domain.DefaultWaitTiming()}, Policy: scope.Policy{Enabled: true, ReplyMode: scope.ModeIntentBased, AllowHistoryRead: true, StoreMessages: true}, Request: &domain.RequestContext{ID: req.ID, OriginJobID: job, OriginSenderID: sender, WaitReason: domain.WaitObserveHumanAnswer, WaitStartedAt: started, MergedMessageIDs: []int64{row}}}
			if window == "participation-plain-human-partial" {
				human := ingest(sender+1, group+1, "一部分已经解决。")
				var hasCandidate bool
				if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM group_topic_route_candidates WHERE route_id=$1)`, human.MessageID).Scan(&hasCandidate); err != nil || hasCandidate {
					t.Fatalf("unquoted answer should stay eligible for processing: candidate=%v err=%v", hasCandidate, err)
				}
				msgs, err := requests.WaitMessages(ctx, req, row, time.Now(), domain.GroupRecentLimit)
				if err != nil || len(msgs) != 1 || msgs[0].RowID != human.MessageID {
					t.Fatalf("plain human answer=%+v, err=%v", msgs, err)
				}
				input.Request.Delta = msgs
				cls.GroupParticipation.Resolution = "partial"
				cls.GroupParticipation.EvidenceMessageIDs = append(cls.GroupParticipation.EvidenceMessageIDs, msgs[0].MessageID)
			}
			decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: "wait_unanswered", RequestID: req.ID, WaitFinish: req.Finish(domain.RequestStateDone, domain.RequestReasonReply), Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: run, Input: input, Classification: cls}}
			if err := journal.SaveDecisionRecovery(ctx, task, decision); err != nil {
				t.Fatal(err)
			}
			if window == "expired-before-recovery" {
				exec(`UPDATE intent_requests SET wait_started_at=$2,wait_expires_at=$3 WHERE id=$1`, req.ID, now.Add(-65*time.Second), now.Add(-55*time.Second))
			}
			if window == "answer-before-recovery" || window == "answer-before-commit" {
				ingest(sender+1, group+1, "我知道，答案是三。")
			}
			if window == "revoke-history-before-recovery" {
				exec(`UPDATE scope_policies SET allow_history_read=false WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, group)
			}
			if window == "answer-before-commit" {
				// The second write models a retry after a lost commit acknowledgement.
				// 第二次写入模拟提交回执丢失后的重试。
				for range 2 {
					if err := journal.RecordDecisionRun(ctx, job, decision, task.ClaimToken); err != nil {
						t.Fatal(err)
					}
					got, reason, err := journal.CommittedDecision(ctx, job, run)
					if err != nil || got != domain.DecisionSilent || reason != "wait_observation_stale" {
						t.Fatalf("committed %s/%s err=%v", got, reason, err)
					}
				}
				return
			}
			exec(`UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, job)
			if err := jobs.RecoverStaleJobs(ctx); err != nil {
				t.Fatal(err)
			}
			task.ClaimToken = dbtest.Claim(t, pool, job)
			got, ok, err := journal.LoadDecisionRecovery(ctx, task)
			if err != nil || !ok || got.RunID != run {
				t.Fatalf("recover run=%s ok=%v err=%v", got.RunID, ok, err)
			}
			stale := window == "expired-before-recovery" || window == "answer-before-recovery" || window == "revoke-history-before-recovery"
			wantDecision, wantCode, wantState, wantReason := domain.DecisionReply, "wait_unanswered", domain.RequestStateDone, domain.RequestReasonReply
			if stale {
				wantDecision, wantCode, wantState, wantReason = domain.DecisionSilent, "wait_observation_stale", domain.RequestStateCancelled, "wait_observation_stale"
			}
			if got.Decision != wantDecision || got.ReasonCode != wantCode {
				t.Errorf("recovery returned %s/%s, want %s/%s", got.Decision, got.ReasonCode, wantDecision, wantCode)
			}
			var state, reason, decisionKind, decisionReason string
			var version int64
			err = pool.QueryRow(ctx, `SELECT q.state,q.reason_code,q.state_version,d.decision,d.reason_code FROM intent_requests q JOIN intent_decision_runs r ON r.job_id=q.origin_job_id JOIN intent_decisions d ON d.id=r.decision_id WHERE q.id=$1 AND r.id=$2 AND r.state='completed'`, req.ID, run).Scan(&state, &reason, &version, &decisionKind, &decisionReason)
			if err != nil || state != wantState || reason != wantReason || version != req.StateVersion+1 || decisionKind != string(wantDecision) || decisionReason != wantCode {
				t.Errorf("stored request=%s/%s v%d decision=%s/%s err=%v", state, reason, version, decisionKind, decisionReason, err)
			}
			if stale {
				return
			}
			if window == "answer-after-commit" {
				ingest(sender+1, group+1, "我知道，答案是三。")
			}
			opened, err := journal.BeginDecisionReply(ctx, task, run)
			if err != nil || opened != (window != "answer-after-commit") {
				t.Fatalf("reply opened=%v err=%v", opened, err)
			}
			if !opened {
				return
			}
			ledger, err := outboundinfra.NewRepo(pool)
			if err != nil {
				t.Fatal(err)
			}
			slot, err := ledger.Reserve(ctx, outbound.ReserveInput{JobID: job, ClaimToken: task.ClaimToken, BotID: bot, ConversationID: conv, Text: "我的回答", ToolCallID: "final"})
			if err != nil {
				t.Fatal(err)
			}
			if participation {
				if duplicate, err := journal.BeginDecisionReply(ctx, task, run); err != nil || duplicate {
					t.Fatalf("duplicate generation claim opened=%v err=%v", duplicate, err)
				}
			}
			switch window {
			case "quiet", "participation-quiet", "participation-topic-from-open-question", "participation-plain-human-partial":
			case "participation-history-revoked-at-send":
				exec(`UPDATE scope_policies SET allow_history_read=false WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, group)
			default:
				if window == "pending-no-candidate" {
					exec(`UPDATE group_topics SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, job)
				}
				later := ingest(sender+1, group+1, "有人发来了新消息。")
				switch window {
				case "pending-no-candidate":
					var candidates int
					if err := pool.QueryRow(ctx, `SELECT count(*) FROM group_topic_route_candidates WHERE route_id=$1`, later.MessageID).Scan(&candidates); err != nil || candidates != 0 {
						t.Fatalf("route candidates=%d err=%v", candidates, err)
					}
					exec(`UPDATE group_topics SET expires_at=$2 WHERE id=$1`, job, now.Add(time.Minute))
				case "expired-route":
					exec(`UPDATE group_topic_routes SET status='expired',deadline=clock_timestamp()-interval '1 second' WHERE id=$1`, later.MessageID)
				case "same-topic", "other-topic":
					claim := conversation.TopicRouteClaim{MessageID: later.MessageID, ConversationID: conv}
					if err := pool.QueryRow(ctx, `UPDATE group_topic_routes SET status='routing',claim_token=gen_random_uuid(),lease_expires_at=clock_timestamp()+interval '10 seconds' WHERE id=$1 AND status='pending' RETURNING claim_token`, later.MessageID).Scan(&claim.Token); err != nil {
						t.Fatal(err)
					}
					resolution := conversation.TopicRouteResolution{Action: conversation.TopicRouteOpen, ExpiresAt: now.Add(time.Minute)}
					if window == "same-topic" {
						resolution.Action = conversation.TopicRouteContribution
						resolution.TopicID = job
					}
					route, err := jobs.ResolveTopicRoute(ctx, claim, resolution)
					if err != nil || route.Status != "resolved" || (window == "same-topic" && (route.TopicID != job || route.Version != 2)) || (window == "other-topic" && route.TopicID == job) {
						t.Fatalf("route=%+v err=%v", route, err)
					}
				}
			}
			calls := 0
			_, err = outboundapp.Deliver(ctx, ledger, slot.ID, func(context.Context) (int64, error) { calls++; return -job, nil }, task.ClaimToken)
			wantCalls := 0
			if window == "quiet" || window == "other-topic" || window == "participation-quiet" || newTopic {
				wantCalls = 1
			}
			if calls != wantCalls || (err == nil) != (wantCalls == 1) {
				t.Fatalf("platform calls=%d want=%d err=%v", calls, wantCalls, err)
			}
			if window == "participation-quiet" {
				second, err := ledger.Reserve(ctx, outbound.ReserveInput{JobID: job, ClaimToken: task.ClaimToken, BotID: bot, ConversationID: conv, Text: "多余回答", ToolCallID: "second"})
				if err != nil {
					t.Fatal(err)
				}
				_, err = outboundapp.Deliver(ctx, ledger, second.ID, func(context.Context) (int64, error) { calls++; return -job - 1, nil }, task.ClaimToken)
				if err == nil || calls != 1 {
					t.Fatalf("second platform delivery: calls=%d err=%v", calls, err)
				}
			}
			if wantCalls == 0 {
				wantReason := outbound.GateStale
				if window == "pending-with-candidate" {
					wantReason = outbound.GatePending
				}
				var gate *outbound.GateError
				if !errors.As(err, &gate) || gate.Reason != wantReason {
					t.Fatalf("send error=%v, want %s", err, wantReason)
				}
			}
		})
	}
}
