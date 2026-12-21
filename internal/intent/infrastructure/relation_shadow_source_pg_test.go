//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"testing"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestRelationShadowSourcePG(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	repo, _ := NewDecisionsRepo(pool)
	bot := time.Now().UnixNano()
	const owner, peer, group, other = int64(101), int64(102), int64(401), int64(402)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM agent_outbound_messages WHERE bot_id=$1`,
			`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`,
			`DELETE FROM messages WHERE bot_id=$1`,
			`DELETE FROM conversations WHERE bot_id=$1`,
			`DELETE FROM scope_policies WHERE bot_id=$1`,
			`DELETE FROM bot_accounts WHERE bot_id=$1`,
		} {
			if _, err := pool.Exec(context.Background(), q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	var conv, otherConv string
	for id, ptr := range map[int64]*string{group: &conv, other: &otherConv} {
		if err := pool.QueryRow(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id) VALUES(gen_random_uuid(),$1,'group',$2) RETURNING id`, bot, id).Scan(ptr); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,updated_at)
 VALUES($1,'group',0,true,true,true,now()-interval '1 hour'),($1,'group',$2,true,true,true,now()-interval '1 hour')`, bot, group)
	var now time.Time
	if err := pool.QueryRow(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	row := func(room string, who, platform int64, direction, text, segments, control, status string, at time.Time) int64 {
		t.Helper()
		var id int64
		err := pool.QueryRow(ctx, `INSERT INTO messages(bot_id,conversation_id,sender_id,platform_message_id,direction,text_content,segments,control_kind,sent_status,created_at)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,NULLIF($9,''),$10) RETURNING id`, bot, room, who, platform, direction, text, segments, control, status, at).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	proof := func(room string, where, who, platform int64, at time.Time) int64 {
		t.Helper()
		source := row(room, who, platform, "incoming", "question", `[]`, "", "", at.Add(-time.Second))
		reply := row(room, bot, platform+1, "outgoing", "confirmed answer", `[{"type":"text","data":{"text":"confirmed answer"}}]`, "", "sent", at)
		var job int64
		if err := pool.QueryRow(ctx, `INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'done') RETURNING id`, source).Scan(&job); err != nil {
			t.Fatal(err)
		}
		var outbound string
		if err := pool.QueryRow(ctx, `INSERT INTO agent_outbound_messages(id,bot_id,conversation_id,job_id,sequence,status,text_content,target_kind,target_id,platform_message_id)
 VALUES(gen_random_uuid(),$1,$2,$3,1,'sent','confirmed answer','group',$4,$5) RETURNING id`, bot, room, job, where, platform+1).Scan(&outbound); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE messages SET outbound_id=$2 WHERE id=$1`, reply, outbound)
		exec(`INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,interaction_id,policy_instance,policy_version,opened_at,replied_at)
 SELECT $1,$1,$2,gen_random_uuid(),send_permit_instance,version,$3,$3 FROM scope_policies WHERE bot_id=$4 AND scope_type='group' AND scope_id=$5`, source, reply, at, bot, where)
		return reply
	}
	ownerReply := proof(conv, group, owner, 100, now.Add(-4*time.Second))
	peerReply := proof(conv, group, peer, 200, now.Add(-3*time.Second))
	exec(`UPDATE agent_outbound_messages SET memory_dependencies='[{"shared_preference":{"subject":{"user_id":102}}}]'
 WHERE id=(SELECT outbound_id FROM messages WHERE id=$1)`, ownerReply)
	row(otherConv, owner, 101, "incoming", "OTHER ROOM", `[]`, "", "", now.Add(-3*time.Second))
	row(conv, bot, 300, "outgoing", "CONTROL", `[]`, "memory_consent_reply", "sent", now.Add(-3*time.Second))
	row(conv, bot, 301, "outgoing", "NOT CONFIRMED", `[]`, "", "unknown", now.Add(-3*time.Second))
	row(conv, owner, 302, "incoming", "AFTER TRIGGER TIME", `[]`, "", "", now.Add(time.Second))
	trigger := row(conv, owner, 303, "incoming", "stored trigger", `[{"type":"reply","data":{"id":101}},{"type":"at","data":{"qq":"102"}},{"type":"text","data":{"text":"trigger segment"}}]`, "", "", now)
	row(conv, peer, 304, "incoming", "AFTER TRIGGER ROW", `[]`, "", "", now.Add(-2*time.Second))
	peerTrigger := row(conv, peer, 305, "incoming", "peer trigger\n[语音转写] 请帮我看看", `[{"type":"record","data":{"file":"private-audio","url":"https://example.invalid/voice","`+media.TranscriptMarker+`":"true"}}]`, "", "", now)
	otherTrigger := row(otherConv, owner, 308, "incoming", "OTHER TRIGGER", `[]`, "", "", now)
	source := RelationShadowSource{BotID: bot, Kind: "group", TargetID: group, ConversationID: conv, OwnerSenderID: owner, CurrentMessageRowID: trigger}
	read := func(source RelationShadowSource) error {
		_, _, err := repo.ReadRelationShadowSource(ctx, source, 10*time.Minute, 25)
		return err
	}
	in, active, err := repo.ReadRelationShadowSource(ctx, source, 10*time.Minute, 25)
	if err != nil {
		t.Fatal(err)
	}
	msg := in.Task.Message
	if msg.RowID != trigger || msg.Text != "stored trigger" || len(msg.Segments) != 3 || msg.Segments[0].Data["id"] != "101" || msg.Segments[1].Data["qq"] != "102" || msg.Segments[2].Data["text"] != "trigger segment" || len(in.Recent) != 4 {
		t.Fatalf("wrong row or history %+v / %+v", msg, in.Recent)
	}
	foundReply := false
	for _, prior := range in.Recent {
		if prior.RowID == ownerReply {
			foundReply = prior.Text == "confirmed answer" && len(prior.Segments) == 1 && prior.Segments[0].Data["text"] == prior.Text
		}
	}
	if !foundReply {
		t.Fatal("missing delivered answer from the speaker's conversation")
	}
	if len(active) != 1 || active[0].OwnerSenderID != owner || len(active[0].CompletedTurns) != 1 || active[0].CompletedTurns[0].ReplyMessageRowID != ownerReply || !active[0].CompletedTurns[0].WithheldSharedReply {
		t.Fatalf("owner interaction %+v", active)
	}
	p := source
	p.OwnerSenderID, p.CurrentMessageRowID = peer, peerTrigger
	peerInput, active, err := repo.ReadRelationShadowSource(ctx, p, 10*time.Minute, 25)
	if err != nil || len(active) != 1 || active[0].OwnerSenderID != peer || active[0].CompletedTurns[0].ReplyMessageRowID != peerReply {
		t.Fatalf("peer interaction %+v / %v", active, err)
	}
	if voice := peerInput.Task.Message.Segments; len(voice) != 1 || len(voice[0].Data) != 1 || voice[0].Data[media.TranscriptMarker] != "true" {
		t.Fatalf("voice projection must preserve only the trusted transcript marker: %+v", voice)
	}
	p.OwnerSenderID, p.CurrentMessageRowID = owner, peerTrigger
	if err := read(p); !errors.Is(err, ErrRelationShadowUnavailable) {
		t.Fatalf("wrong owner %v", err)
	}
	p.TargetID, p.ConversationID, p.CurrentMessageRowID = other, otherConv, trigger
	if err := read(p); !errors.Is(err, ErrRelationShadowUnavailable) {
		t.Fatalf("wrong group %v", err)
	}
	p.CurrentMessageRowID = otherTrigger
	if err := read(p); !errors.Is(err, ErrRelationShadowUnavailable) {
		t.Fatalf("template alone authorized capture %v", err)
	}
	p = source
	p.CurrentMessageRowID = row(conv, owner, 306, "incoming", "old", `[]`, "", "", now.Add(-91*time.Second))
	if err := read(p); !errors.Is(err, ErrRelationShadowStale) {
		t.Fatalf("stale trigger %v", err)
	}
	p.OwnerSenderID = 103
	proof(conv, group, p.OwnerSenderID, 400, now.Add(-5*time.Minute-time.Second))
	p.CurrentMessageRowID = row(conv, p.OwnerSenderID, 402, "incoming", "expired proof", `[]`, "", "", now.Add(-2*time.Second))
	if err := read(p); !errors.Is(err, ErrRelationShadowStale) {
		t.Fatalf("expired since trigger %v", err)
	}

	t.Run("participation protects owner evidence before filling the recent window", func(t *testing.T) {
		exec(`UPDATE scope_policies SET reply_mode='intent_based' WHERE bot_id=$1 AND scope_id=$2`, bot, group)
		const requester, bystander = int64(501), int64(502)
		root := proof(conv, group, requester, 700, now.Add(-105*time.Second))
		exec(`UPDATE agent_outbound_messages SET memory_dependencies='[{"person_read":{}}]'
 WHERE id=(SELECT outbound_id FROM messages WHERE id=$1)`, root)
		proof(conv, group, bystander, 800, now.Add(-103*time.Second))
		for i := int64(0); i < 30; i++ {
			row(conv, bystander, 1000+i, "incoming", "插话", `[]`, "", "", now.Add(time.Duration(-100+i)*time.Second))
		}
		origin := row(conv, requester, 1500, "incoming", "稍等，我分三条补材料", `[]`, "", "", now.Add(-45*time.Second))
		var job int64
		if err := pool.QueryRow(ctx, `INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'pending') RETURNING id`, origin).Scan(&job); err != nil {
			t.Fatal(err)
		}
		firstSource := RelationShadowSource{BotID: bot, Kind: "group", TargetID: group, ConversationID: conv, OwnerSenderID: requester, CurrentMessageRowID: origin}
		freshRepo, _ := NewDecisionsRepo(pool)
		if err := freshRepo.RecoverInteractions(ctx); err != nil {
			t.Fatal(err)
		}
		// The queued fragment trigger arrived before the reply expired.
		// 排队中的分条触发在回复到期前已入站。
		projection, owned, err := freshRepo.ReadGroupParticipationSource(ctx, firstSource, 10*time.Minute, 25)
		if err != nil || len(owned) != 1 || owned[0].CompletedTurns[0].ReplyMessageRowID != root {
			t.Fatalf("queued owner interaction %+v, %v", owned, err)
		}
		preview, err := NewInboundPreviewRepo(pool, func() int { return 0 }).ReadInbound(ctx, access.Scope{
			BotID: bot, Kind: "group", TargetID: group, SenderID: requester,
		}, origin, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, input := range []domain.Input{projection, preview.Input} {
			found := false
			for _, m := range input.Recent {
				if m.RowID == root {
					found = m.Text == "confirmed answer" && len(m.Segments) == 1 && m.Segments[0].Data["text"] == m.Text
				}
			}
			if !found {
				t.Fatal("live and MCP history must both retain the confirmed answer")
			}
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		allowed, err := changeInteractionTurn(ctx, tx, job, "701", "claimed", domain.ReasonFocusFollowup, false)
		if err != nil || !allowed {
			t.Fatalf("on-time input could not claim expired-by-processing-time receipt: %t, %v", allowed, err)
		}
		allowed, err = freshRepo.CheckInteractionDelivery(ctx, tx, conv, job)
		if err != nil || !allowed {
			t.Fatalf("on-time input could not send: %t, %v", allowed, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE scope_policies SET allow_history_read=false,version=version+1 WHERE bot_id=$1 AND scope_id=$2`, bot, group); err != nil {
			t.Fatal(err)
		}
		allowed, err = freshRepo.CheckInteractionDelivery(ctx, tx, conv, job)
		if err != nil || allowed {
			t.Fatalf("claimed interaction survived revoke: %t, %v", allowed, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		projection.GroupParticipation = true
		firstWindow, err := app.BuildRelationShadowInput(projection, owned)
		if err != nil || len(firstWindow.Messages) != app.GroupBackgroundLimit+3 ||
			firstWindow.Messages[0].PlatformMessageID != 700 || firstWindow.Messages[1].PlatformMessageID != 701 ||
			firstWindow.Messages[2].PlatformMessageID != 1018 || len(firstWindow.Interactions) != 1 ||
			len(firstWindow.Interactions[0].Turns) != 1 || !firstWindow.HistoryGap {
			t.Fatalf("protected window %+v, %v", firstWindow, err)
		}
		for _, m := range firstWindow.Messages {
			if m.PlatformMessageID == 800 || m.PlatformMessageID == 801 {
				t.Fatalf("bystander's older turn displaced requester evidence: %+v", m)
			}
		}

		quoted := row(conv, requester, 2600, "incoming", "按刚才说的来", `[{"type":"reply","data":{"id":701}}]`, "", "", now.Add(-20*time.Second))
		firstSource.CurrentMessageRowID = quoted
		projection, owned, err = freshRepo.ReadGroupParticipationSource(ctx, firstSource, 10*time.Minute, 25)
		if err != nil || len(owned) != 1 {
			t.Fatalf("quoted old reply %+v, %v", owned, err)
		}
		projection.GroupParticipation = true
		window, err := app.BuildRelationShadowInput(projection, owned)
		if err != nil || len(window.Interactions) != 1 || len(window.Messages[len(window.Messages)-1].QQ.Replies) != 1 ||
			window.Interactions[0].Turns[0].ReplyID != window.Messages[len(window.Messages)-1].QQ.Replies[0] {
			t.Fatalf("old quote did not resolve %+v, %v", window, err)
		}
	})

	t.Run("participation pauses tasks for thirty minutes without retaining expired invitations", func(t *testing.T) {
		const member, stranger = int64(601), int64(602)
		pausedReply := proof(conv, group, member, 9000, now.Add(-11*time.Minute))
		currentReply := proof(conv, group, member, 9010, now.Add(-25*time.Second))
		invitation := proof(conv, group, member, 9040, now.Add(-6*time.Minute))
		exec(`UPDATE intent_interaction_turns SET kind='invitation' WHERE reply_message_id=$1`, invitation)
		proof(conv, group, member, 9050, now.Add(-31*time.Minute))
		exec(`UPDATE intent_interaction_turns SET opened_at=$2,expires_at=$3 WHERE reply_message_id=$1`,
			currentReply, now.Add(-10*time.Minute-5*time.Second), now.Add(-5*time.Second))
		proof(conv, group, stranger, 9020, now.Add(-121*time.Second))
		ask := row(conv, member, 9030, "incoming", "延续同一收话人", `[]`, "", "", now)
		query := RelationShadowSource{BotID: bot, Kind: "group", TargetID: group, ConversationID: conv, OwnerSenderID: member, CurrentMessageRowID: ask}
		input, turns, err := repo.ReadGroupParticipationSource(ctx, query, 10*time.Minute, 25)
		if err != nil || len(turns) != 2 || turns[0].Paused || !turns[1].Paused ||
			turns[0].CompletedTurns[0].ReplyMessageRowID != currentReply || turns[1].CompletedTurns[0].ReplyMessageRowID != pausedReply {
			t.Fatalf("expected only the current and paused owner receipts: %+v / %v", turns, err)
		}
		input.GroupParticipation = true
		window, err := app.BuildRelationShadowInput(input, turns)
		if err != nil || len(window.Interactions) != 2 || len(window.RecentExpired) != 0 ||
			!window.Interactions[1].Paused || window.Interactions[1].TaskState != "delivered" {
			t.Fatalf("paused task lost its confirmed evidence: %+v / %v", window, err)
		}
	})

	// Commit a revoke after the repeatable-read capture, before the final read.
	_, _, fence, err := repo.readRelationShadowSource(ctx, source, 10*time.Minute, 25, relationShadowScopeSQL)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE scope_policies SET allow_history_read=false,version=version+1 WHERE bot_id=$1 AND scope_id=$2`, bot, group)
	if err := repo.verifyRelationShadowSource(ctx, source, fence, relationShadowScopeSQL); !errors.Is(err, ErrRelationShadowUnavailable) {
		t.Fatalf("late revoke %v", err)
	}
	if err := read(source); !errors.Is(err, ErrRelationShadowUnavailable) {
		t.Fatalf("opt-out %v", err)
	}
	exec(`UPDATE scope_policies SET allow_history_read=true,version=version+1 WHERE bot_id=$1 AND scope_id=$2`, bot, group)
	if err := repo.verifyRelationShadowSource(ctx, source, fence, relationShadowScopeSQL); !errors.Is(err, ErrRelationShadowUnavailable) {
		t.Fatalf("regrant resurrected captured input %v", err)
	}
}
