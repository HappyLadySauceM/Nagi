//go:build integration

package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	audit "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	convo "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	cfg "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

type continuationTestCipher struct{}

func (continuationTestCipher) Seal(string) (string, error) { return "", nil }
func (continuationTestCipher) Open(string) (string, error) { return "", nil }

type continuationTestGenerator struct {
	requests   []ac.Request
	firstReply string
	focus      bool
}

func (g *continuationTestGenerator) Run(_ context.Context, req ac.Request) (ac.Result, error) {
	g.requests = append(g.requests, req)
	if len(g.requests) > 1 {
		return ac.Result{Text: "fixture answer", Model: "fixture-generation"}, nil
	}
	text := g.firstReply
	if g.focus {
		_, footer, found := strings.Cut(req.Messages[0].Content, "NAGI_FOCUS_")
		if !found {
			return ac.Result{}, errors.New("fixture generation did not receive a focus marker")
		}
		text += "\nNAGI_FOCUS_" + strings.Fields(footer)[0] + ` {"kind":"clarification","anchor":"哪个观测地点","expected_slots":["观测地点"]}`
	}
	return ac.Result{Text: text, Model: "fixture-generation"}, nil
}

func TestContinuationIngressWorker(t *testing.T) {
	type scenario struct {
		name, relation, trigger                                         string
		foreign, otherOwner, ambiguous, reply, review, focus, truncated bool
	}
	cases := []scenario{
		{name: "truncated source rejects a binding", relation: "continuation", trigger: nextQuestion, truncated: true},
		{name: "ambiguous address with a verified question", relation: "new", ambiguous: true, reply: true},
		{name: "ambiguous address on a statement", relation: "new", ambiguous: true},
		{name: "verified other recipient", relation: "new", foreign: true},
		{name: "other receipt owner", relation: "new", otherOwner: true},
		{name: "review routes a new topic without old materials", relation: "new", reply: true, review: true},
	}
	for _, focus := range []bool{false, true} {
		kind := "general"
		if focus {
			kind = "clarification"
		}
		for _, sample := range []struct {
			relation, trigger string
			reply             bool
		}{
			{"continuation", nextQuestion, true},
			{"supplement", "观测地点在北郊。", true},
			{"correction", "刚才说错了，观测地点是南郊。", true},
			{"closure", "已经解决了，不用继续。", false},
			{"new", "Nagi，木材要怎么防潮？", true},
		} {
			cases = append(cases, scenario{
				name: kind + "/" + sample.relation, relation: sample.relation,
				trigger: sample.trigger, reply: sample.reply, focus: focus,
			})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			pool := isolatedE4WorkerPool(t, ctx)
			spans := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
			original := otel.GetTracerProvider()
			otel.SetTracerProvider(tp)
			t.Cleanup(func() {
				otel.SetTracerProvider(original)
				if err := tp.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const bot, group, owner, message int64 = 7213900, 7213901, 7213902, 7213903
			const primaryModel = "fixture-systemone"
			firstAddressedQuestion, firstReply, trigger := "Nagi，"+firstQuestion, invitationText, nextQuestion
			if tc.trigger != "" {
				firstAddressedQuestion = "Nagi，帮我看看今晚能否观星？"
				firstReply, trigger = "还需要知道是哪个观测地点。", tc.trigger
			}
			if tc.truncated {
				firstAddressedQuestion += strings.Repeat("甲", 260) + "截断之外"
			}
			modelRequests := 1
			if tc.ambiguous && !tc.reply {
				trigger = "星图上的线看着挺密。"
			}
			if tc.ambiguous && tc.reply {
				modelRequests = 2
			}
			if tc.review {
				firstAddressedQuestion, firstReply, trigger = "nagi 在不在？", "在，怎么啦？", "你知道我喜欢吃什么嘛？"
				modelRequests = 2
			}
			var primaryCalls atomic.Int32
			type modelRequest struct {
				Model     string
				State     json.RawMessage
				Questions map[string]struct {
					Criteria     map[string]string
					Instructions string
				}
			}
			secondRequest := make(chan modelRequest, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/systemone":
					turn := primaryCalls.Add(1)
					var req modelRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != primaryModel {
						t.Errorf("invalid SystemOne request: model=%q err=%v", req.Model, err)
						http.Error(w, "primary request", 400)
						return
					}
					if turn == 2 {
						secondRequest <- req
					}
					var state intentapp.RelationShadowInput
					if err := json.Unmarshal(req.State, &state); err != nil {
						t.Errorf("invalid ModelState: %v", err)
						http.Error(w, "model state", 400)
						return
					}
					choices := fixtureParticipationOptions(state.TriggerID, "new_to_bot")
					if turn >= 2 {
						sourceText := firstAddressedQuestion
						if tc.truncated {
							sourceText = string([]rune(sourceText)[:256])
						}
						if len(state.Messages) != 3 || state.TriggerID != "m3" || state.Messages[0].Text != sourceText ||
							state.Messages[0].TextTruncated != tc.truncated || state.Messages[1].Text != firstReply ||
							state.Messages[0].Sender == state.SelfSender || state.Messages[1].Sender != state.SelfSender || state.Messages[2].Sender == state.SelfSender ||
							!strings.Contains(state.Messages[2].Text, trigger) || (len(state.Interactions) == 1) != !tc.otherOwner {
							t.Errorf("invalid continuation window: %+v", state)
						}
						if tc.trigger != "" && len(state.Interactions) == 1 {
							candidate := state.Interactions[0]
							kind := "general"
							var slots []string
							if tc.focus {
								kind, slots = "clarification", []string{"观测地点"}
							}
							if len(candidate.Turns) != 1 || candidate.ID != "i1" {
								t.Errorf("unexpected projected candidate: %+v", candidate)
							} else if round := candidate.Turns[0]; round.SourceID != "m1" || round.ReplyID != "m2" || !round.Current ||
								round.Kind != kind || round.EvidenceIncomplete != tc.truncated || !slices.Equal(round.ExpectedSlots, slots) || round.TopicSwitchAllowed {
								t.Errorf("unexpected projected round: %+v", round)
							}
							if tc.relation == "closure" && !slices.Equal(state.Messages[2].QQ.Replies, []string{"m2"}) {
								t.Error("QQ reference did not resolve to the delivered reply alias")
							}
						}
						switch {
						case tc.truncated:
							choices["action"] = "uncertain"
							if _, present := req.Questions["action"].Criteria["follow_up@t2"]; present {
								t.Error("truncated turn was offered as a bindable action")
							}
						case tc.relation == "continuation":
							choices["action"] = "follow_up@t2"
						case tc.relation == "supplement":
							choices["action"], choices["previous_task_progress"] = "answer@t2", "awaiting_input@t2"
						case tc.relation == "correction":
							choices["action"] = "revise@t2"
						case tc.relation == "closure":
							choices["action"], choices["previous_task_effect"], choices["task_effect_evidence"] = "ack", "complete@t2", state.TriggerID
						case tc.review || tc.ambiguous && tc.reply:
							choices["memory_action"] = "recall"
							if strings.Contains(req.Questions["action"].Instructions, "独立核对") {
								choices["information_needs.personal_memory"], choices["subject_resolution"] = "yes", "resolved"
								choices["memory_subjects."+state.Messages[len(state.Messages)-1].Sender] = "yes"
							}
						case tc.ambiguous || tc.otherOwner:
							choices["action"] = "uncertain"
						case tc.foreign:
							choices["action"] = "to_other"
						}
					}
					answers := map[string]any{}
					for key, question := range req.Questions {
						answer := fixtureParticipationChoice(key, choices)
						if key == "human_recipient_evidence" {
							answer = "none"
						}
						if tc.foreign && strings.HasPrefix(key, "mention_roles.") {
							answer = "addressee"
						}
						if _, ok := question.Criteria[answer]; !ok {
							t.Errorf("SystemOne field %s lacks expected choice %s", key, answer)
						}
						field := "choice"
						switch key {
						case "action":
							field = "label"
						case "refs":
							field = "category"
						}
						answers[key] = map[string]string{field: answer}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
				default:
					t.Errorf("unexpected upstream path: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			_, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
			must(err)
			sr, err := si.NewRepo(pool)
			must(err)
			scopes, err := scope.NewService(sr)
			must(err)
			policy := sd.Default(sd.ScopeGroup, group)
			policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead = true, true, true
			policy.ReplyMode = sd.ModeIntentBased
			policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
			must(sr.Upsert(ctx, bot, policy))
			repo, err := ci.NewRepo(pool)
			must(err)
			conversation, err := convo.NewService(repo, logger)
			must(err)
			ingress, err := ci.NewIngress(conversation, scopes, nil, logger)
			must(err)
			accounts := svc.NewAccounts()
			wire := &consentWire{}
			wire.client = obapp.NewClientService(wire, time.Second, logger)
			must(wire.client.BindIdentity(ob.BotID(bot)))
			must(accounts.Add(svc.NewAccountConnection("fixture", bot, wire.client)))
			outbound, err := oi.NewRepo(pool)
			must(err)
			ledger, err := out.NewCoordinator(outbound)
			must(err)
			gen := &continuationTestGenerator{firstReply: firstReply, focus: tc.focus}
			replier, err := agent.NewReplier(agent.Options{Runtime: gen, Scopes: scopes, Senders: accounts, Recorder: conversation, Outbound: ledger, Logger: logger})
			must(err)

			live := cfg.Settings{SemanticV3Groups: []cfg.SemanticV3Group{{BotID: bot, GroupID: group}}}
			live.Role.CallNames = map[int64]string{bot: "Nagi"}
			live.Intent.Enabled, live.Intent.Provider, live.Intent.Model = true, "systemone", primaryModel
			live.AI.Enabled = true
			now := time.Now()
			live.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{
				{ID: "fixture-intent", Usage: "intent", Protocol: "systemone", Model: primaryModel, BaseURL: upstream.URL + "/systemone", Version: 1, VerifiedVersion: 1, VerifiedAt: now},
				{ID: "fixture-generation", Usage: "generation", Protocol: "openai", Model: "fixture-generation", BaseURL: upstream.URL, Version: 1, VerifiedVersion: 1, VerifiedAt: now},
			}, Defaults: map[string]string{"intent": "fixture-intent", "generation": "fixture-generation"}}
			settingsRepo, err := settingsinfra.NewRepo(pool)
			must(err)
			revision, err := settingsRepo.Insert(ctx, live, "continuation-fixture")
			must(err)
			provider := settings.NewProvider(settings.Snapshot{Settings: live, Version: revision.Version})
			catalog, err := settings.NewService(settings.Options{Repository: settingsRepo, Provider: provider, Cipher: continuationTestCipher{}, Logger: logger})
			must(err)
			workerConfig := &config.Config{Worker: config.Worker{Concurrency: 1, MaxPendingJobs: 10, PollInterval: config.Duration(5 * time.Millisecond)}}
			prompts, err := buildPromptService(workerConfig, logger, pool, provider)
			must(err)
			recorder, err := audit.NewAIRecorder(pool)
			must(err)
			worker, decisions, _, _, replay, err := buildWorker(workerConfig, logger, pool, provider, catalog, nil, prompts, nil, scopes, conversation, accounts, replier, nil, recorder, nil, nil)
			must(err)

			firstSegments := []ob.Segment{ob.Text(firstAddressedQuestion)}
			if tc.truncated {
				firstSegments = append([]ob.Segment{ob.At(ob.UserID(bot))}, firstSegments...)
			}
			firstJob, firstTopic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, message, firstSegments, 0, func(job int64) bool {
				var projected bool
				must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_interaction_turns t JOIN message_jobs j ON j.incoming_message_id=t.source_message_id WHERE j.id=$1)`, job).Scan(&projected))
				return projected
			})
			sender := owner
			segments := []ob.Segment{ob.Text(trigger)}
			var followUpTopic int64
			if tc.relation == "closure" {
				segments = append([]ob.Segment{ob.Reply(-101)}, segments...)
				followUpTopic = firstTopic
			}
			if tc.foreign {
				segments = append([]ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": strconv.FormatInt(owner+10, 10)}}}, segments...)
			}
			if tc.otherOwner {
				sender++
			}
			secondJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, message+1, segments, followUpTopic)
			for _, job := range []int64{firstJob, secondJob} {
				var traceID, auditStatus string
				var configRevision int64
				must(pool.QueryRow(ctx, `SELECT trace_id,status,config_version FROM ai_audit_runs WHERE job_id=$1`, job).Scan(&traceID, &auditStatus, &configRevision))
				assertContinuationTrace(t, spans.Ended(), traceID)
				if configRevision != revision.Version || auditStatus != "done" {
					t.Errorf("job %d audit status=%s revision=%d (want done, %d)", job, auditStatus, configRevision, revision.Version)
				}
			}
			if primaryCalls.Load() != int32(modelRequests+1) {
				t.Errorf("SystemOne calls=%d, want %d for both turns", primaryCalls.Load(), modelRequests+1)
			}
			want := []string{firstReply}
			if tc.reply {
				want = append(want, "fixture answer")
			}
			if len(wire.actions) != len(want) || len(gen.requests) != len(want) {
				t.Fatalf("send calls=%d, generation calls=%d, want %d", len(wire.actions), len(gen.requests), len(want))
			}
			for i, action := range wire.actions {
				if action.Name != ob.ActionSendGroup || action.Params["group_id"] != group || ob.PlainText(action.Params["message"].([]ob.Segment)) != want[i] || gen.requests[i].SenderID != owner {
					t.Errorf("turn %d sent unexpected message or used an ineligible generation owner", i+1)
				}
			}
			var receiptCount, ownedReceiptCount int
			must(pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status='sent' AND tool_call_id='final' AND target_kind='group' AND target_id=$3 AND ((job_id=$1 AND platform_message_id=-101) OR (job_id=$2 AND platform_message_id=-102))) FROM agent_outbound_messages WHERE job_id IN ($1,$2)`, firstJob, secondJob, group).Scan(&receiptCount, &ownedReceiptCount))
			if receiptCount != len(want) || ownedReceiptCount != len(want) {
				t.Errorf("outbound rows=%d confirmed=%d, want %d each", receiptCount, ownedReceiptCount, len(want))
			}
			var decision, reason string
			var bound bool
			var decisionID int64
			must(pool.QueryRow(ctx, `SELECT d.id,d.decision,d.reason_code,COALESCE(s.semantic#>>'{group_participation,bound_reply_message_id}'='-101',false)
				FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id WHERE d.job_id=$1`, secondJob).Scan(&decisionID, &decision, &reason, &bound))
			replyReason := id.ReasonFocusFollowup
			independent := tc.review || tc.ambiguous && tc.reply || tc.trigger != "" && tc.relation == "new"
			if independent {
				replyReason = id.ReasonSceneDirected
				for _, message := range gen.requests[1].Messages {
					if strings.Contains(message.Content, firstAddressedQuestion) || strings.Contains(message.Content, firstReply) {
						t.Fatalf("an unrelated prior task leaked into reply generation: %q", message.Content)
					}
				}
			}
			if tc.relation == "closure" {
				if decision != "silent" || reason != id.ReasonTurnClosed {
					t.Errorf("closure decision=%s reason=%s", decision, reason)
				}
			} else if tc.reply && (decision != "reply" || reason != replyReason || bound == independent) || !tc.reply && (decision != "silent" || bound) {
				t.Errorf("second decision=%s reason=%s receipt bound=%t; want reply=%t", decision, reason, bound, tc.reply)
			}
			if !tc.reply && tc.relation != "closure" && !tc.truncated {
				return
			}
			snapshot, err := decisions.Snapshot(ctx, decisionID)
			must(err)
			freeze := snapshot.Input.GroupParticipationFreeze
			if freeze == nil || freeze.First.Model != primaryModel || len(freeze.Turns) != 1 ||
				!strings.Contains(freeze.First.Response, `"action":`) {
				t.Fatalf("classification snapshot: %+v", freeze)
			}
			if tc.trigger != "" {
				var request intentcontracts.GroupParticipationRequest
				must(json.Unmarshal([]byte(freeze.First.Request), &request))
				modelState, err := request.ModelState()
				must(err)
				select {
				case got := <-secondRequest:
					if !bytes.Equal(got.State, modelState) {
						t.Fatal("HTTP state differs from the frozen request's ModelState")
					}
					var recorded modelRequest
					must(json.Unmarshal([]byte(freeze.First.RenderedPrompt), &recorded.Questions))
					actual, err := json.Marshal(got.Questions)
					must(err)
					expected, err := json.Marshal(recorded.Questions)
					must(err)
					if !bytes.Equal(actual, expected) || !hasFixtureSubjectQuestions(got.Questions) {
						t.Fatal("HTTP questions differ from the frozen options")
					}
				default:
					t.Fatal("missing captured HTTP ModelState")
				}
				audit, result := freeze.Dialogue, snapshot.Classification.GroupParticipation
				wantFirstRefs := []string{"m3"}
				wantRefs := wantFirstRefs
				if !independent && !tc.truncated {
					wantRefs = []string{"m3", "m1", "m2"}
					if tc.relation == "closure" {
						wantRefs = []string{"m3", "m2", "m1"}
					}
				}
				wantCandidates, wantTruncated := 1, 0
				wantAction := map[string]string{
					"continuation": "follow_up@t2", "supplement": "answer@t2", "correction": "revise@t2",
					"closure": "ack", "new": "new_to_bot",
				}[tc.relation]
				if tc.truncated {
					wantCandidates, wantTruncated, wantAction = 0, 1, "uncertain"
				}
				if audit == nil || audit.CandidateCount != wantCandidates || audit.TruncatedMessages != wantTruncated ||
					audit.First == nil || audit.Final == nil || audit.First.Action != wantAction || audit.Final.Action != wantAction || !slices.Equal(audit.First.Refs, wantFirstRefs) || !slices.Equal(audit.Final.Refs, wantRefs) {
					t.Fatalf("decoded and applied selections: %+v", audit)
				}
				switch {
				case tc.truncated:
					if audit.BindingKind != "none" || result.Binding != nil || result.CandidateBound || result.BoundSourceMessageID != 0 || result.BoundReplyMessageID != 0 {
						t.Fatalf("incomplete source unexpectedly bound to a turn: %+v", result)
					}
					return
				case independent:
					if audit.BindingKind != "none" || result.Binding != nil || result.BoundSourceMessageID != 0 || result.BoundReplyMessageID != 0 {
						t.Fatalf("independent request retained a task binding: %+v", result)
					}
				case tc.relation == "closure":
					if audit.BindingKind != "closure" || result.Closure == nil || result.Binding != nil {
						t.Fatalf("closure lost the selected turn: %+v", result)
					}
					return
				default:
					if audit.BindingKind != "task" || result.Binding == nil || result.BoundSourceMessageID != message || result.BoundReplyMessageID != -101 {
						t.Fatalf("same request lost the delivered turn: %+v", result)
					}
					var roles []string
					for _, m := range gen.requests[1].Messages {
						if strings.Contains(m.Content, firstAddressedQuestion) || strings.Contains(m.Content, firstReply) || m.CurrentInbound {
							roles = append(roles, m.Role)
						}
					}
					if !slices.Equal(roles, []string{"user", "assistant", "user"}) {
						t.Fatalf("generation did not receive the full source, reply and trigger in order: %v", roles)
					}
				}
				if tc.focus || (tc.relation != "continuation" && tc.relation != "correction") {
					return
				}
			}

			if tc.review && (freeze.Review == nil || freeze.Dialogue == nil || freeze.Dialogue.First.ReplyPath != id.ReplyPathOrdinary ||
				freeze.Dialogue.Final.Addressee != "bot" || freeze.Dialogue.ReviewStatus != "applied" ||
				snapshot.Classification.GroupParticipation.Binding != nil) {
				t.Fatalf("review decision snapshot: %+v", freeze)
			}
			if tc.ambiguous && (freeze.Dialogue == nil || freeze.Dialogue.Final == nil || freeze.Dialogue.Final.Action != "new_to_bot") {
				t.Fatalf("server did not resolve the verified question: %+v", freeze.Dialogue)
			}
			replay.WithReplayBudgetPlanner(func(_ context.Context, params intentcontracts.ReplayParameters) intentcontracts.ReplayBudgetPlan {
				plan := params.Budget
				plan.RequestLimit = modelRequests - 1
				return plan
			})
			estimate, err := replay.EstimateModelReplay(ctx, decisionID)
			must(err)
			if estimate.ConfirmationToken != "" || estimate.ReasonCode != "semantic_replay_budget_exhausted" {
				t.Fatalf("insufficient request budget: %+v", estimate)
			}
			replay.WithReplayBudgetPlanner(nil)
			estimate, err = replay.EstimateModelReplay(ctx, decisionID)
			must(err)
			if estimate.EstimatedExternalRequests != modelRequests || estimate.ConfirmationToken == "" {
				t.Fatalf("request budget estimate: %+v", estimate)
			}
			evaluation, err := replay.ReplayModelConfirmed(ctx, decisionID, estimate.ConfirmationToken, "", "")
			must(err)
			run := evaluation.After
			if run.Replay == nil || run.Replay.Status != "completed" || run.Replay.ExternalRequests != modelRequests ||
				run.Summary.Decision != "reply" || run.Summary.ReasonCode != replyReason || primaryCalls.Load() != int32(2*modelRequests+1) ||
				len(wire.actions) != 2 || len(gen.requests) != 2 {
				t.Fatalf("replay=%+v requests=%d sends=%d", run.Replay, primaryCalls.Load(), len(wire.actions))
			}
			must(repo.RecallGroupSource(ctx, cd.GroupRecall{BotID: bot, GroupID: group, PlatformMessageID: message, SenderID: owner, OperatorID: owner, ReceivedAt: time.Now()}))
			run, err = replay.ReplayModel(ctx, decisionID)
			must(err)
			if run.Replay == nil || run.Replay.Status != "not_comparable" || run.Replay.ReasonCode != "participation_replay_source_unavailable" ||
				primaryCalls.Load() != int32(2*modelRequests+1) {
				t.Fatalf("recall replay=%+v requests=%d", run.Replay, primaryCalls.Load())
			}
		})
	}
}

func assertContinuationTrace(t *testing.T, spans []sdktrace.ReadOnlySpan, auditTraceID string) {
	t.Helper()
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range spans {
		if span.SpanContext().TraceID().String() == auditTraceID {
			if span.Name() == "nagi.message.receive" || span.Name() == "nagi.message.persist" || span.Name() == "nagi.message.process" {
				if byName[span.Name()] != nil {
					t.Errorf("duplicate %s span on audit trace %s", span.Name(), auditTraceID)
				}
				byName[span.Name()] = span
			}
		}
	}
	receive, persist, process := byName["nagi.message.receive"], byName["nagi.message.persist"], byName["nagi.message.process"]
	if receive == nil || persist == nil || process == nil {
		t.Errorf("audit trace %s missing receive=%t persist=%t process=%t", auditTraceID, receive != nil, persist != nil, process != nil)
		return
	}
	if receive.Parent().IsValid() || persist.Parent().SpanID() != receive.SpanContext().SpanID() || process.Parent().SpanID() != persist.SpanContext().SpanID() || persist.SpanKind() != trace.SpanKindProducer || process.SpanKind() != trace.SpanKindConsumer {
		t.Errorf("audit trace %s does not have receive → persist → process ancestry", auditTraceID)
	}
}
