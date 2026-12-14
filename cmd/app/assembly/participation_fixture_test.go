package assembly

import (
	"encoding/json"
	"io"
	"strings"
)

func fixtureParticipationOptions(trigger, action string) map[string]string {
	return map[string]string{
		"action": action, "previous_task_effect": "keep", "task_effect_evidence": "none", "previous_task_progress": "none",
		"information_needs.task_context": "no", "information_needs.history": "no",
		"information_needs.personal_memory": "no", "information_needs.group_memory": "no",
		"capability_needs.tool": "no", "capability_needs.media": "no",
		"social_intent": "none", "memory_action": "none", "control": "none", "refs": trigger,
	}
}

func writeFixtureParticipation(w io.Writer, options map[string]string) {
	answers := make(map[string]map[string]string, len(options))
	for key, choice := range options {
		answers[key] = map[string]string{"choice": choice}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
}

func fixtureParticipationJSON(trigger, action string) map[string]any {
	return map[string]any{
		"action": action, "previous_task_effect": map[string]string{"effect": "keep"},
		"task_effect_evidence": "none", "previous_task_progress": "none",
		"information_needs": []string{}, "capability_needs": []string{},
		"social_intent": "none", "memory_action": "none", "control": "none", "refs": []string{trigger},
	}
}

func fixtureTurn(reply string) string {
	return "t" + strings.TrimPrefix(reply, "m")
}
