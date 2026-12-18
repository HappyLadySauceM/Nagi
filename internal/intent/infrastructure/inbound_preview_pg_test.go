//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestInboundPreviewRepositoryHistoricalWindow(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	bot := time.Now().UnixNano()
	repo := NewInboundPreviewRepo(pool, func() int { return 7 })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	t.Cleanup(func() {
		for _, query := range []string{
			`DELETE FROM group_source_recalls WHERE bot_id=$1`,
			`DELETE FROM private_source_recalls WHERE bot_id=$1`,
			`DELETE FROM intent_interaction_turns WHERE source_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`,
			`DELETE FROM agent_outbound_messages WHERE bot_id=$1`,
			`DELETE FROM intent_decisions WHERE job_id IN (SELECT j.id FROM message_jobs j JOIN messages m ON j.incoming_message_id=m.id WHERE m.bot_id=$1)`,
			`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`,
			`DELETE FROM messages WHERE bot_id=$1`,
			`DELETE FROM conversations WHERE bot_id=$1`,
			`DELETE FROM scope_policies WHERE bot_id=$1`,
			`DELETE FROM bot_accounts WHERE bot_id=$1`,
		} {
			if _, err := pool.Exec(context.Background(), query, bot); err != nil {
				t.Error(err)
			}
		}
	})
	for _, scenario := range []struct {
		kind                    string
		host, bystander         int64
		platform, replyPlatform int64
	}{
		{kind: "private", host: 101, bystander: 102, platform: -101, replyPlatform: -102},
		{kind: "group", host: 401, bystander: 102, platform: 101, replyPlatform: 102},
	} {
		t.Run(scenario.kind, func(t *testing.T) {
			const speaker = 101
			tuple := access.Scope{BotID: bot, Kind: scenario.kind, TargetID: scenario.host, SenderID: speaker}
			other := tuple
			other.SenderID = scenario.bystander
			var conversation string
			if err := pool.QueryRow(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id)
 VALUES(gen_random_uuid(),$1,$2,$3) RETURNING id`, bot, tuple.Kind, tuple.TargetID).Scan(&conversation); err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,reply_mode)
 VALUES($1,$2,0,true,true,true,'intent_based')`, bot, tuple.Kind)
			at := time.Now().Add(-36 * time.Hour).Truncate(time.Microsecond)
			row := func(who, platform int64, direction, text, control string, at time.Time) int64 {
				t.Helper()
				var id int64
				err := pool.QueryRow(ctx, `INSERT INTO messages(bot_id,conversation_id,sender_id,platform_message_id,direction,
 text_content,segments,control_kind,sent_status,created_at)
 VALUES($1,$2,$3,$4,$5,$6,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$6::text))),$7,
 CASE WHEN $5='outgoing' THEN 'sent' END,$8) RETURNING id`,
					bot, conversation, who, platform, direction, text, control, at).Scan(&id)
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			source := row(speaker, scenario.platform, "incoming", "请解释这个问题", "", at.Add(-50*time.Second))
			replyAt := at.Add(-47637 * time.Millisecond)
			reply := row(bot, scenario.replyPlatform, "outgoing", "这是正文", "", replyAt)
			completeTurn := func(source, reply, platform int64, at time.Time) {
				t.Helper()
				var jobID int64
				if err := pool.QueryRow(ctx, `INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'done') RETURNING id`, source).Scan(&jobID); err != nil {
					t.Fatal(err)
				}
				var outbound string
				if err := pool.QueryRow(ctx, `INSERT INTO agent_outbound_messages(id,bot_id,conversation_id,job_id,sequence,status,text_content,target_kind,target_id,platform_message_id)
 VALUES(gen_random_uuid(),$1,$2,$3,1,'sent','这是正文',$4,$5,$6) RETURNING id`,
					bot, conversation, jobID, tuple.Kind, tuple.TargetID, platform).Scan(&outbound); err != nil {
					t.Fatal(err)
				}
				exec(`UPDATE messages SET outbound_id=$2 WHERE id=$1`, reply, outbound)
				exec(`INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,interaction_id,policy_instance,policy_version,opened_at,replied_at)
 SELECT $1,$1,$2,gen_random_uuid(),send_permit_instance,version,$3,$3
 FROM scope_policies WHERE bot_id=$4 AND scope_type=$5 AND scope_id=0`, source, reply, at, bot, tuple.Kind)
			}
			completeTurn(source, reply, scenario.replyPlatform, replyAt)
			bystander := row(scenario.bystander, 501, "incoming", "不应公开的其他人原文", "", at.Add(-2*time.Second))
			row(speaker, 502, "incoming", "原入站之后的消息", "", at.Add(2*time.Second))
			control := row(speaker, 503, "incoming", "控制消息", "memory_consent_command", at.Add(-time.Second))
			expired := row(speaker, 504, "incoming", "超过留存期", "", at.Add(-8*24*time.Hour))
			laterReplyAt := at.Add(-500 * time.Millisecond)
			var laterReply int64
			if scenario.kind == "group" {
				laterReply = row(bot, 507, "outgoing", "之后的回执", "", laterReplyAt)
			}
			trigger := row(speaker, 505, "incoming", "这个例子呢？", "", at)
			future := row(speaker, 506, "incoming", "更晚的行", "", at.Add(-time.Second))
			if got, err := repo.ResolveInbound(ctx, trigger, []access.Scope{tuple}); err != nil || got != tuple {
				t.Fatalf("resolve trigger: %+v, %v", got, err)
			}
			for _, id := range []int64{bystander, control, expired, reply, future + 1000000} {
				if _, err := repo.ResolveInbound(ctx, id, []access.Scope{tuple}); !errors.Is(err, access.ErrDenied) {
					t.Fatalf("unexpected resolution of row %d: %v", id, err)
				}
			}
			if _, err := repo.ResolveInbound(ctx, trigger, []access.Scope{other}); !errors.Is(err, access.ErrDenied) {
				t.Fatalf("wrong owner can resolve: %v", err)
			}
			query := contracts.MessageQuery{Keyword: "例子", Since: at.Add(-time.Hour)}
			matches, err := repo.SearchMessages(ctx, tuple, query)
			if err != nil || len(matches.Items) != 1 || matches.Items[0].RowID != trigger || matches.Items[0].Excerpt != "这个例子呢？" {
				t.Fatalf("search: %+v %v", matches, err)
			}
			exec(`UPDATE scope_policies SET allow_history_read=false WHERE bot_id=$1 AND scope_type=$2`, bot, tuple.Kind)
			matches, err = repo.SearchMessages(ctx, tuple, query)
			if err != nil || len(matches.Items) != 0 {
				t.Fatalf("history disabled: %+v %v", matches, err)
			}
			exec(`UPDATE scope_policies SET allow_history_read=true WHERE bot_id=$1 AND scope_type=$2`, bot, tuple.Kind)
			page, err := repo.ListInbound(ctx, tuple, 0, 1)
			if err != nil || len(page.Items) != 1 || page.Items[0].RowID != future || page.NextBeforeRowID != future {
				t.Fatalf("first page: %+v %v", page, err)
			}
			page, err = repo.ListInbound(ctx, tuple, page.NextBeforeRowID, 1)
			if err != nil || len(page.Items) != 1 || page.Items[0].RowID != trigger {
				t.Fatalf("cursor page: %+v %v", page, err)
			}
			without, err := repo.ReadInbound(ctx, tuple, trigger, false)
			if err != nil || len(without.Input.Recent) != 0 || len(without.Turns) != 0 {
				t.Fatalf("history without permission: %+v %v", without, err)
			}
			exec(`UPDATE agent_outbound_messages SET memory_dependencies='[{"person_read":{}}]'
 WHERE id=(SELECT outbound_id FROM messages WHERE id=$1)`, reply)
			snapshot, err := repo.ReadInbound(ctx, tuple, trigger, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Input.Recent) != 2 || snapshot.Input.Recent[0].RowID != source || snapshot.Input.Recent[1].RowID != reply || snapshot.Input.Recent[1].Text != "这是正文" ||
				len(snapshot.Turns) != 1 || snapshot.Turns[0].CurrentSourceMessageRowID != source {
				t.Fatalf("wrong historical window: %+v, %+v", snapshot.Input.Recent, snapshot.Turns)
			}
			input := snapshot.Input
			input.GroupParticipation = true
			window, err := app.BuildRelationShadowInput(input, snapshot.Turns)
			if err != nil || len(window.Interactions) != 1 || len(window.Interactions[0].Turns) != 1 ||
				!window.Interactions[0].Turns[0].Current || window.Interactions[0].Turns[0].Kind != "general" {
				t.Fatalf("legacy turn missing from historical projection: %+v %v", window.Interactions, err)
			}
			if scenario.kind == "group" {
				exec(`WITH job AS (
 INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'done') RETURNING id
), decision AS (
 INSERT INTO intent_decisions(job_id,provider,decision,reason_code) SELECT id,'fixture','silent','test' FROM job RETURNING id
)
INSERT INTO intent_decision_snapshots(decision_id,input)
 SELECT decision.id,jsonb_build_object('group_participation_freeze',jsonb_build_object('messages',
 jsonb_agg(jsonb_build_object('RowID',m.id,'PlatformMessageID',m.platform_message_id,'SenderID',m.sender_id))))
 FROM decision CROSS JOIN messages m WHERE m.id IN ($2,$3,$4,$5,$6,$7) GROUP BY decision.id`,
					trigger, source, reply, bystander, control, expired, future)
				withPeer, err := repo.ReadInboundQuoteAuthors(ctx, tuple, trigger, true, []int64{scenario.bystander})
				if err != nil || len(withPeer.Input.Recent) != 3 || withPeer.Input.Recent[2].RowID != bystander || withPeer.Input.Recent[2].Text == "" {
					t.Fatalf("unexpected authorized snapshot history: %+v %v", withPeer.Input.Recent, err)
				}
				turn := window.Interactions[0].Turns[0]
				if turn.Interrupted || turn.InterruptionOmitted {
					t.Fatalf("ungranted bystander influenced preview evidence: %+v", turn)
				}
				exec(`UPDATE messages SET control_kind='memory_consent_command' WHERE id=$1`, bystander)
				if err := repo.RecheckInbound(ctx, withPeer); !errors.Is(err, access.ErrDenied) {
					t.Fatalf("changed evidence survived recheck: %v", err)
				}
				withoutAside, err := repo.ReadInbound(ctx, tuple, trigger, true)
				if err != nil {
					t.Fatal(err)
				}
				withoutAside.Input.GroupParticipation = true
				baseline, err := app.BuildRelationShadowInput(withoutAside.Input, withoutAside.Turns)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(snapshot.Turns, withoutAside.Turns) || !reflect.DeepEqual(window, baseline) {
					t.Fatalf("preview evidence depends on an ungranted bystander: %+v vs %+v", window, baseline)
				}
				exec(`UPDATE messages SET control_kind='' WHERE id=$1`, bystander)
			}
			if err := repo.RecheckInbound(ctx, snapshot); err != nil {
				t.Fatalf("stable evidence failed recheck: %v", err)
			}
			if snapshot.Input.Policy.AllowProactive {
				t.Fatal("template must not allow proactive participation in the preview")
			}
			if scenario.kind == "group" {
				exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,reply_mode,allow_proactive,proactive_version)
 VALUES($1,'group',$2,true,true,true,'intent_based',true,1)`, bot, tuple.TargetID)
				active, err := repo.ReadInbound(ctx, tuple, trigger, true)
				if err != nil || !active.Input.Policy.AllowProactive || !active.Input.Activity.Known || active.Input.Policy.ProactiveVersion != 1 {
					t.Fatalf("preview did not load independent proactive settings: %+v %v", active.Input, err)
				}
				exec(`UPDATE scope_policies SET allow_proactive=false,proactive_version=2 WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, tuple.TargetID)
				if err := repo.RecheckInbound(ctx, active); !errors.Is(err, access.ErrDenied) {
					t.Fatalf("preview retained stale proactive permission: %v", err)
				}
				exec(`DELETE FROM scope_policies WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, tuple.TargetID)

				exec(`UPDATE messages SET control_kind='' WHERE id=$1`, control)
				completeTurn(control, laterReply, 507, laterReplyAt)
				exec(`UPDATE intent_interaction_turns SET transitions=jsonb_build_array(jsonb_build_object(
 'ConversationPreviousSource',$2::bigint,'At',$3::timestamptz,'State','open')) WHERE source_message_id=$1`,
					control, source, laterReplyAt)
				checkSuperseded := func(want bool) {
					t.Helper()
					current, err := repo.ReadInbound(ctx, tuple, trigger, true)
					if err != nil {
						t.Fatal(err)
					}
					for _, turn := range current.Turns {
						if turn.CurrentSourceMessageRowID == source {
							if turn.ConversationSuperseded != want {
								t.Fatalf("superseded = %t, want %t", turn.ConversationSuperseded, want)
							}
							return
						}
					}
					t.Fatal("original turn missing")
				}
				checkSuperseded(true)
				exec(`INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 VALUES($1,$2,503,$3,$3)`, bot, tuple.TargetID, speaker)
				checkSuperseded(false)
				exec(`UPDATE intent_interaction_turns SET transitions=jsonb_build_array(jsonb_build_object(
 'Reason','conversation_departed','MessageRowID',$2::bigint,'At',$3::timestamptz,'State','open')) WHERE source_message_id=$1`,
					source, control, laterReplyAt)
				checkSuperseded(true)
				exec(`INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 VALUES($1,$2,$3,$4,$4)`, bot, tuple.TargetID, scenario.platform, speaker)
			} else {
				exec(`INSERT INTO private_source_recalls(bot_id,peer_id,platform_message_id) VALUES($1,$2,$3)`, bot, tuple.TargetID, scenario.platform)
			}
			if err := repo.RecheckInbound(ctx, snapshot); !errors.Is(err, access.ErrDenied) {
				t.Fatalf("revoked evidence survives recheck: %v", err)
			}
			valid, err := repo.MemorySourcesCurrent(ctx, snapshot.Input.Task, []int64{source, bystander, future, expired})
			if err != nil || len(valid) != 0 {
				t.Fatalf("unauthorized sources were accepted: %+v %v", valid, err)
			}
		})
	}
}
