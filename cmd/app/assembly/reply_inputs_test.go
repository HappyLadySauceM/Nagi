//go:build integration

package assembly

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

type replyInputExecutor func(context.Context, intent.Task, []intent.Message) error

func (e replyInputExecutor) ExecuteReply(ctx context.Context, task intent.Task, history []intent.Message) error {
	return e(ctx, task, history)
}

type replyInputRaceLedger struct {
	*outboundapp.Coordinator
	arrive func()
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
	for _, mode := range []string{"all before", "third after", "generation fails", "unknown receipt", "cross-target receipt", "tool write", "revoked", "recovery releases", "existing plan"} {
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
	other := ingest(owner+1, "我的屏幕刚才黑了")
	var first, second, later conversation.IngestResult
	race := &replyInputRaceLedger{Coordinator: ledger, arrive: func() {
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
	if mode == "recovery releases" {
		enabled, err := store.StartReplyInputCheck(ctx, task)
		must(err)
		if !enabled {
			t.Fatal("input review was not created")
		}
		race.arrive()
		candidate, err := store.NextReplyInput(ctx, task)
		must(err)
		attached, err := store.CommitReplyInput(ctx, task, candidate, true, intent.ReplyPathToolMedia)
		must(err)
		if !attached {
			t.Fatal("candidate was not attached")
		}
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
		Store: store,
		Classify: func(_ context.Context, head intent.Task, accepted []intent.Message, update intent.Message) (bool, intent.ReplyPath, error) {
			reviews++
			if head.JobID != root.JobID || update.SenderID != owner || len(accepted) != reviews-1 {
				t.Fatal("incorrectly scoped review")
			}
			return true, intent.ReplyPathToolMedia, nil
		},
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
	if len(members) != wantMembers || route != intent.ReplyPathToolMedia {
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
