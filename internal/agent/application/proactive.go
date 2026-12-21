package application

import (
	"slices"
	"strings"
	"unicode"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func proactiveAuthorized(task intent.Task, p scope.Policy) bool {
	plan := task.ReplyPlan
	return task.Kind == "group" && plan != nil && p.AllowsProactiveReply(task.TargetID) &&
		p.ProactiveVersion == plan.ProactiveVersion && p.Version == plan.PolicyVersion &&
		plan.ProactiveReadsAllowed(p, task.TargetID, task.Message.SenderID)
}

func proactiveMedia(task intent.Task, p scope.Policy) (bool, bool) {
	segments := task.Segments
	if len(segments) == 0 {
		segments = task.Message.Segments
	}
	images, voices := 0, 0
	for _, seg := range segments {
		switch seg.Type {
		case ob.SegText, ob.SegAt, ob.SegReply:
		case ob.SegImage:
			images++
		case ob.SegRecord:
			if seg.Data[media.TranscriptMarker] != "true" {
				return false, false
			}
			voices++
		default:
			return false, false
		}
	}
	if images+voices == 0 {
		return false, !task.ReplyPlan.NeedsCapability("media")
	}
	if len(task.ReplyPlan.InformationNeeds) > 0 || voices > 0 && task.ReplyPlan.NeedsCapability("tool") {
		return false, false
	}
	return images == 1, images+voices == 1 && task.ReplyPlan.SocialIntent != "playful" && p.AllowsProactiveRead(task.TargetID, "media")
}

func proactiveAbstention(plan *intent.ReplyPlan, result agent.Result, materials agent.ReplyMaterials, history []intent.Message, topic string) string {
	if strings.TrimSpace(result.Text) == "" || strings.Contains(result.Text, "NAGI_SKIP") {
		return "no_increment"
	}
	if plan.SocialIntent == "open_help_partial" {
		normalize := func(s string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsSpace(r) || unicode.IsPunct(r) {
					return -1
				}
				return unicode.ToLower(r)
			}, s)
		}
		answer := normalize(result.Text)
		found := false
		for _, m := range history {
			if agent.PlannedMaterial(plan, m) != "partial_answer" || m.QuoteIdentityOnly || normalize(m.Text) == "" {
				continue
			}
			found = true
			if strings.Contains(normalize(m.Text), answer) {
				return "no_increment"
			}
		}
		if !found {
			return "partial_missing"
		}
	}
	if len(result.ToolRuns) > 1 && !(len(result.ToolRuns) == 2 && !plan.NeedsCapability("tool") &&
		(result.ToolRuns[0].ToolID == "history.search" && result.ToolRuns[1].ToolID == "memory.search" || result.ToolRuns[1].ToolID == "history.search" && result.ToolRuns[0].ToolID == "memory.search")) {
		return "budget_exceeded"
	}
	for _, run := range result.ToolRuns {
		if agent.ProactiveSource(run.ToolID) == "" || plan.NeedsCapability("tool") && run.ToolID != "web.search" || run.Status != "ok" || run.Bytes <= 0 || run.ErrorCode != "" {
			return "lookup_failed"
		}
	}
	if plan.NeedsCapability("tool") && len(result.ToolRuns) == 0 {
		return "lookup_missing"
	}
	if plan.NeedsInformation("history") && topic == "" && !slices.ContainsFunc(history, func(m intent.Message) bool {
		return !m.QuoteIdentityOnly && m.Text != "" && agent.PlannedMaterial(plan, m) != "partial_answer"
	}) {
		return "history_missing"
	}
	if plan.NeedsInformation("personal_memory") || plan.NeedsInformation("group_memory") {
		if len(materials.Subjects) == 0 || slices.ContainsFunc(materials.Subjects, func(m agent.ReplySubjectMaterials) bool { return len(m.Values) == 0 }) {
			return "memory_missing"
		}
	}
	return ""
}

func proactiveDiscovery(task intent.Task, p scope.Policy) bool {
	plan := task.ReplyPlan
	if plan == nil || plan.Participation != intent.ParticipationOptional || plan.SocialIntent != "open_help" && plan.SocialIntent != "open_help_partial" || len(plan.InformationNeeds)+len(plan.CapabilityNeeds)+len(plan.MemorySubjects) > 0 {
		return false
	}
	segs := task.Segments
	if len(segs) == 0 {
		segs = task.Message.Segments
	}
	if slices.ContainsFunc(segs, func(seg ob.Segment) bool { return seg.Type != ob.SegText }) {
		return false
	}
	for _, id := range []string{"web.search", "history.search", "memory.search"} {
		if p.PermissionGranted(id) && p.AllowsProactiveRead(task.TargetID, agent.ProactiveSource(id)) {
			return true
		}
	}
	return false
}

func proactiveToolsAllowed(task intent.Task, p scope.Policy, runs []agent.ToolRun) bool {
	for _, run := range runs {
		if !task.ReplyPlan.NeedsCapability("tool") && !proactiveDiscovery(task, p) {
			return false
		}
		if !p.PermissionGranted(run.ToolID) || !p.AllowsProactiveRead(task.TargetID, agent.ProactiveSource(run.ToolID)) {
			return false
		}
	}
	return true
}
