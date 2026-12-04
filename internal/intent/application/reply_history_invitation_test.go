package application

import (
	"encoding/json"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReplyHistoryBoundCrossTopicInvitation(t *testing.T) {
	now := time.Unix(1000, 0)
	task := groupTask(44)
	task.Message.CreatedAt = now
	f := domain.FocusTurn{InvitationSourceAt: now.Add(-151 * time.Second), SentAt: now.Add(-149 * time.Second), ExpiresAt: now.Add(time.Minute), OutboundID: "receipt", SourceMessageID: 15, MessageID: 16, SourceText: strings.Repeat("甲", 200), Text: "你也可以继续问", OwnerSenderID: task.Message.SenderID, InteractionKind: "invitation"}
	in := domain.Input{SemanticV3: true, Task: task, Now: now, Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}, FocusCandidates: []domain.FocusTurn{f}}
	in.BindV3Focus(domain.Classification{Available: true, SemanticV3: &domain.SemanticV3Result{FocusEvidenceBound: true, Prediction: domain.SemanticV3Prediction{FocusCandidateID: "f1"}}})
	if in.Focus == nil {
		t.Fatal("fixture invitation unbound")
	}
	decision := domain.FinalDecision{Decision: domain.DecisionReply, ReasonCode: domain.ReasonFocusQuestion}
	check := func(want ...int64) {
		t.Helper()
		got := replyHistory(in, decision)
		var ids []int64
		for _, m := range got {
			ids = append(ids, m.MessageID)
			if m.MessageID == 15 && (len([]rune(m.Text)) != 192 || m.SenderID != task.Message.SenderID || m.IsBot) {
				t.Fatalf("source=%+v", m)
			}
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("history=%v want=%v", ids, want)
		}
	}
	check(15, 16)
	in.Recent = []domain.Message{{MessageID: 16, SenderID: task.BotID, IsBot: true, CreatedAt: f.SentAt}, {MessageID: 33, CreatedAt: now.Add(-time.Minute)}}
	check(15, 16, 33)
	in.Policy.AllowHistoryRead = false
	check()
	in.Policy.AllowHistoryRead = true
	raw, err := json.Marshal(in.Focus)
	if err != nil {
		t.Fatal(err)
	}
	var restored domain.FocusTurn
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	in.Focus = &restored
	check(16, 33)
}
