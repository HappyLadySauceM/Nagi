//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func TestSharedPreferenceRequiresGroupSelfReportAndLiveSubjectProof(t *testing.T) {
	f := newMaintenanceFixture(t, time.Now().UnixNano())
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	var recalledPlatformID int64
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM group_source_recalls WHERE bot_id=$1", f.bot); err != nil {
			t.Error(err)
		}
	})
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	learn := func(name, shareCategory string, protected bool) (string, int64) {
		t.Helper()
		value, text := name, "在种田游戏里，"+name+"是我最喜欢玩的。"
		switch shareCategory {
		case "hobby":
			text = "我休闲时最喜欢" + name + "。"
		case "food":
			text = "我最喜欢吃" + name + "。"
		}
		if shareCategory == "" {
			value, text = "玩"+name, "欢迎分享游戏！我喜欢玩"+name+"。"
		}
		sourceID := f.message(t, text)
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		var sharing *domain.SharedPreferenceReviewDecision
		switch shareCategory {
		case "game", "hobby", "food":
			sharing = &domain.SharedPreferenceReviewDecision{Category: shareCategory, Value: name}
		case "denied":
			sharing = &domain.SharedPreferenceReviewDecision{}
		}
		memory := domain.Memory{
			BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10), Origin: domain.OriginExtraction,
			SourceMessageID: sourceID, SourceSenderID: f.user, SubjectType: domain.SubjectUser, SubjectID: strconv.FormatInt(f.user, 10),
			Content: text, Confidence: .99, Learning: &domain.LearningProposal{
				Action: "remember", Category: "种田游戏", Value: value, Evidence: text, Kind: domain.EvidenceSelfReport, Verified: true,
				SharingReview: sharing, Protected: protected,
			},
		}
		created, _, id, err := repo.storeLearnedMemory(f.ctx, tx, scope, domain.ExtractionSourceMessage{
			ID: sourceID, SenderID: f.user, ProfileLearning: true,
		}, memory)
		if err != nil || !created {
			t.Fatalf("learn created=%v: %v", created, err)
		}
		if err := tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return id, sourceID
	}
	id, source := learn("星露谷物语", "game", false)
	_, _ = learn("牧场物语", "", false)
	_, _ = learn("太阳港", "game", true)
	_, _ = learn("动物森友会", "denied", false)
	job := seedPersonalRecallJob(t, f.pool, f.conversation.String(), f.bot, f.user+1)
	var triggerID, platformID int64
	if err := f.pool.QueryRow(f.ctx, `UPDATE messages SET platform_message_id=$3, segments=jsonb_build_array(jsonb_build_object('type','at',
 'data',jsonb_build_object('qq',$2::bigint::text))) WHERE id=(SELECT incoming_message_id FROM message_jobs WHERE id=$1)
 RETURNING id,platform_message_id`, job.ID, f.user, time.Now().UnixNano()).Scan(&triggerID, &platformID); err != nil {
		t.Fatal(err)
	}
	subject := contracts.SharedPreferenceSubject{UserID: f.user, Category: "game", EvidenceKind: "mention", EvidenceRowID: triggerID,
		EvidenceMessageID: platformID, EvidenceTriggerRowID: triggerID, EvidenceTriggerMessageID: platformID}
	request := contracts.SharedPreferenceRequest{BotID: f.bot, TargetID: f.group, Kind: "group", ConversationID: f.conversation.String(),
		TriggerRowID: triggerID, Subjects: []contracts.SharedPreferenceSubject{subject}}
	ctx := contracts.WithRunReads(contracts.WithReplyJob(f.ctx, job.ID, job.Claim))
	read := func(req contracts.SharedPreferenceRequest, preview bool) contracts.SharedPreferenceResult {
		t.Helper()
		var result contracts.SharedPreferenceResult
		var err error
		if preview {
			result, err = repo.PreviewSharedPreferences(f.ctx, req)
		} else {
			result, err = repo.SharedPreferences(ctx, req)
		}
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	got := read(request, false)
	if len(got.Items) != 1 || got.Items[0].Value != "星露谷物语" || got.Items[0].ID != id || len(got.Statuses) != 1 || got.Statuses[0].Reason != "matched" {
		t.Fatalf("unexpected limited result %+v", got)
	}
	if preview := read(request, true); len(preview.Items) != 1 || preview.Items[0] != got.Items[0] {
		t.Fatalf("unexpected preview %+v", preview)
	}
	hobbyID, _ := learn("绘制地图", "hobby", false)
	_, _ = learn("蜂蜜蛋糕", "food", false)
	leisure := request
	leisure.Subjects = slices.Clone(request.Subjects)
	leisure.Subjects[0].Category = contracts.PreferenceLeisure
	for _, isPreview := range []bool{false, true} {
		got := read(leisure, isPreview)
		if len(got.Items) != 2 || !slices.ContainsFunc(got.Items, func(item contracts.SharedPreference) bool { return item.ID == id }) ||
			!slices.ContainsFunc(got.Items, func(item contracts.SharedPreference) bool { return item.ID == hobbyID }) {
			t.Fatalf("leisure scope returned unexpected categories: %+v", got)
		}
		if !isPreview {
			if err := repo.ValidateSharedPreferences(ctx, leisure, got.Items); err != nil {
				t.Fatalf("live authorization failed to revalidate leisure facts: %v", err)
			}
		}
	}
	if _, err := repo.SharedPreferences(f.ctx, request); !errors.Is(err, contracts.ErrReadChanged) {
		t.Fatalf("read without live lease returned %v", err)
	}
	forged := request
	badSubject := subject
	badSubject.UserID++
	forged.Subjects = []contracts.SharedPreferenceSubject{subject, badSubject}
	if result := read(forged, false); len(result.Items) != 1 || len(result.Statuses) != 2 || result.Statuses[1].Reason != "unverified_subject" {
		t.Fatalf("forged subject %+v", result)
	}
	wrongGroup := request
	wrongGroup.TargetID++
	if result := read(wrongGroup, false); len(result.Items) != 0 || result.Statuses[0].Reason != "no_permission" {
		t.Fatalf("wrong group %+v", result)
	}
	wrongCategory := request
	subject.Category = "drink"
	wrongCategory.Subjects = []contracts.SharedPreferenceSubject{subject}
	if result := read(wrongCategory, false); len(result.Items) != 0 || result.Statuses[0].Reason != "no_match" {
		t.Fatalf("wrong category %+v", result)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE scope_policies SET allow_history_read=true WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, f.bot, f.group); err != nil {
		t.Fatal(err)
	}
	member := seedPersonalRecallJob(t, f.pool, f.conversation.String(), f.bot, f.user+1)
	var memberRow, memberPlatform int64
	if err := f.pool.QueryRow(f.ctx, `UPDATE messages m SET platform_message_id=$2,segments=origin.segments
 FROM messages origin WHERE m.id=(SELECT incoming_message_id FROM message_jobs WHERE id=$1)
   AND origin.id=$3 RETURNING m.id,m.platform_message_id`, member.ID, platformID+1, triggerID).Scan(&memberRow, &memberPlatform); err != nil {
		t.Fatal(err)
	}
	merged := request
	merged.Subjects = []contracts.SharedPreferenceSubject{request.Subjects[0]}
	merged.Subjects[0].EvidenceRowID, merged.Subjects[0].EvidenceTriggerRowID = memberRow, memberRow
	merged.Subjects[0].EvidenceMessageID, merged.Subjects[0].EvidenceTriggerMessageID = memberPlatform, memberPlatform
	checkMerged := func(reason string) {
		t.Helper()
		result := read(merged, false)
		if len(result.Statuses) != 1 || result.Statuses[0].Reason != reason || (len(result.Items) == 1) != (reason == "matched") {
			t.Fatalf("merge proof got %+v, want %s", result, reason)
		}
	}
	checkMerged("unverified_subject")
	if _, err := f.pool.Exec(f.ctx, `UPDATE message_jobs SET reply_input_state=jsonb_build_object('merged_into',$2::bigint) WHERE id=$1`, member.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	checkMerged("unverified_subject")
	if _, err := f.pool.Exec(f.ctx, `UPDATE message_jobs SET reply_input_state=jsonb_build_object('members',jsonb_build_array($2::bigint),
 'policy_instance',p.send_permit_instance,'policy_version',p.version)
 FROM scope_policies p WHERE message_jobs.id=$1 AND p.bot_id=$3 AND p.scope_type='group' AND p.scope_id=$4`, job.ID, member.ID, f.bot, f.group); err != nil {
		t.Fatal(err)
	}
	checkMerged("matched")
	if _, err := f.pool.Exec(f.ctx, `UPDATE message_jobs SET source_recalled=true WHERE id=$1`, member.ID); err != nil {
		t.Fatal(err)
	}
	checkMerged("unverified_subject")

	verifySharedPreferenceHistoryProof(t, f, repo, request, job, source)
	contracts.TrackSharedPreferences(ctx, repo, request, got.Items)
	refs := contracts.ReadDependencies(ctx)
	outbound := contracts.DeliveryScope{BotID: f.bot, Kind: "group", TargetID: f.group, ConversationID: request.ConversationID, InboundMessageID: triggerID}
	validateOutbound := func(want bool) {
		t.Helper()
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		valid, err := repo.ValidateDeliveryReads(ctx, tx, outbound, refs)
		if err != nil || valid != want {
			t.Fatalf("outbound allowed=%v want %v err=%v", valid, want, err)
		}
	}
	validateOutbound(true)
	if err := f.pool.QueryRow(f.ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1 RETURNING platform_message_id`, source, f.group).
		Scan(&recalledPlatformID); err != nil {
		t.Fatal(err)
	}
	validateOutbound(false)
	if err := contracts.ValidateRunReads(ctx); !errors.Is(err, contracts.ErrReadChanged) {
		t.Fatalf("recalled source did not block dispatch: %v", err)
	}
	if _, err := f.pool.Exec(f.ctx, "DELETE FROM group_source_recalls WHERE bot_id=$1 AND platform_message_id=$2", f.bot, recalledPlatformID); err != nil {
		t.Fatal(err)
	}
	detail, err := repo.ProfileDetail(f.ctx, domain.ProfileConsoleQuery{Kind: "personal", BotID: f.bot, ID: f.user, Page: 1, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var version time.Time
	for _, entry := range detail.Items {
		if entry.ID == id && entry.SharingState == "shared" {
			version = entry.UpdatedAt
		}
	}
	if version.IsZero() {
		t.Fatalf("console must show live sharing: %+v", detail.Items)
	}
	if err := repo.DisableSharedPreference(f.ctx, domain.ProfileConsoleChange{BotID: f.bot, ProfileID: f.user, SourceID: f.group,
		Kind: "personal", SourceKind: "group", EntryID: id, ExpectedUpdatedAt: version}); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeSharedPreference(f.ctx, tx, id, source, 0, "game", "星露谷物语", "在种田游戏里，星露谷物语是我最喜欢玩的。", nil); err != nil {
		_ = tx.Rollback(f.ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if result := read(request, false); len(result.Items) != 0 {
		t.Fatalf("reverification reopened admin-disabled preference: %+v", result)
	}
	validateOutbound(false)
	if err := contracts.ValidateRunReads(ctx); !errors.Is(err, contracts.ErrReadChanged) {
		t.Fatalf("disabled sharing did not block dispatch: %v", err)
	}
	item, found, err := repo.ClaimSharedPreferenceReview(f.ctx, 0)
	if err != nil || !found || item.Value != "玩牧场物语" {
		t.Fatalf("claim legacy preference: found=%v item=%+v err=%v", found, item, err)
	}
	current, err := repo.SharedPreferenceReviewCurrent(f.ctx, item)
	if err != nil || !current {
		t.Fatalf("backfill source lease: current=%v err=%v", current, err)
	}
	if err := repo.FinishSharedPreferenceReview(f.ctx, 0, item, domain.SharedPreferenceReviewDecision{Category: "game", Value: "牧场物语"}); err != nil {
		t.Fatal(err)
	}
	if result := read(request, false); len(result.Items) != 1 || result.Items[0].Value != "牧场物语" {
		t.Fatalf("legacy review should add only the unprotected preference: %+v", result)
	}
	if review, found, err := repo.ClaimSharedPreferenceReview(f.ctx, 0); err != nil || found {
		t.Fatalf("the new negative decision must not be selected for legacy review: found=%v item=%+v err=%v", found, review, err)
	}
}

func verifySharedPreferenceHistoryProof(t *testing.T, f maintenanceFixture, repo *Repo, request contracts.SharedPreferenceRequest, originalJob domain.ReplyJob, subjectSource int64) {
	t.Helper()
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	var sourceMessageID int64
	if err := f.pool.QueryRow(f.ctx, "SELECT platform_message_id FROM messages WHERE id=$1", subjectSource).Scan(&sourceMessageID); err != nil {
		t.Fatal(err)
	}
	originalRow := request.TriggerRowID
	originalProof := request.Subjects[0]
	now := time.Now()
	replyID := now.UnixNano()
	if _, err := f.pool.Exec(f.ctx, "UPDATE messages SET created_at=$2 WHERE id=$1", originalRow, now.Add(-16*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var interaction string
	var replyRow int64
	if err := f.pool.QueryRow(f.ctx, `WITH outbound AS (
 INSERT INTO agent_outbound_messages(id,job_id,conversation_id,bot_id,sequence,text_content,status,target_kind,target_id,platform_message_id)
 VALUES(gen_random_uuid(),$1,$2,$3,1,'已回复','sent','group',$4,$8) RETURNING id
 ), msg AS (
 INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,sent_status,outbound_id,created_at)
 SELECT $2,$3,'outgoing',$8,$3,'已回复','sent',id,$5 FROM outbound RETURNING id
 ), interaction AS (
 INSERT INTO intent_interactions(id,conversation_id,owner_sender_id,current_source_message_id,state,last_activity_at,hard_deadline)
 VALUES(gen_random_uuid(),$2,$6,$7,'open',$5,$5::timestamptz+interval '30 minutes') RETURNING id
 )
 INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,interaction_id,
 policy_instance,policy_version,opened_at,replied_at,state,kind)
 SELECT $7,$7,msg.id,interaction.id,p.send_permit_instance,p.version,$5,$5,'open','general'
 FROM msg CROSS JOIN interaction JOIN scope_policies p ON p.bot_id=$3 AND p.scope_type='group' AND p.scope_id=$4
 RETURNING interaction_id::text,reply_message_id`, originalJob.ID, f.conversation, f.bot, f.group, now.Add(-15*time.Minute), f.user+1, originalRow, replyID).
		Scan(&interaction, &replyRow); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM messages WHERE id=$1", replyRow); err != nil {
			t.Error(err)
		}
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM agent_outbound_messages WHERE job_id=$1", originalJob.ID); err != nil {
			t.Error(err)
		}
	})
	job := seedPersonalRecallJob(t, f.pool, f.conversation.String(), f.bot, f.user+1)
	var currentRow, currentMessageID int64
	if err := f.pool.QueryRow(f.ctx, `UPDATE messages SET platform_message_id=$2,
 segments=jsonb_build_array(jsonb_build_object('type','reply','data',jsonb_build_object('id',$3::bigint::text)))
 WHERE id=(SELECT incoming_message_id FROM message_jobs WHERE id=$1) RETURNING id,platform_message_id`,
		job.ID, now.UnixNano()+1, sourceMessageID).Scan(&currentRow, &currentMessageID); err != nil {
		t.Fatal(err)
	}
	request.TriggerRowID = currentRow
	quote := contracts.SharedPreferenceSubject{UserID: f.user, Category: "game", EvidenceKind: "quote", EvidenceRowID: subjectSource,
		EvidenceMessageID: sourceMessageID, EvidenceTriggerRowID: currentRow, EvidenceTriggerMessageID: currentMessageID}
	continuation := originalProof
	continuation.EvidenceKind, continuation.OriginalEvidenceKind = "continuation", originalProof.EvidenceKind
	continuation.ContinuationInteractionID, continuation.ContinuationReplyRowID = interaction, replyRow
	ctx := contracts.WithReplyJob(f.ctx, job.ID, job.Claim)
	check := func(subject contracts.SharedPreferenceSubject, reason string) {
		t.Helper()
		request.Subjects = []contracts.SharedPreferenceSubject{subject}
		got, err := repo.SharedPreferences(ctx, request)
		if err != nil || len(got.Statuses) != 1 || got.Statuses[0].Reason != reason || (len(got.Items) == 1) != (reason == "matched") {
			t.Fatalf("proof kind=%s reason=%s: %+v err=%v", subject.EvidenceKind, reason, got, err)
		}
	}
	check(quote, "matched")
	check(continuation, "matched")
	forgedAnchor := continuation
	forgedAnchor.ContinuationReplyRowID++
	check(forgedAnchor, "unverified_subject")
	f.policy.AllowHistoryRead = false
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	check(quote, "unverified_subject")
	check(continuation, "unverified_subject")
}
