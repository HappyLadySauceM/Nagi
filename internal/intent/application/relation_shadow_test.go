package application

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func shadowInputFixture() (domain.Input, []contracts.InteractionSnapshot) {
	at := time.Unix(1700000000, 0)
	message := func(row, sender int64, text string) domain.Message {
		return domain.Message{RowID: row, MessageID: 100 + row, SenderID: sender, IsBot: sender == 1, Text: text, CreatedAt: at.Add(time.Duration(row) * time.Second)}
	}
	in := domain.Input{
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true},
		Task:   domain.Task{Kind: "group", BotID: 1, TargetID: 2, ConversationID: "room", Message: message(8, 10, "那另一个呢？")},
		Recent: []domain.Message{
			message(1, 10, "这个怎么样？"),
			message(2, 1, "机器人回复"),
			message(3, 20, "另一个也可以"),
			message(4, 30, "我看看"),
			message(5, 10, "还是第一个？"),
			message(6, 1, "机器人第二次回复"),
			message(9, 30, "触发后的发言"),
		},
	}
	interaction := func(id string, src, reply domain.Message) contracts.InteractionSnapshot {
		return contracts.InteractionSnapshot{
			ID: id, BotID: 1, ConversationID: "room", GroupID: 2, OwnerSenderID: 10,
			OpenedAt: reply.CreatedAt, LastActivityAt: reply.CreatedAt, ExpiresAt: reply.CreatedAt.Add(90 * time.Second),
			CompletedTurns: []contracts.InteractionTurn{{SourceMessageRowID: src.RowID, ReplyMessageRowID: reply.RowID, OutboundID: "receipt_" + id, SourceAt: src.CreatedAt, RepliedAt: reply.CreatedAt}},
		}
	}
	return in, []contracts.InteractionSnapshot{interaction("newer", in.Recent[4], in.Recent[5]), interaction("older", in.Recent[0], in.Recent[1])}
}

func TestGroupParticipationVoiceProjectionUsesTrustedTranscript(t *testing.T) {
	in, active := shadowInputFixture()
	in.GroupParticipation = true
	in.Task.Message.Text = "[CQ:record,file=secret-ref]\n[语音转写] 请回答这个问题[CQ:image,file=secret-image]"
	in.Task.Segments = []ob.Segment{{Type: ob.SegRecord, Data: map[string]string{"file": "secret-ref"}}}
	window, err := BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	if got := window.Messages[len(window.Messages)-1].Text; got != "[语音]" {
		t.Fatalf("unmarked transcript was projected: %q", got)
	}
	in.Task.Segments[0].Data[media.TranscriptMarker] = "true"
	window, err = BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	if got := window.Messages[len(window.Messages)-1].Text; got != "[语音]\n[语音转写] 请回答这个问题" {
		t.Fatalf("bad trusted transcript projection: %q", got)
	}
}

func TestGroupParticipationProjectsAuthorizedFragments(t *testing.T) {
	in, active := shadowInputFixture()
	in.GroupParticipation = true
	in.Task.JobID = 42
	trigger := in.Task.Message
	in.Now = trigger.CreatedAt.Add(10 * time.Second)
	fragment := func(row, sender int64, text string) domain.Message {
		return domain.Message{RowID: row, SenderID: sender, MessageID: 100 + row, Text: text, CreatedAt: trigger.CreatedAt.Add(time.Duration(row-trigger.RowID) * time.Second)}
	}
	last := fragment(15, trigger.SenderID, "接着说 @456")
	last.Segments = []ob.Segment{ob.At(456)}
	in.Request = &domain.RequestContext{
		OriginJobID: 42,
		Accumulated: []domain.Message{fragment(10, trigger.SenderID, "较早片段"), fragment(11, trigger.SenderID, "第一条")},
		Delta: []domain.Message{fragment(12, 555, "他人的闲聊"), fragment(13, trigger.SenderID, "第二条"), last,
			fragment(14, trigger.SenderID, "第三条")},
	}
	window, err := BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	if !window.HistoryGap || len(window.FollowupIDs) != 4 || window.TriggerID != "m7" {
		t.Fatalf("unexpected evidence window: %+v", window)
	}
	tail := window.Messages[len(window.Messages)-len(window.FollowupIDs):]
	want := []string{"第一条", "第二条", "第三条", "接着说 "}
	for i, m := range tail {
		if m.ID != window.FollowupIDs[i] || m.Sender != window.Messages[6].Sender || m.Text != want[i] {
			t.Fatalf("fragment %d = %+v", i, m)
		}
	}
	if facts := tail[len(tail)-1].QQ; len(facts.Mentions) != 1 || facts.Mentions[0] == "456" {
		t.Fatalf("mention must be represented by a local alias: %+v", facts)
	}
	in.Policy.AllowHistoryRead = false
	window, err = BuildRelationShadowInput(in, active)
	if err != nil || len(window.FollowupIDs) != 0 || len(window.Messages) != 1 {
		t.Fatalf("unapproved followup history disclosed: %+v, %v", window, err)
	}
}

func TestRelationShadowSameWordsDifferentRecipient(t *testing.T) {
	for _, tc := range []struct {
		name          string
		structured    []ob.Segment
		interactionID string
		anchor        string
		want          string
	}{
		{"QQ bot reply", []ob.Segment{ob.Reply(102)}, "i2", "", "agent"},
		{"QQ human reply", []ob.Segment{ob.Reply(103)}, "", "m3", "member_2"},
		{"QQ human mention", []ob.Segment{ob.At(30)}, "", "", "member_3"},
		{"unbound words with bot evidence", nil, "i2", "", "agent"},
		{"unbound words with human evidence", nil, "", "m3", "member_2"},
		{"unbound words without anchor", nil, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			in.Task.Message.IsBot = true // Stale flag on a user must not suppress shadow.
			in.Recent[1].IsBot, in.Recent[2].IsBot = false, true
			in.Task.Segments = append(tc.structured, ob.Text(in.Task.Message.Text))
			window, err := BuildRelationShadowInput(in, active)
			if err != nil {
				t.Fatal(err)
			}
			wantText := []string{"这个怎么样？", "机器人回复", "另一个也可以", "我看看", "还是第一个？", "机器人第二次回复", "那另一个呢？"}
			var actualText []string
			for _, m := range window.Messages {
				actualText = append(actualText, m.Text)
			}
			if !slices.Equal(actualText, wantText) || len(window.Interactions) != 2 || window.HistoryGap {
				t.Fatalf("wrong history/candidates: %+v", window)
			}
			refs := []string{window.TriggerID}
			if tc.interactionID != "" {
				refs = append(refs, "m2")
			}
			if tc.anchor != "" {
				refs = append(refs, tc.anchor)
			}
			got := ResolveRelationShadow(window, RelationShadowSelection{Relation: "new_topic", InteractionID: tc.interactionID, AnchorID: tc.anchor, Refs: refs})
			if got.Recipient != tc.want || (got.Status == "bound") != (tc.want != "") {
				t.Fatalf("resolution = %+v, want recipient %q", got, tc.want)
			}
		})
	}
}

func TestRelationShadowChecksPartialAndCompetingRefs(t *testing.T) {
	for _, tc := range []struct {
		name, candidate, anchor, want string
		refs                          []string
		facts                         []ob.Segment
	}{
		{"missing current", "i2", "", "insufficient_evidence", []string{"m2"}, nil},
		{"current only", "i2", "", "insufficient_evidence", []string{"m7"}, nil},
		{"interaction source only", "i2", "", "insufficient_evidence", []string{"m7", "m1"}, nil},
		{"fabricated ref", "i2", "", "invalid_selection", []string{"m7", "m2", "m100"}, nil},
		{"other candidate cited", "i2", "", "conflicting_evidence", []string{"m7", "m2", "m6"}, nil},
		{"competing human speakers", "", "m3", "conflicting_evidence", []string{"m7", "m3", "m4"}, nil},
		{"human plus bot evidence", "", "m3", "conflicting_evidence", []string{"m7", "m2", "m3"}, nil},
		{"bot plus human evidence", "i2", "", "conflicting_evidence", []string{"m7", "m2", "m3"}, nil},
		{"QQ reply points elsewhere", "i2", "", "conflicting_evidence", []string{"m7", "m2", "m6"}, []ob.Segment{ob.Reply(106)}},
		{"QQ facts disagree", "i2", "", "conflicting_evidence", []string{"m7", "m2"}, []ob.Segment{ob.Reply(102), ob.At(30)}},
		{"QQ reply outside window", "", "m3", "insufficient_evidence", []string{"m7", "m3"}, []ob.Segment{ob.Reply(999)}},
		{"QQ reply would point to future", "", "m3", "insufficient_evidence", []string{"m7", "m3"}, []ob.Segment{ob.Reply(109)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			in.Task.Segments = tc.facts
			window, err := BuildRelationShadowInput(in, active)
			if err != nil {
				t.Fatal(err)
			}
			got := ResolveRelationShadow(window, RelationShadowSelection{Relation: "continue", InteractionID: tc.candidate, AnchorID: tc.anchor, Refs: tc.refs})
			if got.Status != tc.want || got.Recipient != "" {
				t.Fatalf("resolution = %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestRelationShadowKeepsBoundedSuffix(t *testing.T) {
	in, active := shadowInputFixture()
	trigger := in.Task.Message
	trigger.RowID = 100
	in.Task.Message = trigger
	first := in.Recent[0]
	for i := int64(10); i <= 40; i++ {
		in.Recent = append(in.Recent, domain.Message{RowID: i, MessageID: 100 + i, SenderID: 30, Text: "recent", CreatedAt: trigger.CreatedAt})
	}
	in.Recent = append(in.Recent, domain.Message{RowID: 101, SenderID: 30, Text: "future row", CreatedAt: first.CreatedAt})
	window, err := BuildRelationShadowInput(in, active)
	if err != nil || !window.HistoryGap || len(window.Messages) != RelationShadowHistoryLimit+1 || len(window.Interactions) != 0 {
		t.Fatalf("invalid bounded window: %+v, %v", window, err)
	}
	for _, msg := range window.Messages[:RelationShadowHistoryLimit] {
		if msg.Text != "recent" {
			t.Fatalf("wrong history suffix: %+v", msg)
		}
	}
}

func TestRelationShadowTextTruncation(t *testing.T) {
	prefix := strings.Repeat("😀", shadowTextLimit)
	cue := " 改问小明"
	for _, tc := range []struct {
		name     string
		plain    string
		segments []ob.Segment
		wantText string
		gap      bool
	}{
		{name: "late recipient cue", segments: []ob.Segment{ob.Text(prefix), ob.Text(cue)}, wantText: prefix, gap: true},
		{name: "split over limit", segments: []ob.Segment{ob.Text(strings.Repeat("😀", shadowTextLimit-1)), ob.Text("😀" + cue)}, wantText: prefix, gap: true},
		{name: "oversize single segment", segments: []ob.Segment{ob.Text(prefix + cue)}, wantText: prefix, gap: true},
		{name: "exact Unicode limit", segments: []ob.Segment{ob.Text(prefix), ob.Text("")}, wantText: prefix},
		{name: "ordinary segments", segments: []ob.Segment{ob.Text("你好"), ob.Text("小明")}, wantText: "你好小明"},
		{name: "ordinary plain text", plain: "你好小明", wantText: "你好小明"},
		{name: "oversize plain text", plain: prefix + cue, wantText: prefix, gap: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			in.Task.Message.Text = tc.plain
			in.Task.Segments = tc.segments
			window, err := BuildRelationShadowInput(in, active)
			if err != nil {
				t.Fatal(err)
			}
			text := window.Messages[len(window.Messages)-1].Text
			if text != tc.wantText || !utf8.ValidString(text) || window.HistoryGap != tc.gap {
				t.Fatalf("text has %d runes, matches expected=%t, history_gap=%t, want %t", utf8.RuneCountInString(text), text == tc.wantText, window.HistoryGap, tc.gap)
			}
		})
	}
}

func TestRelationShadowAuthorizationAndGaps(t *testing.T) {
	in, active := shadowInputFixture()
	in.Task.Message.Text = "[CQ:reply,id=102] @1 " + strings.Repeat("界", shadowTextLimit)
	in.Policy.AllowHistoryRead = false
	window, err := BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	if len(window.Messages) != 1 || len(window.Interactions) != 0 || !window.HistoryGap {
		t.Fatalf("history disclosed or gap hidden: %+v", window)
	}
	msg := window.Messages[0]
	if len(msg.QQ.Replies) != 0 || len(msg.QQ.Mentions) != 0 || utf8.RuneCountInString(msg.Text) != shadowTextLimit {
		t.Fatalf("ordinary text produced protocol facts or exceeded budget: %+v", msg)
	}

	in, active = shadowInputFixture()
	in.Recent = in.Recent[1:]
	active[0].GroupID++
	window, err = BuildRelationShadowInput(in, active)
	if err != nil || !window.HistoryGap || len(window.Interactions) != 0 {
		t.Fatalf("candidate lacked current scope or visible proof: %+v, %v", window, err)
	}

	in, active = shadowInputFixture()
	in.Task.Segments = []ob.Segment{ob.Reply(103)}
	in.Recent[3].MessageID = 103
	window, err = BuildRelationShadowInput(in, active)
	if err != nil || !window.Messages[len(window.Messages)-1].QQ.Incomplete {
		t.Fatalf("duplicate QQ ID should remain unbound: %+v, %v", window, err)
	}
}
