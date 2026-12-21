package application

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	directorycontracts "github.com/HappyLadySauceM/Nagi/internal/directory/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

type ParticipantRef struct {
	ID     int64
	Alias  string
	Source string
}

func (b IntentBackground) ReadIdentities(ctx context.Context, task intentdomain.Task, refs []ParticipantRef) ([]intentdomain.ParticipantIdentity, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	var out []intentdomain.ParticipantIdentity
	if task.HasPrivatePeer() {
		ref := refs[0]
		if ref.ID != task.Message.SenderID {
			return nil, nil
		}
		identity := intentdomain.ParticipantIdentity{Alias: ref.Alias, QQID: strconv.FormatInt(ref.ID, 10), Source: ref.Source}
		if b.ContactNickname != nil {
			name, err := b.ContactNickname(ctx, task.BotID, ref.ID)
			if err != nil {
				return nil, err
			}
			identity.Nickname = participantName(name)
			identity.DisplayName = identity.Nickname
		}
		return append(out, identity), nil
	}
	if task.Kind != "group" {
		return nil, nil
	}
	ids := make([]int64, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	var members map[int64]directorycontracts.MemberIdentity
	if b.MemberIdentities != nil {
		var err error
		members, err = b.MemberIdentities(ctx, task.BotID, task.TargetID, ids)
		if err != nil {
			return nil, err
		}
	}
	for _, ref := range refs {
		member, found := members[ref.ID]
		if ref.ID <= 0 || ref.ID == task.BotID || ref.Alias == "" || (!found && ref.ID != task.Message.SenderID) {
			continue
		}
		if !found && b.MemberIdentities == nil {
			member.DisplayName = b.participantDisplayName(ctx, participantProfileRequest(task))
		}
		out = append(out, intentdomain.ParticipantIdentity{Alias: ref.Alias, QQID: strconv.FormatInt(ref.ID, 10),
			DisplayName: participantName(member.DisplayName), Nickname: participantName(member.Nickname), Source: ref.Source})
	}
	return out, nil
}

func participantName(name string) string {
	return shadowClip(strings.Join(strings.Fields(name), " "), 64)
}

func (b IntentBackground) RecheckIdentities(ctx context.Context, task intentdomain.Task, identities []intentdomain.ParticipantIdentity) bool {
	refs := make([]ParticipantRef, 0, len(identities))
	for _, identity := range identities {
		id, _ := strconv.ParseInt(identity.QQID, 10, 64)
		refs = append(refs, ParticipantRef{ID: id, Alias: identity.Alias, Source: identity.Source})
	}
	actual, err := b.ReadIdentities(ctx, task, refs)
	return err == nil && reflect.DeepEqual(actual, identities)
}

func MergeParticipantRefs(current, extra []ParticipantRef) []ParticipantRef {
	current = slices.Clone(current)
	for _, ref := range extra {
		if !slices.ContainsFunc(current, func(item ParticipantRef) bool { return item.ID == ref.ID || item.Alias == ref.Alias }) {
			current = append(current, ref)
		}
	}
	return current
}

func ParticipationIdentityRefs(window RelationShadowInput) []ParticipantRef {
	index := participationTrigger(window)
	if index < 0 {
		return nil
	}
	trigger := window.Messages[index]
	out := []ParticipantRef{{ID: trigger.senderID, Alias: trigger.Sender, Source: "speaker"}}
	add := func(subject intentdomain.MemorySubject, alias, source string) {
		if subject.UserID > 0 && alias != "" && alias != window.SelfSender && !slices.ContainsFunc(out, func(ref ParticipantRef) bool {
			return ref.ID == subject.UserID || ref.Alias == alias
		}) {
			out = append(out, ParticipantRef{ID: subject.UserID, Alias: alias, Source: source})
		}
	}
	for _, item := range dialogueSubjectCandidates(window, index) {
		if item.Kind != intentdomain.SubjectSelf {
			add(item.subject, item.Alias, string(item.Kind))
		}
	}
	for _, candidate := range participationCandidates(window) {
		if candidate.binding == nil || candidate.ReplyID == "" || candidate.ListenerOnly || !slices.Contains(trigger.QQ.Replies, candidate.ReplyID) {
			continue
		}
		for _, subject := range candidate.memorySubjects {
			add(subject, subject.Alias, string(intentdomain.SubjectContinuation))
		}
	}
	return out
}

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
	// Group routing needs verified identity only. The agent reads facts after commitment.
	// 群聊路由只使用核验后的身份，个人事实由回复阶段按需读取。
	var facts []intentdomain.BackgroundMemoryRef
	memoryOutcome := "not_requested"
	if task.Kind != "group" {
		memoryOutcome = "no_match"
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
		if reader, ok := b.Profiles.(memorycontracts.ImpressionReader); ok && in.Policy.AllowHistoryRead {
			if s, err := reader.ImpressionSnapshot(ctx, req); err == nil && s.Intent != "" {
				proof.ImpressionVersion, proof.ImpressionSources = s.Version, s.Sources
				participant.Memories = append(participant.Memories, participantMemory("交流印象", s.Intent))
			}
		}
		if in.TopicEarly && in.Policy.AllowHistoryRead && b.Topics != nil {
			m := memorycontracts.RecallTopics(ctx, b.Topics, memorycontracts.TopicQuery{ProfileRequest: req, Stage: "intent"})
			if m.Context != "" {
				proof.TopicIDs = m.Proof.IDs
				proof.TopicVersion = m.Proof.Version
				participant.Memories = append(participant.Memories, participantMemory("历史话题，仅辅助理解，不改变参与条件", m.Context))
			}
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
		TriggerID: task.Message.RowID, BotID: task.BotID, UserID: task.Message.SenderID, TargetID: task.TargetID, Kind: task.Kind, ConversationID: task.ConversationID,
	}
}

func (b IntentBackground) participantDisplayName(ctx context.Context, req memorycontracts.ProfileRequest) string {
	if b.MemberIdentities != nil {
		members, _ := b.MemberIdentities(ctx, req.BotID, req.TargetID, []int64{req.UserID})
		return participantName(members[req.UserID].DisplayName)
	}
	if b.MemberNames == nil {
		return ""
	}
	names, err := b.MemberNames(ctx, req.BotID, req.TargetID, []int64{req.UserID})
	if err != nil {
		return ""
	}
	return participantName(names[req.UserID])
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
			visible[participantProfileRef(item)] = participantMemory(item.Predicate, item.Value)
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
	if proof.ImpressionVersion != "" {
		reader, ok := b.Profiles.(memorycontracts.ImpressionReader)
		if !ok || !in.Policy.AllowHistoryRead {
			return nil, "background_disclosure_denied"
		}
		s, err := reader.ImpressionSnapshot(ctx, req)
		if err != nil {
			return nil, "background_memory_unavailable"
		}
		// Live decisions can keep their original style when every input is still valid.
		// 实时决策只在原依据全部有效时保留本轮语气，固定回放仍要求版本一致。
		if s.Version != proof.ImpressionVersion && (in.FixedBackground || in.FrozenParticipation != nil || !s.Covers(proof.ImpressionVersion, proof.ImpressionSources)) {
			return nil, "background_impression_changed"
		}
		participant.Memories = append(participant.Memories, participantMemory("交流印象", s.Intent))
	}
	if proof.TopicVersion != "" {
		if !in.Policy.AllowHistoryRead || b.Topics == nil {
			return nil, "background_disclosure_denied"
		}
		text, err := b.Topics.RestoreTopics(ctx, req, memorycontracts.TopicProof{IDs: proof.TopicIDs, Version: proof.TopicVersion})
		if err != nil {
			return nil, "background_memory_unavailable"
		}
		participant.Memories = append(participant.Memories, participantMemory("历史话题，仅辅助理解，不改变参与条件", text))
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
