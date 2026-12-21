package application

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

const (
	syntheticToolLimit     = "tools_and_media_disabled"
	SyntheticFirstTimeout  = 8 * time.Second
	SyntheticReviewTimeout = 2 * time.Second
)

// SyntheticParticipationModel is the model boundary for the fictional evidence window.
// SyntheticParticipationModel 是合成证据窗口的模型端口。
type SyntheticParticipationModel interface {
	GroupParticipation(context.Context, contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error)
}

type syntheticPreview struct {
	model    SyntheticParticipationModel
	generate func(context.Context, contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error)
	role     domain.CallIdentity
	engine   domain.EngineConfig
}

func NewSyntheticPreview(model SyntheticParticipationModel, generator func(context.Context, contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error), role domain.CallIdentity, engine domain.EngineConfig) contracts.SyntheticPreview {
	return &syntheticPreview{model: model, generate: generator, role: role, engine: engine}
}

// SyntheticParticipationInput holds the normalized case and its fictional participant evidence.
// SyntheticParticipationInput 保存归一化样本和虚构发言者证据。
type SyntheticParticipationInput struct {
	domain.Input
	turns             []contracts.InteractionSnapshot
	aliases           []string
	participant       *contracts.SyntheticParticipant
	imageDescription  string
	mentionNames      map[int64]string
	subjectNames      map[int64]string
	syntheticMemories []contracts.SyntheticSubjectMemory
	unplacedMentions  int
}

// PrepareSyntheticParticipation binds fictional aliases, messages and turns to request-local identifiers.
// PrepareSyntheticParticipation 将虚构的别名、消息和回合绑定到请求内 ID。
func PrepareSyntheticParticipation(sample contracts.SyntheticCase, role domain.CallIdentity, engine domain.EngineConfig) (SyntheticParticipationInput, error) {
	st := sample.State
	invalid := contracts.ErrInvalidSyntheticCase
	if (sample.Source != "" && sample.Source != "synthetic") || strings.TrimSpace(sample.ID) == "" ||
		strings.TrimSpace(st.SelfSender) == "" || st.SelfSender == "all" || st.DecisionAtMS < 0 ||
		len(st.Messages) == 0 || len(st.Messages) > 128 || len(st.Candidates) > 6 ||
		st.Messages[len(st.Messages)-1].ID != st.TriggerID {
		return SyntheticParticipationInput{}, invalid
	}
	kind := st.ConversationKind
	if kind == "" {
		kind = "group"
	}
	if kind != "private" && kind != "group" {
		return SyntheticParticipationInput{}, invalid
	}
	mode := scope.ReplyMode(st.ReplyMode)
	if mode == "" {
		mode = scope.ModeIntentBased
	}
	if !mode.Valid() {
		return SyntheticParticipationInput{}, invalid
	}
	historyAllowed := st.AllowHistoryRead == nil || *st.AllowHistoryRead
	memoryAllowed := st.AllowMemoryRead == nil || *st.AllowMemoryRead
	role.BotID = 1
	if role.CallName == "" {
		role.CallName = "Nagi"
	}
	in := SyntheticParticipationInput{Input: domain.Input{
		BotName: role.CallName, CallIdentity: &role, GroupParticipation: mode == scope.ModeIntentBased, Engine: engine,
		Now: time.UnixMilli(st.DecisionAtMS).UTC(), HistoryWindowSkipped: st.Truncated,
		Activity: domain.BotActivity{Known: true},
		Policy:   scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: historyAllowed, AllowMemoryRead: memoryAllowed, ReplyMode: mode, ToolPermissions: map[string]bool{"qq.reply.current": true}},
	}, participant: st.SyntheticParticipant, mentionNames: map[int64]string{1: role.CallName}, subjectNames: map[int64]string{}}
	in.Engine.AllowProactive, in.Policy.AllowProactive = st.AllowProactive, st.AllowProactive
	ids := make(map[string]int64, len(st.Messages))
	senders := map[string]int64{st.SelfSender: 1}
	senderID := func(sender string) int64 {
		if senders[sender] == 0 {
			senders[sender] = int64(len(senders) + 1)
			in.mentionNames[senders[sender]] = sender
			in.subjectNames[senders[sender]] = sender
		}
		return senders[sender]
	}
	knownAliases := map[string]bool{st.SelfSender: true}
	for _, message := range st.Messages {
		knownAliases[message.Sender] = true
		for _, mention := range message.Mentions {
			knownAliases[mention] = true
		}
	}
	messages := make([]domain.Message, 0, len(st.Messages))
	var previousAt int64
	for _, m := range st.Messages {
		if strings.TrimSpace(m.ID) == "" || ids[m.ID] != 0 || strings.TrimSpace(m.Sender) == "" || m.Sender == "all" ||
			m.AtMS < 0 || m.AtMS < previousAt || m.AtMS > st.DecisionAtMS ||
			strings.TrimSpace(m.Text) == "" && len(m.Mentions) == 0 && m.ReplyTo == "" && strings.TrimSpace(m.ImageDescription) == "" ||
			m.ReplyToSender != "" && m.ReplyTo == "" {
			return SyntheticParticipationInput{}, invalid
		}
		previousAt = m.AtMS
		var segments []ob.Segment
		if m.ReplyTo != "" {
			quoteID := ids[m.ReplyTo]
			if quoteID == 0 || m.ReplyToSender != "" && m.ReplyToSender != st.Messages[quoteID-1].Sender {
				return SyntheticParticipationInput{}, invalid
			}
			segments = append(segments, ob.Segment{Type: ob.SegReply, Data: map[string]string{"id": strconv.FormatInt(quoteID, 10)}})
		}
		mentions := make(map[string]string, len(m.Mentions))
		for _, mention := range m.Mentions {
			if strings.TrimSpace(mention) == "" {
				return SyntheticParticipationInput{}, invalid
			}
			target := mention
			if mention != "all" {
				target = strconv.FormatInt(senderID(mention), 10)
			}
			mentions[mention] = target
		}
		mentionSegments, unplaced := syntheticMentionSegments(m.Text, m.Mentions, mentions, knownAliases)
		segments = append(segments, mentionSegments...)
		in.unplacedMentions = unplaced

		id := int64(len(messages) + 1)
		ids[m.ID] = id
		in.aliases = append(in.aliases, m.ID)
		messages = append(messages, domain.Message{RowID: id, MessageID: id, SenderID: senderID(m.Sender), IsBot: m.Bot || m.Sender == st.SelfSender, Text: m.Text, CreatedAt: time.UnixMilli(m.AtMS).UTC(), Segments: segments})
	}
	trigger := messages[len(messages)-1]
	if trigger.IsBot {
		return SyntheticParticipationInput{}, invalid
	}
	target := int64(1)
	if kind == "private" {
		target = trigger.SenderID
	}
	in.Task = domain.Task{BotID: 1, TargetID: target, Kind: kind, ConversationID: "synthetic", Message: trigger, Segments: trigger.Segments, ReplyMode: mode}
	in.imageDescription = shadowClip(st.Messages[len(messages)-1].ImageDescription, 1500)
	for _, message := range messages[:len(messages)-1] {
		if message.IsSelf(in.Task.BotID) {
			in.Activity.LastReplyAt = message.CreatedAt
			if message.CreatedAt.After(in.Now.Add(-time.Hour)) {
				in.Activity.RepliesLastHour++
			}
		}
	}
	if historyAllowed {
		in.Recent = messages[:len(messages)-1]
	}
	candidates := map[string]bool{}
	for _, c := range st.Candidates {
		from, to := ids[c.SourceID], ids[c.ReplyID]
		if strings.TrimSpace(c.ID) == "" || candidates[c.ID] || from <= 0 || from >= to || to >= trigger.RowID ||
			messages[from-1].IsBot || !messages[to-1].IsSelf(in.Task.BotID) {
			return SyntheticParticipationInput{}, invalid
		}
		candidates[c.ID] = true
		source, reply := messages[from-1], messages[to-1]
		activity := reply.CreatedAt
		if c.LastActivityAtMS != 0 {
			activity = time.UnixMilli(c.LastActivityAtMS).UTC()
			if activity.Before(reply.CreatedAt) || activity.After(trigger.CreatedAt) {
				return SyntheticParticipationInput{}, invalid
			}
		}
		window := contracts.InteractionResumeWindow
		if c.InteractionKind == "invitation" || c.InteractionKind == "social" {
			window = contracts.InteractionActiveWindow
		}
		activeUntil, expiry := activity.Add(contracts.InteractionActiveWindow), activity.Add(window)
		taskState := c.TaskState
		switch taskState {
		case "", contracts.InteractionAwaitingInput, contracts.InteractionDelivered, contracts.InteractionReady,
			contracts.InteractionGenerating, contracts.InteractionCancelled, contracts.InteractionTransferred:
		default:
			return SyntheticParticipationInput{}, invalid
		}
		if !trigger.CreatedAt.Before(expiry) {
			continue
		}
		closed := taskState == contracts.InteractionCancelled || taskState == contracts.InteractionTransferred
		if len(c.MemorySubjects) > 3 {
			return SyntheticParticipationInput{}, invalid
		}
		var subjects []domain.MemorySubject
		for _, alias := range c.MemorySubjects {
			user := senders[alias]
			if user <= 1 || slices.ContainsFunc(subjects, func(subject domain.MemorySubject) bool { return subject.UserID == user }) {
				return SyntheticParticipationInput{}, invalid
			}
			subject := domain.MemorySubject{UserID: user, Alias: alias, Role: domain.MentionReferent, Category: "general",
				EvidenceTriggerRowID: source.RowID, EvidenceTriggerMessageID: source.MessageID}
			switch {
			case user == source.SenderID:
				subject.EvidenceKind, subject.EvidenceRowID, subject.EvidenceMessageID = domain.SubjectSelf, source.RowID, source.MessageID
			case slices.ContainsFunc(source.Segments, func(segment ob.Segment) bool {
				return segment.Type == ob.SegAt && segment.Data["qq"] == strconv.FormatInt(user, 10)
			}):
				subject.EvidenceKind, subject.EvidenceRowID, subject.EvidenceMessageID = domain.SubjectMention, source.RowID, source.MessageID
			default:
				for _, message := range messages[:from-1] {
					if message.SenderID == user && slices.ContainsFunc(source.Segments, func(segment ob.Segment) bool {
						return segment.Type == ob.SegReply && segment.Data["id"] == strconv.FormatInt(message.MessageID, 10)
					}) {
						subject.EvidenceKind, subject.EvidenceRowID, subject.EvidenceMessageID = domain.SubjectQuote, message.RowID, message.MessageID
						break
					}
				}
			}
			if subject.EvidenceKind == "" {
				return SyntheticParticipationInput{}, invalid
			}
			subject.OriginalEvidenceKind = subject.EvidenceKind
			subjects = append(subjects, subject)
		}
		in.turns = append(in.turns, contracts.InteractionSnapshot{
			ID: c.ID, ConversationID: in.Task.ConversationID, BotID: in.Task.BotID, Kind: kind, TargetID: target,
			OwnerSenderID: source.SenderID, CurrentSourceMessageRowID: source.RowID, Version: 1, OpenedAt: source.CreatedAt,
			LastActivityAt: activity, ExpiresAt: expiry, Expired: closed, TaskState: taskState,
			Paused:                 c.InteractionKind != "invitation" && c.InteractionKind != "social" && !closed && (c.Paused || !trigger.CreatedAt.Before(activeUntil)),
			ConversationValidUntil: activeUntil, PendingObligations: c.ExpectedSlots,
			CompletedTurns: []contracts.InteractionTurn{{MemorySubjects: subjects, SourceMessageRowID: source.RowID, ReplyMessageRowID: reply.RowID, RootMessageRowID: source.RowID,
				SourceAt: source.CreatedAt, RepliedAt: reply.CreatedAt, OutboundID: c.ID, Kind: c.InteractionKind, ExpectedSlots: c.ExpectedSlots}},
		})
	}
	slices.SortStableFunc(in.turns, func(a, b contracts.InteractionSnapshot) int { return b.LastActivityAt.Compare(a.LastActivityAt) })
	current := false
	for i := range in.turns {
		turn := &in.turns[i]
		if turn.OwnerSenderID != trigger.SenderID || turn.Expired || (turn.CompletedTurns[0].Kind == "invitation" || turn.CompletedTurns[0].Kind == "social") {
			continue
		}
		turn.Paused = turn.Paused || current
		turn.ConversationSuperseded = turn.Paused
		current = true
	}

	if len(st.SyntheticMemories) > 32 {
		return SyntheticParticipationInput{}, invalid
	}
	if st.SyntheticMemories != nil {
		in.syntheticMemories = make([]contracts.SyntheticSubjectMemory, 0, len(st.SyntheticMemories))
	}
	seenFacts := map[string]bool{}
	for _, fact := range st.SyntheticMemories {
		fact.ID, fact.Value = strings.TrimSpace(fact.ID), strings.TrimSpace(fact.Value)
		if fact.ID == "" || len(fact.ID) > 128 || seenFacts[fact.ID] || strings.TrimSpace(fact.Subject) == "" || fact.Subject == st.SelfSender ||
			fact.Value == "" || len([]rune(fact.Value)) > 200 ||
			!slices.Contains([]string{"game", "hobby", "food", "drink"}, fact.Kind) ||
			!slices.Contains([]string{"conversation", "self", "private", "denied"}, fact.Visibility) {
			return SyntheticParticipationInput{}, invalid
		}
		seenFacts[fact.ID] = true
		in.syntheticMemories = append(in.syntheticMemories, fact)
	}
	if p := in.participant; p != nil {
		if len(p.Memories) > 8 {
			return SyntheticParticipationInput{}, invalid
		}
		normalized := &contracts.SyntheticParticipant{DisplayName: shadowClip(strings.Join(strings.Fields(p.DisplayName), " "), 64)}
		for _, m := range p.Memories {
			if strings.TrimSpace(m.Kind) == "" || strings.TrimSpace(m.Value) == "" {
				return SyntheticParticipationInput{}, invalid
			}
			fact := participantMemory(m.Kind, m.Value)
			if in.syntheticMemories == nil {
				normalized.Memories = append(normalized.Memories, contracts.SyntheticMemory{Kind: fact.Kind, Value: fact.Value})
			}
		}
		in.participant = normalized
		if normalized.DisplayName != "" {
			in.mentionNames[trigger.SenderID] = normalized.DisplayName
		}
	}
	return in, nil
}

func (s *syntheticPreview) Evaluate(ctx context.Context, sample contracts.SyntheticCase) (contracts.SyntheticDecision, error) {
	in, err := PrepareSyntheticParticipation(sample, s.role, s.engine)
	if err != nil {
		return contracts.SyntheticDecision{}, err
	}
	return s.evaluate(ctx, sample.ID, in, nil)
}

func (s *syntheticPreview) evaluate(ctx context.Context, id string, in SyntheticParticipationInput, generation **contracts.SyntheticReplyInput) (contracts.SyntheticDecision, error) {
	if err := ctx.Err(); err != nil {
		return contracts.SyntheticDecision{}, err
	}
	start := time.Now()
	out := contracts.SyntheticDecision{ID: id, Status: "complete", ToolLimit: syntheticToolLimit, SubjectResolution: string(domain.SubjectNone)}
	meta := ParticipationMetadata(in.Input)
	if in.Policy.ReplyMode != scope.ModeIntentBased || meta.LocalReason != "" {
		cls := LocalAddressClassification(in.Input, meta)
		rule := domain.EvaluateParticipationRules(in.Input, cls, meta)
		out.Outcome, out.Reason, out.DecisionSource, out.LatencyMS = string(rule.Action), rule.ReasonCode, "policy", time.Since(start).Milliseconds()
		if meta.LocalReason != "" {
			out.DecisionSource = "local_address"
			projectSyntheticParticipation(&out, in, rule.Action, cls.GroupParticipation, nil)
		}
		out.ReplyPlan = contracts.ProjectReplyPlan(domain.PlanReply(rule.Action, cls.GroupParticipation))
		if generation != nil {
			*generation = syntheticGenerationInput(in, rule.Action, cls.GroupParticipation)
		}
		return out, nil
	}
	if s.model == nil {
		return contracts.SyntheticDecision{}, contracts.ErrSyntheticUnavailable
	}
	window, err := in.Window()
	if err != nil {
		return contracts.SyntheticDecision{}, err
	}
	var modelName, protocol string
	if identity, ok := s.model.(interface{ ParticipationModelIdentity() (string, string) }); ok {
		protocol, modelName = identity.ParticipationModelIdentity()
	}
	if in.Task.Kind != "group" && in.Policy.AllowMemoryRead && in.participant != nil {
		out.MemoryHits = len(in.participant.Memories)
	}
	call := func(req contracts.GroupParticipationRequest, timeout time.Duration) ([]byte, *contracts.SyntheticModelCall, error) {
		req = in.WithParticipant(window, req)
		stage, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		started := time.Now()
		var raw []byte
		var usage domain.SemanticUsage
		var err error
		requests := 1
		if observed, ok := s.model.(interface {
			GroupParticipationObserved(context.Context, contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, int, error)
		}); ok {
			raw, usage, requests, err = observed.GroupParticipationObserved(stage, req)
		} else {
			raw, usage, err = s.model.GroupParticipation(stage, req)
		}
		info := &contracts.SyntheticModelCall{Model: modelName, Protocol: protocol, Requests: requests, InputTokens: usage.InputValue(), OutputTokens: usage.OutputValue(), LatencyMS: time.Since(started).Milliseconds()}
		if err != nil {
			info.Failure = syntheticModelFailure(err)
			if errors.Is(stage.Err(), context.DeadlineExceeded) {
				info.Failure = "timeout"
				err = context.DeadlineExceeded
			}
		}
		out.ModelRequests += requests
		return raw, info, err
	}
	answer, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
		raw, info, err := call(GroupParticipationRequest(window), SyntheticFirstTimeout)
		out.FirstCall = info
		return raw, err
	}, func(review ParticipationReview) ([]byte, error) {
		raw, info, err := call(review.Request(), SyntheticReviewTimeout)
		out.ReviewCall = info
		return raw, previewReviewError(err)
	})
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if errors.Is(err, access.ErrDenied) || errors.Is(err, access.ErrUnavailable) {
		return out, err
	}
	if err != nil || !answer.Available && audit.First == nil {
		out.Status, out.Failure = "failed", answer.FailureCode
	}
	aliases := map[string]string{}
	for _, msg := range window.Messages {
		aliases[msg.ID] = in.alias(msg.PlatformMessageID)
	}
	subjectAliases := make(map[string]string, len(window.subjectUsers))
	for alias, id := range window.subjectUsers {
		subjectAliases[alias] = in.subjectNames[id]
	}
	out.First, out.Review, out.Final = syntheticJudgment(audit.First, aliases, subjectAliases),
		syntheticJudgment(audit.Reviewed, aliases, subjectAliases), syntheticJudgment(audit.Final, aliases, subjectAliases)
	out.ReviewStatus, out.VerificationUsed, out.ConflictReasons = audit.ReviewStatus, out.ReviewCall != nil && out.ReviewCall.Requests > 0, audit.ConflictReasons
	applySyntheticAudit(&out, audit, aliases)
	final := domain.EvaluateParticipationRules(in.Input, answer, meta)
	out.Outcome, out.Reason = string(final.Action), final.ReasonCode
	if audit.First != nil {
		out.FirstOutcome = string(domain.EvaluateParticipationRules(in.Input, FirstDialogueParticipation(window, *audit.First), meta).Action)
	}
	projectSyntheticParticipation(&out, in, final.Action, answer.GroupParticipation, subjectAliases)
	out.ReplyPlan = contracts.ProjectReplyPlan(domain.PlanReply(final.Action, answer.GroupParticipation))
	if generation != nil {
		*generation = syntheticGenerationInput(in, final.Action, answer.GroupParticipation)
	}
	out.LatencyMS = time.Since(start).Milliseconds()
	return out, nil
}

func projectSyntheticParticipation(out *contracts.SyntheticDecision, in SyntheticParticipationInput, action domain.Decision, p *domain.GroupParticipationResult, subjectAliases map[string]string) {
	if p != nil {
		out.Target, out.ResponseNeed, out.FocusRelation, out.ReplyPath = p.Addressee, p.ResponseNeed, p.Relation, string(p.ReplyPath)
		out.DialogueAction = contracts.ProjectDialogueAction(p)
		if action == domain.DecisionReply && p.SubjectResolution != "" {
			out.SubjectResolution = string(p.SubjectResolution)
		}
		out.MentionRoles = syntheticMentionRoles(p.MentionRoles, subjectAliases)
		if action == domain.DecisionReply {
			for _, subject := range p.MemorySubjects {
				if alias := in.subjectNames[subject.UserID]; alias != "" {
					out.MemorySubjects = append(out.MemorySubjects, alias)
				}
			}
		} else if out.Final != nil {
			out.Final.SubjectResolution, out.Final.MemorySubjects = domain.SubjectNone, nil
		}
		out.BoundSourceID, out.BoundReplyID = in.alias(p.BoundSourceMessageID), in.alias(p.BoundReplyMessageID)
		if p.CandidateBound {
			for _, c := range in.turns {
				if c.CompletedTurns[0].SourceMessageRowID == p.BoundSourceMessageID && c.CompletedTurns[0].ReplyMessageRowID == p.BoundReplyMessageID {
					out.FocusCandidateID = c.ID
					break
				}
			}
		}
		for _, messageID := range p.EvidenceMessageIDs {
			if alias := in.alias(messageID); alias != "" {
				out.EvidenceMessageIDs = append(out.EvidenceMessageIDs, alias)
			}
		}
	}
}

func syntheticGenerationInput(in SyntheticParticipationInput, decision domain.Decision, result *domain.GroupParticipationResult) *contracts.SyntheticReplyInput {
	if decision != domain.DecisionReply {
		return nil
	}
	plan := domain.PlanReply(decision, result)
	in.Task.ReplyPlan = plan
	in.Task.ReplyPath = plan.Path()
	var history []domain.Message
	if in.Policy.AllowHistoryRead {
		history = plannedReplyHistory(in.Task, in.Recent, result, plan)
		for _, message := range history {
			plan.HistoryMaterials = append(plan.HistoryMaterials, domain.ReplyMaterial{RowID: message.RowID, MessageID: message.MessageID, SenderID: message.SenderID, Role: replyEvidenceRole(in.Task, message)})
		}
	}
	reply := &contracts.SyntheticReplyInput{Task: in.Task, History: history, BotName: in.BotName, ImageDescription: in.imageDescription, MentionNames: in.mentionNames}
	if in.syntheticMemories != nil || plan.SubjectResolution == domain.SubjectAmbiguous ||
		slices.ContainsFunc(plan.MemorySubjects, func(subject domain.MemorySubject) bool { return subject.UserID != in.Task.Message.SenderID }) {
		reply.Materials, reply.SelectedMemoryIDs = syntheticReplyMaterials(in, in.Task)
		return reply
	}
	if in.Policy.AllowMemoryRead && in.participant != nil && (plan.NeedsInformation("personal_memory") || plan.NeedsInformation("group_memory")) {
		participant := *in.participant
		participant.Memories = slices.DeleteFunc(slices.Clone(participant.Memories), func(item contracts.SyntheticMemory) bool {
			if item.Kind == "group" || item.Kind == "group_memory" {
				return !plan.NeedsInformation("group_memory")
			}
			return !plan.NeedsInformation("personal_memory")
		})
		reply.Participant = &participant
		reply.Materials, _ = agent.PlanReplyMaterials(in.Task)
		for i := range reply.Materials.Subjects {
			subject := &reply.Materials.Subjects[i]
			subject.Queried, subject.Outcome = true, agent.MaterialNoMatch
			for _, fact := range participant.Memories {
				group := fact.Kind == "group" || fact.Kind == "group_memory"
				if group != (subject.Source == agent.MaterialGroup) || len(subject.Values) >= 3 || !group && (fact.Kind != "preference" || subject.Category == memory.PreferenceLeisure) && !agent.MatchesMaterialCategory(subject.Category, fact.Kind) {
					continue
				}
				subject.Values = append(subject.Values, agent.ReplyMaterialValue{Category: fact.Kind, Value: fact.Value})
				subject.Outcome = agent.MaterialMatched
			}
		}
	}
	return reply
}

func syntheticReplyMaterials(in SyntheticParticipationInput, task domain.Task) (agent.ReplyMaterials, []string) {
	materials, _ := agent.PlanReplyMaterials(task)
	var selected []string
	for i := range materials.Subjects {
		subject := &materials.Subjects[i]
		name := in.subjectNames[subject.UserID]
		if name == "" {
			continue
		}
		if !in.Policy.AllowMemoryRead {
			subject.Outcome = agent.MaterialDenied
			continue
		}
		subject.Queried, subject.Outcome = true, agent.MaterialNoMatch
		for _, fact := range in.syntheticMemories {
			if fact.Subject != name || !memory.MatchesPreferenceScope(subject.Category, fact.Kind) {
				continue
			}
			self := subject.UserID == task.Message.SenderID
			visible := task.Kind == "group" && fact.Visibility == "conversation" ||
				self && (fact.Visibility == "self" || task.Kind == "private" && fact.Visibility == "private")
			if !visible {
				if subject.Outcome == agent.MaterialNoMatch {
					subject.Outcome = agent.MaterialDenied
				}
				continue
			}
			if len(subject.Values) >= 3 || slices.ContainsFunc(subject.Values, func(item agent.ReplyMaterialValue) bool {
				return item.Category == fact.Kind && item.Value == fact.Value
			}) {
				continue
			}
			subject.Outcome = agent.MaterialMatched
			subject.Values = append(subject.Values, agent.ReplyMaterialValue{Category: fact.Kind, Value: fact.Value})
			selected = append(selected, fact.ID)
		}
	}
	return materials, selected
}

// Window projects the fictional evidence through the same builder used by the live policy.
// Window 通过实时策略所用的窗口构建器投影虚构证据。
func (in SyntheticParticipationInput) Window() (RelationShadowInput, error) {
	window, err := buildRelationShadowInput(in.Input, in.turns, in.unplacedMentions)
	if err != nil {
		return RelationShadowInput{}, contracts.ErrInvalidSyntheticCase
	}
	if in.imageDescription != "" {
		window.CurrentImage = (&domain.IntentImageEvidence{Status: domain.IntentImageDescribed, Description: in.imageDescription}).ModelEvidence()
	}
	return window, nil
}

func syntheticMentionSegments(text string, ordered []string, mentions map[string]string, knownAliases map[string]bool) ([]ob.Segment, int) {
	if len(ordered) == 0 {
		return []ob.Segment{ob.Text(text)}, 0
	}
	remaining := make(map[string]int, len(ordered))
	for _, alias := range ordered {
		remaining[alias]++
	}
	var body []ob.Segment
	offset := 0
	for start := range len(text) {
		if text[start] != '@' || start < offset {
			continue
		}
		left, _ := utf8.DecodeLastRuneInString(text[:start])
		if left < utf8.RuneSelf && (unicode.IsLetter(left) || unicode.IsDigit(left) || left == '_' || left == '@') {
			continue
		}
		match := ""
		for alias := range knownAliases {
			if len(alias) > len(match) && strings.HasPrefix(text[start+1:], alias) {
				match = alias
			}
		}
		if remaining[match] == 0 {
			continue
		}
		end := start + 1 + len(match)
		next, _ := utf8.DecodeRuneInString(text[end:])
		// CJK prose may start immediately after a structured mention.
		// 中日韩正文可以直接跟在已知的结构化提及之后。
		cjk := unicode.In(next, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
		if end < len(text) && !cjk && (unicode.IsLetter(next) || unicode.IsNumber(next) || unicode.IsMark(next) || next == '_') {
			continue
		}
		if start > offset {
			body = append(body, ob.Text(text[offset:start]))
		}
		body = append(body, ob.Segment{Type: ob.SegAt, Data: map[string]string{"qq": mentions[match]}})
		remaining[match]--
		offset = start + 1 + len(match)
	}
	var segments []ob.Segment
	for _, alias := range ordered {
		if remaining[alias] > 0 {
			segments = append(segments, ob.Segment{Type: ob.SegAt, Data: map[string]string{"qq": mentions[alias]}})
			remaining[alias]--
		}
	}
	if offset < len(text) {
		body = append(body, ob.Text(text[offset:]))
	}
	return append(segments, body...), len(segments)
}

// WithParticipant attaches fictional background to the triggering speaker's projected alias.
// WithParticipant 将虚构背景绑定到触发消息发言者的投影别名。
func (in SyntheticParticipationInput) WithParticipant(window RelationShadowInput, req contracts.GroupParticipationRequest) contracts.GroupParticipationRequest {
	if !in.Policy.AllowMemoryRead || in.participant == nil {
		return req
	}
	for _, msg := range window.Messages {
		if msg.ID != window.TriggerID {
			continue
		}
		participant := &domain.ParticipantContext{
			Alias: msg.Sender, QQID: "1000000000",
			DisplayName: in.participant.DisplayName,
		}
		if window.ConversationKind != "group" {
			for _, fact := range in.participant.Memories {
				participant.Memories = append(participant.Memories, domain.ParticipantMemory{Kind: fact.Kind, Value: fact.Value})
			}
		}
		req.Participant, req.UsesParticipantContext, req.SpeakerBackgroundByAlias = participant, true, true
		break
	}
	return req
}

func (in SyntheticParticipationInput) alias(id int64) string {
	if id <= 0 || id > int64(len(in.aliases)) {
		return ""
	}
	return in.aliases[id-1]
}

func syntheticAliases(refs []string, aliases map[string]string) []string {
	var out []string
	for _, ref := range refs {
		if alias := aliases[ref]; alias != "" {
			out = append(out, alias)
		}
	}
	return out
}

func syntheticMentionRoles(roles map[string]domain.MentionRole, aliases map[string]string) map[string]domain.MentionRole {
	var names map[string]domain.MentionRole
	for alias, role := range roles {
		if name := aliases[alias]; name != "" {
			if names == nil {
				names = make(map[string]domain.MentionRole)
			}
			names[name] = role
		}
	}
	return names
}

func syntheticJudgment(d *domain.ParticipationDecision, aliases, subjectAliases map[string]string) *contracts.SyntheticJudgment {
	if d == nil {
		return nil
	}
	return &contracts.SyntheticJudgment{Addressee: d.Addressee, Relation: d.Relation, ResponseNeed: d.ResponseNeed,
		ReplyPath: string(d.ReplyPath), Control: d.Control, EvidenceMessageIDs: syntheticAliases(d.Refs, aliases),
		SubjectResolution: d.SubjectResolution, MemorySubjects: syntheticAliases(d.MemorySubjects, subjectAliases),
		MentionRoles: syntheticMentionRoles(d.MentionRoles, subjectAliases)}
}

func syntheticModelFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, contracts.ErrParticipationInvalidAnswer):
		return "invalid_answer"
	default:
		return "model_unavailable"
	}
}

func (s *syntheticPreview) ReplyPreview(ctx context.Context, sample contracts.SyntheticCase) (contracts.SyntheticReply, error) {
	in, err := PrepareSyntheticParticipation(sample, s.role, s.engine)
	if err != nil {
		return contracts.SyntheticReply{}, err
	}
	var reply *contracts.SyntheticReplyInput
	decision, err := s.evaluate(ctx, sample.ID, in, &reply)
	out := contracts.SyntheticReply{Decision: decision, Status: "silent", ToolLimit: syntheticToolLimit}
	if err != nil {
		return out, err
	}
	if decision.Status == "failed" {
		out.Status = "decision_failed"
		return out, nil
	}
	if decision.Outcome != string(domain.DecisionReply) {
		return out, nil
	}
	if s.generate == nil || reply == nil {
		return contracts.SyntheticReply{}, contracts.ErrSyntheticUnavailable
	}
	out.ReplyEvidence = &contracts.ReplyEvidence{HistoryAllowed: in.Policy.AllowHistoryRead, HistoryMessages: len(reply.History), MemoryAllowed: in.Policy.AllowMemoryRead}
	for _, message := range reply.History {
		if alias := in.alias(message.MessageID); alias != "" {
			out.ReplyEvidence.MessageAliases = append(out.ReplyEvidence.MessageAliases, alias)
		}
	}
	if reply.Participant != nil && len(reply.Materials.Subjects) == 0 {
		for _, item := range reply.Participant.Memories {
			if item.Kind == "group" || item.Kind == "group_memory" {
				out.ReplyEvidence.GroupMemoryHits++
			} else {
				out.ReplyEvidence.PersonalMemoryHits++
			}
		}
		out.ReplyEvidence.MemoryHits = len(reply.Participant.Memories)
		out.ReplyEvidence.MemoryBasis = "synthetic_input"
	}
	generated, err := s.generate(ctx, *reply)
	out.Generation = &generated.Call
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if errors.Is(err, access.ErrDenied) || errors.Is(err, access.ErrUnavailable) {
		return out, err
	}
	if err != nil || strings.TrimSpace(generated.Text) == "" {
		out.Status = "generation_failed"
		if out.Generation.Failure == "" {
			out.Generation.Failure = "empty_reply"
		}
		if err != nil {
			out.Generation.Failure = syntheticModelFailure(err)
		}
		return out, nil
	}
	if plan := reply.Task.ReplyPlan; plan != nil && plan.Participation == domain.ParticipationOptional && strings.Contains(generated.Text, "NAGI_SKIP") {
		return out, nil
	}
	out.Status, out.Text = "generated", strings.TrimSpace(generated.Text)
	out.ReplyEvidence.AnswerEvidenceSupport = "not_evaluated"
	out.ReplyEvidence.SelectedMemoryIDs = slices.Clone(reply.SelectedMemoryIDs)
	out.ReplyEvidence.SubjectMaterials = reply.Materials.Audit(out.Text, in.Task.Message.Text)
	for i, subject := range reply.Materials.Subjects {
		if name := in.subjectNames[subject.UserID]; name != "" {
			out.ReplyEvidence.SubjectMaterials[i].Alias = name
		}
	}
	if len(reply.Materials.Subjects) != 0 {
		out.ReplyEvidence.MemoryBasis = "synthetic_input"
		for _, row := range out.ReplyEvidence.SubjectMaterials {
			out.ReplyEvidence.MemoryQueried = out.ReplyEvidence.MemoryQueried || row.Queried
			out.ReplyEvidence.MemoryHits += row.Adopted
			if row.Source == agent.MaterialGroup {
				out.ReplyEvidence.GroupMemoryHits += row.Adopted
			} else {
				out.ReplyEvidence.PersonalMemoryHits += row.Adopted
			}
		}
	}
	return out, nil
}

func applySyntheticAudit(out *contracts.SyntheticDecision, audit domain.DialogueAudit, aliases map[string]string) {
	out.DecisionSource, out.FinalStage, out.ConversationState = audit.DecisionSource, audit.FinalStage, audit.ConversationState
	out.ResponseObligation, out.ObligationBlock = audit.ResponseObligation, audit.ObligationBlock
	out.ObligationRefs = syntheticAliases(audit.ObligationRefs, aliases)
	out.ReviewVeto = audit.ReviewVeto
	out.ReviewEvidence = syntheticAliases(audit.EvidenceRefs, aliases)
	if out.FirstCall != nil && audit.First == nil && out.FirstCall.Failure == "" {
		out.FirstCall.Failure = "invalid_answer"
	}
	if out.ReviewCall != nil && audit.ReviewStatus == "invalid_answer" && out.ReviewCall.Failure == "" {
		out.ReviewCall.Failure = "invalid_answer"
	}
}

// previewReviewError preserves permission failures through the optional review stage.
// previewReviewError 确保可选复核阶段的权限失败能继续返回调用方。
func previewReviewError(err error) error {
	if errors.Is(err, access.ErrDenied) || errors.Is(err, access.ErrUnavailable) {
		return errors.Join(ErrIntentBackgroundDenied, err)
	}
	return err
}
