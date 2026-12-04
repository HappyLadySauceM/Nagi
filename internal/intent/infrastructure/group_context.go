package infrastructure

import (
	"encoding/json"
	"slices"
	"strconv"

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

// addWaitDelta gives later evidence priority within the group history budget.
// addWaitDelta 在群历史预算内优先保留等待期间的新证据。
func addWaitDelta(state map[string]any, in domain.Input) {
	if !in.Policy.AllowHistoryRead || in.Request == nil || len(in.Request.Delta) == 0 {
		return
	}
	type entry struct {
		Sender string `json:"sender"`
		Text   string `json:"text"`
	}
	delta := slices.Concat(in.Request.Accumulated, in.Request.Delta)
	window := delta[max(0, len(delta)-domain.GroupRecentLimit):]
	var entries []entry
	units := 4
	for _, m := range slices.Backward(window) {
		text := []rune(semanticText(m.Text))
		sender := "bot"
		if !m.IsSelf(in.Task.BotID) {
			sender = "user_" + strconv.FormatInt(m.SenderID, 10)
		}
		e := entry{sender, string(text[:min(len(text), 192)])}
		encoded, _ := json.Marshal(e)
		if units+len(encoded)+1 > domain.GroupContextBudget {
			break
		}
		entries = append(entries, e)
		units += len(encoded) + 1
	}
	slices.Reverse(entries)
	newCount := min(len(entries), len(in.Request.Delta))
	state["wait_delta"] = entries[len(entries)-newCount:]
	if len(entries) > newCount {
		state["accumulated_evidence"] = entries[:len(entries)-newCount]
	}
	if in.Request.EvidenceTruncated || len(entries) < len(delta) {
		state["wait_evidence_truncated"] = true
	}
	if group, ok := state["group_context"].(domain.GroupContext); ok {
		for len(group.Messages) > 0 && group.HistoryUnits+units > domain.GroupContextBudget {
			group.Messages = group.Messages[1:]
			encoded, _ := json.Marshal(group.Messages)
			group.HistoryUnits = len(encoded)
			group.Truncated = true
		}
		state["group_context"] = group
	}
}

func groupParticipants(in domain.Input) map[string]string {
	people := make(map[string]string)
	if in.GroupContext == nil {
		return people
	}
	add := func(id int64) {
		if id <= 0 || id == in.Task.BotID || len(people) >= 10 {
			return
		}
		idText := strconv.FormatInt(id, 10)
		people["user_"+idText] = "QQ账号 " + idText
	}
	fromMessage := func(message domain.GroupEvidence) {
		for _, mention := range message.Mentions {
			id, _ := strconv.ParseInt(mention, 10, 64)
			add(id)
		}
	}
	fromMessage(in.GroupContext.Current)
	if in.Policy.AllowHistoryRead {
		for _, message := range slices.Backward(in.GroupContext.Messages) {
			fromMessage(message)
			add(message.SenderID)
		}
	}
	return people
}
