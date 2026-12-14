package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/testsupport"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/internal/nagimcp"
)

const (
	helperEnv = "NAGI_MCP_TEST_SUBPROCESS"
	testToken = "nagi_mcp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

func TestNagiMCPSubprocess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	main()
	os.Exit(0)
}

type testIntentModel struct {
	calls    atomic.Int64
	started  chan struct{}
	canceled chan struct{}
}

func (m *testIntentModel) GroupParticipation(ctx context.Context, r intent.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	m.calls.Add(1)
	if m.started != nil {
		close(m.started)
		<-ctx.Done()
		close(m.canceled)
		return nil, domain.SemanticUsage{}, ctx.Err()
	}
	return fmt.Appendf(nil, `{"action":"new_to_bot","previous_task_effect":{"effect":"keep"},"task_effect_evidence":"none","previous_task_progress":"none","information_needs":[],"capability_needs":[],"social_intent":"none","memory_action":"none","control":"none","refs":[%q]}`, r.TriggerID), domain.SemanticUsage{}, nil
}

func TestStdioBridgeListsAndCallsRemoteTools(t *testing.T) {
	model := &testIntentModel{}
	var generationCalls atomic.Int64
	preview := intentapp.NewSyntheticPreview(model, func(_ context.Context, in intent.SyntheticReplyInput) (intent.SyntheticGenerated, error) {
		generationCalls.Add(1)
		return intent.SyntheticGenerated{Text: "可以，来聊聊栗子南瓜汤吧。"}, nil
	}, domain.CallIdentity{}, domain.EngineConfig{})
	auth := testsupport.NewSyntheticMCPAccess(testToken)
	handler, err := nagimcp.Mount(http.NotFoundHandler(), nagimcp.NewServer(preview, auth, nil, nil), auth, "")
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	var stderr bytes.Buffer
	cmd := bridgeCommand(ctx, server.URL+nagimcp.Path)
	cmd.Stderr = &stderr
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect stdio: %v, stderr: %s", err, stderr.String())
	}
	defer session.Close()
	before := count.Load()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 4 || count.Load() != before+1 {
		t.Fatalf("expected four tools from backend: %v", err)
	}
	before = count.Load()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "nagi_capabilities"})
	if err != nil || result.IsError || result.StructuredContent == nil || count.Load() != before+1 {
		t.Fatalf("expected structured response from backend: %v", err)
	}
	input := intent.SyntheticCase{ID: "fictional-preview", State: intent.SyntheticDialogueState{
		SelfSender: "nagi", TriggerID: "m1", DecisionAtMS: 1,
		Messages: []intent.SyntheticMessage{{ID: "m1", Sender: "speaker", Text: "能聊聊南瓜汤吗？", AtMS: 1, Mentions: []string{"nagi"}}},
	}}
	before = count.Load()
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "nagi_reply_preview", Arguments: input})
	if err != nil || result.IsError || count.Load() != before+1 {
		t.Fatalf("reply preview did not complete through the bridge: %v", err)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var reply intent.SyntheticReply
	if err := json.Unmarshal(data, &reply); err != nil {
		t.Fatal(err)
	}
	action := reply.Decision.DialogueAction
	if reply.Status != "generated" || reply.Text != "可以，来聊聊栗子南瓜汤吧。" || model.calls.Load() != 1 || generationCalls.Load() != 1 ||
		action == nil || action.Action != "new_to_bot" || action.Participation != "required" || action.TaskEffectTargetBound {
		t.Fatalf("unexpected synthetic reply: %+v", reply)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() > 0 {
		t.Fatalf("bridge wrote unexpected stderr: %s", stderr.String())
	}
}

func TestStdioBridgeFailsClosedOnRedirect(t *testing.T) {
	var redirected atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+nagimcp.Path, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := bridgeCommand(ctx, redirect.URL+nagimcp.Path)
	cmd.Stdin = strings.NewReader("")
	cmd.Stdout = io.Discard
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil || redirected.Load() != 0 {
		t.Fatal("bridge followed the redirect or reported success")
	}
	if !strings.Contains(stderr.String(), "cannot connect") ||
		strings.Contains(stderr.String(), testToken) || strings.Contains(stderr.String(), target.URL) {
		t.Fatal("bridge did not return a redacted connection error")
	}
}

func bridgeCommand(ctx context.Context, endpoint string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNagiMCPSubprocess$")
	cmd.Env = append(os.Environ(), helperEnv+"=1", nagimcp.TokenEnv+"="+testToken, nagimcp.URLEnv+"="+endpoint)
	return cmd
}

func TestStdioCancellationReachesModel(t *testing.T) {
	model := &testIntentModel{started: make(chan struct{}), canceled: make(chan struct{})}
	preview := intentapp.NewSyntheticPreview(model, nil, domain.CallIdentity{}, domain.EngineConfig{})
	auth := testsupport.NewSyntheticMCPAccess(testToken)
	handler, err := nagimcp.Mount(http.NotFoundHandler(), nagimcp.NewServer(preview, auth, nil, nil), auth, "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: bridgeCommand(ctx, server.URL+nagimcp.Path)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	callCtx, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: "nagi_intent_evaluate", Arguments: intent.SyntheticCase{
			ID: "fictional-cancel", State: intent.SyntheticDialogueState{
				SelfSender: "nagi", TriggerID: "m1", DecisionAtMS: 1,
				Messages: []intent.SyntheticMessage{{ID: "m1", Sender: "speaker", Text: "能聊聊吗？", AtMS: 1, Mentions: []string{"nagi"}}},
			},
		}})
		done <- err
	}()
	select {
	case <-model.started:
	case <-time.After(3 * time.Second):
		t.Fatal("model was not called")
	}
	cancelCall()
	select {
	case <-model.canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not reach the model")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled call reported success")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled call did not return")
	}
}
