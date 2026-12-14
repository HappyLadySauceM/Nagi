//go:build integration

package assembly

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	intentroute "github.com/HappyLadySauceM/Nagi/cmd/app/routes/intent"
	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	directorydomain "github.com/HappyLadySauceM/Nagi/internal/directory/domain"
	directoryinfra "github.com/HappyLadySauceM/Nagi/internal/directory/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	memorydomain "github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

func TestGroupParticipationDisclosesOnlyAuthorizedSpeakerContext(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai", modelhttp.OpenAIDecisionsProtocol} {
		t.Run(protocol, func(t *testing.T) {
			testGroupParticipationSpeakerContext(t, protocol)
		})
	}
}

func testGroupParticipationSpeakerContext(t *testing.T, protocol string) {
	ctx := t.Context()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, otherGroup, sender, peer int64 = 740001, 740002, 740003, 740004, 740005
	const profileMemory, peerMemory, groupMemory, relationshipMemory, relevantFact = "SYNTH_PROFILE", "SYNTH_PEER_PROFILE", "SYNTH_GROUP", "SYNTH_RELATION", "SYNTH_RELEVANT"
	const card, peerCard, otherGroupCard = "SYNTH_CARD", "SYNTH_PEER_CARD", "SYNTH_OTHER_GROUP_CARD"
	var calls atomic.Int32
	requests := make(chan string, 12)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var wire struct {
			State     json.RawMessage
			Input     string
			Model     string
			Questions json.RawMessage
			Messages  []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Error("invalid synthetic model request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch protocol {
		case "systemone":
			var questions map[string]json.RawMessage
			if json.Unmarshal(wire.Questions, &questions) != nil || !hasFixtureSubjectQuestions(questions) {
				t.Error("SystemOne must receive the V5 questions")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		case "openai":
			if r.URL.Path != "/chat/completions" || len(wire.Messages) != 2 || wire.Messages[0].Role != "system" || wire.Messages[1].Role != "user" ||
				!strings.Contains(wire.Messages[0].Content, "previous_task_effect") || !strings.Contains(wire.Messages[0].Content, "refs") {
				t.Error("OpenAI-compatible provider must receive the V5 classification prompt")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			wire.State = json.RawMessage(wire.Messages[1].Content)
		case modelhttp.OpenAIDecisionsProtocol:
			if r.URL.Path != "/v1/decisions" || r.Host != "api.openai.com" || wire.Model != modelhttp.OpenAIDecisionsModel || len(wire.State) != 0 {
				t.Error("unexpected OpenAI Decisions destination or classifier payload")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			wire.State = json.RawMessage(wire.Input)
		}
		var window intentapp.RelationShadowInput
		if err := json.Unmarshal(wire.State, &window); err != nil || window.TriggerID == "" {
			t.Error("invalid synthetic participation window")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- string(wire.State)
		if protocol == "openai" {
			raw, _ := json.Marshal(fixtureParticipationJSON(window.TriggerID, "new_to_bot"))
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(raw)}}}})
			return
		}
		choices := fixtureParticipationOptions(window.TriggerID, "new_to_bot")
		if protocol == modelhttp.OpenAIDecisionsProtocol {
			writeFixtureOpenAIDecisions(t, w, wire.Questions, choices)
			return
		}
		var questions map[string]json.RawMessage
		_ = json.Unmarshal(wire.Questions, &questions)
		writeFixtureParticipation(t, w, choices, questions)
	})
	var server *httptest.Server
	if protocol == modelhttp.OpenAIDecisionsProtocol {
		server = httptest.NewTLSServer(handler)
	} else {
		server = httptest.NewServer(handler)
	}
	defer server.Close()

	model := models.Profile{ID: "participant-fixture", Usage: "intent", Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now(), Protocol: protocol, BaseURL: server.URL, Model: "fixture", TimeoutSeconds: 5}
	if protocol == modelhttp.OpenAIDecisionsProtocol {
		model.BaseURL, model.Model = modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel
	}
	dest, err := settingsapp.IntentModelDestination(model)
	must(err)
	settingsRepo, err := settingsinfra.NewRepo(pool)
	must(err)
	stored := settingsdomain.Settings{}
	stored.Intent.Enabled = true
	stored.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{model}, Defaults: map[string]string{"intent": model.ID}}
	revision, err := settingsRepo.Insert(ctx, stored, "fixture")
	must(err)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: stored})
	catalog, err := settingsapp.NewService(settingsapp.Options{Repository: settingsRepo, Provider: provider, Logger: logger})
	must(err)
	memoryRepo, err := memoryinfra.NewRepo(pool)
	must(err)
	directory, err := directoryinfra.NewRepo(pool)
	must(err)
	policies, err := scopeinfra.NewRepo(pool)
	must(err)
	scopes, err := scopeapp.NewService(policies)
	must(err)
	conversations, err := conversationinfra.NewRepo(pool, conversationinfra.WithMemoryAuthorizationStamper(policies))
	must(err)
	decisions, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	router := newSemanticRouter(provider, backgroundResolver{model}, logger)
	if protocol == modelhttp.OpenAIDecisionsProtocol {
		router.transport = fixtureDecisionsTransport(t, server)
	}
	router.background = intentapp.IntentBackground{Facts: memoryRepo, Profiles: memoryRepo, Core: memoryRepo, MemberIdentities: directory.GroupMemberIdentities, Scopes: scopes, Grants: catalog}
	router.participationReplaySource = decisions.WithParticipationReplaySource
	_, err = pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES ($1)`, bot)
	must(err)
	for _, gid := range []int64{group, otherGroup} {
		policy := scopedomain.Default(scopedomain.ScopeGroup, gid)
		policy.Enabled, policy.StoreMessages, policy.AllowMemoryRead, policy.AllowMemoryWrite = true, true, true, true
		policy.ReplyMode = scopedomain.ModeIntentBased
		must(policies.Upsert(ctx, bot, policy))
	}
	setCard := func(card string) {
		t.Helper()
		must(directory.UpsertGroupMembers(ctx, bot, group, []directorydomain.GroupMember{{UserID: sender, Card: card}, {UserID: peer, Card: peerCard}}))
	}
	setCard(card)
	must(directory.UpsertGroupMembers(ctx, bot, otherGroup, []directorydomain.GroupMember{{UserID: sender, Card: otherGroupCard}}))
	ingest := func(gid, user, platform int64, body string) intentdomain.Task {
		t.Helper()
		segments := []ob.Segment{ob.Text(body)}
		res, err := conversations.Ingest(ctx, conversationdomain.IngestInput{BotID: bot, Kind: conversationdomain.KindGroup,
			TargetID: gid, SenderID: user, PlatformMessageID: platform, Text: body, Segments: segments})
		must(err)
		message := intentdomain.Message{SenderID: user, MessageID: platform, Text: body}
		must(pool.QueryRow(ctx, `SELECT m.id,m.created_at FROM messages m JOIN message_jobs j ON j.incoming_message_id=m.id WHERE j.id=$1`, res.JobID).Scan(&message.RowID, &message.CreatedAt))
		return intentdomain.Task{BotID: bot, TargetID: gid, Kind: "group", ConversationID: res.ConversationID, JobID: res.JobID, Message: message, Segments: segments}
	}
	addMemory := func(source intentdomain.Task, subject memorydomain.SubjectType, subjectID, content string, profile, fact bool) {
		t.Helper()
		item := memorydomain.Memory{BotID: bot, OwnerKey: source.ConversationID, Visibility: memorydomain.VisibilityConversation,
			SourceConversationID: source.ConversationID, SourceMessageID: source.Message.RowID, SourceSenderID: source.Message.SenderID,
			SubjectType: subject, SubjectID: subjectID, Content: content, Status: memorydomain.StatusActive}
		if profile {
			item.Origin, item.EvidenceKind, item.Category = memorydomain.OriginExtraction, memorydomain.EvidenceSelfReport, "address"
			item.StructuredContent = map[string]any{"profile": true, "explicit": true, "value": content}
		} else {
			item.ApprovedBy = "fixture"
		}
		id, err := memoryRepo.Insert(ctx, item)
		must(err)
		if fact {
			_, err := pool.Exec(ctx, `UPDATE memories SET fact_key=$2 WHERE memory_id=$1`, id, "fixture:"+id)
			must(err)
		}
		if profile || fact {
			_, err := pool.Exec(ctx, `INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
 SELECT gen_random_uuid(),$1,id,memory_authorization_event_id FROM messages WHERE id=$2`, id, source.Message.RowID)
			must(err)
		}
	}
	task := ingest(group, sender, 740010, "Nagi，地图问题能解释一下吗？")
	profileSource := ingest(group, sender, 740011, "请记住称呼")
	peerSource := ingest(group, peer, 740012, "请记住别人的称呼")
	otherTask := ingest(otherGroup, sender, 740013, "Nagi，另一个群的问题")
	addMemory(profileSource, memorydomain.SubjectUser, strconv.FormatInt(sender, 10), profileMemory, true, false)
	addMemory(peerSource, memorydomain.SubjectUser, strconv.FormatInt(peer, 10), peerMemory, true, false)
	addMemory(profileSource, memorydomain.SubjectGroup, strconv.FormatInt(group, 10), groupMemory, false, false)
	addMemory(profileSource, memorydomain.SubjectRelationship, fmt.Sprintf("%d:%d", bot, sender), relationshipMemory, false, false)
	addMemory(peerSource, memorydomain.SubjectRelationship, fmt.Sprintf("%d:%d", bot, peer), peerMemory, false, false)
	addMemory(profileSource, memorydomain.SubjectUser, strconv.FormatInt(sender, 10), "地图 "+relevantFact, false, true)
	input := func(task intentdomain.Task, live bool) intentdomain.Input {
		t.Helper()
		policy, err := scopes.Resolve(ctx, bot, scopedomain.ScopeGroup, task.TargetID)
		must(err)
		return intentdomain.Input{Task: task, Policy: policy, Now: time.Now(), BotName: "Nagi", GroupParticipation: true, UseParticipantContext: live}
	}
	check := func(in intentdomain.Input, allowed bool, field string) intentdomain.Classification {
		t.Helper()
		before := calls.Load()
		answer, err := router.Decide(ctx, in)
		if calls.Load() != before+1 {
			t.Fatalf("got %d external calls for one decision", calls.Load()-before)
		}
		if err != nil || !answer.Available {
			t.Fatalf("participation classification unavailable: %s / %s / %v", answer.FailureCode, answer.BackgroundFailure, err)
		}
		select {
		case state := <-requests:
			for _, value := range []string{field, strconv.FormatInt(sender, 10), card, profileMemory, groupMemory, relationshipMemory, relevantFact} {
				if strings.Contains(state, value) != allowed {
					t.Fatalf("authorization mismatch for %s", value)
				}
			}
			opposite := "current_participant"
			if field == opposite {
				opposite = "speaker_background_untrusted"
			}
			for _, value := range []string{opposite, strconv.FormatInt(peer, 10), peerCard, peerMemory, otherGroupCard} {
				if strings.Contains(state, value) {
					t.Fatalf("unrelated identity or memory present: %s", value)
				}
			}
			withIdentities := allowed && reviewParticipationProtocol(protocol) &&
				(in.FrozenParticipation == nil || in.FrozenParticipation.First.IdentityContextHash != "")
			if strings.Contains(state, "participant_identities") != withIdentities {
				t.Fatal("live identity projection did not match the configured grant and replay context")
			}
		default:
			t.Fatal("expected one model request")
		}
		return answer
	}
	run := func(in intentdomain.Input, allowed bool) intentdomain.Classification {
		return check(in, allowed, "speaker_background_untrusted")
	}
	run(input(task, true), false)
	version, err := catalog.SetIntentMemoryGrant(ctx, bot, group, true, dest.Fingerprint, revision.Version, "fixture")
	must(err)
	run(input(task, false), false)
	run(input(otherTask, true), false)
	forged := input(task, true)
	forged.Task.Message.SenderID = peer
	before := calls.Load()
	if ret, _ := router.Decide(ctx, forged); ret.Available || ret.BackgroundFailure != "participation_source_unavailable" || calls.Load() != before {
		t.Fatalf("forged speaker reached the model: %s", ret.BackgroundFailure)
	}
	live := input(task, true)
	out := run(live, true)
	if (out.ParticipationFreeze.First.IdentityContextHash != "") != reviewParticipationProtocol(protocol) {
		t.Fatal("live identity projection did not record comparable evidence")
	}
	ambiguous := ingest(group, sender, 740014, "那地图呢？")
	ambiguousAnswer := run(input(ambiguous, true), true)
	if p := ambiguousAnswer.GroupParticipation; p == nil || p.Relation != intentdomain.GroupRelationNoResponse || ambiguousAnswer.FailureCode != intentdomain.ReasonParticipationUncertain {
		t.Fatalf("unrelated authorized memory changed the requested recipient: %+v", p)
	}
	if protocol == modelhttp.OpenAIDecisionsProtocol && (out.ParticipationFreeze.First.Protocol != protocol ||
		out.ParticipationFreeze.First.Model != modelhttp.OpenAIDecisionsModel || out.Usage.InputTokens != 27 || out.Usage.OutputTokens != 0 ||
		out.ExternalRequests != 1 || out.Usage.Responses != 1) {
		t.Fatalf("native decision usage or audit missing: %+v / %+v", out.Usage, out.ParticipationFreeze)
	}
	if out.BackgroundEvidence.Participant == nil || len(out.BackgroundEvidence.Participant.Profile) != 1 ||
		out.BackgroundEvidence.Participant.Profile[0].SourceMessageID != profileSource.Message.RowID {
		t.Fatal("profile source missing from frozen references")
	}
	frozen, err := json.Marshal(out.ParticipationFreeze)
	must(err)
	for _, value := range []string{card, profileMemory, groupMemory, relationshipMemory, relevantFact, `"qq_id"`} {
		if strings.Contains(string(frozen), value) {
			t.Fatalf("context found in frozen model request: %s", value)
		}
	}
	replay := live
	replay.FixedBackground, replay.UseParticipantContext = true, false
	replay.FrozenParticipation, replay.FrozenBackground = out.ParticipationFreeze, out.BackgroundEvidence
	run(replay, true)
	oldWindow, ok := intentapp.RestoreParticipationWindow(out.ParticipationFreeze)
	if !ok {
		t.Fatal("participant replay evidence is incomplete")
	}
	legacy := *out.ParticipationFreeze
	legacyRequest := participationCallRequest(oldWindow, &intentdomain.ParticipantContext{}, nil)
	legacyRequest.LeadingNameCall = false
	legacyRequest.SpeakerBackgroundByAlias = false
	legacy.First = captureParticipationCall(legacyRequest, dest.Fingerprint, model.Protocol, model.Model)
	replay.FrozenParticipation = &legacy
	check(replay, true, "current_participant")
	replay.FrozenParticipation = out.ParticipationFreeze
	t.Run("migrate v3 frozen requests and replay", func(t *testing.T) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		const migration = "20261213001700_remove_intent_requests"
		migrationOnly := fstest.MapFS{}
		for _, suffix := range []string{".up.sql", ".down.sql"} {
			name := migration + suffix
			content, err := fs.ReadFile(migrations.FS, name)
			must(err)
			migrationOnly[name] = &fstest.MapFile{Data: content}
		}
		must(db.Down(ctx, pool, migrationOnly))
		claim := dbtest.Claim(t, pool, task.JobID)
		var ordinary, retiredWait, retiredReplyHead int64
		var request map[string]json.RawMessage
		must(json.Unmarshal([]byte(out.ParticipationFreeze.First.Request), &request))
		refs := `,"Refs":` + string(request["Refs"])
		for _, sample := range []struct {
			legacy string
			id     *int64
		}{
			{`,"FollowupIDs":null,"WaitingForMaterial":false,"ReplyHeadID":""`, &ordinary},
			{`,"FollowupIDs":["m2"],"WaitingForMaterial":true,"ReplyHeadID":""`, &retiredWait},
			{`,"FollowupIDs":null,"WaitingForMaterial":false,"ReplyHeadID":"m2"`, &retiredReplyHead},
		} {
			freeze := *out.ParticipationFreeze
			freeze.Metadata = &intentdomain.MetadataSignals{}
			freeze.First.Request = strings.Replace(freeze.First.Request, refs, refs+sample.legacy, 1)
			if freeze.First.Request == out.ParticipationFreeze.First.Request || !json.Valid([]byte(freeze.First.Request)) {
				t.Fatal("v3 fixture did not contain the previous encoding")
			}
			snapshot := intentdomain.DecisionSnapshot{Version: intentdomain.SnapshotVersion, Input: intentdomain.SnapshotInput{
				Task: task, IntentAsked: true, BotName: live.BotName, Policy: live.Policy, Now: live.Now,
				GroupParticipation: true, GroupParticipationFreeze: &freeze,
			}, Classification: out}
			must(decisions.Record(ctx, task.JobID, intentdomain.FinalDecision{
				Decision: intentdomain.DecisionReply, ReasonCode: "explicit_mention", Snapshot: &snapshot,
			}, claim))
			must(pool.QueryRow(ctx, "SELECT max(id) FROM intent_decisions WHERE job_id=$1", task.JobID).Scan(sample.id))
		}
		_, err := db.Migrate(ctx, pool, migrationOnly)
		must(err)
		migrated, err := decisions.Snapshot(ctx, ordinary)
		must(err)
		freeze := migrated.Input.GroupParticipationFreeze
		if freeze == nil || freeze.First != out.ParticipationFreeze.First {
			t.Fatal("migration changed the equivalent request, rendered prompt, hashes, or model identity")
		}
		decider, err := intentapp.NewDecider(intentapp.Options{Scopes: scopes, Recorder: decisions, Semantic: router, Logger: logger})
		must(err)
		service := intentapp.NewReplayService(decider, decisions, decisions)
		runCtx := intentapp.WithRuntimeConfig(ctx, intentapp.RuntimeConfig{AIEnabled: true, GroupParticipation: true})
		before := calls.Load()
		result, err := service.ReplayModel(runCtx, ordinary)
		if err != nil || result.Replay == nil || result.Replay.Status != "not_comparable" ||
			result.Replay.ReasonCode != intentdomain.RetiredIntentPolicy || calls.Load() != before {
			t.Fatalf("ordinary v3 replay: %+v model calls=%d error=%v", result.Replay, calls.Load()-before, err)
		}
		for _, decisionID := range []int64{retiredWait, retiredReplyHead} {
			result, err = service.ReplayModel(runCtx, decisionID)
			if err != nil || result.Replay == nil || result.Replay.Status != "not_comparable" ||
				result.Replay.ReasonCode != intentdomain.RetiredIntentPolicy || calls.Load() != before {
				t.Fatalf("retired v3 replay: %+v model calls=%d error=%v", result.Replay, calls.Load()-before, err)
			}
		}
		for _, change := range []struct {
			reason string
			update func(*intentdomain.ParticipationCall)
		}{
			{"participation_prompt_changed", func(call *intentdomain.ParticipationCall) {
				call.Request = strings.Replace(call.Request, `"TriggerID":`+string(request["TriggerID"]), `"TriggerID":"changed"`, 1)
			}},
			{"participation_prompt_changed", func(call *intentdomain.ParticipationCall) { call.PromptHash += "invalid" }},
			{"participation_model_changed", func(call *intentdomain.ParticipationCall) { call.ModelFingerprint += "invalid" }},
		} {
			altered := replay
			copy := *freeze
			change.update(&copy.First)
			altered.FrozenParticipation = &copy
			if reason := router.CheckGroupParticipationReplay(ctx, altered); reason != change.reason || calls.Load() != before {
				t.Errorf("changed frozen material: reason=%q, want %q", reason, change.reason)
			}
		}
	})
	setCard("SYNTH_RENAMED")
	before = calls.Load()
	if ret, _ := router.Decide(ctx, replay); ret.Available || ret.BackgroundFailure != "background_participant_changed" || calls.Load() != before {
		t.Fatalf("renamed speaker was replayed: %s", ret.BackgroundFailure)
	}
	setCard(card)
	_, err = pool.Exec(ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id) VALUES($1,$2,$3,$4,$4)`, bot, group, profileSource.Message.MessageID, sender)
	must(err)
	if reason, err := router.WithSemanticResult(ctx, live, out, func() error {
		t.Error("withdrawn profile result was persisted")
		return nil
	}); reason != "background_memory_unavailable" || err != nil {
		t.Fatalf("late profile withdrawal: %s / %v", reason, err)
	}
	version, err = catalog.SetIntentMemoryGrant(ctx, bot, group, false, "", version, "fixture")
	must(err)
	_, err = catalog.SetIntentMemoryGrant(ctx, bot, group, true, dest.Fingerprint, version, "fixture")
	must(err)
	if ret, _ := router.Decide(ctx, replay); ret.Available || ret.BackgroundFailure != "background_disclosure_denied" || calls.Load() != before {
		t.Fatalf("replay reused an old grant: %s", ret.BackgroundFailure)
	}
}

func TestIntentMemoryDurableRevocationBeforeFirstWrite(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := settingsinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, found, err := repo.Load(ctx); err != nil || found {
		t.Fatalf("fixture requires empty settings row: found=%v err=%v", found, err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM system_settings WHERE id=1 AND updated_by='hap56_wire_fixture'`); err != nil {
			t.Error(err)
		}
	})
	const actor = "hap56_wire_fixture"
	for i, tc := range []struct {
		protocol string
		https    bool
	}{{"systemone", false}, {"openai", false}, {"systemone", true}, {"openai", true}} {
		protocol := tc.protocol
		t.Run(fmt.Sprintf("%s/https=%t", protocol, tc.https), func(t *testing.T) {
			var requests, leaked atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "SYNTH_FACT") {
					leaked.Add(1)
				}
				if protocol == "systemone" {
					_, _ = io.WriteString(w, `{"answers":{}}`)
					return
				}
				_, _ = io.WriteString(w, backgroundOpenAIAnswer)
			}))
			if tc.https {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			profile := router.models.(backgroundResolver).profile
			profile.Usage = "intent"
			profile.VerifiedVersion, profile.VerifiedAt = profile.Version, time.Now()
			destination, err := settingsapp.IntentModelDestination(profile)
			if err != nil {
				t.Fatal(err)
			}
			settings := settingsdomain.Settings{}
			settings.Intent.Enabled = true
			settings.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{profile}, Defaults: map[string]string{"intent": profile.ID}}
			var revision settingsdomain.Revision
			if i == 0 {
				revision, err = repo.Insert(ctx, settings, actor)
			} else {
				prior, found, loadErr := repo.Load(ctx)
				if loadErr != nil || !found {
					t.Fatalf("load: %v %v", found, loadErr)
				}
				var updated bool
				revision, updated, err = repo.Update(ctx, settings, prior.Version, actor)
				if err == nil && !updated {
					t.Fatal("settings CAS failed")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			newService := func() *settingsapp.Service {
				s, err := settingsapp.NewService(settingsapp.Options{Repository: repo, Provider: settingsapp.NewProvider(settingsapp.Snapshot{}), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			reader, writer := newService(), newService()
			version, err := writer.SetIntentMemoryGrant(ctx, in.Task.BotID, in.Task.TargetID, true, destination.Fingerprint, revision.Version, actor)
			if err != nil {
				t.Fatal(err)
			}
			router.background = intentapp.IntentBackground{Roles: probe, Facts: probe, Scopes: probe, Grants: reader}
			connected := make(chan struct{})
			resume := make(chan struct{})
			var first atomic.Bool
			router.transport.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return conn, err
				}
				if first.CompareAndSwap(false, true) {
					close(connected)
				}
				select {
				case <-resume:
					return conn, nil
				case <-ctx.Done():
					_ = conn.Close()
					return nil, ctx.Err()
				}
			}
			if tc.https {
				roots := x509.NewCertPool()
				roots.AddCert(server.Certificate())
				router.transport.Dial = (&net.Dialer{}).DialContext
				router.transport.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, VerifyConnection: func(state tls.ConnectionState) error {
					if len(state.VerifiedChains) == 0 {
						return fmt.Errorf("fixture TLS peer is unverified")
					}
					if first.CompareAndSwap(false, true) {
						close(connected)
					}
					<-resume
					return nil
				}}
			}
			runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			result := make(chan intentdomain.Classification, 1)
			go func() { answer, _ := router.Decide(runCtx, in); result <- answer }()
			select {
			case <-connected:
			case <-runCtx.Done():
				t.Fatal(runCtx.Err())
			}
			_, err = writer.SetIntentMemoryGrant(ctx, in.Task.BotID, in.Task.TargetID, false, "", version, actor)
			close(resume)
			if err != nil {
				t.Fatal(err)
			}
			var out intentdomain.Classification
			select {
			case out = <-result:
			case <-runCtx.Done():
				t.Fatal(runCtx.Err())
			}
			if out.ExternalRequests != 0 || requests.Load() != 0 || leaked.Load() != 0 || out.UnknownRequests != 0 || out.BackgroundFailure != "background_disclosure_denied" {
				t.Fatalf("requests=%d old_memory=%d answer=%+v", requests.Load(), leaked.Load(), out)
			}
			t.Logf("committed_revocation=true https=%t requests=%d old_memory=%d unknown=%d", tc.https, requests.Load(), leaked.Load(), out.UnknownRequests)
		})
	}
}

func TestIntentLivePolicyRecheckedAfterFacts(t *testing.T) {
	for _, mode := range []string{"mention_only", "history_during_fact_read"} {
		t.Run(mode, func(t *testing.T) {
			var requests, reads atomic.Int32
			var probe *backgroundProbe
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 && mode == "mention_only" {
					changed := probe.policy
					changed.ReplyMode = scopedomain.ModeMentionOnly
					probe.currentPolicy.Store(&changed)
				}
				writeParticipationFixture(t, w, "openai", "m2")
			}))
			defer server.Close()
			router, fixture, in := newBackgroundFixture("openai", server.URL)
			probe = fixture
			probe.policy.ReplyMode = scopedomain.ModeIntentBased
			probe.policy.AllowHistoryRead = true
			in.Policy = probe.policy
			in.Recent = []intentdomain.Message{{RowID: 3, Text: "SYNTH_HISTORY", MessageID: 3, SenderID: in.Task.Message.SenderID,
				CreatedAt: in.Task.Message.CreatedAt.Add(-time.Second)}}
			router.relationSource = func(context.Context, intentinfra.RelationShadowSource, time.Duration, int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error) {
				return intentdomain.Input{Recent: in.Recent}, nil, nil
			}
			probe.readHook = func(_ context.Context, ids []string) error {
				if mode == "history_during_fact_read" && len(ids) > 0 && reads.Add(1) == 1 {
					changed := probe.policy
					changed.AllowHistoryRead = false
					probe.currentPolicy.Store(&changed)
				}
				return nil
			}
			answer, _ := router.Decide(context.Background(), in)
			want := "background_history_denied"
			if mode != "mention_only" {
				want = "background_history_denied"
			}
			if requests.Load() > 2 || answer.ExternalRequests != int(requests.Load()) || answer.Available || answer.BackgroundFailure != want {
				t.Fatalf("requests=%d reason=%s answer=%+v", requests.Load(), want, answer)
			}
			t.Logf("requests=%d reason=%s", requests.Load(), want)
		})
	}
}

func TestParticipationRejectsWholeResponseViolations(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		for _, noise := range []string{" {}", " invalid"} {
			t.Run(protocol+noise, func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					body, _ := io.ReadAll(r.Body)
					writeParticipationFixture(t, w, protocol, "m1", body)
					_, _ = io.WriteString(w, noise)
				}))
				defer server.Close()
				router, _, in := newBackgroundFixture(protocol, server.URL)
				out, err := router.Decide(t.Context(), in)
				if requests.Load() != 1 || out.ExternalRequests != 1 || len(out.Attempts) != 1 || out.Available {
					t.Fatalf("requests=%d result=%+v err=%v", requests.Load(), out, err)
				}
			})
		}
	}
}

func TestConfirmedIntentReplayBudgetThroughHTTP(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES(1) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	conversation, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	decisions, err := intentinfra.NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	evaluations, err := intentinfra.NewReplayEvaluationsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, wantReason, protocol       string
		cap, perRequest, wantAmount      int64
		confirmed, target, unknown, held int
		revoke, review                   bool
	}{
		{name: "request-only", confirmed: 1, target: 1, held: 1},
		{name: "systemone-one", protocol: "systemone", confirmed: 1, target: 1, held: 1},
		{name: "systemone-reviewed", protocol: "systemone", review: true, cap: 10, perRequest: 4, wantAmount: 2, confirmed: 2, target: 2, held: 2},
		{name: "review-amount-insufficient", protocol: "systemone", review: true, cap: 7, perRequest: 4, wantReason: "semantic_replay_budget_exhausted"},
		{name: "revoke", revoke: true, confirmed: 1, target: 1, held: 1, wantReason: "background_disclosure_denied"},
		{name: "amount-unverified", cap: 10, wantReason: "semantic_replay_price_unverified"},
		{name: "blocked", cap: 10, perRequest: 4, wantAmount: 10, wantReason: "background_disclosure_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			protocol := tc.protocol
			if protocol == "" {
				protocol = "openai"
			}
			var target, dials atomic.Int32
			var paid atomic.Bool
			entered := make(chan struct{}, 2)
			blocked := tc.name == "blocked"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, _ := io.ReadAll(req.Body)
				if paid.Load() {
					target.Add(1)
					if tc.revoke {
						entered <- struct{}{}
						<-req.Context().Done()
						return
					}
				}
				if protocol == "systemone" {
					choices := fixtureParticipationOptions("m1", "new_to_bot")
					if tc.review {
						choices["memory_action"] = "recall"
					}
					if strings.Contains(string(body), "独立核对") {
						choices["information_needs.history"] = "yes"
					}
					writeFixtureParticipation(t, w, choices, fixtureQuestionSet(body))
					return
				}
				answer, _ := json.Marshal(fixtureParticipationJSON("m1", "new_to_bot"))
				_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, string(answer))
			}))
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			router.transport.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if paid.Load() {
					dials.Add(1)
					if blocked {
						probe.allowed.Store(false)
					}
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}
			triggerText := "这个报错怎么处理？"
			if tc.review {
				triggerText = "你知道我喜欢什么嘛？"
			}
			now := time.Now()
			platformID := now.UnixNano()
			segments := []ob.Segment{ob.At(1), ob.Text(triggerText)}
			inserted, err := conversation.Ingest(ctx, conversationdomain.IngestInput{BotID: 1, Kind: conversationdomain.KindGroup, TargetID: 22,
				SenderID: 123, PlatformMessageID: platformID, Text: triggerText, Segments: segments, ReceivedAt: now})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(ctx, `DELETE FROM message_jobs WHERE id=$1`, inserted.JobID); err != nil {
					t.Errorf("delete fixture job: %v", err)
				}
				if _, err := pool.Exec(ctx, `DELETE FROM messages WHERE id=$1`, inserted.MessageID); err != nil {
					t.Errorf("delete fixture message: %v", err)
				}
			})
			in.Task.JobID = inserted.JobID
			in.Task.ConversationID = inserted.ConversationID
			in.Task.Segments = segments
			in.Task.Message = intentdomain.Message{RowID: inserted.MessageID, MessageID: platformID, SenderID: 123, CreatedAt: now, Text: triggerText, Segments: segments}
			in.Policy = probe.policy
			in.Now = now
			classification, err := router.Decide(ctx, in)
			if err != nil || !classification.Available || classification.ParticipationFreeze == nil ||
				(classification.ParticipationFreeze.Review != nil) != tc.review {
				t.Fatalf("live decision: %+v %v", classification, err)
			}
			paid.Store(true)
			meta := &intentdomain.MetadataSignals{}
			classification.ParticipationFreeze.Metadata = meta
			snapshot := intentdomain.DecisionSnapshot{Version: intentdomain.SnapshotVersion,
				Input: intentdomain.SnapshotInput{DialogueVersion: intentdomain.DialogueVersion, DialogueMetadata: meta, Task: in.Task,
					Policy: in.Policy, Now: now, IntentAsked: true, GroupParticipation: true, GroupParticipationFreeze: classification.ParticipationFreeze},
				Classification: classification, HardRule: intentdomain.HardRule{RuleID: "R08", Action: intentdomain.DecisionReply}}
			if err := decisions.Record(ctx, inserted.JobID, intentdomain.FinalDecision{Decision: intentdomain.DecisionSilent, Provider: protocol, Model: "fixture", Snapshot: &snapshot}, dbtest.Claim(t, pool, inserted.JobID)); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := pool.QueryRow(ctx, `SELECT id FROM intent_decisions WHERE job_id=$1`, inserted.JobID).Scan(&id); err != nil {
				t.Fatalf("fixture decision: %v", err)
			}
			d, err := intentapp.NewDecider(intentapp.Options{Scopes: probe, Recorder: decisions, Semantic: router, Provider: protocol, Model: "fixture", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			if err != nil {
				t.Fatal(err)
			}
			replay := intentapp.NewReplayService(d, decisions, decisions, evaluations)
			if tc.cap != 0 {
				replay.WithReplayBudgetPlanner(func(_ context.Context, p intentcontracts.ReplayParameters) intentcontracts.ReplayBudgetPlan {
					plan := p.Budget
					plan.AmountLimitMicros = &tc.cap
					plan.Currency = "CNY"
					plan.PriceVersion = "fixture-cap-v1"
					if tc.perRequest > 0 {
						plan.RequestUpperBoundMicros = &tc.perRequest
					}
					return plan
				})
			}
			mux := http.NewServeMux()
			intentroute.NewHandler(&svc.ServiceContext{IntentReplayer: replay}).Register(mux)
			path := fmt.Sprintf("/api/v1/intent/decisions/%d/replay-model", id)
			call := func(url, body string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest("POST", url, strings.NewReader(body)))
				return w
			}
			estimateResp := call(path+"/estimate", "")
			var estimate struct {
				Data intentcontracts.ReplayCostEstimate
			}
			if estimateResp.Code != 200 || json.Unmarshal(estimateResp.Body.Bytes(), &estimate) != nil {
				t.Fatalf("estimate: %d %s", estimateResp.Code, estimateResp.Body.String())
			}
			token := estimate.Data.ConfirmationToken
			if tc.target == 0 && !blocked {
				if token != "" || estimate.Data.ReasonCode != tc.wantReason || target.Load() != 0 || dials.Load() != 0 {
					t.Fatalf("preflight=%+v target=%d", estimate.Data, target.Load())
				}
				return
			}
			requests := 1
			if tc.review {
				requests = 2
			}
			if token == "" || estimate.Data.Budget == nil || estimate.Data.Budget.RequestLimit != requests || estimate.Data.EstimatedExternalRequests != requests {
				t.Fatalf("estimate=%+v", estimate.Data)
			}
			body := fmt.Sprintf(`{"ConfirmationToken":%q}`, token)
			var result *httptest.ResponseRecorder
			if tc.revoke {
				results := make(chan *httptest.ResponseRecorder, 1)
				go func() { results <- call(path, body) }()
				deadline := time.After(4 * time.Second)
				select {
				case <-entered:
				case <-deadline:
					t.Fatal("expected one in-flight request")
				}
				probe.allowed.Store(false)
				select {
				case result = <-results:
				case <-deadline:
					t.Fatal("replay did not settle after revocation")
				}
			} else {
				result = call(path, body)
			}
			var decoded struct {
				Data struct {
					Evaluation intentcontracts.ReplayEvaluation
				}
			}
			if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &decoded) != nil {
				t.Fatalf("replay: %d %s", result.Code, result.Body.String())
			}
			persisted, err := evaluations.Get(ctx, decoded.Data.Evaluation.ID)
			if err != nil {
				t.Fatal(err)
			}
			report := persisted.After.Replay
			if report == nil || report.Budget == nil {
				t.Fatalf("report nil: %+v", report)
			}
			if report.Budget.RemainingRequests != estimate.Data.Budget.RequestLimit-tc.held {
				t.Fatalf("remaining=%d want=%d", report.Budget.RemainingRequests, estimate.Data.Budget.RequestLimit-tc.held)
			}
			if report.ExternalRequests != tc.confirmed || report.UnresolvedReservations != tc.unknown {
				t.Fatalf("ext=%d unknown=%d want=%d/%d", report.ExternalRequests, report.UnresolvedReservations, tc.confirmed, tc.unknown)
			}
			if report.ReasonCode != tc.wantReason || int(target.Load()) != tc.target {
				t.Fatalf("reason=%q want=%q target=%d", report.ReasonCode, tc.wantReason, target.Load())
			}
			if tc.cap > 0 && (report.Budget.RemainingAmountMicros == nil || *report.Budget.RemainingAmountMicros != tc.wantAmount) {
				t.Fatalf("amount balance=%+v", report.Budget)
			}
			if tc.held > 0 && (persisted.Cost.Known || persisted.Cost.Amount != nil) {
				t.Fatalf("reservation appeared as actual cost: %+v", persisted.Cost)
			}
			if tc.held > 0 && len(report.Attempts) != tc.held {
				t.Fatalf("attempt rows missing: %+v", report)
			}
			if blocked && len(report.Attempts) != 0 {
				t.Fatalf("release=%+v", report.Attempts)
			}
			if tc.revoke && report.Status != "not_comparable" {
				t.Fatalf("revoked report=%+v", report)
			}
			repeated := call(path, body)
			if repeated.Code < 400 || int(target.Load()) != tc.target {
				t.Fatalf("repeated: %d target=%d", repeated.Code, target.Load())
			}
			again, err := evaluations.Get(ctx, persisted.ID)
			if err != nil || again.After.Replay.Budget.RemainingRequests != report.Budget.RemainingRequests {
				t.Fatalf("repeated mutated balance: %+v %v", again, err)
			}
			if tc.cap > 0 && (again.After.Replay.Budget.RemainingAmountMicros == nil || *again.After.Replay.Budget.RemainingAmountMicros != tc.wantAmount) {
				t.Fatalf("repeated mutated the amount balance: %+v", again.After.Replay.Budget)
			}
			var savedCount int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM intent_replay_evaluations WHERE decision_id=$1`, id).Scan(&savedCount); err != nil || savedCount != 1 {
				t.Fatalf("duplicate confirmation: saved evaluations=%d err=%v", savedCount, err)
			}
		})
	}
}

func backgroundSystemOneAnswers() string {
	return `{"answers":{"primary_scene":{"choice":"A01"},"target":{"choice":"self_agent"},"message_state":{"choice":"complete"},"control":{"choice":"none"},"already_resolved":{"noul":0},"confidence":{"noul":0.9}},"usage":{"prompt_tokens":1,"completion_tokens":1}}`
}

func TestIntentAdaptersKeepQuotedTopicTermsBeforeLimit(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := memoryinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id,nickname) VALUES(1,'intent-quoted-fixture') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	policy := scopedomain.Default(scopedomain.ScopeGroup, 22)
	policy.Enabled, policy.StoreMessages, policy.AllowMemoryRead, policy.AllowMemoryWrite = true, true, true, true
	policy.ReplyMode = "intent_based"
	if err := scopeRepo.Upsert(ctx, 1, policy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=1 AND scope_type='group' AND scope_id=22`); err != nil {
			t.Error(err)
		}
	})
	event, allowed, err := scopeRepo.ResolveMemoryAuthorization(ctx, 1, scopedomain.ScopeGroup, 22)
	if err != nil || !allowed || event == 0 {
		t.Fatalf("source authorization: %d %v %v", event, allowed, err)
	}
	ingested, err := conv.Ingest(ctx, conversationdomain.IngestInput{BotID: 1, Kind: conversationdomain.KindGroup, TargetID: 22, SenderID: 123, PlatformMessageID: time.Now().UnixNano(), Text: "我喜欢topicneedle SYNTH_TOPIC_FACT"})
	if err != nil {
		t.Fatal(err)
	}
	var sourceID int64
	if err := pool.QueryRow(ctx, `SELECT incoming_message_id FROM message_jobs WHERE id=$1`, ingested.JobID).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE messages SET memory_authorization_event_id=$2,segments='[{"type":"text","data":{"text":"我喜欢topicneedle SYNTH_TOPIC_FACT"}}]'::jsonb WHERE id=$1`, sourceID, event); err != nil {
		t.Fatal(err)
	}
	base := memorydomain.Memory{BotID: 1, OwnerKey: "22", SubjectType: memorydomain.SubjectUser, SubjectID: "123", Visibility: memorydomain.VisibilityGroup, Status: memorydomain.StatusActive, ApprovedBy: "fixture", SourceMessageID: sourceID, Content: "本人自述：我喜欢topicneedle SYNTH_TOPIC_FACT"}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM memories WHERE bot_id=1 AND fact_key IS NOT NULL AND source_message_id IN (SELECT id FROM messages WHERE conversation_id=$1 AND memory_authorization_event_id=$2)`, ingested.ConversationID, event); err != nil {
			t.Error(err)
		}
	})
	for i := 0; i < 10; i++ {
		row := base
		if i > 0 {
			text := fmt.Sprintf("我喜欢unrelated fixture %d", i)
			row.Confidence, row.Content = .9, "本人自述："+text
			if err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,direction,sender_id,text_content,segments,memory_authorization_event_id) VALUES($1,1,'incoming',123,$2,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$2::text))),$3) RETURNING id`, ingested.ConversationID, text, event).Scan(&row.SourceMessageID); err != nil {
				t.Fatal(err)
			}
		}
		id, err := repo.Insert(ctx, row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE memories SET fact_key=$2 WHERE memory_id=$1`, id, "fixture:"+id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id) VALUES(gen_random_uuid(),$1,$2,$3)`, id, row.SourceMessageID, event); err != nil {
			t.Fatal(err)
		}
	}
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var requests, hit atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wire, _ := io.ReadAll(r.Body)
				requests.Add(1)
				if strings.Contains(string(wire), "SYNTH_TOPIC_FACT") {
					hit.Add(1)
				}
				if protocol == "systemone" {
					_, _ = io.WriteString(w, backgroundSystemOneAnswers())
					return
				}
				_, _ = io.WriteString(w, backgroundOpenAIAnswer)
			}))
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			router.background.Facts = repo
			in.Task.JobID = ingested.JobID
			in.Task.ConversationID = ingested.ConversationID
			in.Task.Message.SenderID = 123
			// 话题机制删除后，被引用消息即主题证据：当前消息引用 SYNTH 消息，
			// 引用文本经 intentFactQueries 进入记忆检索查询。
			in.Task.Segments = []ob.Segment{
				{Type: ob.SegReply, Data: map[string]string{"id": strconv.FormatInt(ingested.MessageID, 10)}},
				{Type: ob.SegAt, Data: map[string]string{"qq": "123"}},
			}
			in.Task.Message.Text = "那我喜欢的是什么？"
			in.Task.Message.RowID = sourceID + 1
			in.Recent = []intentdomain.Message{{RowID: sourceID, MessageID: ingested.MessageID, SenderID: 123,
				Text: "我喜欢topicneedle SYNTH_TOPIC_FACT", CreatedAt: in.Task.Message.CreatedAt.Add(-time.Second)}}
			router.relationSource = func(context.Context, intentinfra.RelationShadowSource, time.Duration, int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error) {
				return intentdomain.Input{Recent: in.Recent}, nil, nil
			}
			probe.policy.AllowHistoryRead = true
			in.Policy = probe.policy
			answer, _ := router.Decide(ctx, in)
			// 单请求分类：话题记忆事实必须出现在唯一一次请求的载荷里。
			want := int32(1)
			if requests.Load() != want || hit.Load() != want {
				t.Fatalf("requests=%d topic_hits=%d", requests.Load(), hit.Load())
			}
			// 引用文本作为主题查询，命中的事实数可以超过 1（近因 + 引用），
			// 但必须全部携带 SYNTH 事实且 wire 中出现主题词。
			if answer.BackgroundEvidence == nil || len(answer.BackgroundEvidence.Memories) == 0 {
				t.Fatalf("evidence=%+v memories=%d", answer.BackgroundEvidence, len(answer.BackgroundEvidence.Memories))
			}
			t.Logf("current_terms=8 requests=%d older_topic_fact_in_wire=%d", requests.Load(), hit.Load())
		})
	}
}

type replyDispatchClassifier struct{}

func (replyDispatchClassifier) Decide(context.Context, intentdomain.Input) (intentdomain.Classification, error) {
	return intentdomain.Classification{Available: true, PrimaryScene: "D01", Target: intentdomain.TargetUnknown}, nil
}

func TestIntentProcessorDispatchesPersistedReply(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	jobs, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	decisions, err := intentinfra.NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	const bot, sender int64 = 740001, 740003
	group := time.Now().UnixNano() % 1_000_000_000
	const message = "nagi在不在？"
	inserted, err := jobs.Ingest(ctx, conversationdomain.IngestInput{
		BotID: bot, Kind: conversationdomain.KindGroup, TargetID: group, SenderID: sender,
		PlatformMessageID: time.Now().UnixNano(), Text: message,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, entry := range []struct {
			statement string
			id        any
		}{
			{"DELETE FROM message_jobs WHERE id=$1", inserted.JobID},
			{"DELETE FROM messages WHERE id=$1", inserted.MessageID},
			{"DELETE FROM conversations WHERE id=$1", inserted.ConversationID},
		} {
			if _, err := pool.Exec(ctx, entry.statement, entry.id); err != nil {
				t.Error(err)
			}
		}
	})
	var hasClaim bool
	if err := pool.QueryRow(ctx, "SELECT claim_token IS NOT NULL FROM message_jobs WHERE id=$1", inserted.JobID).Scan(&hasClaim); err != nil || hasClaim {
		t.Fatalf("pending job claim present=%t err=%v", hasClaim, err)
	}
	claimed, err := jobs.ClaimReadyJobs(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	var job conversationdomain.Job
	for _, item := range claimed {
		if item.ID == inserted.JobID {
			job = item
		}
	}
	if job.ClaimToken == "" {
		t.Fatal("claiming the pending job must supply a token")
	}
	scopes, err := scopeapp.NewService(&mutableScopeRepo{policy: scopedomain.Policy{
		Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased,
	}})
	if err != nil {
		t.Fatal(err)
	}
	executor := &intentProcessorProbe{}
	decider, err := intentapp.NewDecider(intentapp.Options{
		Scopes: scopes, Recorder: decisions, Executor: executor, Semantic: replyDispatchClassifier{},
		CallName: func(context.Context, int64) (string, string) { return "nagi", "fixture" },
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	processor := intentProcessor{decider: decider, models: executor}
	ctx = intentapp.WithRuntimeConfig(ctx, intentapp.RuntimeConfig{Enabled: true, AIEnabled: true})
	processErr := processor.Process(ctx, job)
	var started, sameClaim bool
	var decision, reason, rule string
	if err := pool.QueryRow(ctx, `SELECT r.reply_started, r.claim_token=j.claim_token, d.decision,
	 d.reason_code, s.rule->>'RuleID' FROM intent_decision_runs r JOIN message_jobs j ON j.id=r.job_id
	 JOIN intent_decisions d ON d.id=r.decision_id JOIN intent_decision_snapshots s ON s.decision_id=d.id
	 WHERE r.job_id=$1`, job.ID).Scan(&started, &sameClaim, &decision, &reason, &rule); err != nil {
		t.Fatal(err)
	}
	t.Logf("initial claim NULL; dispatch started=%t same claim=%t decision=%q reason=%q rule=%q executor calls=%d", started, sameClaim, decision, reason, rule, executor.resolveCalls)
	if processErr != nil {
		t.Fatalf("process claimed job: %v", processErr)
	}
	if err := processor.Process(ctx, job); err != nil {
		t.Fatalf("reprocess same claim: %v", err)
	}
	if executor.resolveCalls != 1 {
		t.Fatalf("reply executor calls = %d, want 1", executor.resolveCalls)
	}
	if !started || !sameClaim || decision != "reply" || reason != "direct_name_call" || rule != "R08" {
		t.Fatalf("started=%t same claim=%t decision=%q reason=%q rule=%q", started, sameClaim, decision, reason, rule)
	}
	if err := jobs.CompleteJob(ctx, job.ID, job.ClaimToken); err != nil {
		t.Fatal(err)
	}
}
