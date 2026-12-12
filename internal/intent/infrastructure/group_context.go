package infrastructure

import (
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func addGroupState(state map[string]any, in domain.Input) {
	evidence := *in.GroupContext
	if !in.Policy.AllowHistoryRead {
		evidence.Messages = nil
		evidence.Truncated = false
		evidence.HistoryUnits = 0
	}
	evidence.Current.Bot = evidence.Current.SenderID > 0 && evidence.Current.SenderID == in.Task.BotID
	evidence.Messages = slices.Clone(evidence.Messages)
	for j := range evidence.Messages {
		m := &evidence.Messages[j]
		m.Bot = m.SenderID > 0 && m.SenderID == in.Task.BotID
	}
	state["group_context"] = evidence
}
