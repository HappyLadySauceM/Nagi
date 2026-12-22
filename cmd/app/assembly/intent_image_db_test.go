//go:build integration

package assembly

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestIntentImageDecisionCommitWithRealSource(t *testing.T) {
	ctx := t.Context()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	picture, err := os.ReadFile("../../../internal/models/infrastructure/testdata/probe.png")
	must(err)
	caption := "合成图片说明"
	var visionCalls, systemOneCalls atomic.Int32
	var expectText atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.URL.Path {
		case "/chat/completions":
			visionCalls.Add(1)
			if !strings.Contains(string(body), "data:image/png;base64,") || strings.Contains(string(body), "SYNTH_TEXT") {
				t.Error("image model received incorrect input")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": caption}}}})
		case "/systemone":
			systemOneCalls.Add(1)
			if strings.Contains(string(body), "base64,") || !strings.Contains(string(body), caption) || strings.Contains(string(body), "SYNTH_TEXT") != expectText.Load() {
				t.Error("SystemOne did not receive the caption and text separately")
			}
			answers := map[string]any{
				"primary_scene": map[string]string{"choice": "A01"}, "target": map[string]string{"choice": "self_agent"},
				"already_resolved": map[string]int{"noul": 0}, "confidence": map[string]float64{"noul": 0.9},
				"message_state": map[string]string{"choice": "complete"}, "control": map[string]string{"choice": "none"},
			}
			var wire struct {
				State struct {
					TriggerID string `json:"trigger_id"`
				}
				Questions map[string]json.RawMessage
			}
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Error("invalid SystemOne request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, participated := wire.Questions["action"]; participated {
				if !hasFixtureParticipationQuestions(wire.Questions) || wire.State.TriggerID == "" {
					t.Error("image description must feed one V4 participation decision")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				writeFixtureParticipation(t, w, fixtureParticipationOptions(wire.State.TriggerID, "new_to_bot"), wire.Questions)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		default:
			t.Error("unexpected request destination")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	systemOne := models.Profile{ID: "systemone", Usage: "intent", Protocol: "systemone", Model: "fixture-systemone", BaseURL: upstream.URL + "/systemone", Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now(), TimeoutSeconds: 5}
	vision := models.Profile{ID: "vision", Usage: "generation", Protocol: "openai", Model: "fixture-vision", BaseURL: upstream.URL, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now(), Images: true, TimeoutSeconds: 5}
	stored := settingsdomain.Settings{Intent: settingsdomain.Intent{Enabled: true}, Models: models.Catalog{Initialized: true,
		Defaults: map[string]string{"intent": systemOne.ID, models.IntentImageDefault: vision.ID}, Profiles: []models.Profile{systemOne, vision}}}
	settingsRepo, err := settingsinfra.NewRepo(pool)
	must(err)
	_, err = settingsRepo.Insert(ctx, stored, "fixture")
	must(err)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: stored})
	settings, err := settingsapp.NewService(settingsapp.Options{Repository: settingsRepo, Provider: provider, Logger: logger})
	must(err)
	policies, err := scopeinfra.NewRepo(pool)
	must(err)
	scopes, err := scopeapp.NewService(policies)
	must(err)
	conversations, err := conversationinfra.NewRepo(pool)
	must(err)
	decisions, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	router := newSemanticRouter(provider, intentImageFixtureModels{"intent": {Profile: systemOne}, models.IntentImageDefault: {Profile: vision}}, logger)
	router.background = intentapp.IntentBackground{Scopes: scopes, Grants: settings}
	router.imageBackground = imageBackground(settings, router.background)
	router.imageSource = decisions.WithIntentImageSource
	router.currentImageReader = intentImageFixtureReader(func(_ context.Context, _ int64, _ string, segments []ob.Segment, _ string) ([]media.Part, error) {
		index := 1
		if len(segments) != 2 || segments[index].Data["file"] != "fixture" {
			t.Error("image source did not supply the retained attachment")
		}
		return []media.Part{{PictureSegment: &index, MIME: "image/png", Base64: base64.StdEncoding.EncodeToString(picture)}}, nil
	})

	for i, test := range []struct {
		name, kind   string
		recallBefore bool
		recallInUse  bool
	}{
		{name: "private", kind: "private"},
		{name: "group", kind: "group"},
		{name: "source recalled before guard", kind: "group", recallBefore: true},
		{name: "source recalled before commit", kind: "group", recallInUse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			bot, target, sender, platform := int64(7710+i), int64(90001), int64(90002), int64(90003)
			if test.kind == "private" {
				target = sender
			}
			scopeType := scopedomain.ScopeType(test.kind)
			policy := scopedomain.Default(scopeType, target)
			policy.AllowMemoryRead, policy.AllowHistoryRead = false, false
			policy.Enabled, policy.StoreMessages, policy.ReplyMode = true, true, scopedomain.ModeIntentBased
			_, err := pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES ($1)", bot)
			must(err)
			must(policies.Upsert(ctx, bot, policy))
			policy, err = scopes.Resolve(ctx, bot, scopeType, target)
			must(err)
			message := intentdomain.Message{SenderID: sender, MessageID: platform, Text: "测试助手，SYNTH_TEXT 是什么？"}
			segments := []ob.Segment{ob.Text(message.Text), {Type: ob.SegImage, Data: map[string]string{"file": "fixture"}}}
			if test.kind == "group" {
				segments[0] = ob.Text(" ")
				message.Text = "[图片]"
			}
			ingest, err := conversations.Ingest(ctx, conversationdomain.IngestInput{BotID: bot, Kind: conversationdomain.Kind(test.kind), TargetID: target,
				SenderID: sender, PlatformMessageID: platform, Text: message.Text, Segments: segments})
			must(err)
			must(pool.QueryRow(ctx, `SELECT m.id,m.created_at FROM messages m JOIN message_jobs j ON j.incoming_message_id=m.id WHERE j.id=$1`, ingest.JobID).
				Scan(&message.RowID, &message.CreatedAt))
			task := intentdomain.Task{BotID: bot, TargetID: target, Kind: test.kind, ConversationID: ingest.ConversationID, JobID: ingest.JobID,
				Message: message, Segments: segments, ClaimToken: dbtest.Claim(t, pool, ingest.JobID)}
			in := intentdomain.Input{Policy: policy, Task: task, Now: time.Now(), GroupParticipation: true,
				CallIdentity: &intentdomain.CallIdentity{BotID: bot, CallName: "测试助手"}}
			if test.kind == "group" {
				in.PendingReplyInputJobID = 10
			}
			expectText.Store(test.kind == "private")
			answer, err := router.Decide(ctx, in)
			must(err)
			if !answer.Available || answer.IntentImage == nil || answer.IntentImage.Description != caption || answer.IntentImage.Requests != 1 || answer.ExternalRequests != 1 {
				t.Fatalf("expected two successful, separately accounted requests: available=%t vision=%v SystemOne=%d", answer.Available, answer.IntentImage != nil, answer.ExternalRequests)
			}
			run, created, err := decisions.StartDecisionRun(ctx, task)
			if err != nil || !created {
				t.Fatalf("register decision run: %v", err)
			}
			recall := func(ctx context.Context) error {
				return conversations.RecallGroupSource(ctx, conversationdomain.GroupRecall{BotID: bot, GroupID: target,
					PlatformMessageID: platform, SenderID: sender, OperatorID: sender, ReceivedAt: time.Now()})
			}
			if test.recallBefore {
				must(recall(ctx))
			}
			commit, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			called := false
			reason, err := router.WithSemanticResult(commit, in, answer, func() error {
				called = true
				if test.recallInUse {
					if err := recall(commit); err != nil {
						return err
					}
				}
				d := intentdomain.FinalDecision{RunID: run, Decision: intentdomain.DecisionReply, ReasonCode: "fixture",
					Snapshot: &intentdomain.DecisionSnapshot{Version: intentdomain.SnapshotVersion, RunID: run, Input: intentdomain.SnapshotInput{
						Task: task, IntentImage: answer.IntentImage, GroupParticipation: in.GroupParticipation},
						Classification: answer}}
				return decisions.RecordDecisionRun(commit, task.JobID, d, task.ClaimToken)
			})
			switch {
			case test.recallBefore:
				if reason != "intent_image_source_unavailable" || called || err != nil {
					t.Fatalf("recalled source reached commit: called=%t reason=%s err=%v", called, reason, err)
				}
			case test.recallInUse:
				if !called || err == nil || commit.Err() != nil {
					t.Fatalf("recall race must stop the commit before its deadline: called=%t reason=%s err=%v", called, reason, err)
				}
			default:
				if err != nil || reason != "" || !called {
					t.Fatalf("commit failed: called=%t reason=%s err=%v", called, reason, err)
				}
			}
			var written bool
			must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id
 WHERE d.job_id=$1 AND s.input#>>'{IntentImage,Description}'=$2)`, task.JobID, caption).Scan(&written))
			if written == (test.recallBefore || test.recallInUse) {
				t.Fatalf("unexpected durable decision: %t", written)
			}
		})
	}
	if visionCalls.Load() != 4 || systemOneCalls.Load() != 4 {
		t.Fatalf("unexpected physical requests: image=%d SystemOne=%d", visionCalls.Load(), systemOneCalls.Load())
	}
}
