package infrastructure

import (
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
	state["group_context"] = evidence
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
