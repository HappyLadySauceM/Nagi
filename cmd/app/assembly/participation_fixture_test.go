package assembly

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

func fixtureParticipationOptions(trigger, action string) map[string]string {
	options := map[string]string{
		"action": action, "previous_task_effect": "keep", "task_effect_evidence": "none", "previous_task_progress": "none",
		"information_needs.task_context": "no", "information_needs.history": "no",
		"information_needs.personal_memory": "no", "information_needs.group_memory": "no",
		"capability_needs.tool": "no", "capability_needs.media": "no",
		"social_intent": "none", "memory_action": "none", "control": "none", "refs": trigger,
		"subject_resolution": "none", "memory_category": "general",
	}
	return options
}

func fixtureParticipationChoice(field string, options map[string]string) string {
	if choice, ok := options[field]; ok {
		return choice
	}
	switch {
	case field == "human_recipient_evidence":
		return "none"
	case strings.HasPrefix(field, "memory_subjects."):
		return "no"
	case strings.HasPrefix(field, "mention_roles."):
		if field == "mention_roles.agent" {
			return "addressee"
		}
		if options["action"] == "to_other" {
			return "addressee"
		}
		return "referent"
	default:
		return ""
	}
}

func fixtureQuestionSet(raw []byte) map[string]json.RawMessage {
	var payload struct{ Questions map[string]json.RawMessage }
	_ = json.Unmarshal(raw, &payload)
	return payload.Questions
}

func writeFixtureParticipation(t testing.TB, w io.Writer, options map[string]string, questions map[string]json.RawMessage) {
	t.Helper()
	if len(questions) == 0 {
		t.Error("missing SystemOne fixture questions")
	}
	answers := make(map[string]map[string]string, len(questions))
	for field, raw := range questions {
		choice := fixtureParticipationChoice(field, options)
		var question struct{ Criteria map[string]string }
		if err := json.Unmarshal(raw, &question); err != nil {
			t.Error(fmt.Errorf("decode fixture question %s: %w", field, err))
		}
		if _, ok := question.Criteria[choice]; !ok {
			t.Errorf("SystemOne question %s did not offer fixture choice %q", field, choice)
		}
		answers[field] = map[string]string{"choice": choice}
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

func hasFixtureParticipationQuestions[T any](questions map[string]T) bool {
	_, category := questions["memory_category"]
	if !category {
		_, action := questions["action"]
		_, refs := questions["refs"]
		_, progress := questions["previous_task_progress"]
		return action && refs && !progress
	}
	for field := range questions {
		if strings.HasPrefix(field, "memory_subjects.") {
			return category
		}
	}
	return false
}
