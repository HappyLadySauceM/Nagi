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
			ID: id, BotID: 1, ConversationID: "room", Kind: "group", TargetID: 2, OwnerSenderID: 10,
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
	active[0].TargetID++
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

func TestOldTopicIsAvailableForReplyButExcludedFromGroupIntent(t *testing.T) {
	in, _ := shadowInputFixture()
	in.GroupParticipation = true
	in.ConversationTokens = 32768
	in.Task.Message.RowID = 100
	in.Task.Message.Text = "前期应该做治愈之斧任务解决食物问题吗"
	in.Recent = nil
	for id := int64(1); id <= 45; id++ {
		text := "补充"
		if id == 1 {
			text = strings.Repeat("背景", 160) + "GTNH 2.9.0 beta3，当前 LV"
		}
		in.Recent = append(in.Recent, domain.Message{RowID: id, MessageID: 200 + id, SenderID: 10, Text: text, CreatedAt: in.Task.Message.CreatedAt.Add(-time.Hour)})
	}
	window, err := BudgetedWindow(in, nil, 27034, func(r RelationShadowInput) int { return len(GroupParticipationRequest(r).State) })
	if err != nil || len(window.Messages) != 1 || !window.HistoryGap || window.Messages[0].ID != window.TriggerID {
		t.Fatalf("window size %d: %v", len(window.Messages), err)
	}
	in.Task.Kind = "private"
	history := mergePrivateHistory(in.Task, in.Recent[:1], append(in.Recent, domain.Message{RowID: 46, MessageID: 300, SenderID: 20, Text: "无关聊天"}))
	if len(history) != 45 || !history[1].TopicBackground || history[0].TopicBackground {
		t.Fatal("topic merge leaked peers or replaced evidence")
	}
}

func TestBudgetIncludesFinalEnvelope(t *testing.T) {
	in, _ := shadowInputFixture()
	in.GroupParticipation = true
	in.ConversationTokens = 32768
	w, err := BudgetedWindow(in, nil, 27034, func(w RelationShadowInput) int { return 24000 + len(w.Messages)*1000 })
	if err != nil || len(w.Messages) > 3 || len(w.Messages) == 0 || w.Messages[len(w.Messages)-1].ID != w.TriggerID {
		t.Fatalf("budget: %d %v", len(w.Messages), err)
	}
}

func TestGroupWindowPreservesOldEvidenceAndBoundsNoise(t *testing.T) {
	in, _ := shadowInputFixture()
	in.GroupParticipation = true
	in.Task.Message.RowID = 200
	in.Task.Segments = []ob.Segment{ob.Reply(101)}
	in.PendingReplyInputRowID = 2
	in.Recent[1].SenderID, in.Recent[1].IsBot = 10, false
	in.Recent = in.Recent[:2]
	for i := range in.Recent {
		in.Recent[i].CreatedAt = in.Task.Message.CreatedAt.Add(-time.Hour)
	}
	for i := int64(3); i <= 102; i++ {
		in.Recent = append(in.Recent, domain.Message{RowID: i, MessageID: 300 + i, SenderID: 10, Text: "无关偏好", CreatedAt: in.Task.Message.CreatedAt.Add(time.Duration(i-103) * time.Second)})
	}
	for _, tc := range []struct {
		peer int64
		want int
	}{{10, 6}, {20, 12}} {
		in.Recent[101].SenderID = tc.peer
		w, err := BuildRelationShadowInput(in, nil)
		if err != nil || len(w.Messages) != tc.want+3 || !w.HistoryGap || w.PendingRequestID != "m2" || !slices.Equal(w.Messages[len(w.Messages)-1].QQ.Replies, []string{"m1"}) || w.Messages[2].rowID != 103-int64(tc.want) {
			t.Fatalf("peer %d: %d messages, pending=%q, err=%v", tc.peer, len(w.Messages), w.PendingRequestID, err)
		}
	}
}

func TestGroupWindowPreservesCandidateAcrossNoise(t *testing.T) {
	in, active := shadowInputFixture()
	in.GroupParticipation = true
	in.Task.Message.RowID = 100
	in.Recent = in.Recent[:6]
	for i := int64(7); i < 99; i++ {
		in.Recent = append(in.Recent, domain.Message{RowID: i, MessageID: 300 + i, SenderID: 10, Text: "补充", CreatedAt: in.Task.Message.CreatedAt.Add(-time.Second)})
	}
	w, err := BuildRelationShadowInput(in, active[:1])
	if err != nil || len(w.Interactions) != 1 || len(w.Interactions[0].Turns) != 1 || len(w.Messages) != 9 || w.Messages[0].rowID != 5 || w.Messages[1].rowID != 6 {
		t.Fatalf("receipt lost: %v %+v", err, w.Interactions)
	}
}

func TestGroupWindowSoftBudgetKeepsAdjacentMessages(t *testing.T) {
	in, _ := shadowInputFixture()
	in.GroupParticipation = true
	in.ConversationTokens = 32768
	in.Recent = in.Recent[:6]
	for i := range in.Recent {
		in.Recent[i].SenderID = 10
	}
	w, err := BudgetedWindow(in, nil, 32768, func(w RelationShadowInput) int { return 2000 + 1000*len(w.Messages) })
	if err != nil || len(w.Messages) != 3 || w.Messages[0].rowID != 5 || !w.HistoryGap {
		t.Fatalf("soft budget lost adjacency: %d %v", len(w.Messages), err)
	}
}

func TestGroupImageDialogue(t *testing.T) {
	in, active := shadowInputFixture()
	in.GroupParticipation = true
	in.Task.Segments = []ob.Segment{ob.Image("current")}
	in.Recent[4].Segments = []ob.Segment{ob.Text("看看这个"), ob.Image("previous")}
	active = active[:1]
	active[0].CurrentSourceMessageRowID = 5
	active[0].TaskState = contracts.InteractionDelivered
	active[0].Version = 1
	active[0].CompletedTurns[0].Kind = "general"
	if !DeferGroupImage(in) {
		t.Fatal("pure image required visual routing")
	}
	window, err := BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	social := func() *domain.GroupParticipationResult {
		return &domain.GroupParticipationResult{Status: "complete", Action: "direct_social", Participation: domain.ParticipationRequired}
	}
	p := social()
	KeepImageReaction(in, window, active, p)
	plan := domain.PlanReply(domain.DecisionReply, p)
	if len(plan.TaskMaterials) != 1 || plan.TaskMaterials[0].MessageID != 106 || plan.Binding != nil || len(p.EvidenceMessageIDs) != 1 {
		t.Fatalf("missing prior comment: %+v candidates=%+v", plan, participationCandidates(window))
	}
	if got := plannedReplyHistory(in.Task, in.Recent, p, plan); len(got) != 1 || got[0].RowID != 6 {
		t.Fatalf("context=%v", got)
	}
	for _, change := range []func(*domain.Input, *RelationShadowInput, *domain.GroupParticipationResult){
		func(i *domain.Input, _ *RelationShadowInput, _ *domain.GroupParticipationResult) {
			i.Policy.AllowHistoryRead = false
		},
		func(_ *domain.Input, w *RelationShadowInput, _ *domain.GroupParticipationResult) {
			w.Messages[len(w.Messages)-2].Sender = "peer"
		},
		func(_ *domain.Input, w *RelationShadowInput, _ *domain.GroupParticipationResult) {
			w.Messages[len(w.Messages)-1].AtMS += 300000
		},
		func(_ *domain.Input, _ *RelationShadowInput, p *domain.GroupParticipationResult) {
			p.Participation = domain.ParticipationSilent
		},
		func(_ *domain.Input, _ *RelationShadowInput, p *domain.GroupParticipationResult) {
			p.Action = "new_to_bot"
		},
	} {
		test, w, p := in, window, social()
		w.Messages = slices.Clone(window.Messages)
		change(&test, &w, p)
		KeepImageReaction(test, w, active, p)
		if len(p.TaskMaterials) != 0 {
			t.Fatal("unrelated comment escaped")
		}
	}
	active[0].CompletedTurns[0].WithheldSharedReply = true
	p = social()
	KeepImageReaction(in, window, active, p)
	if !DeferGroupImage(in) || len(p.TaskMaterials) != 0 {
		t.Fatal("withheld text affected routing or escaped into reply")
	}
	in.PendingReplyInputRowID = 1
	if DeferGroupImage(in) {
		t.Fatal("lost pending material")
	}
	in.Task.Segments = append(in.Task.Segments, ob.Text("这个呢"))
	if !DeferGroupImage(in) {
		t.Fatal("captioned pending image required a visual pass")
	}
	in.PendingReplyInputRowID = 0
	if !DeferGroupImage(in) {
		t.Fatal("mixed image routing")
	}
	in.Task.Kind = "private"
	if DeferGroupImage(in) {
		t.Fatal("changed private image routing")
	}
}
