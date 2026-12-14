package application

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func FreezeParticipationWindow(window RelationShadowInput) *domain.GroupParticipationFreeze {
	freeze := &domain.GroupParticipationFreeze{
		Version:     domain.GroupParticipationFreezeVersion,
		NameAddress: window.NameAddress,
	}
	freeze.Window, _ = json.Marshal(window)
	rows := make(map[string]int64, len(window.Messages))
	for _, m := range window.Messages {
		rows[m.ID] = m.rowID
		freeze.Messages = append(freeze.Messages, domain.ParticipationMessage{
			Alias: m.ID, RowID: m.rowID, PlatformMessageID: m.PlatformMessageID, SenderID: m.senderID,
		})
	}
	for _, list := range [][]RelationShadowInteraction{window.Interactions, window.RecentExpired} {
		for _, candidate := range list {
			for _, turn := range candidate.Turns {
				freeze.Turns = append(freeze.Turns, domain.ParticipationTurn{
					CandidateAlias: candidate.ID, SourceAlias: turn.SourceID, ReplyAlias: turn.ReplyID,
					InteractionID: candidate.interactionID, Version: candidate.version,
					SourceRowID: rows[turn.SourceID], ReplyRowID: rows[turn.ReplyID],
				})
			}
		}
	}
	return freeze
}

// RestoreParticipationWindow restores private bindings without sending them to the model.
// RestoreParticipationWindow 恢复供规则核验的私有绑定，模型仍只接收会话别名。
func RestoreParticipationWindow(freeze *domain.GroupParticipationFreeze) (RelationShadowInput, bool) {
	var window RelationShadowInput
	if freeze == nil || freeze.Version != domain.GroupParticipationFreezeVersion ||
		json.Unmarshal(freeze.Window, &window) != nil || len(window.Messages) == 0 || len(window.Messages) != len(freeze.Messages) {
		return window, false
	}
	rows := make(map[string]int64, len(freeze.Messages))
	seenRows := make(map[int64]bool, len(freeze.Messages))
	for i, m := range freeze.Messages {
		if m.Alias == "" || m.Alias != window.Messages[i].ID || m.RowID <= 0 || m.SenderID <= 0 || rows[m.Alias] != 0 || seenRows[m.RowID] {
			return window, false
		}
		rows[m.Alias], seenRows[m.RowID] = m.RowID, true
		window.Messages[i].PlatformMessageID = m.PlatformMessageID
		window.Messages[i].rowID, window.Messages[i].senderID = m.RowID, m.SenderID
	}
	if rows[window.TriggerID] == 0 {
		return window, false
	}
	window.NameAddress = freeze.NameAddress
	index := 0
	for _, list := range [][]RelationShadowInteraction{window.Interactions, window.RecentExpired} {
		for i := range list {
			c := &list[i]
			for j := range c.Turns {
				if index >= len(freeze.Turns) {
					return window, false
				}
				b := freeze.Turns[index]
				index++
				t := &c.Turns[j]
				if b.CandidateAlias != c.ID || b.SourceAlias != t.SourceID || b.ReplyAlias != t.ReplyID ||
					b.InteractionID == "" || b.Version <= 0 || b.SourceRowID <= 0 || b.ReplyRowID <= 0 ||
					rows[t.SourceID] != b.SourceRowID || rows[t.ReplyID] != b.ReplyRowID ||
					j > 0 && (c.interactionID != b.InteractionID || c.version != b.Version) {
					return window, false
				}
				c.interactionID, c.version = b.InteractionID, b.Version
				if t.Current {
					t.sourceRowID, t.replyRowID = b.SourceRowID, b.ReplyRowID
				}
			}
		}
	}
	return window, index == len(freeze.Turns)
}

func ParticipationImageRefs(images []domain.SemanticV3Image) []domain.ParticipationImage {
	var refs []domain.ParticipationImage
	for _, image := range images {
		sum := sha256.Sum256(image.Data)
		refs = append(refs, domain.ParticipationImage{Segment: image.Segment, MIME: image.MIME, SHA256: hex.EncodeToString(sum[:])})
	}
	return refs
}

func frozenParticipationAnswer(freeze *domain.GroupParticipationFreeze, window RelationShadowInput) (GroupParticipationWire, bool) {
	if freeze.Dialogue == nil {
		return GroupParticipationWire{}, false
	}
	switch freeze.Dialogue.FinalStage {
	case "first":
		return DecodeGroupParticipation(window, []byte(freeze.First.Response))
	case "evidence":
		if freeze.Version == domain.GroupParticipationFreezeVersion && freeze.Dialogue.Final != nil {
			raw, err := json.Marshal(freeze.Dialogue.Final)
			if err == nil {
				return DecodeGroupParticipation(window, raw)
			}
		}
	case "review":
		if freeze.Review != nil {
			initial, ok := DecodeGroupParticipation(window, []byte(freeze.First.Response))
			if ok {
				plan := PlanParticipationReview(window, initial)
				return DecodeGroupParticipation(plan.Window, []byte(freeze.Review.Response))
			}
		}
	}
	return GroupParticipationWire{}, false
}
