package application

import (
	"reflect"
	"slices"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestReplyHistoryWaitEvidence(t *testing.T) {
	old := domain.Message{RowID: 11, Text: "fragment"}
	next := domain.Message{RowID: 12, Text: "next"}
	before := domain.Message{RowID: 9}
	raw := domain.Message{RowID: 11, Text: "untrimmed"}
	in := domain.Input{Recent: []domain.Message{before, raw}, Request: &domain.RequestContext{Accumulated: []domain.Message{old}, Delta: []domain.Message{next}}}
	in.Policy.AllowHistoryRead = true
	check := func(want []domain.Message) {
		t.Helper()
		if got := replyHistory(in, domain.FinalDecision{Decision: domain.DecisionReply}); !reflect.DeepEqual(got, want) {
			t.Fatalf("history=%+v want=%+v", got, want)
		}
	}
	check([]domain.Message{before, old, next})
	if !reflect.DeepEqual(in.Recent[1], raw) {
		t.Fatal("mutated recent history")
	}
	in.Recent = []domain.Message{before}
	in.Request.Delta = nil
	check([]domain.Message{before, old})
	in.Policy.AllowHistoryRead = false
	check(nil)
}

func TestGroupReplyHistoryUsesBoundEvidence(t *testing.T) {
	recent := []domain.Message{
		{RowID: 1, MessageID: 101, SenderID: 3, Text: "nagi你会吃饭嘛"},
		{RowID: 2, MessageID: 102, SenderID: 9, Text: "我不会吃饭。"},
		{RowID: 3, MessageID: 103, SenderID: 4, Text: "原神是一款游戏。"},
	}
	for _, tt := range []struct {
		name, relation string
		input          string
		quote          int64
		path           domain.ReplyPath
		evidence, want []int64
		independent    bool
	}{
		{"isolated first question", domain.GroupRelationDirected, "nagi 你知道原神吗", 0, domain.ReplyPathOrdinary, []int64{104}, nil, true},
		{"latest update can use tools", domain.GroupRelationDirected, "Nagi，原神最新版本更新了什么？", 0, domain.ReplyPathToolMedia, []int64{104}, nil, true},
		{"history dependence cannot bypass", domain.GroupRelationDirected, "Nagi，你觉得他刚才说的怎么样？", 0, domain.ReplyPathHistory, []int64{104, 101}, nil, false},
		{"explicit quote", domain.GroupRelationDirected, "Nagi，这里说得对吗？", 103, domain.ReplyPathOrdinary, []int64{104, 103}, []int64{103}, false},
		{"bound continuation", domain.GroupRelationContinuation, "那你有什么替代方式？", 0, domain.ReplyPathOrdinary, []int64{104, 101, 102, 103}, []int64{101, 102}, false},
		{"bound continuation keeps only the selected round", domain.GroupRelationContinuation, "那你有什么替代方式？", 103, domain.ReplyPathOrdinary, []int64{104, 101, 102, 103}, []int64{101, 102}, false},
		{"public topic", domain.GroupRelationOpen, "大家觉得这个游戏怎么样？", 0, domain.ReplyPathOrdinary, []int64{104, 103}, []int64{103}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := domain.Input{Recent: recent, Task: domain.Task{Kind: "group", BotID: 9, Message: domain.Message{
				RowID: 4, MessageID: 104, SenderID: 4, Text: tt.input,
			}}}
			in.Policy.AllowHistoryRead = true
			if tt.quote != 0 {
				in.Task.Segments = []ob.Segment{ob.Reply(ob.MessageID(tt.quote))}
			}
			cls := domain.Classification{Available: true, GroupParticipation: &domain.GroupParticipationResult{
				Status: "complete", Relation: tt.relation, MessageState: domain.MessageStateComplete, ReplyPath: tt.path,
				EvidenceMessageIDs: tt.evidence, CandidateBound: tt.relation == domain.GroupRelationContinuation,
			}}
			if cls.GroupParticipation.CandidateBound {
				cls.GroupParticipation.BoundSourceMessageID = 101
				cls.GroupParticipation.BoundReplyMessageID = 102
			}
			decision := domain.FinalDecision{Decision: domain.DecisionReply, Snapshot: &domain.DecisionSnapshot{Classification: cls}}
			var got []int64
			for _, message := range replyHistory(in, decision) {
				got = append(got, message.MessageID)
			}
			if !slices.Equal(got, tt.want) || independentQuestion(in, cls) != tt.independent {
				t.Fatalf("history=%v independent=%t, want history=%v independent=%t", got, independentQuestion(in, cls), tt.want, tt.independent)
			}
		})
	}
}

func TestGroupReplyHistoryDoesNotInheritAddressOnlyTurn(t *testing.T) {
	recent := []domain.Message{{MessageID: 101, RowID: 1}, {MessageID: 102, RowID: 2}}
	in := domain.Input{Recent: recent, Task: domain.Task{Kind: "group", Message: domain.Message{MessageID: 103, RowID: 3}}}
	in.Policy.AllowHistoryRead = true
	p := &domain.GroupParticipationResult{Status: "complete", Relation: domain.GroupRelationDirected, TaskScope: "new_request",
		ReplyPath: domain.ReplyPathOrdinary, HistoricalReplyID: 102, EvidenceMessageIDs: []int64{103, 101, 102}}
	decision := domain.FinalDecision{Decision: domain.DecisionReply, Snapshot: &domain.DecisionSnapshot{
		Classification: domain.Classification{Available: true, GroupParticipation: p},
	}}
	if history := replyHistory(in, decision); len(history) != 0 {
		t.Fatalf("new task inherited old work history: %+v", history)
	}
	p.ReplyPath = domain.ReplyPathHistory
	if history := replyHistory(in, decision); !slices.EqualFunc(history, recent, func(a, b domain.Message) bool { return a.RowID == b.RowID }) {
		t.Fatalf("history-dependent task lost its evidence: %+v", history)
	}
}
