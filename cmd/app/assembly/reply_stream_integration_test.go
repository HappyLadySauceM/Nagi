//go:build integration

package assembly

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	intentroute "github.com/HappyLadySauceM/Nagi/cmd/app/routes/intent"
	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	einoinfra "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	conversationapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

var errFixtureTailPrepared = errors.New("fixture stops after tail preparation")

type preparedStreamTailLedger struct {
	*outboundapp.Coordinator
}

func (l preparedStreamTailLedger) Reserve(ctx context.Context, req outboundapp.Request) (outbounddomain.Record, error) {
	record, err := l.Coordinator.Reserve(ctx, req)
	if err == nil && req.ToolCallID == "final:part:2" {
		return record, errFixtureTailPrepared
	}
	return record, err
}

func TestStreamedReplyCommitsFirstReceiptBeforeModelCompletes(t *testing.T) {
	t.Run("confirmed", func(t *testing.T) { testStreamedReplyReceipt(t, "confirmed") })
	t.Run("resume prepared tail", func(t *testing.T) { testStreamedReplyReceipt(t, "prepared") })
	t.Run("unfinished tail", func(t *testing.T) { testStreamedReplyReceipt(t, "unfinished") })
}

func testStreamedReplyReceipt(t *testing.T, scenario string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, user, message int64 = 7219900, 7219901, 7219902, -7219903
	_, err := pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	must(err)
	scopesRepo, err := scopeinfra.NewRepo(pool)
	must(err)
	policy := scopedomain.Default(scopedomain.ScopeGroup, group)
	policy.AllowHistoryRead = true
	policy.Enabled, policy.StoreMessages, policy.ReplyMode, policy.MinReplyIntervalMS = true, true, scopedomain.ModeIntentBased, 0
	must(scopesRepo.Upsert(ctx, bot, policy))
	scopes, err := scopeapp.NewService(scopesRepo)
	must(err)
	repo, err := conversationinfra.NewRepo(pool)
	must(err)
	conversation, err := conversationapp.NewService(repo, slog.Default())
	must(err)
	ingress, err := conversationinfra.NewIngress(conversation, scopes, nil, slog.Default())
	must(err)
	inbound := obdomain.Event{Post: obdomain.PostMessage, Type: obdomain.TypeGroup, GroupID: obdomain.GroupID(group),
		UserID: obdomain.UserID(user), MessageID: obdomain.MessageID(message),
		Segments: []obdomain.Segment{obdomain.Text("数组和切片有什么区别？")}}
	must(ingress.Handle(ctx, obdomain.BotID(bot), inbound))
	jobs, err := repo.ClaimReadyJobs(ctx, 1)
	must(err)
	if len(jobs) != 1 {
		t.Fatal("missing inbound claim")
	}
	job := jobs[0]

	first := "数组的长度固定，而切片可以指向数组的一部分，并按需要扩容。"
	second := "例如，可以在已有列表末尾加入一项，数组则需要重新分配更大的长度。"
	preview := second
	if scenario == "unfinished" {
		preview = "例如，可以"
	}
	previewSeen := make(chan struct{})
	drafts := &agentapp.Drafts{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if scenario == "confirmed" {
			fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", "数组的长度固定")
			w.(http.Flusher).Flush()
			select {
			case <-previewSeen:
			case <-time.After(3 * time.Second):
				t.Error("no authorized draft before receipt")
			case <-r.Context().Done():
				return
			}
			fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", strings.TrimPrefix(first, "数组的长度固定")+"\n\n"+preview)
		} else {
			fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", first+"\n\n"+preview)
		}
		w.(http.Flusher).Flush()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			var confirmed bool
			err := pool.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM agent_outbound_messages
			    WHERE job_id=$1 AND status='sent' AND platform_message_id<>0
			    AND tool_call_id='final:part:1' AND platform_receipt_at IS NOT NULL)`, job.ID).Scan(&confirmed)
			if err != nil {
				return
			}
			if confirmed {
				break
			}
			select {
			case <-r.Context().Done():
				return
			case <-deadline.C:
				t.Error("first receipt was not committed while generation remained open")
				return
			case <-tick.C:
			}
		}
		if scenario == "unfinished" {
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	wire := &consentWire{}
	wire.client = obapp.NewClientService(wire, time.Second, logger)
	must(wire.client.BindIdentity(obdomain.BotID(bot)))
	accounts := svc.NewAccounts()
	must(accounts.Add(svc.NewAccountConnection("fixture-stream", bot, wire.client)))
	outbound, err := outboundinfra.NewRepo(pool)
	must(err)
	ledger, err := outboundapp.NewCoordinator(outbound)
	must(err)
	runtime, err := einoinfra.NewRuntime(ctx, einoinfra.Config{BaseURL: server.URL, Model: "fixture", APIKey: "fixture"})
	must(err)
	var delivery agentapp.OutboundLedger = ledger
	if scenario == "prepared" {
		delivery = preparedStreamTailLedger{Coordinator: ledger}
	}
	replier, err := agentapp.NewReplier(agentapp.Options{Drafts: drafts, Runtime: runtime, Scopes: scopes, Senders: accounts, Recorder: conversation,
		Outbound: delivery, Logger: logger, Sending: outbounddomain.Limits{MaxMessages: 2, MaxCharsPerMessage: 300, MaxTotalChars: 600}})
	must(err)
	task := intentdomain.Task{JobID: job.ID, ClaimToken: job.ClaimToken, BotID: bot, TargetID: group, Kind: "group",
		ConversationID: job.ConversationID, ReplyPath: intentdomain.ReplyPathOrdinary, Segments: inbound.Segments,
		Message: intentdomain.Message{RowID: job.MessageID, MessageID: message, SenderID: user, Text: job.Message.Text}}
	cleared := make(chan struct{})
	if scenario == "confirmed" {
		repo, err := intentinfra.NewDecisionsRepo(pool)
		must(err)
		cfg := &config.Config{}
		cfg.Server.TrustedDecisionAudit = true
		cfg.Server.AdminToken = "draft-fixture"
		mux := http.NewServeMux()
		intentroute.NewHandler(&svc.ServiceContext{Config: cfg, Accounts: accounts, Decisions: repo, Drafts: drafts}).Register(mux)
		api := httptest.NewServer(middleware.Auth(cfg.Server.AdminToken)(mux))
		defer api.Close()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/conversations/%s/drafts/stream?bot_id=%d", api.URL, job.ConversationID, bot), nil)
		must(err)
		req.Header.Set("Authorization", "Bearer "+cfg.Server.AdminToken)
		res, err := api.Client().Do(req)
		must(err)
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("stream status %d", res.StatusCode)
		}
		go func() {
			scanner := bufio.NewScanner(res.Body)
			var found bool
			for scanner.Scan() {
				line := scanner.Text()
				if !found && strings.Contains(line, "数组的长度固定") {
					found = true
					close(previewSeen)
				}
				if found && line == "event: clear" {
					close(cleared)
					return
				}
			}
		}()
	}
	if scenario == "prepared" {
		if err := replier.ExecuteReply(ctx, task, nil); !errors.Is(err, errFixtureTailPrepared) {
			t.Fatalf("expected interruption after prepared tail: %v", err)
		}
		if len(wire.actions) != 1 {
			t.Fatal("tail was dispatched before recovery")
		}
		_, err = pool.Exec(ctx, "UPDATE message_jobs SET lease_expires_at=clock_timestamp() WHERE id=$1", job.ID)
		must(err)
		must(repo.RecoverStaleJobs(ctx, conversationdomain.RecoveryPolicy{MaxAttempts: 1}))
		var ready bool
		must(pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM message_jobs j JOIN agent_outbound_messages o ON o.job_id=j.id
		    WHERE j.id=$1 AND j.status='pending' AND j.delivery_continuation AND o.tool_call_id='final:part:2'
		    AND o.status='cancelled' AND o.error_code='lease_recovered' AND o.resume_digest IS NOT NULL)`, job.ID).Scan(&ready))
		if !ready {
			t.Fatal("restart failed to queue the sealed tail")
		}
		resume := func(call context.Context, record outbounddomain.Record) (int64, error) {
			if record.Text != second || record.ToolCallID != "final:part:2" {
				t.Fatalf("unexpected resumed delivery: %s", record.ToolCallID)
			}
			var payload struct{ Segments json.RawMessage }
			if err := json.Unmarshal([]byte(record.Payload), &payload); err != nil {
				return 0, err
			}
			segments, err := obdomain.SegmentsFromWire(payload.Segments)
			if err != nil {
				return 0, err
			}
			return wire.client.SendGroupMessageReceipt(call, obdomain.GroupID(record.TargetID), segments...)
		}
		worked, err := outbound.ResumeNext(ctx, resume)
		must(err)
		if !worked {
			t.Fatal("no original tail was claimed")
		}
		worked, err = outbound.ResumeNext(ctx, resume)
		must(err)
		if worked {
			t.Fatal("the same tail was claimed twice")
		}
	} else if scenario == "unfinished" {
		if err := replier.ExecuteReply(ctx, task, nil); !errors.Is(err, outbounddomain.ErrPartialDelivery) {
			t.Fatalf("an unfinished stream with a confirmed receipt must report partial delivery: %v", err)
		}
		var tail int
		must(pool.QueryRow(ctx, "SELECT count(*) FROM agent_outbound_messages WHERE job_id=$1 AND tool_call_id='final:part:2'", job.ID).Scan(&tail))
		if tail != 0 {
			t.Fatal("unfinished prose was reserved as a tail")
		}
	} else {
		must(replier.ExecuteReply(ctx, task, nil))
		select {
		case <-cleared:
		case <-time.After(2 * time.Second):
			t.Fatal("draft still visible after first delivery")
		}
		must(replier.ExecuteReply(ctx, task, nil))
	}
	wantReceipts := 2
	if scenario == "unfinished" {
		wantReceipts = 1
	}
	if len(wire.actions) != wantReceipts {
		t.Fatalf("expected %d unique wire deliveries, got %d", wantReceipts, len(wire.actions))
	}
	for i, action := range wire.actions {
		if action.Name != obdomain.ActionSendGroup {
			t.Fatalf("unexpected action for part %d: %s", i+1, action.Name)
		}
		segments, ok := action.Params["message"].([]obdomain.Segment)
		if !ok || len(segments) != 2 || segments[0].Type != obdomain.SegReply || segments[0].Data["id"] != fmt.Sprint(message) {
			t.Fatalf("part %d lacks its original QQ platform quote", i+1)
		}
	}
	var count int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM agent_outbound_messages
	    WHERE job_id=$1 AND status='sent' AND platform_receipt_at IS NOT NULL`, job.ID).Scan(&count))
	if count != wantReceipts {
		t.Fatal("every confirmed platform receipt must persist an exact time")
	}
	wantStatus, wantCode := "done", ""
	if scenario != "prepared" {
		_, err = pool.Exec(ctx, "UPDATE message_jobs SET lease_expires_at=clock_timestamp() WHERE id=$1", job.ID)
		must(err)
		must(repo.RecoverStaleJobs(ctx))
		wantStatus, wantCode = "failed", "partial"
	}
	var status, code string
	must(pool.QueryRow(ctx, "SELECT status,COALESCE(last_error_code,'') FROM message_jobs WHERE id=$1", job.ID).Scan(&status, &code))
	if status != wantStatus || code != wantCode {
		t.Fatalf("recovered job status = %s/%s, want %s/%s", status, code, wantStatus, wantCode)
	}
}
