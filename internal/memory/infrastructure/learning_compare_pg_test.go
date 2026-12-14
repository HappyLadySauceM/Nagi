//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func TestLearningComparisonPagesKeepRankAndUUIDTies(t *testing.T) {
	f := newMaintenanceFixture(t, 998792)
	repo, _ := NewRepo(f.pool)
	probe := f.learningPreference(t, "检查芋头糕", "芋头糕")
	want := make(map[string]bool)
	for index := 0; index < 48; index++ {
		value := "其他"
		if index < 37 {
			value = probe.Learning.Value
		}
		item := f.learningPreference(t, "自述细节"+strconv.Itoa(index), value)
		id := f.storeLearningPreference(t, repo, item)
		want[id] = index < 37
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE memories SET created_at='2026-12-01 12:00:00.123456+00' WHERE bot_id=$1", f.bot); err != nil {
		t.Fatal(err)
	}
	review, err := repo.LearningComparisons(f.ctx, f.learningScope(), probe)
	if err != nil || review == nil || review.Exact || !review.Incomplete || len(review.Facts) != 32 {
		t.Fatalf("first page = %+v: %v", review, err)
	}
	got := append([]domain.LearningFact(nil), review.Facts...)
	page, _, more, err := repo.LearningComparisonFacts(f.ctx, f.learningScope(), probe, review.ResumeAt, learningComparisonFetchPage)
	if err != nil || more {
		t.Fatalf("second page length=%d more=%v: %v", len(page), more, err)
	}
	got = append(got, page...)
	var previous string
	for index, fact := range got {
		preferred, found := want[fact.ID]
		if !found || preferred != (index < 37) || index != 0 && index != 37 && fact.ID <= previous {
			t.Fatalf("rank/UUID cursor position %d: %+v", index, fact)
		}
		delete(want, fact.ID)
		previous = fact.ID
	}
	if len(want) != 0 {
		t.Fatalf("cursor skipped %d facts", len(want))
	}
}

func TestLearningReviewRejectsNewConcurrentHistoryEvenWithoutMatch(t *testing.T) {
	f := newMaintenanceFixture(t, 998796)
	repo, _ := NewRepo(f.pool)
	probe := f.learningPreference(t, "喜欢芋头糕", "芋头糕")
	review, err := repo.LearningComparisons(f.ctx, f.learningScope(), probe)
	if err != nil || review == nil || len(review.Facts) != 0 {
		t.Fatalf("initial review %+v: %v", review, err)
	}
	concurrent := f.learningPreference(t, "我不喜欢芋头糕", "不喜欢")
	f.storeLearningPreference(t, repo, concurrent)
	probe.LearningReview = review
	if err := verifyLearningReviews(f.ctx, f.pool, f.learningScope(), []domain.Memory{probe}); !errors.Is(err, errLearningComparisonChanged) {
		t.Fatalf("stale independent review accepted: %v", err)
	}
}

func TestLearningGroupSourceRecallReevaluatesMemory(t *testing.T) {
	f := newMaintenanceFixture(t, 998793)
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	conversations, err := conversationinfra.NewRepo(f.pool, conversationinfra.WithSourceRecallMemory(repo))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM group_source_recalls WHERE bot_id=$1", f.bot); err != nil {
			t.Error(err)
		}
	})
	source := f.message(t, "本群周四读书")
	var platformID int64
	if err := f.pool.QueryRow(f.ctx, "SELECT platform_message_id FROM messages WHERE id=$1", source).Scan(&platformID); err != nil {
		t.Fatal(err)
	}
	memoryID := uuid.NewString()
	_, err = f.pool.Exec(f.ctx, `
 INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,
 source_message_id,source_sender_id,origin,subject_type,subject_id,confidence,status,source_conversation_id)
 VALUES($1,$2,'group',$3,'本群周四读书','活动','fact',$4,$5,'extraction','group',$3,0.95,'active',$6)`,
		memoryID, f.bot, strconv.FormatInt(f.group, 10), source, f.user, f.conversation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `
 INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id) VALUES(gen_random_uuid(),$1,$2,$3)`, memoryID, source, f.event); err != nil {
		t.Fatal(err)
	}
	if err := conversations.RecallGroupSource(f.ctx, conversationdomain.GroupRecall{
		BotID: f.bot, GroupID: f.group, SenderID: f.user, OperatorID: f.user,
		PlatformMessageID: platformID, ReceivedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.pool.QueryRow(f.ctx, "SELECT status FROM memories WHERE memory_id=$1", memoryID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "candidate" {
		t.Fatalf("group memory with recalled sole source has status %q", status)
	}
}

func TestLearningRefinementUsesSpecificityAndWithdrawsOnlyItsDetails(t *testing.T) {
	f := newMaintenanceFixture(t, 998794)
	repo, _ := NewRepo(f.pool)
	scope := f.learningScope()
	base := f.learningPreference(t, "喜欢芋头糕，平日总是很愿意吃芋头糕", "喜欢芋头糕")
	refined := f.learningPreference(t, "只吃蒸芋头糕", "蒸芋头糕")
	id := f.storeLearningPreference(t, repo, base)
	refined.LearningReview = f.learningMatch(t, repo, refined, id, domain.LearningRefinement)
	refined.LearningReview.Match.MoreSpecific = domain.LearningIncomingMoreSpecific
	if got := f.storeLearningPreference(t, repo, refined); got != id {
		t.Fatalf("refinement stored as %s instead of %s", got, id)
	}
	assertValue := func(want string) {
		t.Helper()
		items, err := repo.PersonalProfile(f.ctx, contracts.ProfileRequest{BotID: f.bot, UserID: f.user,
			Kind: "group", TargetID: f.group, ConversationID: f.conversation.String()})
		if err != nil || len(items) != 1 || items[0].Value != want {
			t.Fatalf("profile = %+v, want value %q: %v", items, want, err)
		}
	}
	assertValue(refined.Learning.Value)
	f.recallLearningSource(t, repo, refined.SourceMessageID)
	assertValue(base.Learning.Value)
	f.policy.AllowMemoryWrite = false
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	items, err := repo.PersonalProfile(f.ctx, contracts.ProfileRequest{BotID: f.bot, UserID: f.user,
		Kind: scope.ScopeType, TargetID: f.group, ConversationID: f.conversation.String()})
	if err != nil || len(items) != 0 {
		t.Fatalf("revoked profile = %+v: %v", items, err)
	}
}

func TestLearningConflictClarificationAndRecallKeepDisputeHidden(t *testing.T) {
	f := newMaintenanceFixture(t, 998795)
	repo, _ := NewRepo(f.pool)
	old := f.learningPreference(t, "喜欢芋头糕", "喜欢")
	disputed := f.learningPreference(t, "不喜欢芋头糕", "不喜欢")
	unrelated := f.learningPreference(t, "喜欢散步", "散步")
	oldID := f.storeLearningPreference(t, repo, old)
	disputed.LearningReview = f.learningMatch(t, repo, disputed, oldID, domain.LearningConflict)
	disputedID := f.storeLearningPreference(t, repo, disputed)
	unrelatedID := f.storeLearningPreference(t, repo, unrelated)
	assertIDs := func(want ...string) {
		t.Helper()
		items, err := repo.PersonalProfile(f.ctx, contracts.ProfileRequest{BotID: f.bot, UserID: f.user,
			Kind: "group", TargetID: f.group, ConversationID: f.conversation.String()})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("visible memory IDs = %v, want %v", ids, want)
		}
	}
	assertIDs(unrelatedID)
	repeat := f.learningPreference(t, disputed.Content, disputed.Learning.Value)
	f.storeLearningPreference(t, repo, repeat)
	assertIDs(unrelatedID)

	correction := f.learningPreference(t, "以前喜欢，现在不喜欢", "不喜欢")
	correction.Content = disputed.Content
	correction.Learning.Action = "correct"
	correction.Learning.Previous = "喜欢"
	correction.Learning.PreviousQuoted = true
	correction.LearningReview = f.learningMatch(t, repo, correction, oldID, domain.LearningChange)
	if got := f.storeLearningPreference(t, repo, correction); got != disputedID {
		t.Fatalf("clarification stored as %s instead of %s", got, disputedID)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM memory_replacements WHERE bot_id=$1", f.bot); err != nil {
			t.Error(err)
		}
	})
	assertIDs(unrelatedID, disputedID)
	f.recallLearningSource(t, repo, correction.SourceMessageID)
	assertIDs(unrelatedID)
}

func (f maintenanceFixture) learningScope() domain.ExtractionScope {
	return domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(),
		ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
}

func (f maintenanceFixture) learningPreference(t *testing.T, content, value string) domain.Memory {
	t.Helper()
	evidence := "请记下，" + content
	return domain.Memory{BotID: f.bot, Visibility: domain.VisibilityConversation, OwnerKey: f.conversation.String(),
		Content: content, SourceMessageID: f.message(t, evidence), SourceSenderID: f.user,
		SubjectType: domain.SubjectUser, SubjectID: strconv.FormatInt(f.user, 10), Confidence: 0.95,
		Learning: &domain.LearningProposal{Action: "remember", Category: "活动与食物", Value: value,
			Evidence: evidence, Kind: domain.EvidenceSelfReport, Verified: true, Explicit: true}}
}

func (f maintenanceFixture) storeLearningPreference(t *testing.T, repo *Repo, item domain.Memory) string {
	t.Helper()
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if err := LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
		t.Fatal(err)
	}
	if err := verifyLearningReviews(f.ctx, tx, f.learningScope(), []domain.Memory{item}); err != nil {
		t.Fatal(err)
	}
	_, _, id, err := repo.storeLearnedMemory(f.ctx, tx, f.learningScope(),
		domain.ExtractionSourceMessage{ID: item.SourceMessageID, SenderID: f.user, ProfileLearning: true}, item)
	if err != nil || id == "" {
		t.Fatalf("store learning id=%q: %v", id, err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f maintenanceFixture) learningMatch(t *testing.T, repo *Repo, item domain.Memory, id string, relation domain.LearningRelation) *domain.LearningReview {
	t.Helper()
	review, err := repo.LearningComparisons(f.ctx, f.learningScope(), item)
	if err != nil || review == nil {
		t.Fatalf("reading comparison: %+v, %v", review, err)
	}
	for _, fact := range review.Facts {
		if fact.ID == id {
			review.Match = &domain.LearningMatch{Fact: fact, Relation: relation}
			return review
		}
	}
	t.Fatalf("comparison did not return %s: %+v", id, review.Facts)
	return nil
}

func (f maintenanceFixture) recallLearningSource(t *testing.T, repo *Repo, source int64) {
	t.Helper()
	conversations, err := conversationinfra.NewRepo(f.pool, conversationinfra.WithSourceRecallMemory(repo))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM group_source_recalls WHERE bot_id=$1", f.bot); err != nil {
			t.Error(err)
		}
	})
	var platformID int64
	if err := f.pool.QueryRow(f.ctx, "SELECT platform_message_id FROM messages WHERE id=$1", source).Scan(&platformID); err != nil {
		t.Fatal(err)
	}
	if err := conversations.RecallGroupSource(f.ctx, conversationdomain.GroupRecall{
		BotID: f.bot, GroupID: f.group, SenderID: f.user, OperatorID: f.user, PlatformMessageID: platformID, ReceivedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLearningCheckpointSurvivesReclaimForMultipleCandidatesFromOneMessage(t *testing.T) {
	f := newMaintenanceFixture(t, 998797)
	repo, _ := NewRepo(f.pool)
	scope := f.learningScope()
	source := f.message(t, "请记住两个彼此独立的偏好")
	created, err := repo.CreateExtractionJobs(f.ctx, scope, []domain.ExtractionSourceMessage{{
		ID: source, BotID: f.bot, ConversationID: scope.ConversationID, ScopeType: scope.ScopeType,
		ScopeID: scope.ScopeID, AuthorizationEventID: f.event, SenderID: f.user,
	}}, 0)
	if err != nil || created != 1 {
		t.Fatalf("create extraction jobs (%d): %v", created, err)
	}
	options := domain.ExtractionClaimOptions{MaxMessages: 2, MaxRunes: 1000, Lease: time.Minute, MaxAttempts: 1}
	batch, found, err := repo.ClaimReadyExtractionBatch(f.ctx, options)
	if err != nil || !found || len(batch.Jobs) != 1 || batch.Jobs[0].MessageID != source {
		t.Fatalf("claim extraction batch %+v found=%t: %v", batch, found, err)
	}
	prompt, err := (stubExtractionPromptResolver{}).Resolve(f.ctx, domain.ExtractionRequest{Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.PersistExtractionPromptSnapshot(f.ctx, batch, prompt.Snapshot); err != nil {
		t.Fatal(err)
	}
	prompt.Snapshot.LearningCompareResume = map[string]domain.LearningComparisonProgress{
		"candidate-one": {HistoryRevision: "first-history", Done: true},
		"candidate-two": {HistoryRevision: "second-history",
			Cursor: &domain.LearningComparisonCursor{MemoryID: uuid.NewString(), CreatedAt: "2026-12-07T12:00:00Z"}},
	}
	batch.PromptSnapshot = &prompt.Snapshot
	if err := repo.FailExtractionBatch(f.ctx, batch, "learning_comparison_incomplete", []time.Duration{0}, options.MaxAttempts); err != nil {
		t.Fatal(err)
	}
	retry, found, err := repo.ClaimReadyExtractionBatch(f.ctx, options)
	if err != nil || !found || retry.PromptSnapshot == nil || retry.Jobs[0].ID != batch.Jobs[0].ID {
		t.Fatalf("reclaim checkpoint batch %+v found=%t: %v", retry, found, err)
	}
	if !reflect.DeepEqual(retry.PromptSnapshot.LearningCompareResume, prompt.Snapshot.LearningCompareResume) {
		t.Fatalf("restored checkpoint = %+v", retry.PromptSnapshot.LearningCompareResume)
	}
}

func TestLearningFinalizesSameSubjectBatchWithEmptyHistory(t *testing.T) {
	f := newMaintenanceFixture(t, 998798)
	repo, _ := NewRepo(f.pool)
	scope := f.learningScope()
	first := f.learningPreference(t, "芋头糕是我长期爱吃的点心", "芋头糕")
	second := f.learningPreference(t, "我喜欢吃芋头糕", "芋头糕")
	memories := []domain.Memory{first, second}
	sources := make([]domain.ExtractionSourceMessage, len(memories))
	for index := range memories {
		memories[index].Status = domain.StatusCandidate
		memories[index].Origin = domain.OriginExtraction
		sources[index] = domain.ExtractionSourceMessage{
			ID: memories[index].SourceMessageID, BotID: f.bot, ConversationID: scope.ConversationID, ScopeType: scope.ScopeType,
			ScopeID: scope.ScopeID, AuthorizationEventID: f.event, SenderID: f.user,
		}
	}
	created, err := repo.CreateExtractionJobs(f.ctx, scope, sources, 0)
	if err != nil || created != 2 {
		t.Fatalf("create extraction jobs (%d): %v", created, err)
	}
	batch, found, err := repo.ClaimReadyExtractionBatch(f.ctx, domain.ExtractionClaimOptions{
		MaxMessages: 2, MaxRunes: 1000, Lease: time.Minute, MaxAttempts: 1,
	})
	if err != nil || !found || len(batch.Jobs) != 2 {
		t.Fatalf("claim extraction batch %+v found=%t: %v", batch, found, err)
	}
	reviews, err := repo.BatchLearningComparisons(f.ctx, scope, memories)
	if err != nil {
		t.Fatal(err)
	}
	for index, review := range reviews {
		review.Incomplete = false
		memories[index].LearningReview = review
	}
	memories[1].LearningReview.Match = &domain.LearningMatch{
		Relation: domain.LearningSame, Fact: domain.LearningFact{BatchItem: 1},
	}
	result, err := repo.FinalizeExtractionBatch(f.ctx, batch, memories)
	if err != nil || result.Created != 1 || result.Duplicates != 1 {
		t.Fatalf("finalize empty history batch %+v: %v", result, err)
	}
	var evidence int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM memory_fact_sources f JOIN memories m
	 ON m.memory_id=f.memory_id WHERE m.bot_id=$1`, f.bot).Scan(&evidence); err != nil || evidence != 2 {
		t.Fatalf("grouped sources=%d: %v", evidence, err)
	}
}

func TestVerifiedProfileAdmissionKeepsIndependentFactsAndExplicitEvidence(t *testing.T) {
	f := newMaintenanceFixture(t, 998796)
	repo, _ := NewRepo(f.pool)
	legacyCandidate := f.profile(t, f.message(t, "我的旧候选"), "旧分类", "旧候选", domain.StatusCandidate)
	legacyActive := f.profile(t, f.message(t, "我的旧事实"), "旧分类", "旧事实", domain.StatusActive)
	if _, err := f.pool.Exec(f.ctx, `UPDATE memories SET structured_content=structured_content || '{"explicit":true,"admissible":true}' WHERE memory_id IN ($1,$2)`, legacyCandidate, legacyActive); err != nil {
		t.Fatal(err)
	}

	collect := f.learningPreference(t, "我长期收藏地图", "地图")
	collect.Learning.Evidence = "我长期收藏地图"
	collect.Learning.Explicit = false
	collect.SourceMessageID = f.message(t, collect.Learning.Evidence)
	collectID := f.storeLearningPreference(t, repo, collect)
	draw := f.learningPreference(t, "我长期绘制地图", "地图")
	drawID := f.storeLearningPreference(t, repo, draw)
	if collectID == drawID {
		t.Fatal("independent facts with the same short value were folded together")
	}

	correction := f.learningPreference(t, "我以后不再使用地图，改用星盘", "星盘")
	correction.Learning.Action = "correct"
	correction.Learning.Explicit = false
	correction.Learning.Previous = "地图"
	correction.Learning.PreviousQuoted = true
	correction.LearningReview = f.learningMatch(t, repo, correction, collectID, domain.LearningChange)
	correctionID := f.storeLearningPreference(t, repo, correction)
	pending, found, err := repo.Get(f.ctx, correctionID)
	if err != nil || !found || pending.Status != domain.StatusCandidate {
		t.Fatalf("ambiguous correction became usable: %+v %v", pending, err)
	}

	oldHobby := f.learningPreference(t, "我喜欢拉小提琴", "拉小提琴")
	oldHobbyID := f.storeLearningPreference(t, repo, oldHobby)
	temporary := f.learningPreference(t, "今天不想拉小提琴", "今天不拉小提琴")
	temporary.Learning.Kind = domain.EvidenceObservation
	temporary.Learning.Action = "observe"
	inferred := f.learningPreference(t, "我正在看吉他演出", "喜欢弹吉他")
	inferred.Learning.Kind = domain.EvidenceInference
	inferred.Learning.Action = "observe"
	for _, proposal := range []domain.Memory{temporary, inferred} {
		id := f.storeLearningPreference(t, repo, proposal)
		row, ok, err := repo.Get(f.ctx, id)
		if err != nil || !ok || row.Status != domain.StatusCandidate {
			t.Fatalf("non-asserted proposal became usable: %+v: %v", row, err)
		}
	}
	old, _, err := repo.Get(f.ctx, oldHobbyID)
	if err != nil || old.Status != domain.StatusActive {
		t.Fatalf("temporary exception replaced lasting preference: %+v: %v", old, err)
	}
	denial := f.learningPreference(t, "我以后不再拉小提琴", "不再拉小提琴")
	denial.Learning.Action = "correct"
	denial.Learning.Previous = "拉小提琴"
	denial.Learning.PreviousQuoted = true
	denial.Learning.Explicit = false
	denial.LearningReview = f.learningMatch(t, repo, denial, oldHobbyID, domain.LearningChange)
	denialID := f.storeLearningPreference(t, repo, denial)
	old, _, err = repo.Get(f.ctx, oldHobbyID)
	if err != nil || old.Status != domain.StatusSuperseded {
		t.Fatalf("lasting denial did not supersede old claim: %+v: %v", old, err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM memory_replacements WHERE bot_id=$1", f.bot); err != nil {
			t.Error(err)
		}
	})
	f.recallLearningSource(t, repo, denial.SourceMessageID)

	detail, err := repo.ProfileDetail(f.ctx, domain.ProfileConsoleQuery{
		BotID: f.bot, ID: f.user, Kind: "personal", Page: 1, Limit: 20,
	})
	if err != nil || detail.Active != 3 || detail.Candidate != 5 || len(detail.Items) != 8 {
		t.Fatalf("profile console = %+v: %v", detail, err)
	}
	want := map[string]struct {
		content string
		request bool
	}{legacyActive: {"旧事实", false}, collectID: {collect.Content, false}, drawID: {draw.Content, true}}
	for _, item := range detail.Items {
		if item.State == "candidate" || item.State == "disputed" {
			if item.Content != "" || item.Category != "" || item.SourceConversationID != "" ||
				len(item.Evidence) != 0 || item.Editable {
				t.Fatalf("candidate disclosed protected content: %+v", item)
			}
			if item.ID == legacyCandidate {
				if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, item.ID, item.UpdatedAt, domain.MemoryForget); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		expected, ok := want[item.ID]
		if !ok || item.Content != expected.content || len(item.Evidence) != 1 || item.Evidence[0].ExplicitRequest != expected.request {
			t.Fatalf("unexpected profile evidence: %+v", item)
		}
	}
	if _, found, err := repo.Get(f.ctx, legacyCandidate); err != nil || found {
		t.Fatalf("forgotten candidate remains: %v %v", found, err)
	}

	var ambiguous, valid int
	if err := f.pool.QueryRow(f.ctx, `SELECT COUNT(*) FILTER (WHERE new_memory_id=$1), COUNT(*) FILTER (WHERE new_memory_id=$2)
 FROM memory_replacements WHERE bot_id=$3 AND reason='subject_correction'`, correctionID, denialID, f.bot).Scan(&ambiguous, &valid); err != nil || ambiguous != 0 || valid != 1 {
		t.Fatalf("replacement edges for ambiguous and valid corrections = %d and %d: %v", ambiguous, valid, err)
	}
}
