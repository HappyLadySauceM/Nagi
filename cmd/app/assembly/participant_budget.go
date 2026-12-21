package assembly

import (
	"encoding/json"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

// Keep references aligned with values so replay can only restore selected evidence.
// 取材和版本证据同步裁剪，保证复核只恢复实际采用的内容。
func fitParticipant(p *intent.ParticipantContext, e *intent.BackgroundEvidence, c contextbudget.Config, available int, meter contextbudget.Meter) {
	if p == nil || e == nil || e.Participant == nil {
		return
	}
	proof := e.Participant
	facts := contextbudget.Share(available, c.IntentFactPercent)
	style := contextbudget.Share(available, c.IntentStylePercent)
	original := p.Memories
	kept := make([]intent.ParticipantMemory, 0, len(original))
	i := 0
	consume := func(left *int) bool {
		value := original[i]
		i++
		raw, _ := json.Marshal(value)
		cost := meter.Count(string(raw)) + 1
		if cost > *left {
			return false
		}
		*left -= cost
		kept = append(kept, value)
		return true
	}
	filter := func(refs []intent.BackgroundMemoryRef) []intent.BackgroundMemoryRef {
		out := refs[:0]
		for _, r := range refs {
			if consume(&facts) {
				out = append(out, r)
			}
		}
		return out
	}
	proof.Profile = filter(proof.Profile)
	proof.Core = filter(proof.Core)
	e.Memories = filter(e.Memories)
	if proof.ImpressionVersion != "" && !consume(&style) {
		proof.ImpressionVersion, proof.ImpressionSources = "", ""
	}
	if proof.TopicVersion != "" && !consume(&facts) {
		proof.TopicVersion = ""
		proof.TopicIDs = nil
	}
	p.Memories = kept
	if len(kept) == 0 && e.MemoryOutcome == "matched" {
		e.MemoryOutcome = "no_match"
	}
}
