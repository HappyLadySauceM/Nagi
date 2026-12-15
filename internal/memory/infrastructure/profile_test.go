//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	plugins "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestPersonalProfileAdmissionAndIsolation(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	bot := time.Now().UnixNano()
	otherBot := bot + 1
	const speaker, otherSpeaker int64 = 997823, 997824
	for _, id := range []int64{bot, otherBot} {
		if _, err := pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES($1)", id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE FROM memories WHERE bot_id IN ($1,$2)",
			"DELETE FROM memory_extraction_jobs WHERE bot_id IN ($1,$2)",
			"DELETE FROM memory_extraction_cursors WHERE bot_id IN ($1,$2)",
			"DELETE FROM agent_outbound_messages WHERE bot_id IN ($1,$2)",
			"DELETE FROM message_jobs j USING messages m WHERE j.incoming_message_id=m.id AND m.bot_id IN ($1,$2)",
			"DELETE FROM group_source_recalls WHERE bot_id IN ($1,$2)",
			"DELETE FROM messages WHERE bot_id IN ($1,$2)",
			"DELETE FROM conversations WHERE bot_id IN ($1,$2)",
			"DELETE FROM scope_policies WHERE bot_id IN ($1,$2)",
			"DELETE FROM scope_memory_authorization_events WHERE bot_id IN ($1,$2)",
			"DELETE FROM bot_accounts WHERE bot_id IN ($1,$2)",
		} {
			if _, err := pool.Exec(ctx, query, bot, otherBot); err != nil {
				t.Error(err)
			}
		}
	})
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	policies, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(botID int64, kind scopedomain.ScopeType, id int64, read bool) domain.ExtractionScope {
		conversation := uuid.NewString()
		if _, err := pool.Exec(ctx, "INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at) VALUES($1,$2,$3,$4,now())", conversation, botID, kind, id); err != nil {
			t.Fatal(err)
		}
		policy := scopedomain.Default(kind, id)
		policy.AllowHistoryRead = false
		policy.Enabled, policy.AllowMemoryRead, policy.AllowMemoryWrite = true, read, true
		policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
		if err := policies.Upsert(ctx, botID, policy); err != nil {
			t.Fatal(err)
		}
		event, authorized, err := policies.ResolveMemoryAuthorization(ctx, botID, kind, id)
		if err != nil || !authorized || event <= 0 {
			t.Fatalf("fixture scope authorization %v/%v/%v", event, authorized, err)
		}
		return domain.ExtractionScope{BotID: botID, ScopeType: string(kind), ScopeID: id, ConversationID: conversation, AuthorizationEventID: event}
	}
	a := fixture(bot, scopedomain.ScopeGroup, 997825, true)
	b := fixture(bot, scopedomain.ScopeGroup, 997826, true)
	disabled := fixture(bot, scopedomain.ScopeGroup, 997827, false)
	private := fixture(bot, scopedomain.ScopePrivate, speaker, true)
	anotherBot := fixture(otherBot, scopedomain.ScopeGroup, b.ScopeID, true)

	now := time.Now().UTC()
	seed := func(scope domain.ExtractionScope, sender int64, text string, when time.Time, delivered bool) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id,created_at)
 VALUES($1,$2,'incoming',$3,$4,$5,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$5::text))),$6,$7) RETURNING id`,
			scope.ConversationID, scope.BotID, time.Now().UnixNano(), sender, text, scope.AuthorizationEventID, when).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if delivered {
			if _, err := pool.Exec(ctx, `WITH turn AS (
 INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'done') RETURNING id
 ) INSERT INTO agent_outbound_messages(id,job_id,conversation_id,bot_id,sequence,text_content,status,target_kind,target_id)
 SELECT gen_random_uuid(),id,$2,$3,1,'fixture','sent',$4,$5 FROM turn`, id, scope.ConversationID, scope.BotID, scope.ScopeType, scope.ScopeID); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	candidate := func(scope domain.ExtractionScope, id int64, text, category, value, evidence, action string, explicit bool) domain.Memory {
		visibility := domain.VisibilityGroup
		if scope.ScopeType == "private" {
			visibility = domain.VisibilityPrivateUser
		}
		return domain.Memory{
			BotID: scope.BotID, Visibility: visibility, OwnerKey: strconv.FormatInt(scope.ScopeID, 10),
			Content: text, SourceMessageID: id, SourceSenderID: speaker, SubjectType: domain.SubjectUser,
			SubjectID: strconv.FormatInt(speaker, 10), Origin: domain.OriginExtraction, Status: domain.StatusCandidate, Confidence: .95,
			Learning: &domain.LearningProposal{Category: category, Value: value, Evidence: evidence,
				Kind: domain.EvidenceSelfReport, Action: action, Explicit: explicit, Verified: true},
		}
	}
	learn := func(scope domain.ExtractionScope, memory domain.Memory) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := LockMemoryMutation(ctx, tx, scope.BotID); err != nil {
			return err
		}
		source := domain.ExtractionSourceMessage{ID: memory.SourceMessageID, SenderID: speaker, ProfileLearning: true}
		if _, _, _, err := repo.storeLearnedMemory(ctx, tx, scope, source, memory); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	check := func(scope domain.ExtractionScope, user int64, want ...string) []contracts.ProfileItem {
		t.Helper()
		items, err := repo.PersonalProfile(ctx, contracts.ProfileRequest{BotID: scope.BotID, UserID: user, Kind: scope.ScopeType, TargetID: scope.ScopeID, ConversationID: scope.ConversationID})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, item := range items {
			got = append(got, item.Value)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s profile values = %v, want %v", scope.ScopeType, got, want)
		}
		return items
	}

	learnIncoming := func(scope domain.ExtractionScope, sender int64, body, category, value, evidence, action, previous string) int64 {
		t.Helper()
		id := seed(scope, sender, body, time.Now().UTC(), false)
		memory := candidate(scope, id, body, category, value, evidence, action, true)
		memory.Learning.Previous = previous
		memory.Learning.PreviousQuoted = previous != ""
		if err := learn(scope, memory); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const stableFact = "我喜欢收藏地图"
	stableSource := seed(a, speaker, stableFact, time.Now().UTC(), false)
	unregistered, err := repo.ListUnregisteredMessages(ctx, bot, a.ConversationID, a.AuthorizationEventID, 10)
	if err != nil || len(unregistered) != 1 || unregistered[0].ID != stableSource {
		t.Fatalf("scan profile source: %v, %v", unregistered, err)
	}
	if created, err := repo.CreateExtractionJobs(ctx, a, unregistered, 0); err != nil || created != 1 {
		t.Fatalf("queue profile source: %d, %v", created, err)
	}
	batch, claimed, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxAttempts: 1, MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute})
	if err != nil || !claimed || len(batch.Messages) != 1 || !batch.Messages[0].ProfileLearning {
		t.Fatalf("claim profile source: %v, %v, %v", batch, claimed, err)
	}
	if _, err := repo.FinalizeExtractionBatch(ctx, batch, []domain.Memory{candidate(a, stableSource, stableFact, "interest", "收藏地图", stableFact, "remember", false)}); err != nil {
		t.Fatal(err)
	}
	check(a, speaker, "收藏地图")
	check(a, otherSpeaker)
	seed(a, speaker, "早上好", now.Add(-48*time.Hour), true)
	seed(a, speaker, "可以解释吗", now, true)
	seed(a, speaker, "普通群消息", now, false)
	check(b, speaker)
	seed(a, speaker, "再举个例子", now, true)
	check(a, speaker, "收藏地图")
	check(b, speaker)
	check(b, otherSpeaker)
	check(anotherBot, speaker)
	check(disabled, speaker)
	check(private, speaker)
	privateSource := learnIncoming(private, speaker, "请记住我叫私聊名", "address", "私聊名", "我叫私聊名", "remember", "")
	check(private, speaker, "私聊名")
	check(b, speaker)
	learnIncoming(a, otherSpeaker, "请记住我叫别人的名字", "address", "别人的名字", "我叫别人的名字", "remember", "")
	learnIncoming(a, speaker, "请忘掉我喜欢收藏地图", "interest", "收藏地图", "我喜欢收藏地图", "forget", "")
	itemToForget := check(a, speaker, "收藏地图")[0]
	if err := repo.ProfileLifecycle(ctx, bot, speaker, "group", a.ScopeID, itemToForget.ID, itemToForget.UpdatedAt, domain.MemoryForget); err != nil {
		t.Fatal(err)
	}
	check(a, speaker)
	learnIncoming(a, speaker, "请记住我叫海棠", "address", "海棠", "我叫海棠", "remember", "")
	seed(b, speaker, "之前问的问题", now.Add(-48*time.Hour), true)
	seed(b, speaker, "这次详细点", now, true)
	seed(b, speaker, "再举个例子", now, true)
	learnIncoming(b, speaker, "只在本群请叫我小桥", "address", "小桥", "只在本群请叫我小桥", "remember", "")
	check(a, speaker, "海棠")
	check(b, speaker, "小桥")
	correctionText := "以后不要叫我海棠，请改叫松柏"
	source := learnIncoming(a, speaker, correctionText, "address", "松柏", correctionText, "correct", "海棠")
	check(a, speaker, "松柏")
	check(b, speaker, "小桥")
	check(private, speaker, "私聊名")

	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range cap(results) {
		wg.Go(func() {
			results <- learn(a, candidate(a, source, correctionText, "address", "松柏", correctionText, "remember", false))
		})
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	var evidence int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+profileRows+" p WHERE source_message_id=$1", source).Scan(&evidence); err != nil || evidence != 1 {
		t.Fatalf("duplicate evidence count %d, error %v", evidence, err)
	}

	item := check(a, speaker, "松柏")[0]
	dep := []contracts.ReadDependency{{ID: item.ID, UpdatedAt: item.UpdatedAt, ProfileUserID: speaker}}
	delivery := contracts.DeliveryScope{BotID: bot, Kind: "group", TargetID: a.ScopeID, ConversationID: a.ConversationID, InboundMessageID: source}
	validate := func(want bool) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		valid, err := repo.ValidateDeliveryReads(ctx, tx, delivery, dep)
		if err != nil || valid != want {
			t.Fatal(fmt.Errorf("delivery valid=%v, want %v: %w", valid, want, err))
		}
	}
	validate(true)
	delivery.InboundMessageID = privateSource
	validate(false)
	delivery.InboundMessageID = source

	ledger, err := outboundinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ledger.SetGatePermissions(func() []plugins.RegisteredTool {
		return []plugins.RegisteredTool{{Descriptor: plugins.ToolDescriptor{Permission: "qq.reply.current"}}}
	})
	ledger.SetDeliveryReadValidator(repo)
	settings, err := settingsinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Insert(ctx, settingsdomain.Settings{}, "profile-integration"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM system_settings WHERE updated_by='profile-integration'`); err != nil {
			t.Error(err)
		}
	})
	var jobID int64
	claim := uuid.NewString()
	inbound := seed(a, speaker, "麻烦回答这里的问题", time.Now().UTC(), false)
	if err := pool.QueryRow(ctx, `INSERT INTO message_jobs(incoming_message_id,status,claim_token,lease_expires_at)
 VALUES($1,'processing',$2,now()+interval '1 minute') RETURNING id`, inbound, claim).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	localID, err := repo.Insert(ctx, domain.Memory{
		BotID: bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(a.ScopeID, 10),
		Content: "当前发言人的专属记忆", SubjectType: domain.SubjectUser, SubjectID: strconv.FormatInt(speaker, 10),
		Status: domain.StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	localRequest := domain.SearchRequest{BotID: bot, Kind: "group", TargetID: a.ScopeID, ConversationID: a.ConversationID}
	if _, found, err := repo.ReadVisible(ctx, localRequest, localID); err != nil || found {
		t.Fatalf("personal recall without a live job: found=%v err=%v", found, err)
	}
	localRequest.ReplyJob = domain.ReplyJob{ID: jobID, Claim: claim}
	if _, found, err := repo.ReadVisible(ctx, localRequest, localID); err != nil || !found {
		t.Fatalf("personal recall for its subject: found=%v err=%v", found, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE messages SET sender_id=$2 WHERE id=$1`, inbound, otherSpeaker); err != nil {
		t.Fatal(err)
	}
	if _, found, err := repo.ReadVisible(ctx, localRequest, localID); err != nil || found {
		t.Fatalf("personal recall by another group member: found=%v err=%v", found, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE messages SET sender_id=$2 WHERE id=$1`, inbound, speaker); err != nil {
		t.Fatal(err)
	}
	runCtx := contracts.WithRunReads(ctx)
	profile := contracts.ProfileRequest{BotID: bot, UserID: speaker, Kind: "group", TargetID: a.ScopeID, ConversationID: a.ConversationID}
	contracts.TrackProfile(runCtx, repo, profile, []contracts.ProfileItem{item})
	reserve := outbounddomain.ReserveInput{BotID: bot, JobID: jobID, ClaimToken: claim, ConversationID: a.ConversationID, Text: "松柏，我来解释", ToolCallID: "final"}
	reserved, err := ledger.Reserve(runCtx, reserve)
	if err != nil {
		t.Fatalf("ordinary profile reply reservation: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1`, source, a.ScopeID); err != nil {
		t.Fatal(err)
	}
	validate(false)
	if err := contracts.ValidateRunReads(runCtx); !errors.Is(err, contracts.ErrReadChanged) {
		t.Fatalf("generation should reject recalled profile: %v", err)
	}
	var denied *outbounddomain.GateError
	if err := ledger.MarkSending(runCtx, reserved.ID, claim); !errors.As(err, &denied) || denied.Reason != outbounddomain.GateRevoked {
		t.Fatalf("delivery should reject recalled profile: %v", err)
	}
	check(a, speaker)
	check(b, speaker, "小桥")
	policy := scopedomain.Default(scopedomain.ScopeGroup, b.ScopeID)
	policy.AllowMemoryRead = false
	policy.Enabled, policy.AllowMemoryWrite = true, true
	if err := policies.Upsert(ctx, bot, policy); err != nil {
		t.Fatal(err)
	}
	check(b, speaker)
}

func seedPersonalRecallJob(t *testing.T, pool *db.Pool, conversationID string, botID, senderID int64) domain.ReplyJob {
	t.Helper()
	ctx := context.Background()
	var job domain.ReplyJob
	var inbound int64
	const insert = `WITH input AS (
 INSERT INTO messages(conversation_id,bot_id,direction,sender_id,text_content)
 VALUES($1,$2,'incoming',$3,'fixture request') RETURNING id
 )
 INSERT INTO message_jobs(incoming_message_id,status,claim_token,lease_expires_at)
 SELECT id,'processing',gen_random_uuid(),now()+interval '1 minute' FROM input
 RETURNING id,claim_token::text,incoming_message_id`
	if err := pool.QueryRow(ctx, insert, conversationID, botID, senderID).Scan(&job.ID, &job.Claim, &inbound); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM message_jobs WHERE id=$1`, job.ID); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM messages WHERE id=$1`, inbound); err != nil {
			t.Error(err)
		}
	})
	return job
}

func TestSemanticMemoryLearningUsesEvidenceAndAdmission(t *testing.T) {
	f := newMaintenanceFixture(t, 998790)
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(),
		ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	var lastSource, replaySource int64
	learn := func(text, content string, subject domain.SubjectType, proposal domain.LearningProposal) (bool, bool) {
		t.Helper()
		message := replaySource
		if message == 0 {
			message = f.message(t, text)
		}
		lastSource = message
		source := domain.ExtractionSourceMessage{ID: message, SenderID: f.user, ProfileLearning: true}
		item := domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10),
			Content: content, SourceMessageID: message, SourceSenderID: f.user, SubjectType: subject,
			SubjectID: strconv.FormatInt(f.user, 10), Confidence: 0.95, Learning: &proposal}
		if subject == domain.SubjectGroup {
			item.SubjectID = strconv.FormatInt(f.group, 10)
		}
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if err := LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
			t.Fatal(err)
		}
		created, duplicate, _, err := repo.storeLearnedMemory(f.ctx, tx, scope, source, item)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return created, duplicate
	}
	status := func(content string, want domain.Status) {
		t.Helper()
		var got domain.Status
		var evidence int
		err := f.pool.QueryRow(f.ctx, `SELECT m.status,(SELECT count(*) FROM memory_fact_sources f WHERE f.memory_id=m.memory_id)
  FROM memories m WHERE m.bot_id=$1 AND m.source_conversation_id=$2 AND m.content=$3`,
			f.bot, f.conversation, content).Scan(&got, &evidence)
		if err != nil || got != want || evidence != 1 {
			t.Fatalf("status=%s, evidence=%d, want %s with evidence: %v", got, evidence, want, err)
		}
	}
	remember := domain.LearningProposal{Category: "对话舒适度", Kind: domain.EvidenceSelfReport, Action: "remember", Verified: true,
		Evidence: "讨论书时别插话，我一直希望保留一点思考空档", Protected: true}
	if created, _ := learn(remember.Evidence, "留出思考空档", domain.SubjectUser, remember); !created {
		t.Fatal("a verified self-report should be learned on the first message")
	}
	status("留出思考空档", domain.StatusActive)
	read := func(want ...string) {
		t.Helper()
		items, err := repo.PersonalProfile(f.ctx, contracts.ProfileRequest{BotID: f.bot, UserID: f.user, TargetID: f.group,
			Kind: "group", ConversationID: f.conversation.String()})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, item := range items {
			got = append(got, item.Value)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("visible profile=%v want=%v", got, want)
		}
	}
	read("留出思考空档")

	explicit := remember
	explicit.Evidence = "麻烦你也把讨论书留有问答时间记在心上"
	explicit.Explicit = true
	if created, _ := learn(explicit.Evidence, "留有问答时间", domain.SubjectUser, explicit); !created {
		t.Fatal("an explicit well-supported self-report should be learned")
	}
	status("留有问答时间", domain.StatusActive)
	firstPreferenceSource := lastSource
	read("留有问答时间", "留出思考空档")

	correction := explicit
	correction.Action, correction.Previous = "correct", "留有问答时间"
	correction.PreviousQuoted = true
	correction.Evidence = "讨论书不用留有问答时间了，讨论完先让我整理自己的想法"
	if created, _ := learn(correction.Evidence, "先整理自己的想法", domain.SubjectUser, correction); !created {
		t.Fatal("a correction supported by its own message should be learned")
	}
	status("留有问答时间", domain.StatusSuperseded)
	var correctionLinked bool
	err = f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM memory_replacements r
 JOIN memories old ON old.memory_id=r.old_memory_id JOIN memories new ON new.memory_id=r.new_memory_id
 WHERE r.bot_id=$1 AND r.reason='subject_correction' AND old.content=$2 AND new.content=$3)`,
		f.bot, "留有问答时间", "先整理自己的想法").Scan(&correctionLinked)
	if err != nil || !correctionLinked {
		t.Fatalf("correction did not preserve its evolution: %v", err)
	}
	read("先整理自己的想法", "留出思考空档")
	replaySource = firstPreferenceSource
	if created, duplicate := learn(explicit.Evidence, "留有问答时间", domain.SubjectUser, explicit); created || duplicate {
		t.Fatal("replayed evidence revived a corrected preference")
	}
	replaySource = 0
	if created, duplicate := learn("你知道什么时候讨论书吗", "虚构兴趣", domain.SubjectUser, explicit); created || duplicate {
		t.Fatal("unsupported evidence reached the memory store")
	}
	group := domain.LearningProposal{Category: "读书会流程", Kind: domain.EvidenceFact, Action: "remember",
		Evidence: "本群读书会每次先静读五分钟"}
	if created, _ := learn(group.Evidence, "读书会先静读五分钟", domain.SubjectGroup, group); !created {
		t.Fatal("a supported group fact should be learned without an approver")
	}
	status("读书会先静读五分钟", domain.StatusActive)
	groupProfile, err := repo.ProfileDetail(f.ctx, domain.ProfileConsoleQuery{Kind: "group", BotID: f.bot, ID: f.group, Page: 1, Limit: 20})
	if err != nil || len(groupProfile.Items) != 1 || groupProfile.Items[0].Category != group.Category {
		t.Fatalf("learned group fact is missing from the console: %v", err)
	}
	term := domain.LearningProposal{Category: "群内词义/司凤", Kind: domain.EvidenceFact, Action: "remember", Evidence: "本群司凤指一种玩法", Value: "一种玩法"}
	learn(term.Evidence, "词义", domain.SubjectGroup, term)
	status("司凤 指 一种玩法", domain.StatusCandidate)
	facts, err := repo.PortraitFacts(f.ctx, domain.ProfileConsoleQuery{Kind: "group", BotID: f.bot, ID: f.group})
	if err != nil || len(facts) != 1 || facts[0].Category != group.Category {
		t.Fatalf("portrait facts: %+v %v", facts, err)
	}
	q := domain.ProfileConsoleQuery{Kind: "group", BotID: f.bot, ID: f.group, Page: 1, Limit: 20}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM memory_portraits WHERE bot_id=$1", f.bot)
	})
	if err := repo.SavePortrait(f.ctx, q, facts, domain.Portrait{Summary: "群内先静读。", Count: 1}); err != nil {
		t.Fatal(err)
	}
	assertPortrait := func(want string) {
		t.Helper()
		detail, err := repo.ProfileDetail(f.ctx, q)
		if err != nil || detail.Portrait.Summary != want {
			t.Fatalf("portrait=%q err=%v", detail.Portrait.Summary, err)
		}
	}
	assertPortrait("群内先静读。")
	check := func(want int) {
		var n int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM memories WHERE bot_id=$1 AND category=$2 AND status='active'`, f.bot, term.Category).Scan(&n); err != nil || n != want {
			t.Fatalf("active terms %d want %d: %v", n, want, err)
		}
	}
	learn(term.Evidence, "词义", domain.SubjectGroup, term)
	check(0)
	f.user++
	learn(term.Evidence, "词义", domain.SubjectGroup, term)
	check(1)
	assertPortrait("")
	second := lastSource
	term.Evidence, term.Value = "本群司凤指另一玩法", "另一玩法"
	learn(term.Evidence, "词义", domain.SubjectGroup, term)
	check(0)
	revoke := func(id int64) {
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if _, err = tx.Exec(f.ctx, `UPDATE messages SET control_kind='memory_consent_command' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		if err = repo.AfterSourceRecall(f.ctx, tx, f.bot, id); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	revoke(lastSource)
	check(1)
	revoke(second)
	check(0)
}

func TestLearningConsolidatesSourcesWithinAnAuthorization(t *testing.T) {
	f := newMaintenanceFixture(t, 998791)
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(),
		ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	item := func(category, value, content, evidence string) domain.Memory {
		return domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10),
			Content: content, SourceMessageID: f.message(t, evidence), SourceSenderID: f.user, SubjectType: domain.SubjectUser,
			SubjectID: strconv.FormatInt(f.user, 10), Confidence: 0.95,
			Learning: &domain.LearningProposal{Action: "remember", Category: category, Value: value, Evidence: evidence,
				Kind: domain.EvidenceSelfReport, Verified: true, Explicit: true}}
	}
	store := func(candidate domain.Memory) (bool, bool, error) {
		t.Helper()
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if err := LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
			t.Fatal(err)
		}
		if err := verifyLearningReviews(f.ctx, tx, scope, []domain.Memory{candidate}); err != nil {
			return false, false, err
		}
		created, repeated, _, err := repo.storeLearnedMemory(f.ctx, tx, scope,
			domain.ExtractionSourceMessage{ID: candidate.SourceMessageID, SenderID: f.user, ProfileLearning: true}, candidate)
		if err != nil {
			return false, false, err
		}
		return created, repeated, tx.Commit(f.ctx)
	}
	primary := item("饮食偏好", "芋头糕", "喜欢芋头糕", "请记下，我很喜欢吃芋头糕。")
	if created, _, err := store(primary); err != nil || !created {
		t.Fatalf("primary created=%v: %v", created, err)
	}
	duplicate := item("食物口味", "芋头糕", "爱吃芋头糕", "也记一下，芋头糕是我爱吃的点心。")
	review, err := repo.LearningComparisons(f.ctx, scope, duplicate)
	if err != nil || review == nil || review.Exact || len(review.Facts) != 1 {
		t.Fatalf("expected one in-scope semantic candidate: %+v %v", review, err)
	}
	if review.Facts[0].Evidence != "" || review.Facts[0].Content == "" {
		t.Fatal("fact comparison must not disclose historical message text without permission")
	}
	target := review.Facts[0].ID
	review.Match = &domain.LearningMatch{Relation: domain.LearningSame, Fact: review.Facts[0]}
	duplicate.LearningReview = review
	if _, err := f.pool.Exec(f.ctx, "UPDATE memories SET updated_at=clock_timestamp() WHERE memory_id=$1", target); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store(duplicate); !errors.Is(err, errLearningComparisonChanged) {
		t.Fatalf("expected stale review rejection: %v", err)
	}
	review, err = repo.LearningComparisons(f.ctx, scope, duplicate)
	if err != nil || review == nil || len(review.Facts) != 1 {
		t.Fatalf("expected fresh semantic candidate: %+v %v", review, err)
	}
	review.Match = &domain.LearningMatch{Relation: domain.LearningSame, Fact: review.Facts[0]}
	duplicate.LearningReview = review
	if created, repeated, err := store(duplicate); err != nil || created || !repeated {
		t.Fatalf("paraphrase created=%v repeated=%v: %v", created, repeated, err)
	}
	exact := duplicate
	exact.LearningReview = nil
	exact.Content = primary.Content
	exact.Learning.Category = "其他开放分类"
	if created, repeated, err := store(exact); err != nil || created || !repeated {
		t.Fatalf("exact replay created=%v repeated=%v: %v", created, repeated, err)
	}
	finer := item("食物口味", "芋头糕", "只喜欢蒸的芋头糕", "请记下，我只喜欢蒸的芋头糕。")
	if created, repeated, err := store(finer); err != nil || !created || repeated {
		t.Fatalf("refinement created=%v repeated=%v: %v", created, repeated, err)
	}
	var evidence int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM memory_fact_sources WHERE memory_id=$1", target).Scan(&evidence); err != nil || evidence != 2 {
		t.Fatalf("independent sources=%d: %v", evidence, err)
	}
	recall := func(id int64) {
		t.Helper()
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1`, id, f.group); err != nil {
			t.Fatal(err)
		}
	}
	recall(primary.SourceMessageID)
	recall(finer.SourceMessageID)
	items, err := repo.PersonalProfile(f.ctx, contracts.ProfileRequest{BotID: f.bot, UserID: f.user,
		Kind: "group", TargetID: f.group, ConversationID: f.conversation.String()})
	if err != nil || len(items) != 1 || items[0].ID != target || items[0].Predicate != "饮食偏好" {
		t.Fatalf("surviving independently supported profile=%+v: %v", items, err)
	}
	correction := item("新口味", "桂花糕", "现在喜欢桂花糕", "我不再喜欢吃芋头糕了，现在喜欢桂花糕，请记住。")
	correction.Learning.Action, correction.Learning.Previous = "correct", "芋头糕"
	correction.Learning.PreviousQuoted = true
	review, err = repo.LearningComparisons(f.ctx, scope, correction)
	if err != nil || review == nil || len(review.Facts) != 1 || review.Facts[0].ID != target {
		t.Fatalf("correction candidates=%+v: %v", review, err)
	}
	review.Match = &domain.LearningMatch{Relation: domain.LearningChange, Fact: review.Facts[0]}
	correction.LearningReview = review
	if created, _, err := store(correction); err != nil || !created {
		t.Fatalf("changed taste created=%v: %v", created, err)
	}
	previous, found, err := repo.Get(f.ctx, target)
	if err != nil || !found || previous.Status != domain.StatusSuperseded {
		t.Fatalf("old taste status=%v: %v", previous.Status, err)
	}

}
