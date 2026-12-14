//go:build integration

package assembly

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	conversationapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pluginc "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
)

type invalidatedSubjectLedger struct {
	*outboundapp.Coordinator
	beforeSending func() error
}

func (l *invalidatedSubjectLedger) MarkSending(ctx context.Context, id string, claim ...string) error {
	if call := l.beforeSending; call != nil {
		l.beforeSending = nil
		if err := call(); err != nil {
			return err
		}
	}
	return l.Coordinator.MarkSending(ctx, id, claim...)
}

func TestV41SubjectRevokedBetweenReservationAndDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, speaker, peer int64 = 501, 502, 503, 504
	const learned, revised = "纸桥竞速", "这位成员喜欢玩什么，我暂时不知道。"
	const question = "你知道这位群友喜欢玩什么吗？"
	_, err := pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	must(err)
	scopeRepo, err := scopeinfra.NewRepo(pool)
	must(err)
	configured := scopedomain.Default(scopedomain.ScopeGroup, group)
	configured.Enabled, configured.StoreMessages, configured.AllowMemoryRead, configured.AllowMemoryWrite = true, true, true, true
	configured.AllowHistoryRead = false
	configured.ReplyMode = scopedomain.ModeIntentBased
	must(scopeRepo.Upsert(ctx, bot, configured))
	authorization, _, err := scopeRepo.ResolveMemoryAuthorization(ctx, bot, scopedomain.ScopeGroup, group)
	must(err)
	scopes, err := scopeapp.NewService(scopeRepo)
	must(err)
	policy, err := scopes.Resolve(ctx, bot, scopedomain.ScopeGroup, group)
	must(err)
	_, err = pool.Exec(ctx, `INSERT INTO system_settings(id,payload,version,updated_by) VALUES(1,'{}',1,'subject_fixture') ON CONFLICT(id) DO NOTHING`)
	must(err)
	var conversationID string
	must(pool.QueryRow(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at)
 VALUES(gen_random_uuid(),$1,'group',$2,now()) RETURNING id`, bot, group).Scan(&conversationID))
	var factID string
	must(pool.QueryRow(ctx, `WITH source AS (
  INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id)
  VALUES($1,$2,'incoming',70001,$3,'我喜欢玩纸桥竞速。','[{"type":"text","data":{"text":"我喜欢玩纸桥竞速。"}}]',$4)
  RETURNING id,text_content
 ), fact AS (
  INSERT INTO memories(memory_id,bot_id,visibility,owner_key,source_message_id,source_conversation_id,source_sender_id,
   subject_type,subject_id,category,content,evidence_kind,structured_content,status,origin,authorization_version)
  SELECT gen_random_uuid(),$2,'conversation',$1::uuid::text,id,$1,$3,'user',$3::bigint::text,'game',text_content,
   'self_report','{"profile":true,"value":"纸桥竞速"}','active','extraction',1 FROM source
  RETURNING memory_id
 ), provenance AS (
  INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
  SELECT gen_random_uuid(),fact.memory_id,source.id,$4 FROM fact,source
 )
 INSERT INTO memory_shared_preferences(id,memory_id,fact_version,source_message_id,authorization_event_id,verification_version,category,value,source_digest)
 SELECT gen_random_uuid(),fact.memory_id,1,source.id,$4,1,'game',$5,encode(sha256(convert_to(source.text_content,'UTF8')),'hex') FROM fact,source
 RETURNING memory_id`, conversationID, bot, peer, authorization, learned).Scan(&factID))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	conversationRepo, err := conversationinfra.NewRepo(pool)
	must(err)
	conversation, err := conversationapp.NewService(conversationRepo, logger)
	must(err)
	ingress, err := conversationinfra.NewIngress(conversation, scopes, nil, logger)
	must(err)
	segments := []ob.Segment{ob.At(ob.UserID(bot)), ob.At(ob.UserID(peer)), ob.Text(question)}
	const triggerPlatform = 70002
	must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group),
		UserID: ob.UserID(speaker), MessageID: triggerPlatform, Sender: ob.Sender{ID: ob.UserID(speaker)}, Segments: segments}))
	route, err := conversationRepo.ClaimTopicRoute(ctx, time.Second)
	must(err)
	if route == nil {
		t.Fatal("missing ingress route")
	}
	_, err = conversationRepo.ResolveTopicRoute(ctx, *route, conversationdomain.TopicRouteResolution{
		Action: conversationdomain.TopicRouteUnavailable,
	})
	must(err)
	jobs, err := conversationRepo.ClaimReadyJobs(ctx, 1)
	must(err)
	if len(jobs) != 1 {
		t.Fatalf("missing live lease: %+v", jobs)
	}
	job := jobs[0]
	plan := &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationRequired, Addressee: "bot",
		ReplyStyle: intentdomain.ReplyStyleAnswerQuestion, SubjectResolution: intentdomain.SubjectResolved,
		InformationNeeds: []string{"personal_memory"}, PolicyVersion: policy.Version, TemplateVersion: policy.TemplateVersion,
		MemorySubjects: []intentdomain.MemorySubject{{UserID: peer, Alias: "member_1", Category: "game",
			EvidenceKind: intentdomain.SubjectMention, OriginalEvidenceKind: intentdomain.SubjectMention, Role: intentdomain.MentionReferent,
			EvidenceRowID: job.MessageID, EvidenceMessageID: triggerPlatform, EvidenceTriggerRowID: job.MessageID,
			EvidenceTriggerMessageID: triggerPlatform}},
	}
	task := intentdomain.Task{JobID: job.ID, ClaimToken: job.ClaimToken, ConversationID: job.ConversationID,
		BotID: bot, Kind: "group", TargetID: group, ReplyMode: policy.ReplyMode, ReplyPlan: plan, Segments: segments,
		Message: intentdomain.Message{RowID: job.MessageID, MessageID: triggerPlatform, SenderID: speaker, Text: question}}
	decisions, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	fence := func(call context.Context, write func() error) error {
		return decisions.WithReplyPlanDisclosure(call, task, write)
	}
	ctx = intentcontracts.WithReplyInputDisclosure(ctx, fence)
	ctx = intentcontracts.WithReplyPlanReview(ctx, func(call context.Context) error {
		return fence(call, func() error { return nil })
	})

	memoryRepo, err := memoryinfra.NewRepo(pool)
	must(err)
	decisions.SetReplyMemoryValidator(memoryRepo)
	mem, err := memoryapp.NewService(memoryRepo)
	must(err)
	mem.SetReadPolicies(scopes)
	outboundRepo, err := outboundinfra.NewRepo(pool)
	must(err)
	outboundRepo.SetDeliveryReadValidator(memoryRepo)
	outboundRepo.SetGatePermissions(func() []pluginc.RegisteredTool {
		return []pluginc.RegisteredTool{{Descriptor: pluginc.ToolDescriptor{
			ID: "qq.send_msg", Permission: "qq.reply.current", DefaultAllowed: new(true),
		}}}
	})
	coordinator, err := outboundapp.NewCoordinator(outboundRepo)
	must(err)
	ledger := &invalidatedSubjectLedger{Coordinator: coordinator, beforeSending: func() error {
		_, err := pool.Exec(ctx, "UPDATE memory_shared_preferences SET disabled=true WHERE memory_id=$1", factID)
		return err
	}}
	wire := &consentWire{}
	wire.client = obapp.NewClientService(wire, time.Second, logger)
	must(wire.client.BindIdentity(ob.BotID(bot)))
	accounts := svc.NewAccounts()
	must(accounts.Add(svc.NewAccountConnection("subject-fixture", bot, wire.client)))
	var prompts []string
	runtime := interactionFixtureRuntime(func(run context.Context, req agentcontracts.Request) (agentcontracts.Result, error) {
		prompts = append(prompts, req.Messages[0].Content)
		if strings.Contains(req.Messages[0].Content, learned) {
			dispatch := intentcontracts.ReplyInputDisclosure(run)
			must(dispatch(run, func() error {
				tx, err := pool.Begin(run)
				if err != nil {
					return err
				}
				defer tx.Rollback(run)
				var canMutate bool
				err = tx.QueryRow(run, "SELECT pg_try_advisory_xact_lock(hashtextextended('memory:mutate:'||$1::bigint::text,0))", bot).Scan(&canMutate)
				if canMutate {
					t.Error("another transaction can revoke sharing during the model write")
				}
				return err
			}))
			return agentcontracts.Result{Text: "这位成员喜欢玩" + learned + "。"}, nil
		}
		return agentcontracts.Result{Text: revised}, nil
	})
	replier, err := agentapp.NewReplier(agentapp.Options{Runtime: runtime, Scopes: scopes, Memory: mem, Senders: accounts,
		Recorder: conversation, Outbound: ledger, Logger: logger})
	must(err)
	must(replier.ExecuteReply(ctx, task, nil))
	if len(prompts) != 2 || !strings.Contains(prompts[0], learned) || strings.Contains(prompts[1], learned) ||
		len(wire.actions) != 1 || ob.PlainText(wire.actions[0].Params["message"].([]ob.Segment)) != revised {
		t.Fatalf("stale fact reached delivery: prompts=%v sends=%v", prompts, wire.actions)
	}
	var statuses string
	var reserved int
	must(pool.QueryRow(ctx, `SELECT string_agg(o.status::text,',' ORDER BY o.sequence),b.reserved_messages
 FROM agent_run_budgets b JOIN agent_outbound_messages o USING(job_id) WHERE b.job_id=$1 GROUP BY b.reserved_messages`, job.ID).Scan(&statuses, &reserved))
	if statuses != "cancelled,sent" || reserved != 1 {
		t.Fatalf("invalidated draft was not refunded: outbound=%v reserved=%d", statuses, reserved)
	}
}
