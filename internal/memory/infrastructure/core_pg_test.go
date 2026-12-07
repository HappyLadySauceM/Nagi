//go:build integration

package infrastructure

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
)

func TestCoreSnapshotValidatesSpeakerAndInvalidatesWarmReads(t *testing.T) {
	f := newMaintenanceFixture(t, time.Now().UnixNano())
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	policies, err := scopeapp.NewService(f.scopeRepo)
	if err != nil {
		t.Fatal(err)
	}
	newService := func() *memoryapp.Service {
		t.Helper()
		service, err := memoryapp.NewService(repo)
		if err != nil {
			t.Fatal(err)
		}
		service.SetReadPolicies(policies)
		return service
	}
	service := newService()
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	personal := f.message(t, "希望被叫小海")
	f.profile(t, personal, "address", "小海", domain.StatusActive)
	record := func(subject domain.SubjectType, subjectID, text string, kind domain.EvidenceKind) int64 {
		t.Helper()
		source := f.message(t, text)
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if err := LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
			t.Fatal(err)
		}
		proposal := &domain.LearningProposal{Action: "remember", Category: "共同经历", Evidence: text, Kind: kind, Verified: true, Explicit: true}
		item := domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10), Origin: domain.OriginExtraction,
			SourceMessageID: source, SourceSenderID: f.user, SubjectType: subject, SubjectID: subjectID, Content: text, Confidence: 0.95, Learning: proposal}
		created, _, _, err := repo.storeLearnedMemory(f.ctx, tx, scope, domain.ExtractionSourceMessage{ID: source, SenderID: f.user, ProfileLearning: true}, item)
		if err != nil || !created {
			t.Fatalf("record created=%v: %v", created, err)
		}
		if err := tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return source
	}
	relationshipSource := record(domain.SubjectRelationship, strconv.FormatInt(f.bot, 10)+":"+strconv.FormatInt(f.user, 10), "我和助手一起整理了图书清单", domain.EvidenceSelfReport)
	record(domain.SubjectGroup, strconv.FormatInt(f.group, 10), "本群每周五交换书单", domain.EvidenceFact)
	rq := contracts.ProfileRequest{BotID: f.bot, TargetID: f.group, UserID: f.user, Kind: "group", ConversationID: f.conversation.String()}
	job := seedPersonalRecallJob(t, f.pool, rq.ConversationID, f.bot, f.user)
	ctx := contracts.WithReplyJob(f.ctx, job.ID, job.Claim)
	core, err := service.CoreSnapshot(ctx, rq)
	if err != nil || core.Version == "" || len(core.Personal) != 1 || len(core.Memories) != 2 {
		t.Fatalf("snapshot personal=%d memories=%d version=%t err=%v", len(core.Personal), len(core.Memories), core.Version != "", err)
	}
	var relationship, group contracts.RecallItem
	for _, item := range core.Memories {
		switch item.SubjectType {
		case string(domain.SubjectRelationship):
			relationship = item
		case string(domain.SubjectGroup):
			group = item
		}
	}
	if relationship.MemoryID == "" || relationship.SourceMessageID != relationshipSource || group.MemoryID == "" {
		t.Fatal("expected a sourced relationship and group fact")
	}
	if _, found, err := service.RecallDetail(ctx, contracts.DetailRequest{BotID: f.bot, TargetID: f.group, Kind: "group", ConversationID: rq.ConversationID, MemoryID: relationship.MemoryID}); err != nil || !found {
		t.Fatalf("relationship detail must be visible to its own actor, found=%v err=%v", found, err)
	}
	findRelationship := func(c context.Context) (int, error) {
		result, err := service.Recall(c, contracts.RecallRequest{BotID: f.bot, Kind: "group", TargetID: f.group, ConversationID: rq.ConversationID,
			Query: "整理", SubjectType: "relationship", SubjectID: relationship.SubjectID, SubjectSource: "self"})
		return len(result.Items), err
	}
	if found, err := findRelationship(ctx); err != nil || found != 1 {
		t.Fatalf("current person's relationship recall: found=%d err=%v", found, err)
	}
	var cold, warm []time.Duration
	for range 20 {
		start := time.Now()
		result, err := newService().CoreSnapshot(ctx, rq)
		cold = append(cold, time.Since(start))
		if err != nil || result.Version != core.Version {
			t.Fatalf("cold cache returned inconsistent evidence: %v", err)
		}
		start = time.Now()
		result, err = service.CoreSnapshot(ctx, rq)
		warm = append(warm, time.Since(start))
		if err != nil || result.Version != core.Version {
			t.Fatalf("warm cache returned inconsistent evidence: %v", err)
		}
	}
	slices.Sort(cold)
	slices.Sort(warm)
	t.Logf("20 authorized PostgreSQL samples; cold p50=%s p95=%s, warm p50=%s p95=%s", cold[9], cold[18], warm[9], warm[18])
	var recallTimes []time.Duration
	for range 20 {
		start := time.Now()
		result, err := service.Recall(ctx, contracts.RecallRequest{
			BotID: f.bot, Kind: "group", TargetID: f.group, ConversationID: rq.ConversationID,
			Query: "书单", SubjectType: "group", SubjectID: strconv.FormatInt(f.group, 10), SubjectSource: "explicit_group",
		})
		recallTimes = append(recallTimes, time.Since(start))
		if err != nil || len(result.Items) != 1 || result.Items[0].MemoryID != group.MemoryID {
			t.Fatalf("group literal recall did not return the expected fact: %v", err)
		}
	}
	slices.Sort(recallTimes)
	t.Logf("20 authorized literal recalls; p50=%s p95=%s", recallTimes[9], recallTimes[18])
	other := rq
	other.UserID++
	if snapshot, err := service.CoreSnapshot(ctx, other); err != nil || snapshot.Version != "" {
		t.Fatalf("claim for other speaker yielded a snapshot: %v", err)
	}
	otherJob := seedPersonalRecallJob(t, f.pool, rq.ConversationID, f.bot, other.UserID)
	otherCtx := contracts.WithReplyJob(f.ctx, otherJob.ID, otherJob.Claim)
	snapshot, err := service.CoreSnapshot(otherCtx, other)
	if err != nil || len(snapshot.Personal) != 0 || len(snapshot.Memories) != 1 || snapshot.Memories[0].MemoryID != group.MemoryID {
		t.Fatalf("another speaker can only see this group's common context: %+v %v", snapshot, err)
	}
	if found, err := findRelationship(otherCtx); err != nil || found != 0 {
		t.Fatalf("other person's relationship recall: found=%d err=%v", found, err)
	}
	if _, found, err := service.RecallDetail(otherCtx, contracts.DetailRequest{BotID: f.bot, TargetID: f.group, Kind: "group", ConversationID: rq.ConversationID, MemoryID: relationship.MemoryID}); err != nil || found {
		t.Fatalf("another speaker saw the relationship detail: found=%v err=%v", found, err)
	}
	run := contracts.WithRunReads(ctx)
	contracts.TrackVersionedRead(run, service, contracts.DetailRequest{BotID: f.bot, TargetID: f.group, Kind: "group", ConversationID: rq.ConversationID, MemoryID: relationship.MemoryID},
		contracts.Memory{ID: relationship.MemoryID, UpdatedAt: relationship.UpdatedAt, AuthorizationVersion: relationship.AuthorizationVersion}, nil)
	if err := contracts.ValidateRunReads(run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1`, relationshipSource, f.group); err != nil {
		t.Fatal(err)
	}
	if err := contracts.ValidateRunReads(run); err != contracts.ErrReadChanged {
		t.Fatalf("source recall must invalidate before model dispatch: %v", err)
	}
	snapshot, err = service.CoreSnapshot(ctx, rq)
	if err != nil || snapshot.Version == core.Version || len(snapshot.Memories) != 1 || snapshot.Memories[0].MemoryID != group.MemoryID {
		t.Fatalf("source recall must invalidate a warm snapshot: %+v %v", snapshot, err)
	}
	if deleted, err := repo.DeleteMemory(f.ctx, group.MemoryID); err != nil || !deleted {
		t.Fatalf("delete group fact: deleted=%v err=%v", deleted, err)
	}
	after, err := service.CoreSnapshot(ctx, rq)
	if err != nil || after.Version == snapshot.Version || len(after.Memories) != 0 {
		t.Fatalf("deletion must invalidate a warm snapshot: %+v %v", after, err)
	}
	f.policy.AllowMemoryRead = false
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	after, err = service.CoreSnapshot(ctx, rq)
	if err != nil || after.Version != "" || len(after.Personal) != 0 {
		t.Fatalf("scope revocation must prevent cached profile reads: %+v %v", after, err)
	}
}

func TestQueueCurrentLearningUsesTheLiveAuthorizedMessage(t *testing.T) {
	f := newMaintenanceFixture(t, 998827)
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	job := seedPersonalRecallJob(t, f.pool, f.conversation.String(), f.bot, f.user)
	var source int64
	if err := f.pool.QueryRow(f.ctx, `UPDATE messages SET memory_authorization_event_id=$2
 WHERE id=(SELECT incoming_message_id FROM message_jobs WHERE id=$1) RETURNING id`, job.ID, f.event).Scan(&source); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DELETE FROM memory_extraction_jobs WHERE message_id=$1`, source); err != nil {
			t.Error(err)
		}
	})
	input := contracts.LearningRequest{BotID: f.bot, TargetID: f.group, UserID: f.user, JobID: job.ID,
		Kind: "group", ConversationID: f.conversation.String(), ClaimToken: job.Claim}
	wrong := input
	wrong.UserID++
	if queued, err := repo.QueueCurrentLearning(f.ctx, wrong); err != nil || queued {
		t.Fatalf("session did not prove the requested sender: queued=%v err=%v", queued, err)
	}
	for range 2 {
		if queued, err := repo.QueueCurrentLearning(f.ctx, input); err != nil || !queued {
			t.Fatalf("live authorized message must be scheduled idempotently: queued=%v err=%v", queued, err)
		}
	}
	var jobs int
	var backoff time.Time
	if err := f.pool.QueryRow(f.ctx, `UPDATE memory_extraction_jobs SET attempts=1,next_run_at=now()+interval '1 minute'
 WHERE message_id=$1 RETURNING next_run_at`, source).Scan(&backoff); err != nil {
		t.Fatal(err)
	}
	if queued, err := repo.QueueCurrentLearning(f.ctx, input); err != nil || !queued {
		t.Fatalf("existing scheduled retry must remain acknowledged: queued=%v err=%v", queued, err)
	}
	var next time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*),min(next_run_at) FROM memory_extraction_jobs WHERE message_id=$1`, source).Scan(&jobs, &next); err != nil || jobs != 1 || !next.Equal(backoff) {
		t.Fatalf("invocation duplicated a job or bypassed backoff: count=%d err=%v", jobs, err)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE message_jobs SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if queued, err := repo.QueueCurrentLearning(f.ctx, input); err != nil || queued {
		t.Fatalf("an expired lease must be rejected: queued=%v err=%v", queued, err)
	}
}
