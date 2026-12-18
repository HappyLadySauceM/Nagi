package nagimcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/testsupport"
)

type inboundMetadataStub struct {
	intent.InboundPreviewSource
	scope    access.Scope
	resolves atomic.Int64
	lists    atomic.Int64
}

func (s *inboundMetadataStub) ResolveInbound(_ context.Context, id int64, tuples []access.Scope) (access.Scope, error) {
	s.resolves.Add(1)
	if id != 93 || !slices.Contains(tuples, s.scope) {
		return access.Scope{}, access.ErrDenied
	}
	return s.scope, nil
}

func (s *inboundMetadataStub) ListInbound(_ context.Context, tuple access.Scope, before int64, limit int) (intent.InboundPage, error) {
	s.lists.Add(1)
	if tuple != s.scope || before != 94 || limit != 32 {
		return intent.InboundPage{}, errors.New("unexpected list request")
	}
	return intent.InboundPage{Items: []intent.InboundItem{{RowID: 93, CreatedAt: time.Unix(1, 0)}}}, nil
}

type inboundExecutionStub func(context.Context, access.Principal, access.Call, access.Scope, int64, bool) (intent.InboundEvaluation, intent.InboundRecheck, error)

func (stub inboundExecutionStub) EvaluateInbound(ctx context.Context, p access.Principal, c access.Call, s access.Scope, id int64, reply bool) (intent.InboundEvaluation, intent.InboundRecheck, error) {
	return stub(ctx, p, c, s, id, reply)
}

func authenticatedMCP(t *testing.T, serverURL, token string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "nagi-inbound-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: serverURL + Path, MaxRetries: -1, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: bearerTransport{next: http.DefaultTransport, token: token}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestInboundIsolatedToolsAndStrictArguments(t *testing.T) {
	const second = "nagi_mcp_second-fictional-client"
	tuple := access.Scope{BotID: 41, Kind: "group", TargetID: 51, SenderID: 61}
	otherTuple := tuple
	otherTuple.SenderID++
	metadata := &inboundMetadataStub{scope: tuple}
	auth := &testsupport.MCPAccessFake{Clients: map[string]access.Principal{
		fixtureToken: {ClientID: 1, Version: 1, Permissions: []access.Permission{access.RealInbound}, Scopes: []access.Scope{tuple}},
		second:       {ClientID: 2, Version: 1, Permissions: []access.Permission{access.RealInbound, access.GenerateReply, access.RealContextReply}, Scopes: []access.Scope{otherTuple}},
	}}
	var calls atomic.Int64
	preview := inboundExecutionStub(func(ctx context.Context, p access.Principal, c access.Call, got access.Scope, id int64, reply bool) (intent.InboundEvaluation, intent.InboundRecheck, error) {
		calls.Add(1)
		if p.ClientID != 1 || got != tuple || id != 93 || reply {
			t.Error("incorrect authorized scope, client or mode")
		}
		return intent.InboundEvaluation{RowID: id, Outcome: "reply", Reply: "private output", Usage: access.Usage{Requests: 1}},
			func(ctx context.Context) error { return c.Check(ctx) }, nil
	})
	handler, err := Mount(http.NotFoundHandler(), NewServer(nil, auth, metadata, preview), auth, "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client, other := authenticatedMCP(t, server.URL, fixtureToken), authenticatedMCP(t, server.URL, second)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name  string
		c     *mcp.ClientSession
		tool  access.Tool
		args  any
		error string
	}{
		{"evaluate", client, access.InboundEvaluate, inboundEvaluateArgs{RowID: "93"}, ""},
		{"list", client, access.InboundList, inboundListArgs{BotID: "41", Kind: "group", TargetID: "51", SenderID: "61", BeforeRowID: "94"}, ""},
		{"other client", other, access.InboundEvaluate, inboundEvaluateArgs{RowID: "93"}, errDenied.Error()},
		{"missing row", client, access.InboundEvaluate, inboundEvaluateArgs{RowID: "999"}, errDenied.Error()},
		{"reply needs both grants", client, access.InboundEvaluate, inboundEvaluateArgs{RowID: "93", PreviewReply: true}, errDenied.Error()},
		{"extra contents", client, access.InboundEvaluate, map[string]any{"row_id": "93", "text": "untrusted probe"}, errInvalidArguments.Error()},
		{"extra tuple", client, access.InboundEvaluate, map[string]any{"row_id": "93", "bot_id": "41"}, errInvalidArguments.Error()},
		{"wrong tuple", other, access.InboundList, inboundListArgs{BotID: "41", Kind: "group", TargetID: "51", SenderID: "61"}, errDenied.Error()},
		{"synthetic grant missing", client, access.IntentEvaluate, intent.SyntheticCase{ID: "fake", State: intent.SyntheticDialogueState{Messages: []intent.SyntheticMessage{}}}, errDenied.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tc.c.CallTool(ctx, &mcp.CallToolParams{Name: string(tc.tool), Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if tc.error == "" && (result.IsError || result.StructuredContent == nil) {
				t.Fatalf("expected structured success, got %+v", result.Content[0].(*mcp.TextContent))
			}
			if tc.name == "evaluate" {
				raw, err := json.Marshal(result.StructuredContent)
				if err != nil || strings.Contains(string(raw), "private output") {
					t.Fatal("decision-only call disclosed reply text")
				}
			}
			if tc.error != "" && (!result.IsError || result.StructuredContent != nil ||
				!slices.ContainsFunc(result.Content, func(c mcp.Content) bool { text, ok := c.(*mcp.TextContent); return ok && text.Text == tc.error })) {
				t.Fatalf("expected a redacted failure, got %+v", result)
			}
		})
	}
	if calls.Load() != 1 || metadata.lists.Load() != 1 || metadata.resolves.Load() != 3 {
		t.Fatalf("unexpected protected reads: evaluate=%d list=%d resolve=%d", calls.Load(), metadata.lists.Load(), metadata.resolves.Load())
	}
	audits := auth.Audits()
	if len(audits) != 9 || audits[0].Outcome != access.Succeeded || audits[0].Usage.Requests != 1 ||
		audits[2].Client != 2 || audits[2].Scope != nil || audits[3].Scope != nil {
		t.Fatalf("missing or incorrectly scoped audit entries: %+v", audits)
	}
}

func TestInboundFailsClosedBeforeAndAfterAuditing(t *testing.T) {
	for _, mode := range []string{"audit start", "audit finish", "revoked at dispatch", "grant changed at dispatch", "scope changed before return", "revoked after audit", "discard audit fails", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			tuple := access.Scope{BotID: 41, Kind: "group", TargetID: 51, SenderID: 61}
			auth := &testsupport.MCPAccessFake{Clients: map[string]access.Principal{
				fixtureToken: {ClientID: 1, Version: 1, Permissions: []access.Permission{access.RealInbound}, Scopes: []access.Scope{tuple}},
			}}
			revoke := func() {
				auth.Mutex.Lock()
				delete(auth.Clients, fixtureToken)
				auth.Mutex.Unlock()
			}
			if mode == "audit start" {
				auth.StartError = errors.New("secret repository error")
			}
			if mode == "audit finish" {
				auth.FinishError = errors.New("secret repository error")
			}
			if mode == "revoked after audit" || mode == "discard audit fails" {
				auth.OnFinish = revoke
			}
			if mode == "discard audit fails" {
				auth.DiscardError = errors.New("secret repository error")
			}
			var sent atomic.Int64
			preview := inboundExecutionStub(func(ctx context.Context, _ access.Principal, c access.Call, _ access.Scope, _ int64, _ bool) (intent.InboundEvaluation, intent.InboundRecheck, error) {
				if mode == "revoked at dispatch" {
					revoke()
				}
				if mode == "grant changed at dispatch" {
					auth.Mutex.Lock()
					p := auth.Clients[fixtureToken]
					p.Version++
					p.Permissions = nil
					auth.Clients[fixtureToken] = p
					auth.Mutex.Unlock()
				}
				if err := c.Check(ctx); err != nil {
					return intent.InboundEvaluation{}, nil, err
				}
				sent.Add(1)
				if mode == "timeout" {
					return intent.InboundEvaluation{Usage: access.Usage{Requests: 1}}, nil, context.DeadlineExceeded
				}
				return intent.InboundEvaluation{RowID: 93, Reply: "private output", Usage: access.Usage{Requests: 1}}, func(context.Context) error {
					if mode == "scope changed before return" {
						return access.ErrDenied
					}
					return nil
				}, nil
			})
			handler, err := Mount(http.NotFoundHandler(), NewServer(nil, auth, &inboundMetadataStub{scope: tuple}, preview), auth, "")
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			session := authenticatedMCP(t, server.URL, fixtureToken)
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: string(access.InboundEvaluate), Arguments: inboundEvaluateArgs{RowID: "93"}})
			if err != nil || !result.IsError || result.StructuredContent != nil {
				t.Fatalf("unexpected result: %+v, %v", result, err)
			}
			msg := result.Content[0].(*mcp.TextContent).Text
			if strings.Contains(msg, "secret") || strings.Contains(msg, "private") {
				t.Fatalf("unsafe error: %q", msg)
			}
			wantSent := int64(1)
			if mode == "audit start" || mode == "revoked at dispatch" || mode == "grant changed at dispatch" {
				wantSent = 0
			}
			if sent.Load() != wantSent {
				t.Fatalf("dispatched %d times, want %d", sent.Load(), wantSent)
			}
			if mode == "timeout" && auth.Audits()[0].Outcome != access.TimedOut {
				t.Fatal("timeout outcome was not audited")
			}
			if mode == "revoked after audit" && (auth.Audits()[0].Outcome != access.Denied || auth.Audits()[0].Usage.Requests != 1) {
				t.Fatal("discarded result did not retain a denial outcome and its usage")
			}
			if mode == "discard audit fails" && msg != errUnavailable.Error() {
				t.Fatal("audit write failure did not return an unavailable error")
			}
		})
	}
}

type searchableSource struct {
	inboundMetadataStub
	recalled bool
}

func (s *searchableSource) SearchMessages(_ context.Context, scope access.Scope, query intent.MessageQuery) (intent.MessagePage, error) {
	if scope != s.scope || query.Keyword != "通知" {
		return intent.MessagePage{}, errors.New("unexpected search")
	}
	if s.recalled && s.lists.Add(1) > 1 {
		return intent.MessagePage{}, nil
	}
	return intent.MessagePage{Items: []intent.MessageMatch{{RowID: 99, Excerpt: "通知内容"}}}, nil
}

func TestMessageSearchIsIndependentAndRechecksRecall(t *testing.T) {
	scope := access.Scope{BotID: 1, Kind: "group", TargetID: 2, SenderID: 3}
	for _, tc := range []struct {
		name           string
		grant          access.Permission
		sender         string
		recalled, want bool
	}{
		{"opted in", access.MessageSearch, "3", false, true},
		{"wrong sender", access.MessageSearch, "4", false, false},
		{"prior permission", access.RealInbound, "3", false, false},
		{"recalled", access.MessageSearch, "3", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := access.Principal{ClientID: 1, Version: 1, Permissions: []access.Permission{tc.grant}, Scopes: []access.Scope{scope}}
			auth := &testsupport.MCPAccessFake{Clients: map[string]access.Principal{fixtureToken: p}}
			src := &searchableSource{recalled: tc.recalled}
			src.scope = scope
			handler, err := Mount(http.NotFoundHandler(), NewServer(nil, auth, src, nil), auth, "")
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			client := authenticatedMCP(t, server.URL, fixtureToken)
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: string(access.SearchMessages), Arguments: searchArgs{BotID: "1", Kind: "group", TargetID: "2", SenderID: tc.sender, Keyword: "通知"}})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(result)
			if err != nil || result.IsError == tc.want || strings.Contains(string(raw), "通知内容") != tc.want {
				t.Fatalf("search release: %s %v", raw, err)
			}
		})
	}
}
