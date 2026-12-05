//go:build integration

package assembly

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	einoinfra "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	conversationapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
)

func TestStreamedReplyCommitsFirstReceiptBeforeModelCompletes(t *testing.T) {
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", first+"\n\n"+second)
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
	replier, err := agentapp.NewReplier(agentapp.Options{Runtime: runtime, Scopes: scopes, Senders: accounts, Recorder: conversation,
		Outbound: ledger, Logger: logger, Sending: outbounddomain.Limits{MaxMessages: 2, MaxCharsPerMessage: 300, MaxTotalChars: 600}})
	must(err)
	task := intentdomain.Task{JobID: job.ID, ClaimToken: job.ClaimToken, BotID: bot, TargetID: group, Kind: "group",
		ConversationID: job.ConversationID, ReplyPath: intentdomain.ReplyPathOrdinary, Segments: inbound.Segments,
		Message: intentdomain.Message{RowID: job.MessageID, MessageID: message, SenderID: user, Text: job.Message.Text}}
	must(replier.ExecuteReply(ctx, task, nil))
	must(replier.ExecuteReply(ctx, task, nil))
	if len(wire.actions) != 2 {
		t.Fatalf("expected two unique wire deliveries, got %d", len(wire.actions))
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
	if count != 2 {
		t.Fatal("both confirmed platform receipts must persist an exact time")
	}
	_, err = pool.Exec(ctx, "UPDATE message_jobs SET lease_expires_at=clock_timestamp() WHERE id=$1", job.ID)
	must(err)
	must(repo.RecoverStaleJobs(ctx))
	var status, code string
	must(pool.QueryRow(ctx, "SELECT status,last_error_code FROM message_jobs WHERE id=$1", job.ID).Scan(&status, &code))
	if status != "failed" || code != "partial" {
		t.Fatalf("expired claim with receipts must not requeue: %s/%s", status, code)
	}

}
