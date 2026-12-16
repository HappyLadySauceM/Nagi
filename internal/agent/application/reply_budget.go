package application

import (
	"context"
	"encoding/json"
	"strings"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

type ReplyLimits struct {
	Config    contextbudget.Config
	Meter     contextbudget.Meter
	Available int
}
type ReplyBudget func(context.Context, intent.Task) ReplyLimits

// Keep complete statements so trimming cannot change their meaning.
// 按完整陈述裁剪，避免截断否定或限定条件。
func (l ReplyLimits) fit(m *agent.ReplyMaterials, items *[]memory.RecallItem, profiles *[]memory.ProfileItem, impression *string) {
	facts := contextbudget.Share(l.Available, l.Config.FactPercent)
	stage := contextbudget.Share(l.Available, l.Config.StagePercent)
	episode := contextbudget.Share(l.Available, l.Config.EpisodePercent)
	take := func(left *int, text string) bool {
		cost := l.Meter.Count(text) + 8
		if cost > *left {
			return false
		}
		*left -= cost
		return true
	}
	if l.Meter.Count(*impression) > contextbudget.Share(l.Available, l.Config.PortraitPercent) {
		*impression = ""
	}
	for i := range m.Subjects {
		s := &m.Subjects[i]
		kept := s.Values[:0]
		for _, v := range s.Values {
			left := &facts
			if strings.HasPrefix(v.Category, "情景：") {
				left = &episode
			} else if strings.Count(v.Category, "：") == 2 {
				left = &stage
			}
			raw, _ := json.Marshal(v)
			if take(left, string(raw)) {
				kept = append(kept, v)
			}
		}
		s.Values = kept
		if len(kept) == 0 && s.Outcome == agent.MaterialMatched {
			s.Outcome = agent.MaterialNoMatch
		}
	}
	var selected []memory.RecallItem
	for _, v := range *items {
		if take(&facts, memoryLine(v)) {
			selected = append(selected, v)
		}
	}
	*items = selected
	var selectedProfiles []memory.ProfileItem
	for _, v := range *profiles {
		if take(&facts, v.Predicate+v.Value+v.Content) {
			selectedProfiles = append(selectedProfiles, v)
		}
	}
	*profiles = selectedProfiles
}
