//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	convo "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ii "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/shadowcapture"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	cfg "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

func TestRelationShadowProjectedTurnChain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quote bool
	}{
		{"human_quote", true},
		{"implicit_continuation", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedE4WorkerPool(t, t.Context())
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const bot, group, owner, other, message int64 = 7215900, 7215901, 7215902, 7215903, 7215904
			const sourceText, answerText, humanText, triggerText = "火星直径是多少？", "大约 6779 公里。", "我可以查火星的尺寸。", "那半径呢？"
			logger := slog.New(slog.NewTextHandler(testWriter{t}, nil))
			_, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES ($1)`, bot)
			must(err)
			sr, err := si.NewRepo(pool)
			must(err)
			scopes, err := scope.NewService(sr)
			must(err)
			policy := sd.Default(sd.ScopeGroup, group)
			policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead = true, true, true
			policy.ReplyMode = sd.ModeIntentBased
			must(sr.Upsert(ctx, bot, policy))
			repo, err := ci.NewRepo(pool)
			must(err)
			conversation, err := convo.NewService(repo, logger)
			must(err)
			ingress, err := ci.NewIngress(conversation, scopes, nil, logger)
			must(err)
			wire := &consentWire{}
			wire.client = obapp.NewClientService(wire, time.Second, logger)
			must(wire.client.BindIdentity(ob.BotID(bot)))
			accounts := svc.NewAccounts()
			must(accounts.Add(svc.NewAccountConnection("shadow-fixture", bot, wire.client)))
			outbound, err := oi.NewRepo(pool)
			must(err)
			ledger, err := out.NewCoordinator(outbound)
			must(err)
			var generated int
			replier, err := agent.NewReplier(agent.Options{Runtime: interactionFixtureRuntime(func(context.Context, ac.Request) (ac.Result, error) {
				generated++
				return ac.Result{Text: answerText, Model: "fixture"}, nil
			}), Scopes: scopes, Senders: accounts, Recorder: conversation, Outbound: ledger, Logger: logger})
			must(err)
			decisions, err := ii.NewDecisionsRepo(pool)
			must(err)
			decider, err := intent.NewDecider(intent.Options{Scopes: scopes, Recorder: decisions, Executor: replier, Semantic: rolloutClassifier(func(id.Input) {}), Logger: logger})
			must(err)
			live := cfg.Settings{SemanticV3Groups: []cfg.SemanticV3Group{{BotID: bot, GroupID: group}}}
			live.Intent.Enabled, live.AI.Enabled = true, true
			worker, err := ci.NewWorker(repo, intentProcessor{decider: decider, settings: settings.NewProvider(settings.Snapshot{Settings: live})},
				ci.WorkerOptions{Concurrency: 1, MaxAttempts: 1, PollInterval: 5 * time.Millisecond}, logger)
			must(err)
			firstJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, message,
				[]ob.Segment{ob.At(ob.UserID(bot)), ob.Text(sourceText)}, 0)
			var outboundID, conversationID string
			var sourceAt, replyAt time.Time
			var receipt int64
			must(pool.QueryRow(ctx, `SELECT o.id,o.conversation_id,src.created_at,reply.created_at,o.platform_message_id
			 FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id JOIN messages src ON src.id=j.incoming_message_id
			 JOIN messages reply ON reply.outbound_id=o.id AND reply.platform_message_id=o.platform_message_id
			 WHERE j.id=$1 AND o.status='sent' AND o.tool_call_id='final' AND o.text_content=$2 AND NOT (o.payload ? 'interaction_focus')`,
				firstJob, answerText).Scan(&outboundID, &conversationID, &sourceAt, &replyAt, &receipt))
			if len(wire.actions) != 1 || wire.actions[0].Name != ob.ActionSendGroup || receipt != -101 || generated != 1 {
				t.Fatalf("source turn wire=%+v, receipt=%d, generation calls=%d", wire.actions, receipt, generated)
			}
			segments, ok := wire.actions[0].Params["message"].([]ob.Segment)
			if !ok || !reflect.DeepEqual(segments, []ob.Segment{ob.Reply(ob.MessageID(message)), ob.Text(answerText)}) {
				t.Fatalf("source send segments = %+v", segments)
			}
			projected, err := decisions.ProjectConfirmedInteraction(ctx, outboundID)
			must(err)
			if !projected {
				t.Fatal("confirmed reply did not project a completed interaction")
			}

			archive := func(group, sender, platformID int64, text string, control bool) cd.IngestResult {
				t.Helper()
				row, err := repo.Ingest(ctx, cd.IngestInput{BotID: bot, TargetID: group, SenderID: sender, Kind: cd.KindGroup,
					PlatformMessageID: platformID, Text: text, Segments: []ob.Segment{ob.Text(text)}, ArchiveOnly: true, ConsentControl: control})
				must(err)
				return row
			}
			human := archive(group, other, message+1, humanText, false)
			foreign := archive(group+1, other, message+2, "unauthorized conversation sentinel", false)
			archive(group, other, message+3, "excluded control sentinel", true)
			triggerSegments := []ob.Segment{ob.Text(triggerText)}
			if tc.quote {
				triggerSegments = []ob.Segment{ob.Reply(ob.MessageID(message + 1)), ob.Text(triggerText)}
			}
			triggerJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, message+4, triggerSegments, 0)
			archive(group, other, message+5, "future same-conversation sentinel", false)
			var triggerID int64
			var triggerAt, humanAt time.Time
			must(pool.QueryRow(ctx, `SELECT m.id,m.created_at,h.created_at FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id
			 JOIN messages h ON h.id=$2 WHERE j.id=$1 AND m.conversation_id=$3 AND m.sender_id=$4 AND m.platform_message_id=$5 AND m.direction='incoming'`,
				triggerJob, human.MessageID, conversationID, owner, message+4).Scan(&triggerID, &triggerAt, &humanAt))

			decisionState := func() string {
				t.Helper()
				var state, decision string
				must(pool.QueryRow(ctx, `SELECT jsonb_build_array(to_jsonb(d),to_jsonb(s),to_jsonb(r))::text,d.decision
				 FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id
				 JOIN intent_decision_runs r ON r.decision_id=d.id AND r.state='completed' WHERE d.job_id=$1
				 AND s.input->'Task' @> jsonb_build_object('JobID',$1::bigint,'BotID',$2::bigint,'TargetID',$3::bigint,
				 'ConversationID',$4::text,'Message',jsonb_build_object('RowID',$5::bigint,'SenderID',$6::bigint,'MessageID',$7::bigint))`,
					triggerJob, bot, group, conversationID, triggerID, owner, message+4).Scan(&state, &decision))
				if decision != "silent" {
					t.Fatalf("persisted trigger decision = %q, want silent", decision)
				}
				return state
			}
			before := decisionState()
			source := ii.RelationShadowSource{BotID: bot, Kind: "group", TargetID: group, ConversationID: conversationID, OwnerSenderID: owner, CurrentMessageRowID: triggerID}
			input, err := shadowcapture.Capture(ctx, decisions, source)
			must(err)
			foreignSource := source
			foreignSource.TargetID, foreignSource.ConversationID, foreignSource.OwnerSenderID, foreignSource.CurrentMessageRowID = group+1, foreign.ConversationID, other, foreign.MessageID
			if _, err := shadowcapture.Capture(ctx, decisions, foreignSource); err == nil {
				t.Fatal("capture admitted an unauthorized conversation")
			}
			want := intent.RelationShadowInput{
				ConversationKind: "group", HistoryAllowed: true, SelfSender: "agent", TriggerID: "m4",
				Messages: []intent.RelationShadowMessage{
					{ID: "m1", Sender: "member_1", Text: sourceText, AtMS: sourceAt.Sub(triggerAt).Milliseconds(), QQ: intent.RelationShadowQQFacts{Mentions: []string{"agent"}}},
					{ID: "m2", Sender: "agent", Text: answerText, AtMS: replyAt.Sub(triggerAt).Milliseconds(), QQ: intent.RelationShadowQQFacts{Replies: []string{"m1"}}},
					{ID: "m3", Sender: "member_2", Text: humanText, AtMS: humanAt.Sub(triggerAt).Milliseconds()},
					{ID: "m4", Sender: "member_1", Text: triggerText, AtMS: 0},
				},
				Interactions: []intent.RelationShadowInteraction{{ID: "i1", Turns: []intent.RelationShadowTurn{{SourceID: "m1", ReplyID: "m2"}}}},
			}
			selection := intent.RelationShadowSelection{Relation: "continue", InteractionID: "i1", Refs: []string{"m4", "m2"}}
			wantRecipient := "agent"
			if tc.quote {
				want.Messages[3].QQ.Replies = []string{"m3"}
				selection = intent.RelationShadowSelection{Relation: "switch_recipient", AnchorID: "m3", Refs: []string{"m4", "m3"}}
				wantRecipient = "member_2"
			}
			wantJSON, err := json.Marshal(want)
			must(err)
			inputJSON, err := json.Marshal(input)
			must(err)
			if string(inputJSON) != string(wantJSON) {
				t.Fatalf("persisted capture = %s, want %s", inputJSON, wantJSON)
			}
			var calls int
			var actualJSON string
			result := intent.RunRelationShadowModel(ctx, input, func(_ context.Context, req intent.RelationShadowModelRequest) ([]byte, error) {
				calls++
				actualJSON = req.UserPrompt
				return json.Marshal(map[string]any{
					"relation": selection.Relation, "interaction_id": selection.InteractionID, "anchor_id": selection.AnchorID, "refs": selection.Refs,
					"speech_act": "question", "topic_relation": "same_topic", "message_state": "complete", "response_need": "required", "support": "positive",
				})
			})
			if calls != 1 || actualJSON != string(wantJSON) {
				t.Fatalf("model calls = %d, authorized input = %s, want %s", calls, actualJSON, wantJSON)
			}
			var actual intent.RelationShadowInput
			must(json.Unmarshal([]byte(actualJSON), &actual))
			wantResolution := intent.RelationShadowResolution{Status: "bound", Recipient: wantRecipient}
			if result.Status != "BOUND" || result.Resolution != wantResolution || result.ResponseExpected == nil || !*result.ResponseExpected ||
				result.Candidate == nil || !reflect.DeepEqual(result.Candidate.RelationShadowSelection, selection) {
				t.Fatalf("shadow decision = %+v, want %v for %+v", result, wantResolution, selection)
			}
			if got := intent.ResolveRelationShadow(actual, selection); got != result.Resolution {
				t.Fatalf("exact-input resolution = %+v, model runner resolution = %+v", got, result.Resolution)
			}
			if tc.quote {
				contradicted := intent.RelationShadowSelection{Relation: "continue", InteractionID: "i1", Refs: []string{"m4", "m2"}}
				if got := intent.ResolveRelationShadow(actual, contradicted); got.Recipient != "" || got.Status == "bound" {
					t.Fatalf("human quote admitted contradictory bot continuation: %+v", got)
				}
			}
			var sends, decisionCount int
			must(pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_outbound_messages),(SELECT count(*) FROM intent_decisions)`).Scan(&sends, &decisionCount))
			if sends != 1 || len(wire.actions) != 1 || generated != 1 || decisionCount != 2 || decisionState() != before {
				t.Fatalf("read-only shadow changed live state: ledger=%d wire=%d generation=%d decisions=%d", sends, len(wire.actions), generated, decisionCount)
			}
		})
	}
}
