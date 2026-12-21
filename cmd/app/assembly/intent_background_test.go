package assembly

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

type backgroundResolver struct{ profile models.Profile }

func TestDialogueReviewTimeoutOverHTTPKeepsVerifiedAddress(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read intent request: %v", err)
			return
		}
		switch calls.Add(1) {
		case 1:
			if strings.Contains(string(raw), "独立核对") {
				t.Error("review instructions in the first request")
			}
			answer := fixtureParticipationOptions("m1", "to_other")
			answer["information_needs.personal_memory"] = "yes"
			answer["memory_action"] = "recall"
			answer["subject_resolution"], answer["memory_subjects.member_1"] = "resolved", "yes"
			writeFixtureParticipation(t, w, answer, fixtureQuestionSet(raw))
		case 2:
			if !strings.Contains(string(raw), "独立核对") {
				t.Error("the second request did not carry review instructions")
			}
			<-r.Context().Done()
		default:
			t.Error("an expired review was retried")
		}
	}))
	defer upstream.Close()
	router, probe, in := newBackgroundFixture("systemone", upstream.URL)
	probe.policy.AllowHistoryRead = false
	in.Policy = probe.policy
	in.UseParticipantContext = false
	in.Task.Message.Text = "你知道我喜欢什么嘛？"
	in.Task.Segments = []ob.Segment{ob.At(ob.UserID(in.Task.BotID)), ob.Text(in.Task.Message.Text)}
	answer, err := router.Decide(t.Context(), in)
	if err != nil || !answer.Available || answer.BackgroundFailure != "" || answer.GroupParticipation == nil ||
		answer.GroupParticipation.ReplyPath != intentdomain.ReplyPathOrdinary || answer.ExternalRequests != 2 ||
		answer.UnknownRequests != 0 || calls.Load() != 2 {
		t.Fatalf("classification=%+v calls=%d err=%v", answer, calls.Load(), err)
	}
	freeze := answer.ParticipationFreeze
	if freeze == nil || freeze.Review == nil || freeze.Dialogue == nil || freeze.Dialogue.ReviewStatus != "timeout" ||
		freeze.Dialogue.FinalStage != "first" || freeze.Dialogue.DecisionSource != "evidence" ||
		freeze.Dialogue.Final == nil || freeze.Dialogue.Final.ResponseNeed != "needed" || freeze.Dialogue.Final.ReplyPath != intentdomain.ReplyPathOrdinary || freeze.Dialogue.SemanticLimit != 2 || freeze.Dialogue.SemanticRequests != 2 {
		t.Fatalf("missing timed-out review in the decision snapshot: %+v", freeze)
	}
}

func TestParticipationNameCaptureKeepsOriginalModelAnswer(t *testing.T) {
	raw, err := json.Marshal(fixtureParticipationJSON("m1", "to_other"))
	if err != nil {
		t.Fatal(err)
	}
	in := intentdomain.Input{GroupParticipation: true,
		CallIdentity: &intentdomain.CallIdentity{BotID: 21, CallName: "nagi"},
		Task: intentdomain.Task{BotID: 21, TargetID: 45, Kind: "group", ConversationID: "group-test",
			Message: intentdomain.Message{RowID: 1, SenderID: 42, MessageID: 501, CreatedAt: time.Now(), Text: "nagi 在不在？"}},
		Policy: scopedomain.Policy{Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased},
	}
	window, err := intentapp.BuildRelationShadowInput(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	freeze := intentapp.FreezeParticipationWindow(window)
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			request := participationCallRequest(window, nil, nil)
			original := captureParticipationCall(request, "test-fingerprint", protocol, "test-model")
			captureParticipationResponse(&original, window, raw)
			answer, _, err := intentapp.RunDialogueParticipation(window, func() ([]byte, error) {
				return []byte(original.Response), nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if original.Response != string(raw) || original.ResponseHash != fmt.Sprintf("%x", sha256.Sum256(raw)) ||
				answer.GroupParticipation.Addressee != "bot" || answer.GroupParticipation.ModelAddressee != "other" {
				t.Fatalf("冻结响应或最终收话人错误: %+v / %+v", original, answer.GroupParticipation)
			}
			current := *freeze
			current.First = original
			restored, ok := intentapp.RestoreParticipationWindow(&current)
			if !ok || !sameParticipationCall(&original, captureParticipationCall(participationCallRequest(restored, nil, &current), "test-fingerprint", protocol, "test-model")) {
				t.Fatal("冻结的正文点名未复现相同请求")
			}

			legacy := current
			legacy.Version = intentdomain.GroupParticipationFreezeVersion - 1
			if _, ok := intentapp.RestoreParticipationWindow(&legacy); ok {
				t.Fatal("已替换的语义快照仍可回放")
			}
			if strings.Contains(string(request.State), "name_address") || strings.Contains(string(request.State), `"weak"`) {
				t.Fatal("服务端私有点名证据进入了模型状态")
			}
		})
	}
}

func (m backgroundResolver) ResolveModel(context.Context, string, int64, string, int64) (models.Resolved, error) {
	return models.Resolved{Profile: m.profile}, nil
}

type backgroundProbe struct {
	allowed       atomic.Bool
	reads         atomic.Int32
	readHook      func(context.Context, []string) error
	queryHook     func(string, string, []string)
	route         atomic.Pointer[settingscontracts.IntentDestination]
	policy        scopedomain.Policy
	currentPolicy atomic.Pointer[scopedomain.Policy]
	fact          memorycontracts.IntentFact
}

func (p *backgroundProbe) IntentRoleBackground(context.Context, intentdomain.Input) (*intentdomain.PromptIntentContext, []intentdomain.BackgroundRoleLayer, bool) {
	return &intentdomain.PromptIntentContext{Identity: "SYNTH_ROLE"}, nil, true
}
func (p *backgroundProbe) FrozenIntentRole(_ context.Context, _ intentdomain.Input, _ []intentdomain.BackgroundRoleLayer, digest string) (*intentdomain.PromptIntentContext, bool) {
	role := &intentdomain.PromptIntentContext{Identity: "SYNTH_ROLE"}
	return role, digest == intentapp.RoleBackgroundHash(role)
}
func (p *backgroundProbe) IntentFacts(ctx context.Context, _ int64, _ int64, _, query, topic string, subjects, ids []string) ([]memorycontracts.IntentFact, error) {
	p.reads.Add(1)
	if len(ids) == 0 && p.queryHook != nil {
		p.queryHook(query, topic, subjects)
	}
	if p.readHook != nil {
		if err := p.readHook(ctx, ids); err != nil {
			return nil, err
		}
	}
	return []memorycontracts.IntentFact{p.fact}, nil
}
func (p *backgroundProbe) MayDiscloseIntentMemory(_ context.Context, bot, group int64, dest settingscontracts.IntentDestination, endpoint string) bool {
	return bot == 1 && group == 22 && dest.Endpoint == endpoint && p.allowed.Load()
}
func (p *backgroundProbe) IntentMemoryRouteCurrent(_ context.Context, dest settingscontracts.IntentDestination) bool {
	active := p.route.Load()
	return active == nil || *active == dest
}
func (p *backgroundProbe) Resolve(context.Context, int64, scopedomain.ScopeType, int64) (scopedomain.Policy, error) {
	if policy := p.currentPolicy.Load(); policy != nil {
		return *policy, nil
	}
	return p.policy, nil
}

func TestPrivateParticipationModelReceivesOnlyAuthorizedHistory(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		for _, history := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/history=%v", protocol, history), func(t *testing.T) {
				const peer = int64(991199564)
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					body, _ := io.ReadAll(r.Body)
					wire := string(body)
					if !strings.Contains(wire, "SYNTH_PRIVATE_TRIGGER") || strings.Contains(wire, "SYNTH_PRIVATE_HISTORY") != history ||
						strings.Contains(wire, "991199564") || strings.Contains(wire, "SYNTH_FACT") || strings.Contains(wire, "SYNTH_ROLE") {
						t.Error("private model request projected unauthorized or incomplete context")
					}
					triggerID := "m1"
					if history {
						triggerID = "m2"
					}
					writeParticipationFixture(t, w, protocol, triggerID, body)
				}))
				defer server.Close()
				router, probe, in := newBackgroundFixture(protocol, server.URL)
				in.Task.Kind, in.Task.TargetID, in.Task.Message.SenderID = "private", peer, peer
				in.Task.Message.Text = "SYNTH_PRIVATE_TRIGGER"
				in.Policy.AllowHistoryRead = history
				probe.policy = in.Policy
				historyReads := 0
				router.relationSource = func(_ context.Context, source intentinfra.RelationShadowSource, _ time.Duration, _ int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error) {
					historyReads++
					if source.Kind != "private" || source.TargetID != peer || source.OwnerSenderID != peer ||
						source.BotID != in.Task.BotID || source.ConversationID != in.Task.ConversationID || source.CurrentMessageRowID != in.Task.Message.RowID {
						t.Fatal("private history read was not bound to the exact incoming peer")
					}
					return intentdomain.Input{Recent: []intentdomain.Message{{RowID: 1, MessageID: 11, SenderID: peer,
						Text: "SYNTH_PRIVATE_HISTORY", CreatedAt: in.Task.Message.CreatedAt.Add(-time.Second)}}}, nil, nil
				}
				out, err := router.Decide(t.Context(), in)
				if err != nil || !out.Available || out.ExternalRequests != 1 || requests.Load() != 1 ||
					(historyReads == 1) != history || probe.reads.Load() != 0 || out.BackgroundEvidence == nil || out.BackgroundEvidence.Participant != nil {
					t.Fatalf("requests=%d history=%d memory=%d answer=%+v err=%v", requests.Load(), historyReads, probe.reads.Load(), out, err)
				}
				_, err = router.Decide(t.Context(), intentdomain.Input{GroupParticipation: true, Policy: in.Policy,
					Task: intentdomain.Task{BotID: in.Task.BotID, Kind: "private", TargetID: peer + 1, Message: in.Task.Message}})
				if err != nil || requests.Load() != 1 {
					t.Fatalf("mismatched peer crossed the model boundary: requests=%d err=%v", requests.Load(), err)
				}
			})
		}
	}
}

func (backgroundResolver) BilibiliCredential(context.Context) (string, error) { return "", nil }

const backgroundOpenAIAnswer = `{"choices":[{"message":{"content":"{\"primary_scene\":\"A01\",\"target\":\"self_agent\",\"message_state\":\"complete\",\"control\":\"none\",\"already_resolved\":0,\"confidence\":0.9}"}}],"usage":{"prompt_tokens":0,"completion_tokens":"unknown"}}`

func writeParticipationFixture(t testing.TB, w io.Writer, protocol, triggerID string, raw ...[]byte) {
	if protocol == "systemone" {
		writeFixtureParticipation(t, w, fixtureParticipationOptions(triggerID, "new_to_bot"), fixtureQuestionSet(raw[0]))
		return
	}
	answer := openAISelection(triggerID, raw...)
	content, _ := json.Marshal(answer)
	_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, string(content))
}

func openAISelection(triggerID string, raw ...[]byte) map[string]any {
	answer := fixtureParticipationJSON(triggerID, "new_to_bot")
	if len(raw) != 0 && strings.Contains(string(raw[0]), "mention_roles 是对象") {
		answer["mention_roles"] = map[string]string{"agent": "addressee"}
	}
	if len(raw) == 0 || !strings.Contains(string(raw[0]), "previous_task_progress") {
		for _, field := range []string{"previous_task_progress", "information_needs", "capability_needs"} {
			delete(answer, field)
		}
		if len(raw) == 0 || !strings.Contains(string(raw[0]), "previous_task_effect") {
			delete(answer, "previous_task_effect")
			delete(answer, "task_effect_evidence")
		}
	}
	return answer
}

func newBackgroundFixture(protocol, endpoint string) (*semanticRouter, *backgroundProbe, intentdomain.Input) {
	policy := scopedomain.Policy{Enabled: true, AllowMemoryRead: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased}
	probe := &backgroundProbe{policy: policy, fact: memorycontracts.IntentFact{ID: "sample", SourceMessageID: 21, Content: "SYNTH_FACT", UpdatedAt: time.Now()}}
	probe.allowed.Store(true)
	profile := models.Profile{ID: "fixture", Version: 1, Protocol: protocol, Model: "fixture", BaseURL: endpoint, TimeoutSeconds: 8, Usage: "intent"}
	provider := settingsapp.NewProvider(settingsapp.Snapshot{})
	router := newSemanticRouter(provider, backgroundResolver{profile}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	router.background = intentapp.IntentBackground{Roles: probe, Facts: probe, Grants: probe, Scopes: probe}
	router.participationReplaySource = func(_ context.Context, in intentdomain.Input, use func([]ob.Segment) error) error {
		return use(in.Task.Segments)
	}
	now := time.Now()
	in := intentdomain.Input{Task: intentdomain.Task{JobID: 1, BotID: 1, Kind: "group", TargetID: 22, ConversationID: "fixture",
		Message: intentdomain.Message{RowID: 12, MessageID: 12, SenderID: 42, CreatedAt: now, Text: "message"}},
		Policy: policy, Now: now, GroupParticipation: true, UseParticipantContext: true}
	return router, probe, in
}

func TestIntentMemoryRevokedDuringConnect(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var requests, leaked atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			router.transport.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err == nil {
					probe.allowed.Store(false)
				}
				return conn, err
			}
			out, _ := router.Decide(context.Background(), in)
			if requests.Load() != 0 || leaked.Load() != 0 || out.ExternalRequests != 0 || out.UnknownRequests != 0 || out.BackgroundFailure != "background_disclosure_denied" {
				t.Fatalf("requests=%d old=%d counted=%d unknown=%d reason=%s", requests.Load(), leaked.Load(), out.ExternalRequests, out.UnknownRequests, out.BackgroundFailure)
			}
			t.Logf("requests=%d old_memory=%d counted=%d", requests.Load(), leaked.Load(), out.ExternalRequests)
		})
	}
}

func TestLiveIntentRevocationDiscardsInFlightDecisions(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprint(partial), func(t *testing.T) {
			var total atomic.Int32
			arrivals := make(chan int32, 5)
			respond := make(chan struct{})
			cancelled := make(chan struct{}, 5)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				n := total.Add(1)
				arrivals <- n
				if partial && n == 1 {
					select {
					case <-respond:
						writeParticipationFixture(t, w, "openai", "m1")
					case <-r.Context().Done():
					}
					return
				}
				select {
				case <-r.Context().Done():
					cancelled <- struct{}{}
				case <-time.After(5 * time.Second):
					t.Error("loopback response was not cancelled")
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			router, probe, in := newBackgroundFixture("openai", server.URL)
			// Single-request classification still revokes in flight: two
			// concurrent decides share the frozen background and both stop.
			// 单请求分类同样支持在途回撤销：两个并发判定共享冻结背景且都会中止。
			results := make(chan intentdomain.Classification, 2)
			for range 2 {
				go func() {
					out, _ := router.Decide(ctx, in)
					results <- out
				}()
			}
			for range 2 {
				select {
				case <-arrivals:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if partial {
				close(respond)
			}
			probe.allowed.Store(false)
			discarded := 0
			for range 2 {
				select {
				case out := <-results:
					if !out.Available {
						discarded++
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if discarded == 0 {
				t.Fatal("no decide was discarded by the revocation")
			}
			if total.Load() != 2 {
				t.Fatalf("arrivals=%d", total.Load())
			}
		})
	}
}
func TestFixedIntentBackgroundRequiresConsistentEvidence(t *testing.T) {
	for _, tc := range []struct {
		kind, outcome string
		known, valid  bool
	}{
		{"group", "matched", true, false}, {"group", "", true, false}, {"group", "no_match", true, true},
		{"private", "not_applicable", true, true}, {"private", "matched", true, false}, {"private", "", false, false},
	} {
		router, probe, in := newBackgroundFixture("openai", "http://127.0.0.1:1")
		in.Task.Kind = tc.kind
		in.FixedBackground = true
		_, dest, _ := router.resolve(context.Background())
		var role *intentdomain.PromptIntentContext
		if tc.kind == "group" {
			role, _, _ = probe.IntentRoleBackground(context.Background(), in)
		}
		if tc.known {
			in.FrozenBackground = &intentdomain.BackgroundEvidence{Version: intentapp.BackgroundVersion, Destination: dest.Fingerprint, RoleHash: intentapp.RoleBackgroundHash(role), MemoryOutcome: tc.outcome}
		}
		if reason := router.CheckFrozenBackground(context.Background(), in); (reason == "") != tc.valid {
			t.Errorf("%+v: %s", tc, reason)
		}
	}
}

type changingIntentRoute struct {
	backgroundResolver
	current atomic.Pointer[models.Profile]
}

func (r *changingIntentRoute) ResolveCurrentIntent(context.Context) (models.Resolved, error) {
	return models.Resolved{Profile: *r.current.Load()}, nil
}

func TestLiveIntentRejectsAnswerFromChangedRoute(t *testing.T) {
	var oldCount, newCount atomic.Int32
	var probe *backgroundProbe
	var route *changingIntentRoute
	newServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		newCount.Add(1)
	}))
	defer newServer.Close()
	oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldCount.Add(1)
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "SYNTH_FACT") {
			t.Error("first request missing approved fact")
		}
		current := route.profile
		current.BaseURL = newServer.URL
		current.Version++
		changed, _ := settingsapp.IntentModelDestination(current)
		route.current.Store(&current)
		probe.route.Store(&changed)
		writeParticipationFixture(t, w, "openai", "m1")
	}))
	defer oldServer.Close()
	router, p, in := newBackgroundFixture("openai", oldServer.URL)
	probe = p
	route = &changingIntentRoute{backgroundResolver: router.models.(backgroundResolver)}
	route.current.Store(&route.profile)
	router.models = route
	out, err := router.Decide(t.Context(), in)
	if err == nil || oldCount.Load() != 1 || newCount.Load() != 0 || out.ExternalRequests != 1 || out.Available || out.BackgroundFailure != "background_destination_changed" {
		t.Fatalf("old=%d new=%d out=%+v err=%v", oldCount.Load(), newCount.Load(), out, err)
	}
}

func TestIntentBackgroundRedirectLeavesTargetUntouched(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var source, target atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { target.Add(1) }))
			defer receiver.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				source.Add(1)
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), "SYNTH_FACT") {
					t.Error("approved facts missing from initial dispatch")
				}
				http.Redirect(w, r, receiver.URL, http.StatusTemporaryRedirect)
			}))
			defer server.Close()
			router, _, in := newBackgroundFixture(protocol, server.URL)
			answer, err := router.Decide(context.Background(), in)
			if err == nil || source.Load() < 1 || source.Load() > 2 || target.Load() != 0 || answer.ExternalRequests != int(source.Load()) {
				t.Fatalf("source=%d target=%d accounted=%d err=%v", source.Load(), target.Load(), answer.ExternalRequests, err)
			}
			t.Logf("source=%d redirect_target=%d", source.Load(), target.Load())
		})
	}
}

type fixtureIntentWriteFailure struct {
	net.Conn
	partial bool
}

func (c fixtureIntentWriteFailure) Write(p []byte) (int, error) {
	if c.partial && len(p) > 1 {
		n, err := c.Conn.Write(p[:1])
		if err != nil {
			return n, err
		}
		return n, io.ErrShortWrite
	}
	return 0, io.ErrUnexpectedEOF
}

func TestIntentFactSubjectRequiresExplicitIdentity(t *testing.T) {
	task := intentdomain.Task{BotID: 1, Message: intentdomain.Message{SenderID: 22, Text: "同名阿白是什么称呼"}}
	if got := intentapp.IntentFactSubjects(task); len(got) != 0 {
		t.Fatalf("name ambiguity inferred subject: %v", got)
	}
	task.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "33"}}}
	if got := intentapp.IntentFactSubjects(task); len(got) != 1 || got[0] != "33" {
		t.Fatalf("structured subject unavailable: %v", got)
	}
	task.Segments = nil
	task.Message.Text = "请称呼我阿白"
	if got := intentapp.IntentFactSubjects(task); len(got) != 1 || got[0] != "22" {
		t.Fatalf("self reference unavailable: %v", got)
	}
}

type currentPictureFixture struct {
	data  []byte
	reads atomic.Int32
}

func (f *currentPictureFixture) Parts(context.Context, int64, string, []ob.Segment, string) ([]media.Part, error) {
	f.reads.Add(1)
	index := 0
	return []media.Part{{MIME: "image/png", Base64: base64.StdEncoding.EncodeToString(f.data), PictureSegment: &index}}, nil
}

func TestParticipationImageDisclosureRevokedDuringConnect(t *testing.T) {
	picture, err := os.ReadFile("../../../internal/intent/infrastructure/testdata/v3-image/a.png")
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var received atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { received.Add(1); w.WriteHeader(http.StatusNoContent) }))
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			reader := &currentPictureFixture{data: picture}
			router.currentImageReader = reader
			main, err := router.models.ResolveModel(context.Background(), "intent", 0, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			router.models = intentImageFixtureModels{
				"intent": main,
				models.IntentImageDefault: {Profile: models.Profile{
					ID: "photo", Usage: "generation", Protocol: "openai", Images: true,
					BaseURL: server.URL, Model: "fixture-photo", Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now(),
				}},
			}
			router.imageBackground = intentapp.IntentBackground{Scopes: probe, Grants: probe}
			router.imageSource = func(_ context.Context, in intentdomain.Input, use func([]ob.Segment) error) error {
				return use(in.Task.Segments)
			}
			in.Policy = scopedomain.Policy{Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased}
			probe.policy = in.Policy
			in.Now = time.Now()
			in.Task.Message.CreatedAt = in.Now
			in.Task.Segments = []ob.Segment{{Type: ob.SegImage}}
			router.transport.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err == nil {
					policy := in.Policy
					policy.StoreMessages = false
					probe.currentPolicy.Store(&policy)
				}
				return conn, err
			}
			out, _ := router.Decide(context.Background(), in)
			if reader.reads.Load() != 1 || received.Load() != 0 || out.ExternalRequests != 0 || out.UnknownRequests != 0 ||
				out.IntentImage == nil || out.IntentImage.Requests != 0 || out.IntentImage.UnknownRequests != 0 ||
				out.BackgroundFailure != "background_history_denied" {
				t.Fatalf("read=%d received=%d classified=%+v", reader.reads.Load(), received.Load(), out)
			}
		})
	}
}

type learningProfile struct {
	version  atomic.Int32
	unstable bool
}

func (*learningProfile) PersonalProfile(context.Context, memorycontracts.ProfileRequest) ([]memorycontracts.ProfileItem, error) {
	return nil, nil
}

func (p *learningProfile) ImpressionSnapshot(context.Context, memorycontracts.ProfileRequest) (memorycontracts.Impression, error) {
	v := p.version.Load()
	if p.unstable && v > 0 {
		v = p.version.Add(1)
	}
	return memorycontracts.Impression{Version: fmt.Sprint(v), Intent: fmt.Sprintf("STYLE_%d", v)}, nil
}

type evolvingImpression struct {
	learningProfile
	changed atomic.Bool
	mode    string
}

func (p *evolvingImpression) ImpressionSnapshot(context.Context, memorycontracts.ProfileRequest) (memorycontracts.Impression, error) {
	if !p.changed.Load() {
		return memorycontracts.Impression{Version: "v1", Intent: "STYLE_BEFORE", Sources: "one two"}, nil
	}
	s := memorycontracts.Impression{Version: "v2", Intent: "STYLE_AFTER", Sources: "three one two"}
	if p.mode == "removed" {
		s.Sources = "three four two"
	}
	return s, nil
}

func TestImpressionDuringDialogueReview(t *testing.T) {
	for _, mode := range []string{"append", "removed", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			profile := &evolvingImpression{mode: mode}
			var calls atomic.Int32
			var probe *backgroundProbe
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				options := fixtureParticipationOptions("m3", "follow_up@t2")
				switch calls.Add(1) {
				case 1:
					if !strings.Contains(string(body), "STYLE_BEFORE") {
						t.Error("first missing initial impression")
					}
					options["memory_action"] = "recall"
					profile.changed.Store(true)
					if mode == "revoked" {
						probe.allowed.Store(false)
					}
				case 2:
					if !strings.Contains(string(body), "独立核对") || !strings.Contains(string(body), "STYLE_BEFORE") {
						t.Error("review changed its evidence")
					}
				default:
					t.Error("repeated classification")
				}
				writeFixtureParticipation(t, w, options, fixtureQuestionSet(body))
			}))
			defer server.Close()
			router, p, in := newBackgroundFixture("systemone", server.URL)
			probe = p
			in.Policy.AllowHistoryRead = true
			probe.policy = in.Policy
			router.background.Profiles = profile
			router.relationSource = func(context.Context, intentinfra.RelationShadowSource, time.Duration, int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error) {
				source := intentdomain.Message{RowID: 10, MessageID: 10, SenderID: 42, Text: "这是什么术语", CreatedAt: in.Now.Add(-20 * time.Second)}
				reply := intentdomain.Message{RowID: 11, MessageID: 11, SenderID: 1, Text: "你说的是哪个词？", CreatedAt: in.Now.Add(-10 * time.Second)}
				turn := intentcontracts.InteractionTurn{SourceMessageRowID: 10, RootMessageRowID: 10, ReplyMessageRowID: 11, SourceAt: source.CreatedAt, RepliedAt: reply.CreatedAt, OutboundID: "delivered"}
				active := intentcontracts.InteractionSnapshot{ID: "topic", ConversationID: in.Task.ConversationID, BotID: 1, Kind: "group", TargetID: 22, OwnerSenderID: 42, CurrentSourceMessageRowID: 10, Version: 1, OpenedAt: source.CreatedAt, LastActivityAt: reply.CreatedAt, ExpiresAt: in.Now.Add(time.Minute), CompletedTurns: []intentcontracts.InteractionTurn{turn}}
				return intentdomain.Input{Recent: []intentdomain.Message{source, reply}}, []intentcontracts.InteractionSnapshot{active}, nil
			}
			in.Task.Message.Text = "你知道这个术语嘛"
			out, err := router.Decide(t.Context(), in)
			if out.ParticipationFreeze == nil || out.ParticipationFreeze.Dialogue == nil {
				t.Fatalf("no audit calls=%d failure=%s err=%v", calls.Load(), out.BackgroundFailure, err)
			}
			audit := out.ParticipationFreeze.Dialogue
			if mode == "append" {
				if err != nil || !out.Available || out.GroupParticipation == nil || out.GroupParticipation.Binding == nil || out.GroupParticipation.Participation != intentdomain.ParticipationRequired || calls.Load() != 2 || out.ExternalRequests != 2 || audit.ReviewStatus != "applied" {
					t.Fatalf("available=%t calls=%d review=%s failure=%s err=%v", out.Available, calls.Load(), audit.ReviewStatus, out.BackgroundFailure, err)
				}
				fixed := in
				fixed.FixedBackground = true
				_, dest, _ := router.resolve(t.Context())
				if _, reason := router.background.RestoreParticipant(t.Context(), fixed, dest, dest.Endpoint, out.BackgroundEvidence); reason != "background_impression_changed" {
					t.Fatalf("fixed replay unexpectedly accepted changed evidence: %s", reason)
				}
				committed := 0
				reason, err := router.WithSemanticResult(t.Context(), in, out, func() error { committed++; return nil })
				if err != nil || reason != "" || committed != 1 {
					t.Fatalf("commit blocked: reason=%s calls=%d err=%v", reason, committed, err)
				}
			} else if out.Available || calls.Load() != 1 || out.ExternalRequests != 1 || out.BackgroundFailure == "" || audit.ReviewStatus != "blocked" {
				t.Fatalf("unsafe review: calls=%d status=%s failure=%s", calls.Load(), audit.ReviewStatus, out.BackgroundFailure)
			}
		})
	}
}

func TestIntentImpressionRefresh(t *testing.T) {
	for _, mode := range []string{"learn", "revoke", "unstable", "after_send"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int32
			profile := &learningProfile{unstable: mode == "unstable"}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				if mode == "after_send" {
					profile.version.Store(1)
				} else if strings.Contains(string(body), "STYLE_0") || !strings.Contains(string(body), "STYLE_1") {
					t.Error("model received stale or missing impression")
				}
				writeParticipationFixture(t, w, "openai", "m1", body)
			}))
			defer server.Close()
			router, probe, in := newBackgroundFixture("openai", server.URL)
			in.Policy.AllowHistoryRead = true
			probe.policy = in.Policy
			router.background.Profiles = profile
			router.relationSource = func(context.Context, intentinfra.RelationShadowSource, time.Duration, int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error) {
				return intentdomain.Input{}, nil, nil
			}
			router.transport.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if mode != "after_send" {
					profile.version.CompareAndSwap(0, 1)
				}
				if mode == "revoke" {
					probe.allowed.Store(false)
				}
				return conn, err
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			out, err := router.Decide(ctx, in)
			if mode == "learn" {
				if err != nil || !out.Available || requests.Load() != 1 || out.ExternalRequests != 1 {
					t.Fatalf("sent=%d recorded=%d failure=%s err=%v", requests.Load(), out.ExternalRequests, out.BackgroundFailure, err)
				}
			} else if mode == "after_send" {
				if out.Available || requests.Load() != 1 || out.ExternalRequests != 1 || out.BackgroundFailure != "background_impression_changed" {
					t.Fatalf("unexpected post-send recovery: sent=%d failure=%s", requests.Load(), out.BackgroundFailure)
				}
			} else if out.Available || requests.Load() != 0 || out.ExternalRequests != 0 || ctx.Err() != nil || mode == "unstable" && out.BackgroundFailure != "background_impression_changed" {
				t.Fatalf("unsafe retry: sent=%d failure=%s err=%v", requests.Load(), out.BackgroundFailure, err)
			}
		})
	}
}

type intentTopicCounter struct{ calls atomic.Int32 }

func (p *intentTopicCounter) SelectTopics(context.Context, memorycontracts.TopicQuery) memorycontracts.TopicMatch {
	p.calls.Add(1)
	return memorycontracts.TopicMatch{}
}

func (*intentTopicCounter) RestoreTopics(context.Context, memorycontracts.ProfileRequest, memorycontracts.TopicProof) (string, error) {
	return "", nil
}

func TestGroupFirstDecisionSkipsTopicSelection(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				writeParticipationFixture(t, w, protocol, "m1", body)
			}))
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			in.Policy.AllowHistoryRead = true
			in.CallIdentity = &intentdomain.CallIdentity{BotID: 1, CallName: "nagi"}
			in.Task.Message.Text = "nagi，怎么反转数组？"
			probe.policy = in.Policy
			topics := new(intentTopicCounter)
			router.background.Topics = topics
			router.relationSource = func(context.Context, intentinfra.RelationShadowSource, time.Duration, int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error) {
				return intentdomain.Input{}, nil, nil
			}
			out, err := router.Decide(memorycontracts.WithTopicRound(t.Context()), in)
			if err != nil || !out.Available || requests.Load() != 1 || topics.calls.Load() != 0 {
				t.Fatalf("intent calls=%d topic calls=%d available=%t failure=%s err=%v", requests.Load(), topics.calls.Load(), out.Available, out.BackgroundFailure, err)
			}
		})
	}
}

func TestCompactParticipationQuestions(t *testing.T) {
	window := intentapp.RelationShadowInput{ConversationKind: "group", SelfSender: "agent", TriggerID: "m1", Messages: []intentapp.RelationShadowMessage{{ID: "m1", PlatformMessageID: 101, Sender: "speaker", Text: "帮我看看"}}}
	req := intentapp.GroupParticipationRequest(window)
	for _, protocol := range []string{"systemone", "openai-decisions", "openai"} {
		prompt := intentinfra.GroupParticipationPrompt(req, protocol)
		for _, key := range []string{"previous_task_progress", "previous_task_effect", "task_effect_evidence", "memory_category", "memory_subjects", "information_needs", "capability_needs"} {
			if strings.Contains(prompt, key) {
				t.Errorf("%s unexpectedly asks %s", protocol, key)
			}
		}
		if !strings.Contains(prompt, "action") || !strings.Contains(prompt, "refs") {
			t.Errorf("missing participation evidence in %s", protocol)
		}
	}
	first := intentdomain.ParticipationDecision{Action: "new_to_bot", Addressee: "bot", MemoryAction: "recall", Control: "none", PreviousTaskEffect: intentdomain.PreviousTaskEffect{Effect: "keep"}}
	review := intentapp.PlanParticipationReview(window, first).Request()
	if len(review.Choices["information_needs"]) == 0 || review.Choices["action"] != nil || review.Choices["control"] != nil || review.Choices["previous_task_effect"] != nil {
		t.Fatalf("material request must not change the addressee or task: %v", review.Choices)
	}
}
