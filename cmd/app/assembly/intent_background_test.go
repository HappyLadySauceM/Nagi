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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

type backgroundResolver struct{ profile models.Profile }

func TestParticipationNameCaptureKeepsOriginalModelAnswerAndOldPrompt(t *testing.T) {
	const raw = `{"addressee":"other","relation":"new","response_need":"needed","reply_path":"ordinary","control":"none","refs":["m1"]}`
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
			captureParticipationResponse(&original, request, []byte(raw))
			answer := intentapp.ParseGroupParticipation(window, []byte(original.Response))
			if original.Response != raw || original.ResponseHash != fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) ||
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
			legacy.NameAddress = nil
			request.NamePosition, request.AddressReason, request.LeadingNameCall = "", "", true
			legacy.First = captureParticipationCall(request, "test-fingerprint", protocol, "test-model")
			oldWindow, ok := intentapp.RestoreParticipationWindow(&legacy)
			if !ok || !sameParticipationCall(&legacy.First, captureParticipationCall(participationCallRequest(oldWindow, nil, &legacy), "test-fingerprint", protocol, "test-model")) {
				t.Fatal("旧快照未复现既有的句首称呼请求")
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

func TestSemanticBackgroundPhysicalRequests(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		for _, history := range []bool{false, true} {
			for _, memory := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/history=%v/memory=%v", protocol, history, memory), func(t *testing.T) {
					probe := &backgroundProbe{policy: scopedomain.Policy{Enabled: true, AllowMemoryRead: memory, AllowHistoryRead: history}, fact: memorycontracts.IntentFact{ID: "fixture", SourceMessageID: 21, Content: "SYNTH_FACT", UpdatedAt: time.Now()}}
					probe.allowed.Store(true)
					var count atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						count.Add(1)
						body, err := io.ReadAll(req.Body)
						if err != nil {
							t.Error(err)
						}
						s := string(body)
						if !strings.Contains(s, "SYNTH_ROLE") || strings.Contains(s, "SYNTH_FACT") != memory || strings.Contains(s, "SYNTH_HISTORY") != history {
							t.Errorf("projection history=%v memory=%v: %s", history, memory, s)
						}
						if protocol == "systemone" {
							_, _ = io.WriteString(w, `{"answers":{},"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
							return
						}
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"primary_scene\":\"A01\",\"target\":\"self_agent\",\"message_state\":\"complete\",\"control\":\"none\",\"already_resolved\":0,\"confidence\":0.9}"}}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
					}))
					defer server.Close()
					profile := models.Profile{ID: "fixture", Version: 1, Protocol: protocol, Model: "fixture", BaseURL: server.URL + "/intent", TimeoutSeconds: 5}
					router := newSemanticRouter(settingsapp.NewProvider(settingsapp.Snapshot{}), backgroundResolver{profile}, slog.New(slog.NewTextHandler(io.Discard, nil)))
					router.background = intentapp.IntentBackground{Roles: probe, Facts: probe, Grants: probe, Scopes: probe}
					in := intentdomain.Input{Task: intentdomain.Task{JobID: 1, BotID: 1, Kind: "group", TargetID: 22, ConversationID: "fixture", Message: intentdomain.Message{MessageID: 12, Text: "message"}}, Policy: probe.policy}
					if history {
						in.Recent = []intentdomain.Message{{MessageID: 11, Text: "SYNTH_HISTORY"}}
					}
					answer, _ := router.Decide(context.Background(), in)
					// Both protocols issue exactly one classification request.
					// 两种协议各只发出一次分类请求。
					want := int32(1)
					if count.Load() != want || answer.ExternalRequests != int(want) || answer.Usage.Responses != int64(want) {
						t.Fatalf("requests got=%d accounted=%d usage=%+v want=%d", count.Load(), answer.ExternalRequests, answer.Usage, want)
					}
					if (probe.reads.Load() != 0) != memory || answer.BackgroundEvidence == nil || (len(answer.BackgroundEvidence.Memories) != 0) != memory {
						t.Fatalf("reads=%d evidence=%+v", probe.reads.Load(), answer.BackgroundEvidence)
					}
				})
			}
		}
	}
}

func TestFixedIntentBackgroundStopsAfterRevocation(t *testing.T) {
	probe := &backgroundProbe{policy: scopedomain.Policy{Enabled: true, AllowMemoryRead: true}, fact: memorycontracts.IntentFact{ID: "fixture", SourceMessageID: 1, Content: "SYNTH_FACT", UpdatedAt: time.Now()}}
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		sent.Add(1)
		probe.allowed.Store(false)
		_, _ = io.WriteString(w, backgroundOpenAIAnswer)
	}))
	defer server.Close()
	profile := models.Profile{ID: "fixture", Version: 1, Protocol: "openai", Model: "fixture", BaseURL: server.URL + "/intent", TimeoutSeconds: 5}
	route, _ := settingsapp.IntentModelDestination(profile)
	router := newSemanticRouter(settingsapp.NewProvider(settingsapp.Snapshot{}), backgroundResolver{profile}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	router.background = intentapp.IntentBackground{Roles: probe, Facts: probe, Grants: probe, Scopes: probe}
	role, _, _ := probe.IntentRoleBackground(context.Background(), intentdomain.Input{})
	in := intentdomain.Input{Task: intentdomain.Task{BotID: 1, TargetID: 22, Kind: "group", ConversationID: "fixture"}, Policy: probe.policy, FixedBackground: true, FrozenBackground: &intentdomain.BackgroundEvidence{Version: intentapp.BackgroundVersion, Destination: route.Fingerprint, RoleHash: intentapp.RoleBackgroundHash(role), MemoryOutcome: "matched", Memories: []intentdomain.BackgroundMemoryRef{intentapp.IntentFactRef(probe.fact)}}}
	if got := router.CheckFrozenBackground(context.Background(), in); got != "background_disclosure_denied" {
		t.Fatalf("preflight without grant: %s", got)
	}
	probe.allowed.Store(true)
	if got := router.CheckFrozenBackground(context.Background(), in); got != "" {
		t.Fatalf("preflight with grant: %s", got)
	}
	result, err := router.Decide(context.Background(), in)
	if err != nil || result.Available || result.BackgroundFailure != "background_disclosure_denied" || result.ExternalRequests != int(sent.Load()) || sent.Load() < 1 || sent.Load() > 2 || result.Usage.Responses > int64(sent.Load()) {
		t.Fatalf("answer=%+v sent=%d err=%v", result, sent.Load(), err)
	}
}

func (backgroundResolver) BilibiliCredential(context.Context) (string, error) { return "", nil }

const backgroundOpenAIAnswer = `{"choices":[{"message":{"content":"{\"primary_scene\":\"A01\",\"target\":\"self_agent\",\"message_state\":\"complete\",\"control\":\"none\",\"already_resolved\":0,\"confidence\":0.9}"}}],"usage":{"prompt_tokens":0,"completion_tokens":"unknown"}}`

func newBackgroundFixture(protocol, endpoint string) (*semanticRouter, *backgroundProbe, intentdomain.Input) {
	policy := scopedomain.Policy{Enabled: true, AllowMemoryRead: true}
	probe := &backgroundProbe{policy: policy, fact: memorycontracts.IntentFact{ID: "sample", SourceMessageID: 21, Content: "SYNTH_FACT", UpdatedAt: time.Now()}}
	probe.allowed.Store(true)
	profile := models.Profile{ID: "fixture", Version: 1, Protocol: protocol, Model: "fixture", BaseURL: endpoint, TimeoutSeconds: 8}
	router := newSemanticRouter(settingsapp.NewProvider(settingsapp.Snapshot{}), backgroundResolver{profile}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	router.background = intentapp.IntentBackground{Roles: probe, Facts: probe, Grants: probe, Scopes: probe}
	in := intentdomain.Input{Task: intentdomain.Task{JobID: 1, BotID: 1, Kind: "group", TargetID: 22, ConversationID: "fixture", Message: intentdomain.Message{MessageID: 12, Text: "message"}}, Policy: policy}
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

func TestLiveIntentRevocationDiscardsInFlightScores(t *testing.T) {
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
						_, _ = io.WriteString(w, backgroundOpenAIAnswer)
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

func TestLiveIntentRemainingQuestionsUseCurrentRoute(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprint(fixed), func(t *testing.T) {
			var oldCount, newCount atomic.Int32
			var probe *backgroundProbe
			var route *changingIntentRoute
			newServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				newCount.Add(1)
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "SYNTH_FACT") {
					t.Error("old fact disclosed to the new destination")
				}
				_, _ = io.WriteString(w, backgroundOpenAIAnswer)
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
				_, _ = io.WriteString(w, backgroundOpenAIAnswer)
			}))
			defer oldServer.Close()
			router, p, in := newBackgroundFixture("openai", oldServer.URL)
			probe = p
			route = &changingIntentRoute{backgroundResolver: router.models.(backgroundResolver)}
			route.current.Store(&route.profile)
			router.models = route
			if fixed {
				_, dest, _ := router.resolve(context.Background())
				role, _, _ := probe.IntentRoleBackground(context.Background(), in)
				in.FixedBackground = true
				in.FrozenBackground = &intentdomain.BackgroundEvidence{Version: intentapp.BackgroundVersion, Destination: dest.Fingerprint, RoleHash: intentapp.RoleBackgroundHash(role), MemoryOutcome: "matched", Memories: []intentdomain.BackgroundMemoryRef{intentapp.IntentFactRef(probe.fact)}}
			}
			out, err := router.Decide(context.Background(), in)
			if (err == nil) != fixed || oldCount.Load() < 1 || oldCount.Load() > 2 || newCount.Load() != 0 || out.ExternalRequests != int(oldCount.Load()) || out.Available || out.BackgroundFailure != "background_destination_changed" {
				t.Fatalf("old=%d new=%d out=%+v err=%v", oldCount.Load(), newCount.Load(), out, err)
			}
		})
	}
}

func TestIntentAdaptersDoNotProjectPrivateBackground(t *testing.T) {
	for _, protocol := range []string{"systemone", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "SYNTH_ROLE") || strings.Contains(string(body), "SYNTH_FACT") {
					t.Error("private request disclosed group-only background")
				}
				if protocol == "systemone" {
					_, _ = io.WriteString(w, `{"answers":{}}`)
					return
				}
				_, _ = io.WriteString(w, backgroundOpenAIAnswer)
			}))
			defer server.Close()
			router, probe, in := newBackgroundFixture(protocol, server.URL)
			in.Task.Kind = "private"
			out, _ := router.Decide(context.Background(), in)
			// Both protocols issue exactly one classification request for a
			// private chat and disclose no group background.
			// 两种协议对私聊各只发出一次分类请求，且不披露群聊背景。
			want := 1
			if out.ExternalRequests != want || count.Load() != int32(want) || probe.reads.Load() != 0 || out.BackgroundEvidence.MemoryOutcome != "not_applicable" {
				t.Fatalf("requests=%d answer=%+v", count.Load(), out)
			}
			t.Logf("requests=%d memory_reads=0 private_background=empty", count.Load())
		})
	}
}

func TestFixedIntentMalformedProbabilityStopsDispatch(t *testing.T) {
	// The classification contract keeps two noul answers (already_resolved and
	// confidence); any malformed value must fail the whole answer closed.
	// 分类契约保留两个 noul 回答（already_resolved 与 confidence）；
	// 任何畸形值都必须使整个回答关闭式失败。
	cases := []struct {
		name   string
		answer string
	}{
		{"null", `{"primary_scene":"A01","target":"self_agent","message_state":"complete","control":"none","already_resolved":null,"confidence":0.9}`},
		{"missing", `{"primary_scene":"A01","target":"self_agent","message_state":"complete","control":"none","confidence":0.9}`},
		{"1", `{"primary_scene":"A01","target":"self_agent","message_state":"complete","control":"none","already_resolved":1,"confidence":0.9}`},
		{"0", `{"primary_scene":"A01","target":"self_agent","message_state":"complete","control":"none","already_resolved":0,"confidence":0.9}`},
	}
	for _, mutate := range cases {
		t.Run(mutate.name, func(t *testing.T) {
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				count.Add(1)
				content := mutate.answer
				payload := `{"choices":[{"message":{"content":` + strconv.Quote(content) + `}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`
				if !json.Valid([]byte(payload)) {
					t.Fatal("invalid fixture")
				}
				_, _ = io.WriteString(w, payload)
			}))
			defer server.Close()
			router, probe, in := newBackgroundFixture("openai", server.URL)
			_, dest, _ := router.resolve(context.Background())
			role, _, _ := probe.IntentRoleBackground(context.Background(), in)
			in.FixedBackground = true
			in.FrozenBackground = &intentdomain.BackgroundEvidence{Version: intentapp.BackgroundVersion, Destination: dest.Fingerprint, RoleHash: intentapp.RoleBackgroundHash(role), MemoryOutcome: "matched", Memories: []intentdomain.BackgroundMemoryRef{intentapp.IntentFactRef(probe.fact)}}
			out, err := router.Decide(context.Background(), in)
			valid := mutate.name == "1" || mutate.name == "0"
			if out.Available != valid || (err == nil) != valid || out.ExternalRequests != int(count.Load()) || count.Load() != 1 {
				t.Fatalf("value=%s requests=%d answer=%+v err=%v", mutate.name, count.Load(), out, err)
			}
		})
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

func TestV3ImageDisclosureRevokedDuringConnect(t *testing.T) {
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
			in.SemanticV3 = true
			in.Policy = scopedomain.Policy{Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased}
			probe.policy = in.Policy
			in.Now = time.Now()
			in.Task.Message.CreatedAt = in.Now
			in.Task.Segments = []ob.Segment{{Type: ob.SegImage}}
			in.GroupContext = &intentdomain.GroupContext{Current: intentdomain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID}}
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
