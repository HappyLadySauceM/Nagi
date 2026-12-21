//go:build integration

package assembly

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	replytool "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	auditinfra "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	directorydomain "github.com/HappyLadySauceM/Nagi/internal/directory/domain"
	directoryinfra "github.com/HappyLadySauceM/Nagi/internal/directory/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	plugincontracts "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestGroupReplyInputUsesOneCommittedSystemOneDecision(t *testing.T) {
	for _, mode := range []string{"supplement", "interleaved", "picture", "independent", "redirect", "quoted_redirect", "quoted_other_comment",
		"failed", "recalled", "stop", "closure", "closure_other", "unaddressed_stop", "rejected_redirect", "rejected_closure", "explicit_fallback", "explicit_resume", "explicit_cross_group"} {
		t.Run(mode, func(t *testing.T) { testCommittedReplyInput(t, mode) })
	}
}

func testCommittedReplyInput(t *testing.T, mode string) {
	pool := isolatedE4WorkerPool(t, t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, speaker, rootPlatform, updatePlatform int64 = 7811, 7812, 7813, 7814, 7815
	const pictureDescription = "SYNTH_REPLY_SCREENSHOT"
	const interjection = "这句只是另一位群友的感叹"
	original, update := "Nagi，帮我看看这条报错", "请顺便解释修复原因"
	updateSegments := []ob.Segment{ob.Text(update)}
	if mode == "picture" {
		update, updateSegments = "", []ob.Segment{{Type: ob.SegImage, Data: map[string]string{"file": "fixture-image"}}}
	} else if mode == "independent" {
		update = "Nagi，另外问个问题，怎么重命名文件？"
		updateSegments = []ob.Segment{ob.Text(update)}
	} else if mode == "redirect" {
		update = "刚才那条还是请群里的同学看吧"
		updateSegments = []ob.Segment{ob.Text(update)}
	} else if mode == "quoted_redirect" || mode == "quoted_other_comment" {
		update, updateSegments = "", []ob.Segment{ob.Reply(ob.MessageID(rootPlatform)), {Type: ob.SegAt, Data: map[string]string{"qq": "7816"}}}
		if mode == "quoted_other_comment" {
			update = "只是给你看看我刚才发了什么"
			updateSegments = append(updateSegments, ob.Text(update))
		}
	} else if mode == "stop" || mode == "unaddressed_stop" {
		update = "Nagi，刚才请你查的任务先停一下"
		updateSegments = []ob.Segment{ob.Text(update)}
		if mode == "stop" {
			updateSegments = append([]ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "7811"}}}, updateSegments...)
		}
	} else if mode == "closure" || mode == "rejected_closure" {
		update = "Nagi，前面那件事已经解决"
		updateSegments = []ob.Segment{ob.Text(update)}
	} else if mode == "closure_other" {
		update = "我刚才问的事有人解决了，就不用继续查了"
		updateSegments = []ob.Segment{ob.At(7816), ob.Text(update)}
	}
	_, err := pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	must(err)
	policies, err := scopeinfra.NewRepo(pool)
	must(err)
	policy := scope.Default(scope.ScopeGroup, group)
	policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead, policy.ReplyMode = true, true, true, scope.ModeIntentBased
	must(policies.Upsert(ctx, bot, policy))
	if mode == "explicit_cross_group" {
		target := scope.Default(scope.ScopeGroup, group+1)
		target.Enabled, target.StoreMessages, target.ReplyMode = true, true, scope.ModeIntentBased
		must(policies.Upsert(ctx, bot, target))
	}
	scopes, err := scopeapp.NewService(policies)
	must(err)
	inbox, err := conversationinfra.NewRepo(pool)
	must(err)
	journal, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	book, err := outboundinfra.NewRepo(pool)
	must(err)
	ledger, err := outboundapp.NewCoordinator(book)
	must(err)
	audit, err := auditinfra.NewAIRecorder(pool)
	must(err)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var rootCalls, updateCalls, otherCalls, visionCalls, generations atomic.Int32
	systemOne := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			State     intentapp.RelationShadowInput
			Questions map[string]json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error("invalid SystemOne request")
			return
		}
		window := request.State
		if !hasFixtureParticipationQuestions(request.Questions) {
			t.Error("subject choice fields missing from the standard model")
		}
		addressee, relation, responseNeed, path, control, refs := "directed_to_this_robot", "new", "needed", "ordinary", "none", window.TriggerID
		if slices.ContainsFunc(window.Messages, func(m intentapp.RelationShadowMessage) bool {
			return m.ID == window.TriggerID && m.Text == interjection
		}) {
			otherCalls.Add(1)
			addressee, responseNeed = "address_unclear", "none"
			if window.PendingRequestID != "" {
				t.Error("intervening speaker received another person's pending request binding")
			}
		} else if window.PendingRequestID == "" {
			rootCalls.Add(1)
		} else {
			updateCalls.Add(1)
			if !slices.ContainsFunc(window.Messages, func(m intentapp.RelationShadowMessage) bool {
				return m.ID == window.PendingRequestID && m.Text == original
			}) {
				t.Error("missing scoped pending request")
			}
			refs += "," + window.PendingRequestID
			switch mode {
			case "supplement", "interleaved", "picture", "recalled":
				relation = "supplement"
			case "redirect":
				addressee, relation = "directed_to_other_person", "correction"
			case "quoted_redirect", "quoted_other_comment":
				addressee, relation, responseNeed = "directed_to_other_person", "new", "none"
			case "stop", "unaddressed_stop":
				relation, responseNeed, control = "closure", "none", "stop_task"
			case "closure":
				relation, responseNeed = "closure", "none"
			case "closure_other":
				addressee, relation, responseNeed = "directed_to_other_person", "closure", "none"
			case "rejected_closure":
				relation, responseNeed, control = "closure", "none", "mute_request"
			case "rejected_redirect":
				addressee, relation, responseNeed, control = "directed_to_other_person", "correction", "none", "mute_request"
			case "failed":
				w.WriteHeader(http.StatusBadGateway)
				return
			}

			if mode == "picture" {
				path = "tool_or_media"
				refs = window.TriggerID
				if window.CurrentImage["description"] != pictureDescription {
					t.Error("SystemOne did not receive the screenshot description")
				}
			}
			if mode == "recalled" {
				if err := inbox.RecallGroupSource(r.Context(), conversation.GroupRecall{BotID: bot, GroupID: group, SenderID: speaker, OperatorID: speaker,
					PlatformMessageID: updatePlatform, ReceivedAt: time.Now()}); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
		}
		action := "new_to_bot"
		if responseNeed == "none" {
			action = "ack"
		}
		if addressee == "directed_to_other_person" {
			action = "to_other"
		} else if addressee == "address_unclear" {
			action = "uncertain"
		}
		options := fixtureParticipationOptions(refs, action)
		options["control"] = control
		if path == "tool_or_media" {
			options["capability_needs.media"] = "yes"
		}
		if window.PendingRequestID != "" {
			switch relation {
			case "supplement":
				options["action"] = "answer@pending"
				options["previous_task_progress"] = "awaiting_input@pending"
			case "correction":
				if addressee == "directed_to_other_person" {
					options["previous_task_effect"], options["task_effect_evidence"] = "transfer@pending", window.TriggerID
				} else {
					options["action"] = "revise@pending"
				}
			case "closure":
				options["previous_task_effect"], options["task_effect_evidence"] = "cancel@pending", window.TriggerID
			}
		}
		writeFixtureParticipation(t, w, options, request.Questions)
	}))
	defer systemOne.Close()
	vision := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visionCalls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), "data:image/png;base64,") || strings.Contains(string(body), original) {
			t.Error("invalid vision request")
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+pictureDescription+`"}}]}`)
	}))
	defer vision.Close()
	systemOneProfile := models.Profile{ID: "fixture-systemone", Usage: "intent", Protocol: "systemone", Model: "fixture-systemone", BaseURL: systemOne.URL, Version: 1, TimeoutSeconds: 5}
	visionProfile := models.Profile{ID: "fixture-vision", Usage: "generation", Protocol: "openai", Model: "fixture-vision",
		BaseURL: vision.URL, Images: true, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now(), TimeoutSeconds: 5}
	modelCatalog := models.Catalog{Defaults: map[string]string{"intent": systemOneProfile.ID}, Profiles: []models.Profile{systemOneProfile}}
	router := newSemanticRouter(settingsapp.NewProvider(settingsapp.Snapshot{Settings: settingsdomain.Settings{Models: modelCatalog}}),
		intentImageFixtureModels{"intent": {Profile: systemOneProfile}, models.IntentImageDefault: {Profile: visionProfile}}, logger)
	probe := &backgroundProbe{policy: policy}
	router.background = intentapp.IntentBackground{Grants: probe, Scopes: scopes}
	router.imageBackground = router.background
	router.relationSource = journal.ReadGroupParticipationSource
	router.participationReplaySource = journal.WithParticipationReplaySource
	router.pendingReplyInputOrigin = journal.PendingReplyInputOrigin
	router.imageSource = journal.WithIntentImageSource
	png, err := os.ReadFile("../../../internal/models/infrastructure/testdata/probe.png")
	must(err)
	router.currentImageReader = intentImageFixtureReader(func(context.Context, int64, string, []ob.Segment, string) ([]media.Part, error) {
		index := 0
		return []media.Part{{PictureSegment: &index, MIME: "image/png", Base64: base64.StdEncoding.EncodeToString(png)}}, nil
	})

	ingest := func(platform, sender int64, text string, segments []ob.Segment) (conversation.IngestResult, error) {
		message, err := inbox.Ingest(ctx, conversation.IngestInput{BotID: bot, TargetID: group, Kind: conversation.KindGroup,
			SenderID: sender, PlatformMessageID: platform, Text: text, Segments: segments})
		if err == nil {
			_, err = pool.Exec(ctx, "UPDATE group_topic_routes SET status='unrelated' WHERE id=$1", message.MessageID)
		}
		return message, err
	}
	root, err := ingest(rootPlatform, speaker, original, []ob.Segment{ob.Text(original)})
	must(err)
	var updateJob atomic.Int64
	var otherJob atomic.Int64
	ingestError := make(chan error, 1)
	race := &replyInputRaceLedger{Coordinator: ledger, arrive: func() {
		if mode == "interleaved" {
			other, err := ingest(updatePlatform+1, speaker+1, interjection, []ob.Segment{ob.Text(interjection)})
			if err != nil {
				ingestError <- err
				return
			}
			otherJob.Store(other.JobID)
		}
		message, err := ingest(updatePlatform, speaker, update, updateSegments)
		if err != nil {
			ingestError <- err
			return
		}
		updateJob.Store(message.JobID)
	}}
	sent := make(chan intent.Task, 3)
	send := replyInputExecutor(func(run context.Context, task intent.Task, _ []intent.Message) error {
		attempt := generations.Add(1)
		body := fmt.Sprintf("fixture answer %d", attempt)
		if mode == "explicit_resume" || (mode == "explicit_fallback" || mode == "explicit_cross_group") && attempt == 1 {
			scope := pluginsapp.Scope{BotID: task.BotID, JobID: task.JobID, ClaimToken: task.ClaimToken, ConversationID: task.ConversationID,
				Kind: task.Kind, TargetID: task.TargetID, SenderID: task.Message.SenderID, MessageID: task.Message.MessageID,
				Permissions: map[string]bool{replytool.Permission: true, "qq.cross_conversation": true}}
			target := group
			if mode == "explicit_cross_group" {
				target++
			}
			provider := builtin.NewPublicProvider(builtin.PublicOptions{Send: func(call context.Context, command ob.PublicCommand) (plugincontracts.SendReceipt, error) {
				return replytool.SendPublic(call, replytool.Options{Ledger: race, Limits: outbounddomain.Limits{MaxMessages: 2, MaxTotalChars: 1000, MaxCharsPerMessage: 500}},
					command, func(context.Context, ob.PublicCommand) (ob.PublicResult, error) {
						sent <- task
						return ob.PublicResult{MessageID: task.Message.MessageID + 50}, nil
					})
			}})
			tools, err := provider.Tools(run)
			if err != nil {
				return err
			}
			for _, tool := range tools {
				if tool.Descriptor.ID == replytool.ToolID {
					_, err = pluginsapp.Guard(scope, tool.Descriptor, tool.Invoke)(pluginsapp.WithToolCallID(run, "fixture-send"),
						fmt.Sprintf(`{"message_type":"group","group_id":%d,"message":%q}`, target, body))
					return err
				}
			}
			return errors.New("fixture could not find qq.send_msg")
		}
		reserved, err := ledger.Reserve(run, outboundapp.Request{JobID: task.JobID, BotID: task.BotID, ClaimToken: task.ClaimToken,
			ConversationID: task.ConversationID, ToolCallID: "final", TargetKind: "group", TargetID: task.TargetID,
			Text:   body,
			Limits: outbounddomain.Limits{MaxMessages: 2, MaxTotalChars: 1000, MaxCharsPerMessage: 500}})
		if err != nil {
			return err
		}
		defer ledger.Cancel(context.WithoutCancel(run), reserved.ID, reserved.ClaimToken)
		_, err = outboundapp.Deliver(run, race, reserved.ID, func(context.Context) (int64, error) {
			sent <- task
			return task.Message.MessageID + 50, nil
		}, reserved.ClaimToken)
		return err
	})
	decider, err := intentapp.NewDecider(intentapp.Options{Scopes: scopes, Recorder: journal, Semantic: router, Logger: logger,
		Executor: intentapp.ReplyInputMerger{Store: journal, Next: send},
		Dynamic: func() intentapp.RuntimeConfig {
			return intentapp.RuntimeConfig{Enabled: true, AIEnabled: true, GroupParticipation: true}
		},
		CallName: func(context.Context, int64) (string, string) { return "Nagi", "fixture" },
	})
	must(err)
	worker, err := conversationinfra.NewWorker(inbox, intentProcessor{decider: decider}, conversationinfra.WorkerOptions{
		Concurrency: 1, PollInterval: 5 * time.Millisecond, Audit: audit,
		PrepareRun: func(run context.Context) (context.Context, int64) {
			return context.WithValue(run, runTimeoutKey{}, 15*time.Second), 0
		},
	}, logger)
	must(err)
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() { cancel(); must(<-done) }()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	var rootState, updateState, otherState string
	for {
		if id := updateJob.Load(); id > 0 {
			must(pool.QueryRow(ctx, "SELECT status FROM message_jobs WHERE id=$1", root.JobID).Scan(&rootState))
			must(pool.QueryRow(ctx, "SELECT status FROM message_jobs WHERE id=$1", id).Scan(&updateState))
			if otherID := otherJob.Load(); otherID > 0 {
				must(pool.QueryRow(ctx, "SELECT status FROM message_jobs WHERE id=$1", otherID).Scan(&otherState))
			}
			if rootState != "pending" && rootState != "processing" && updateState != "pending" && updateState != "processing" &&
				otherState != "pending" && otherState != "processing" {
				break
			}
		}
		select {
		case <-poll.C:
		case err := <-ingestError:
			t.Fatalf("ingest before physical write: %v", err)
		case <-ctx.Done():
			t.Fatalf("queue did not settle at concurrency 1: origin=%s update=%s", rootState, updateState)
		}
	}
	wantUpdateCalls := int32(1)
	if mode == "independent" {
		wantUpdateCalls = 0
	}
	if rootCalls.Load() != 0 || updateCalls.Load() != wantUpdateCalls || (mode == "interleaved") != (otherCalls.Load() == 1) {
		t.Fatalf("root classifications=%d, update classifications=%d", rootCalls.Load(), updateCalls.Load())
	}
	wantWrites, wantVision := 1, int32(0)
	switch mode {
	case "picture":
		wantVision = 1
	case "independent":
		wantWrites = 2
	case "redirect", "quoted_redirect", "stop", "closure", "closure_other":
		wantWrites = 0
		if rootState != "cancelled" {
			t.Fatalf("redirect did not cancel origin: %s", rootState)
		}
	case "explicit_cross_group":
		wantWrites = 0
		var unmarked int
		must(pool.QueryRow(ctx, `SELECT count(*) FROM agent_outbound_messages WHERE job_id=$1 AND status='cancelled'
 AND target_id=$2 AND platform_message_id IS NULL AND error_code IS DISTINCT FROM 'reply_inputs_pending'`,
			root.JobID, group+1).Scan(&unmarked))
		if rootState != "failed" || unmarked != 1 {
			t.Fatalf("cross-group reservation was not protected: origin=%s old=%d", rootState, unmarked)
		}
	}
	if mode == "explicit_fallback" || mode == "explicit_resume" {
		var cancelled, delivered, reserved int
		must(pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='cancelled' AND platform_message_id IS NULL AND error_code='reply_inputs_pending'
   AND action='send_msg' AND payload ? 'params'),
 count(*) FILTER (WHERE status='sent' AND text_content='fixture answer 2')
 FROM agent_outbound_messages WHERE job_id=$1`, root.JobID).Scan(&cancelled, &delivered))
		must(pool.QueryRow(ctx, `SELECT reserved_messages FROM agent_run_budgets WHERE job_id=$1`, root.JobID).Scan(&reserved))
		if cancelled != 1 || delivered != 1 || reserved != 1 {
			t.Errorf("interrupted explicit send must refund and send exactly once: cancelled=%d sent=%d reserved=%d", cancelled, delivered, reserved)
		}
	}
	if mode == "stop" || mode == "unaddressed_stop" || mode == "rejected_closure" {
		var reason string
		must(pool.QueryRow(ctx, `SELECT reason_code FROM intent_decisions WHERE job_id=$1 ORDER BY id DESC LIMIT 1`, updateJob.Load()).Scan(&reason))
		want := intent.ReasonControlNotAddressed
		if mode == "stop" {
			want = intent.ReasonStopRequested
		}
		if reason != want {
			t.Errorf("control decision reason=%s, want %s", reason, want)
		}
	}
	if len(sent) != wantWrites || visionCalls.Load() != wantVision {
		t.Fatalf("platform writes=%d, vision calls=%d, origin=%s update=%s", len(sent), visionCalls.Load(), rootState, updateState)
	}
	switch mode {
	case "independent", "failed", "recalled", "unaddressed_stop", "rejected_redirect", "rejected_closure", "quoted_other_comment":
		var reservations, chargedMessages, chargedChars, sentChars int
		var body string
		must(pool.QueryRow(ctx, `SELECT count(*), max(text_content), max(charge_chars)
 FROM agent_outbound_messages WHERE job_id=$1`, root.JobID).Scan(&reservations, &body, &sentChars))
		must(pool.QueryRow(ctx, `SELECT reserved_messages,reserved_chars FROM agent_run_budgets WHERE job_id=$1`,
			root.JobID).Scan(&chargedMessages, &chargedChars))
		if reservations != 1 || body != "fixture answer 2" || chargedMessages != 1 || chargedChars != sentChars {
			t.Fatalf("resumed reply was not rebound and charged once: reservations=%d body=%q messages=%d chars=%d/%d",
				reservations, body, chargedMessages, chargedChars, sentChars)
		}
	}
	if wantWrites != 0 {
		first := <-sent
		if first.JobID != root.JobID || update != "" && (mode == "supplement" || mode == "interleaved") != strings.Contains(first.Message.Text, update) {
			t.Fatal("wrong reply content or ownership")
		}
		if mode == "picture" && (first.ReplyPath != intent.ReplyPathToolMedia ||
			!slices.ContainsFunc(first.Segments, func(s ob.Segment) bool { return s.Type == ob.SegImage && s.Data["file"] == "fixture-image" })) {
			t.Fatal("the original image was lost before generation")
		}
	}
}

type replyInputExecutor func(context.Context, intent.Task, []intent.Message) error

func (e replyInputExecutor) ExecuteReply(ctx context.Context, task intent.Task, history []intent.Message) error {
	return e(ctx, task, history)
}

type replyInputRaceLedger struct {
	*outboundapp.Coordinator
	arrive func()
}

type replyInputFixtureStore struct {
	*intentinfra.DecisionsRepo
	commit func(context.Context, intent.Task, intentcontracts.ReplyInputCandidate) error
}

func (s replyInputFixtureStore) DeferReplyInputs(ctx context.Context, task intent.Task) (bool, error) {
	for {
		candidate, err := s.NextReplyInput(ctx, task)
		if err != nil || candidate.JobID == 0 {
			return false, err
		}
		if err := s.commit(ctx, task, candidate); err != nil {
			return false, err
		}
	}
}

func (l *replyInputRaceLedger) MarkSending(ctx context.Context, id string, claims ...string) error {
	if l.arrive != nil {
		arrive := l.arrive
		l.arrive = nil
		arrive()
	}
	return l.Coordinator.MarkSending(ctx, id, claims...)
}

func TestGroupReplyReplansBeforeFirstPlatformWrite(t *testing.T) {
	for _, mode := range []string{"all before", "third after", "speaker card", "generation fails", "unknown receipt", "cross-target receipt", "tool write", "revoked", "recovery releases", "existing plan"} {
		t.Run(mode, func(t *testing.T) { testReplyInputs(t, mode) })
	}
}

func testReplyInputs(t *testing.T, mode string) {
	thirdBefore := mode != "third after"
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, owner int64 = 5720, 5721, 5722
	_, err := pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	must(err)
	scopes, err := scopeinfra.NewRepo(pool)
	must(err)
	policy := scope.Default(scope.ScopeGroup, group)
	policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead, policy.ReplyMode = true, true, true, scope.ModeIntentBased
	must(scopes.Upsert(ctx, bot, policy))
	inbox, err := conversationinfra.NewRepo(pool)
	must(err)
	store, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	book, err := outboundinfra.NewRepo(pool)
	must(err)
	ledger, err := outboundapp.NewCoordinator(book)
	must(err)

	var msg int64 = 100
	ingest := func(sender int64, text string, segments ...ob.Segment) conversation.IngestResult {
		msg++
		if len(segments) == 0 {
			segments = []ob.Segment{ob.Text(text)}
		}
		item, err := inbox.Ingest(ctx, conversation.IngestInput{BotID: bot, TargetID: group, SenderID: sender, Kind: conversation.KindGroup, PlatformMessageID: msg, Text: text, Segments: segments})
		must(err)
		_, err = pool.Exec(ctx, `UPDATE group_topic_routes SET status='unrelated' WHERE id=$1`, item.MessageID)
		must(err)
		return item
	}
	original := "你帮我找个视频吧"
	root := ingest(owner, original)
	task := intent.Task{JobID: root.JobID, ClaimToken: dbtest.Claim(t, pool, root.JobID), BotID: bot, TargetID: group, Kind: "group", ConversationID: root.ConversationID,
		Message: intent.Message{RowID: root.MessageID, MessageID: msg, SenderID: owner, Text: original}, ReplyPath: intent.ReplyPathToolMedia, MergeBeforeSend: true}
	const oldCard, renamedCard, peerNickname = "合成灰雀", "合成青雀", "合成雨燕"
	other := ingest(owner+1, "我的屏幕刚才黑了")
	otherPlatform := msg
	var directory *directoryinfra.Repo
	if mode == "speaker card" {
		directory, err = directoryinfra.NewRepo(pool)
		must(err)
		must(directory.UpsertGroupMembers(ctx, bot, group, []directorydomain.GroupMember{
			{UserID: owner, Card: oldCard},
			{UserID: owner + 1, Nickname: peerNickname},
		}))
	}
	var first, second, later conversation.IngestResult
	race := &replyInputRaceLedger{Coordinator: ledger, arrive: func() {
		if directory != nil {
			must(directory.UpsertGroupMembers(ctx, bot, group, []directorydomain.GroupMember{{UserID: owner, Card: renamedCard}}))
		}
		first = ingest(owner, "能不能找个卫戍协议的教程",
			ob.Segment{Type: ob.SegAt, Data: map[string]string{"qq": "5720"}},
			ob.Text("能不能找个卫戍协议的教程"))
		if mode == "existing plan" {
			_, err := pool.Exec(ctx, `UPDATE message_jobs SET last_error_code='decision_resume' WHERE id=$1`, first.JobID)
			must(err)
			return
		}
		if thirdBefore {
			second = ingest(owner, "我打不明白")
		}
	}}
	commitCandidate := func(run context.Context, origin intent.Task, candidate intentcontracts.ReplyInputCandidate) error {
		child := intent.Task{JobID: candidate.JobID, ClaimToken: dbtest.Claim(t, pool, candidate.JobID),
			BotID: origin.BotID, Kind: origin.Kind, TargetID: origin.TargetID, ConversationID: origin.ConversationID, Message: candidate.Message}
		runID, owned, err := store.StartDecisionRun(run, child)
		if err != nil {
			return err
		}
		if !owned {
			return errors.New("fixture child is not owned")
		}
		freeze := &intent.GroupParticipationFreeze{Version: intent.GroupParticipationFreezeVersion, PendingReplyInputJobID: origin.JobID,
			Messages: []intent.ParticipationMessage{
				{Alias: "m1", RowID: origin.Message.RowID, PlatformMessageID: origin.Message.MessageID, SenderID: origin.Message.SenderID},
				{Alias: "m2", RowID: child.Message.RowID, PlatformMessageID: child.Message.MessageID, SenderID: child.Message.SenderID},
			}}
		snapshot := &intent.DecisionSnapshot{Version: intent.SnapshotVersion, RunID: runID, FlowVersion: intent.FlowVersion,
			Input:          intent.SnapshotInput{Task: child, GroupParticipation: true, GroupParticipationFreeze: freeze},
			Classification: intent.Classification{Available: true}}
		decision := intent.FinalDecision{RunID: runID, Decision: intent.DecisionSilent, ReasonCode: intent.ReasonNoResponseNeeded, Snapshot: snapshot}
		if err := store.RecordDecisionRun(run, child.JobID, decision, child.ClaimToken); err != nil {
			return err
		}
		proceed, err := store.ApplyReplyInputDecision(run, child, intentcontracts.ReplyInputDecision{
			RunID: runID, OriginJobID: origin.JobID, OriginRowID: origin.Message.RowID, Action: intentcontracts.ReplyInputAdd, Needs: intent.ReplyNeeds{CapabilityNeeds: []string{"media"}},
		})
		if err == nil && !proceed {
			return errors.New("fixture decision did not attach")
		}
		return err
	}
	if mode == "recovery releases" {
		enabled, err := store.StartReplyInputCheck(ctx, task)
		must(err)
		if !enabled {
			t.Fatal("input review was not created")
		}
		race.arrive()
		candidate, err := store.NextReplyInput(ctx, task)
		must(err)
		must(commitCandidate(ctx, task, candidate))
		pending, err := inbox.ClaimReadyJobs(ctx, 4)
		must(err)
		for _, job := range pending {
			if job.ID == first.JobID {
				t.Fatal("claimed child before the origin finished")
			}
		}
		_, err = pool.Exec(ctx, `UPDATE message_jobs SET status='failed',claim_token=NULL,lease_expires_at=NULL WHERE id=$1`, task.JobID)
		must(err)
		must(inbox.RecoverStaleJobs(ctx))
		var released bool
		must(pool.QueryRow(ctx, `SELECT reply_input_state @> jsonb_build_object('released_from',$2::bigint) FROM message_jobs WHERE id=$1`, first.JobID, task.JobID).Scan(&released))
		if !released {
			t.Fatal("abandoned members were not released after restart")
		}
		return
	}
	var calls, reviews, sends int
	noMerge := mode == "tool write" || mode == "existing plan"
	fixtureFailure := errors.New("fixture operation failed")
	executor := intentapp.ReplyInputMerger{
		Store: replyInputFixtureStore{DecisionsRepo: store, commit: func(run context.Context, head intent.Task, update intentcontracts.ReplyInputCandidate) error {
			reviews++
			if head.JobID != root.JobID || update.Message.SenderID != owner {
				t.Fatal("incorrectly scoped review")
			}
			return commitCandidate(run, head, update)
		}},
		Next: replyInputExecutor(func(run context.Context, task intent.Task, _ []intent.Message) error {
			calls++
			if mode == "tool write" && calls == 1 {
				must(outboundcontracts.BeforeOtherWrite(run)(run))
			}
			if calls == 2 && mode == "generation fails" {
				return fixtureFailure
			}
			if calls == 2 && mode == "revoked" {
				policy.AllowHistoryRead = false
				must(scopes.Upsert(run, bot, policy))
				return intentcontracts.ReplyInputDisclosure(run)(run, func() error {
					t.Error("revoked generation disclosed combined input")
					return nil
				})
			}
			if calls == 2 && (task.ReplyPath != intent.ReplyPathToolMedia || !strings.Contains(task.Message.Text, "能不能找个卫戍协议的教程") ||
				strings.Contains(task.Message.Text, "我打不明白") != thirdBefore) {
				t.Fatalf("candidate generation received %q (%s)", task.Message.Text, task.ReplyPath)
			}
			if calls == 2 && !strings.Contains(ob.MentionText(task.Segments, task.Message.Text, nil), "\n@5720能不能找个卫戍协议的教程") {
				t.Fatalf("merged mention and text lost their order: %+v", task.Segments)
			}
			target := group
			if mode == "cross-target receipt" {
				target = group + 1
			}
			r, err := ledger.Reserve(run, outboundapp.Request{BotID: bot, JobID: task.JobID, ClaimToken: task.ClaimToken, ConversationID: task.ConversationID, ToolCallID: "final", TargetKind: "group", TargetID: target, Text: task.Message.Text, Limits: outbounddomain.Limits{MaxMessages: 2, MaxTotalChars: 1000, MaxCharsPerMessage: 500}})
			if err != nil {
				return err
			}
			defer ledger.Cancel(context.WithoutCancel(run), r.ID, r.ClaimToken)
			_, err = outboundapp.Deliver(run, race, r.ID, func(context.Context) (int64, error) {
				sends++
				if calls != 2 && !noMerge {
					t.Fatal("old generation crossed the platform boundary")
				}
				if mode == "unknown receipt" {
					return 0, fixtureFailure
				}
				return 799, nil
			}, r.ClaimToken)
			if err == nil && mode == "cross-target receipt" {
				return fixtureFailure
			}
			if err == nil {
				later = ingest(owner, "我打不明白")
			}
			return err
		}),
	}
	if directory != nil {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		conv, err := buildConversation(pool, logger, false, false)
		must(err)
		wire := &consentWire{}
		wire.client = obapp.NewClientService(wire, time.Second, logger)
		must(wire.client.BindIdentity(ob.BotID(bot)))
		accounts := svc.NewAccounts()
		must(accounts.Add(svc.NewAccountConnection("fixture", bot, wire.client)))
		scopeService, err := scopeapp.NewService(scopes)
		must(err)
		var dispatched []agentcontracts.Request
		replier, err := agent.NewReplier(agent.Options{
			Runtime: interactionFixtureRuntime(func(_ context.Context, req agentcontracts.Request) (agentcontracts.Result, error) {
				dispatched = append(dispatched, req)
				return agentcontracts.Result{Text: "合成回复", Model: "fixture"}, nil
			}),
			Scopes: scopeService, Senders: accounts, Recorder: conv, Outbound: race, Logger: logger,
			GroupMemberIdentities: directory.GroupMemberIdentities,
			Sending:               outbounddomain.Limits{MaxMessages: 2, MaxCharsPerMessage: 500, MaxTotalChars: 1000},
		})
		must(err)
		executor.Next = replier
		must(executor.ExecuteReply(ctx, task, nil))
		if len(dispatched) != 2 || reviews != 2 || len(wire.actions) != 1 {
			t.Fatalf("generation=%d supplements=%d simulated sends=%d", len(dispatched), reviews, len(wire.actions))
		}
		peer := task
		peer.JobID, peer.ClaimToken = other.JobID, dbtest.Claim(t, pool, other.JobID)
		peer.Message = intent.Message{RowID: other.MessageID, MessageID: otherPlatform, SenderID: owner + 1, Text: "我的屏幕刚才黑了"}
		must(replier.ExecuteReply(ctx, peer, []intent.Message{task.Message}))
		if len(dispatched) != 3 || len(wire.actions) != 2 {
			t.Fatalf("generation=%d simulated sends=%d after another speaker", len(dispatched), len(wire.actions))
		}
		for idx, expected := range []struct {
			id        int64
			name      string
			hasUpdate bool
		}{
			{owner, oldCard, false}, {owner, renamedCard, true}, {owner + 1, peerNickname, false},
		} {
			req := dispatched[idx]
			current := req.Messages[len(req.Messages)-1].Content
			if req.SenderID != expected.id || !strings.HasPrefix(current, "[当前发言人] ") ||
				!strings.Contains(current, fmt.Sprintf(`"qq_id":"%d","display_name":%q`, expected.id, expected.name)) ||
				strings.Contains(current, "能不能找个卫戍协议的教程") != expected.hasUpdate {
				t.Fatalf("generation %d did not bind the expected speaker and supplement", idx+1)
			}
			for _, name := range []string{oldCard, renamedCard, peerNickname} {
				if name != expected.name && strings.Contains(current, name) {
					t.Fatalf("generation %d received a different display name", idx+1)
				}
			}
		}
		otherHistory := dispatched[2].Messages[1].Content
		if !strings.HasPrefix(otherHistory, "[其他发言人] ") || strings.Contains(otherHistory, "参与者身份数据") {
			t.Fatal("history gained speaker display data")
		}
		return
	}
	result := executor.ExecuteReply(ctx, task, nil)
	switch mode {
	case "generation fails", "unknown receipt", "cross-target receipt":
		if !errors.Is(result, fixtureFailure) {
			t.Fatalf("missing fixture failure: %v", result)
		}
	case "revoked":
		if !errors.Is(result, intentcontracts.ErrReplyInputPolicyChanged) {
			t.Fatalf("missing policy denial: %v", result)
		}
	default:
		must(result)
	}
	if noMerge || mode == "generation fails" || mode == "revoked" || (mode == "unknown receipt" || mode == "cross-target receipt") {
		for _, item := range []conversation.IngestResult{first, second} {
			if item.JobID == 0 {
				continue
			}
			var status string
			var attached bool
			must(pool.QueryRow(ctx, `SELECT status,reply_input_state ? 'merged_into' FROM message_jobs WHERE id=$1`, item.JobID).Scan(&status, &attached))
			if mode == "unknown receipt" || mode == "cross-target receipt" {
				if status != "cancelled" || !attached {
					t.Fatalf("unknown receipt must freeze, got %s %t", status, attached)
				}
			} else if status != "pending" || attached {
				t.Fatalf("unanswered member must remain independently claimable, got %s %t", status, attached)
			}
		}
		if noMerge && (reviews != 0 || sends != 1 || calls != 1) {
			t.Fatalf("closed origin re-ran: %d %d %d", reviews, sends, calls)
		}
		if (mode == "generation fails" || mode == "revoked") && sends != 0 {
			t.Fatal("failed or revoked reply crossed platform boundary")
		}
		return
	}
	wantMembers := 1
	if thirdBefore {
		wantMembers = 2
	}
	if calls != 2 || reviews != wantMembers || sends != 1 {
		t.Fatalf("generation=%d review=%d platform writes=%d", calls, reviews, sends)
	}
	for _, child := range []conversation.IngestResult{first, second} {
		if child.JobID == 0 {
			continue
		}
		var state, merged string
		must(pool.QueryRow(ctx, `SELECT status,reply_input_state->>'merged_into' FROM message_jobs WHERE id=$1`, child.JobID).Scan(&state, &merged))
		if state != "done" || merged == "" {
			t.Fatalf("child %d did not retain its request association", child.JobID)
		}
	}
	for _, separate := range []conversation.IngestResult{other, later} {
		var state string
		must(pool.QueryRow(ctx, `SELECT status FROM message_jobs WHERE id=$1`, separate.JobID).Scan(&state))
		if state != "pending" {
			t.Fatalf("separate input %d was consumed", separate.JobID)
		}
	}
	reopened, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	members, route, err := reopened.ReplyInputState(ctx, task)
	must(err)
	if len(members) != wantMembers || !slices.Contains(route.CapabilityNeeds, "media") {
		t.Fatalf("reopened request lost members or path")
	}
	after, err := reopened.NextReplyInput(ctx, task)
	must(err)
	if after.JobID != 0 {
		t.Fatal("delivered reply still accepts input")
	}
	policy.AllowHistoryRead = false
	must(scopes.Upsert(ctx, bot, policy))
	if _, _, err := reopened.ReplyInputState(ctx, task); !errors.Is(err, intentcontracts.ErrReplyInputPolicyChanged) {
		t.Fatalf("revoked history remained available: %v", err)
	}
}
