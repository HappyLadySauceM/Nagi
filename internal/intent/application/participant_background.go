package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

func participantBinding(task intentdomain.Task, alias string) string {
	return intentdomain.PromptTextHash(fmt.Sprintf("%d/%d/%s/%d/%d/%d/%s", task.BotID, task.TargetID, task.ConversationID,
		task.Message.RowID, task.Message.MessageID, task.Message.SenderID, alias))
}

func (b IntentBackground) participantRevision(ctx context.Context, in intentdomain.Input, dest settingscontracts.IntentDestination, endpoint string) (int64, string) {
	task := in.Task
	if !in.GroupParticipation || !in.Policy.AllowMemoryRead || task.Message.RowID <= 0 ||
		task.Message.SenderID <= 0 || task.Message.IsSelf(task.BotID) || !b.canRead(ctx, task, dest, endpoint) {
		return 0, "background_disclosure_denied"
	}
	if fence, ok := b.Grants.(settingscontracts.IntentDisclosureFence); ok {
		return fence.IntentDisclosureRevision(ctx, task.BotID, task.TargetID, dest, true)
	}
	return 0, ""
}

// PrepareParticipant selects only the live trigger's authorized identity and memory.
// PrepareParticipant 只选择来自实时触发者的获准身份和记忆。
func (b IntentBackground) PrepareParticipant(ctx context.Context, in intentdomain.Input, dest settingscontracts.IntentDestination, alias string) (intentdomain.SemanticBackground, *intentdomain.BackgroundEvidence) {
	var background intentdomain.SemanticBackground
	evidence := &intentdomain.BackgroundEvidence{Version: BackgroundVersion, Destination: dest.Fingerprint, MemoryOutcome: "not_allowed"}
	if !in.UseParticipantContext || alias == "" {
		return background, evidence
	}
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	revision, reason := b.participantRevision(ctx, in, dest, dest.Endpoint)
	if reason != "" {
		return background, evidence
	}
	task := in.Task
	req := participantProfileRequest(task)
	participant := &intentdomain.ParticipantContext{Alias: alias, QQID: strconv.FormatInt(req.UserID, 10)}
	proof := &intentdomain.BackgroundParticipantEvidence{Alias: alias, Binding: participantBinding(task, alias), GrantRevision: revision}
	memoryOutcome := "no_match"
	if b.Profiles != nil {
		profiles, err := b.Profiles.PersonalProfile(ctx, req)
		if err != nil {
			memoryOutcome = "read_unavailable"
		}
		for _, item := range profiles {
			proof.Profile = append(proof.Profile, participantProfileRef(item))
			participant.Memories = append(participant.Memories, participantMemory(item.Predicate, item.Value))
		}
	}
	if b.Core != nil {
		core, err := b.Core.IntentCoreFacts(ctx, req, task.Message.RowID)
		if err != nil {
			memoryOutcome = "read_unavailable"
		}
		for _, item := range core {
			proof.Core = append(proof.Core, participantCoreRef(item))
			participant.Memories = append(participant.Memories, participantMemory(item.Kind, item.Content))
		}
	}
	var facts []intentdomain.BackgroundMemoryRef
	if b.Facts != nil {
		current, topic := intentFactQueries(in)
		matches, err := b.Facts.IntentFacts(ctx, req.BotID, req.TargetID, req.ConversationID, current, topic, []string{participant.QQID}, nil)
		if err != nil {
			memoryOutcome = "read_unavailable"
		}
		for _, fact := range matches {
			facts = append(facts, IntentFactRef(fact))
			participant.Memories = append(participant.Memories, participantMemory("fact", fact.Content))
		}
	}
	participant.DisplayName = b.participantDisplayName(ctx, req)
	if participant.DisplayName != "" {
		proof.DisplayNameDigest = intentdomain.PromptTextHash(participant.DisplayName)
	}
	if current, reason := b.participantRevision(ctx, in, dest, dest.Endpoint); reason != "" || current != revision {
		return background, evidence
	}
	if len(participant.Memories) > 0 {
		memoryOutcome = "matched"
	}
	evidence.Participant, evidence.Memories, evidence.MemoryOutcome = proof, facts, memoryOutcome
	background.Participant = participant
	return background, evidence
}

func participantProfileRequest(task intentdomain.Task) memorycontracts.ProfileRequest {
	return memorycontracts.ProfileRequest{
		BotID: task.BotID, UserID: task.Message.SenderID, TargetID: task.TargetID, Kind: task.Kind, ConversationID: task.ConversationID,
	}
}

func (b IntentBackground) participantDisplayName(ctx context.Context, req memorycontracts.ProfileRequest) string {
	if b.MemberNames == nil {
		return ""
	}
	names, err := b.MemberNames(ctx, req.BotID, req.TargetID, []int64{req.UserID})
	if err != nil {
		return ""
	}
	return shadowClip(strings.Join(strings.Fields(names[req.UserID]), " "), 64)
}

func participantMemory(kind, value string) intentdomain.ParticipantMemory {
	return intentdomain.ParticipantMemory{Kind: shadowClip(kind, 48), Value: shadowClip(value, 240)}
}

func participantProfileRef(item memorycontracts.ProfileItem) intentdomain.BackgroundMemoryRef {
	hash := intentdomain.PromptTextHash(item.UpdatedAt.UTC().Format(time.RFC3339Nano) + "\n" + item.Predicate + "\n" + item.Value)
	return intentdomain.BackgroundMemoryRef{ID: item.ID, SourceMessageID: item.SourceMessageID, Digest: hash}
}

func participantCoreRef(item memorycontracts.IntentCoreFact) intentdomain.BackgroundMemoryRef {
	ref := IntentFactRef(item.IntentFact)
	ref.Digest = intentdomain.PromptTextHash(fmt.Sprintf("%s\n%d\n%s", item.Kind, item.AuthorizationVersion, ref.Digest))
	return ref
}

// RestoreParticipant reauthorizes and reconstructs only reference-matched live data.
// RestoreParticipant 重新核验授权，并只重建与保存引用一致的数据。
func (b IntentBackground) RestoreParticipant(ctx context.Context, in intentdomain.Input, dest settingscontracts.IntentDestination, endpoint string, evidence *intentdomain.BackgroundEvidence) (*intentdomain.ParticipantContext, string) {
	if evidence == nil || evidence.Participant == nil {
		return nil, ""
	}
	proof, task := evidence.Participant, in.Task
	if evidence.Version != BackgroundVersion || proof.Alias == "" || proof.Binding != participantBinding(task, proof.Alias) {
		return nil, "background_evidence_missing"
	}
	if evidence.Destination != dest.Fingerprint || endpoint != dest.Endpoint {
		return nil, "background_destination_changed"
	}
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	if revision, reason := b.participantRevision(ctx, in, dest, endpoint); reason != "" || revision != proof.GrantRevision {
		return nil, "background_disclosure_denied"
	}
	req := participantProfileRequest(task)
	participant := &intentdomain.ParticipantContext{Alias: proof.Alias, QQID: strconv.FormatInt(req.UserID, 10)}
	visible := make(map[intentdomain.BackgroundMemoryRef]intentdomain.ParticipantMemory)
	if len(proof.Profile) > 0 && b.Profiles != nil {
		rows, err := b.Profiles.PersonalProfile(ctx, req)
		if err != nil {
			return nil, "background_memory_unavailable"
		}
		for _, item := range rows {
			content := item.Content
			if content == "" {
				content = item.Value
			}
			visible[participantProfileRef(item)] = participantMemory(item.Predicate, content)
		}
	}
	if len(proof.Core) > 0 && b.Core != nil {
		rows, err := b.Core.IntentCoreFacts(ctx, req, task.Message.RowID)
		if err != nil {
			return nil, "background_memory_unavailable"
		}
		for _, item := range rows {
			visible[participantCoreRef(item)] = participantMemory(item.Kind, item.Content)
		}
	}
	if len(evidence.Memories) > 0 && b.Facts != nil {
		ids := make([]string, 0, len(evidence.Memories))
		for _, ref := range evidence.Memories {
			ids = append(ids, ref.ID)
		}
		facts, err := b.Facts.IntentFacts(ctx, req.BotID, req.TargetID, req.ConversationID, "", "", []string{participant.QQID}, ids)
		if err != nil {
			return nil, "background_memory_unavailable"
		}
		for _, fact := range facts {
			visible[IntentFactRef(fact)] = participantMemory("fact", fact.Content)
		}
	}
	for _, refs := range [][]intentdomain.BackgroundMemoryRef{proof.Profile, proof.Core, evidence.Memories} {
		for _, ref := range refs {
			item, ok := visible[ref]
			if !ok {
				return nil, "background_memory_unavailable"
			}
			participant.Memories = append(participant.Memories, item)
		}
	}
	if proof.DisplayNameDigest != "" {
		participant.DisplayName = b.participantDisplayName(ctx, req)
		if intentdomain.PromptTextHash(participant.DisplayName) != proof.DisplayNameDigest {
			return nil, "background_participant_changed"
		}
	}
	if revision, reason := b.participantRevision(ctx, in, dest, endpoint); reason != "" || revision != proof.GrantRevision {
		return nil, "background_disclosure_denied"
	}
	return participant, ""
}
