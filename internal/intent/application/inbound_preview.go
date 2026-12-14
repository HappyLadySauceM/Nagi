package application

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

// InboundPreviewModels binds one read-only tool invocation to configured model routes.
// Each client must run the supplied guard around the outbound body write.
// InboundPreviewModels 将一次只读工具调用绑定到已配置模型路径。
// 每个客户端必须在写出请求体时使用传入的授权校验。
type InboundPreviewModels struct {
	CheckRole                          func(context.Context) error
	IntentModel, GenerationModel       string
	IntentProtocol, GenerationProtocol string
	BotName                            string
	Destination                        settings.IntentDestination
	Decide                             func(context.Context, contracts.GroupParticipationRequest, contracts.InboundDispatchGuard) ([]byte, access.Usage, error)
	Generate                           func(context.Context, contracts.InboundReplyInput, contracts.InboundDispatchGuard) (string, access.Usage, error)
	CheckGenerationRoute               func(context.Context) error
}

type InboundSemanticDisclosure struct {
	Principal     access.Principal
	Snapshot      contracts.InboundContext
	Destination   settings.IntentDestination
	MemorySources []int64
	WithMemory    bool
	GrantRevision int64
}

type InboundPreviewOptions struct {
	Source                 contracts.InboundPreviewSource
	Models                 func(context.Context, access.Scope) (InboundPreviewModels, error)
	ReplyMemory            func(context.Context, memory.ProfileRequest, int64, bool, bool) (memory.CoreSnapshot, error)
	Background             IntentBackground
	WithSemanticDisclosure func(context.Context, InboundSemanticDisclosure, func() error) error
}

type inboundPreview struct{ InboundPreviewOptions }

func NewInboundPreview(options InboundPreviewOptions) contracts.InboundPreview {
	return &inboundPreview{options}
}

func (s *inboundPreview) EvaluateInbound(ctx context.Context, principal access.Principal, call access.Call, tuple access.Scope, rowID int64, previewReply bool) (result contracts.InboundEvaluation, verify contracts.InboundRecheck, returnErr error) {
	started := time.Now()
	defer func() { result.LatencyMS = time.Since(started).Milliseconds() }()
	result.RowID = rowID
	var required = []access.Permission{access.RealInbound}
	if previewReply {
		required = append(required, access.GenerateReply, access.RealContextReply)
	}
	history := principal.Has(access.RealHistory)
	if history {
		required = append(required, access.RealHistory)
	}
	memoryAllowed := principal.Has(access.RealMemory)
	if memoryAllowed {
		required = append(required, access.RealMemory)
	}
	checkCall := func(ctx context.Context) error {
		return call.Check(ctx, required...)
	}
	if err := checkCall(ctx); err != nil {
		return result, nil, err
	}
	snapshot, err := s.Source.ReadInbound(ctx, tuple, rowID, history)
	if err != nil {
		return result, nil, err
	}
	in := snapshot.Input
	in.GroupParticipation = true
	checkSource := func(ctx context.Context) error {
		return s.Source.RecheckInbound(ctx, snapshot)
	}
	recheck := contracts.InboundRecheck(func(ctx context.Context) error {
		if err := checkSource(ctx); err != nil {
			return err
		}
		return checkCall(ctx)
	})
	if in.Policy.AllowProactive && s.Background.Scopes != nil {
		current, err := s.Background.Scopes.Resolve(ctx, tuple.BotID, scope.ScopeType(tuple.Kind), tuple.TargetID)
		if err != nil {
			return result, nil, err
		}
		if current.Version != in.Policy.Version || current.ProactiveVersion != in.Policy.ProactiveVersion || !current.Enabled || !current.AllowProactive {
			return result, nil, access.ErrDenied
		}
		in.Policy.EffectiveToolPermissions = map[string]bool{"qq.reply.current": current.PermissionGranted("qq.reply.current")}
	}
	meta := ParticipationMetadata(in)
	meta.Silenced = snapshot.Silenced
	if reason := domain.ParticipationTriggerReason(in, meta); reason != "" {
		result.Outcome, result.Reason, result.DecisionSource = string(domain.DecisionSilent), reason, "policy"
		return result, recheck, recheck(ctx)
	}
	if snapshot.Silenced {
		result.Outcome, result.Reason, result.DecisionSource = string(domain.DecisionSilent), domain.ReasonSilenced, "policy"
		return result, recheck, recheck(ctx)
	}
	if in.Policy.ReplyMode == scope.ModeMentionOnly {
		rule := domain.EvaluateParticipationRules(in, domain.Classification{}, meta)
		result.Outcome, result.Reason, result.DecisionSource = string(rule.Action), rule.ReasonCode, "policy"
		if !previewReply || rule.Action != domain.DecisionReply {
			return result, recheck, recheck(ctx)
		}
	}
	if s.Models == nil {
		return result, nil, access.ErrUnavailable
	}
	models, err := s.Models(ctx, tuple)
	if err != nil {
		return result, nil, err
	}
	if models.CheckRole != nil {
		original := recheck
		recheck = func(ctx context.Context) error {
			if err := original(ctx); err != nil {
				return err
			}
			return models.CheckRole(ctx)
		}
	}
	in.BotName = models.BotName
	in.CallIdentity = &domain.CallIdentity{BotID: tuple.BotID, CallName: models.BotName}
	var participation *domain.GroupParticipationResult
	if in.Policy.ReplyMode == scope.ModeIntentBased {
		recheck, err = s.evaluateSemantic(ctx, &result, in, snapshot, principal, models, recheck, memoryAllowed, &participation)
		if err != nil {
			return result, nil, err
		}
	}
	plan := domain.PlanReply(domain.Decision(result.Outcome), participation)
	result.ReplyPlan = contracts.ProjectReplyPlan(plan)
	if previewReply && result.Outcome == string(domain.DecisionReply) {
		in.Task.ReplyPlan, in.Task.ReplyPath = plan, plan.Path()
		if in.Policy.AllowHistoryRead {
			in.Recent = plannedReplyHistory(in.Task, in.Recent, participation, plan)
		} else {
			in.Recent = nil
		}
		recheck, err = s.generateInboundReply(ctx, &result, in, models, recheck, checkCall, memoryAllowed)
		if err != nil {
			return result, nil, err
		}
	}
	if previewReply && result.PreviewStatus == "" {
		result.PreviewStatus = "silent"
	}
	return result, recheck, recheck(ctx)
}

func (s *inboundPreview) evaluateSemantic(ctx context.Context, result *contracts.InboundEvaluation, in domain.Input, snapshot contracts.InboundContext, principal access.Principal, models InboundPreviewModels, recheck contracts.InboundRecheck, memory bool, participation **domain.GroupParticipationResult) (contracts.InboundRecheck, error) {
	fence, ok := s.Background.Grants.(settings.IntentDisclosureFence)
	if models.Decide == nil || !ok || s.WithSemanticDisclosure == nil {
		return nil, access.ErrUnavailable
	}
	dest := models.Destination
	task := in.Task
	_, reason := fence.IntentDisclosureRevision(ctx, task.BotID, task.TargetID, dest, false)
	if reason != "" {
		return nil, access.ErrDenied
	}
	window, err := BuildRelationShadowInput(in, snapshot.Turns)
	if err != nil {
		return nil, access.ErrDenied
	}
	var participant *domain.ParticipantContext
	var evidence *domain.BackgroundEvidence
	if memory && in.Policy.AllowMemoryRead && task.Kind == "group" {
		in.UseParticipantContext = true
		var background domain.SemanticBackground
		background, evidence = s.Background.PrepareParticipant(ctx, in, dest, window.Messages[len(window.Messages)-1].Sender)
		if background.Participant != nil {
			valid, err := s.Source.MemorySourcesCurrent(ctx, task, semanticMemorySourceIDs(evidence))
			if err != nil {
				return nil, err
			}
			participant = background.Participant
			filterSemanticMemories(participant, evidence, valid)
			result.MemoryHits = len(participant.Memories)
		}
	}
	withParticipant := participant != nil
	var revision int64
	if withParticipant {
		revision = evidence.Participant.GrantRevision
	}
	check := func(ctx context.Context) error {
		if err := recheck(ctx); err != nil {
			return err
		}
		current, reason := fence.IntentDisclosureRevision(ctx, task.BotID, task.TargetID, dest, withParticipant)
		if reason != "" || current != revision {
			return access.ErrDenied
		}
		if withParticipant {
			if err := s.checkSemanticMemorySources(ctx, task, evidence); err != nil {
				return err
			}
			actual, reason := s.Background.RestoreParticipant(ctx, in, dest, dest.Endpoint, evidence)
			if reason != "" || actual == nil || actual.Alias != participant.Alias || actual.QQID != participant.QQID || actual.DisplayName != participant.DisplayName ||
				!slices.Equal(actual.Memories, participant.Memories) {
				return access.ErrDenied
			}
		}
		return nil
	}
	disclosure := InboundSemanticDisclosure{
		Principal: principal, Snapshot: snapshot, Destination: dest, WithMemory: withParticipant, GrantRevision: revision,
	}
	if withParticipant {
		disclosure.MemorySources = semanticMemorySourceIDs(evidence)
	}
	guard := func(ctx context.Context, send func() error) error {
		if err := check(ctx); err != nil {
			return err
		}
		return s.WithSemanticDisclosure(ctx, disclosure, send)
	}
	decide := func(req contracts.GroupParticipationRequest, timeout time.Duration, slot **contracts.InboundModelCall) ([]byte, error) {
		started := time.Now()
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if withParticipant {
			req.Participant, req.UsesParticipantContext, req.SpeakerBackgroundByAlias = participant, true, true
		}
		if err := check(ctx); err != nil {
			return nil, err
		}
		raw, usage, err := models.Decide(ctx, req, guard)
		addInboundUsage(&result.Usage, usage)
		*slot = inboundModelCall(models.IntentModel, models.IntentProtocol, usage, started)
		return raw, err
	}
	answer, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
		return decide(GroupParticipationRequest(window), SyntheticFirstTimeout, &result.FirstCall)
	}, func(review ParticipationReview) ([]byte, error) {
		raw, err := decide(review.Request(), SyntheticReviewTimeout, &result.ReviewCall)
		return raw, previewReviewError(err)
	})
	if err != nil {
		return nil, err
	}
	rule := domain.EvaluateParticipationRules(in, answer, ParticipationMetadata(in))
	result.Outcome, result.Reason = string(rule.Action), rule.ReasonCode
	result.ConversationState, result.TurnKind = audit.ConversationState, audit.TurnKind
	result.First, result.Review, result.Final = audit.First, audit.Reviewed, audit.Final
	result.TurnRefs, result.EvidenceRefs, result.ConflictReasons = audit.TurnRefs, audit.EvidenceRefs, audit.ConflictReasons
	result.ReviewStatus, result.FinalStage = audit.ReviewStatus, audit.FinalStage
	result.DecisionSource, result.ResponseObligation, result.ObligationBlock = audit.DecisionSource, audit.ResponseObligation, audit.ObligationBlock
	result.ObligationRefs = audit.ObligationRefs
	*participation = answer.GroupParticipation
	if p := answer.GroupParticipation; p != nil {
		result.DialogueAction = contracts.ProjectDialogueAction(p)
		result.Target, result.ResponseNeed, result.Relation, result.ReplyPath = p.Addressee, p.ResponseNeed, p.Relation, string(p.ReplyPath)
	}
	return check, nil
}

func semanticMemorySourceIDs(evidence *domain.BackgroundEvidence) []int64 {
	var ids []int64
	for _, refs := range [][]domain.BackgroundMemoryRef{evidence.Participant.Profile, evidence.Participant.Core, evidence.Memories} {
		for _, ref := range refs {
			ids = append(ids, ref.SourceMessageID)
		}
	}
	return ids
}

func filterSemanticMemories(participant *domain.ParticipantContext, evidence *domain.BackgroundEvidence, valid map[int64]bool) {
	memories := participant.Memories
	var selected []domain.ParticipantMemory
	for _, proof := range []*[]domain.BackgroundMemoryRef{&evidence.Participant.Profile, &evidence.Participant.Core, &evidence.Memories} {
		var kept []domain.BackgroundMemoryRef
		for _, ref := range *proof {
			if valid[ref.SourceMessageID] {
				kept = append(kept, ref)
				selected = append(selected, memories[0])
			}
			memories = memories[1:]
		}
		*proof = kept
	}
	participant.Memories = selected
}

func (s *inboundPreview) checkSemanticMemorySources(ctx context.Context, task domain.Task, evidence *domain.BackgroundEvidence) error {
	ids := semanticMemorySourceIDs(evidence)
	valid, err := s.Source.MemorySourcesCurrent(ctx, task, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !valid[id] {
			return access.ErrDenied
		}
	}
	return nil
}

func (s *inboundPreview) generationParticipant(ctx context.Context, task domain.Task, plan *domain.ReplyPlan) (domain.ParticipantContext, memory.CoreSnapshot, error) {
	req := participantProfileRequest(task)
	participant := domain.ParticipantContext{Alias: "member_1", QQID: strconv.FormatInt(req.UserID, 10)}
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	snapshot, err := s.ReplyMemory(ctx, req, task.Message.RowID, plan.NeedsInformation("personal_memory"), plan.NeedsInformation("group_memory"))
	if err != nil {
		return participant, memory.CoreSnapshot{}, err
	}
	var ids []int64
	for _, item := range snapshot.Personal {
		ids = append(ids, item.SourceMessageID)
	}
	for _, item := range snapshot.Memories {
		ids = append(ids, item.SourceMessageID)
	}
	valid, err := s.Source.MemorySourcesCurrent(ctx, task, ids)
	if err != nil {
		return participant, memory.CoreSnapshot{}, err
	}
	snapshot.Personal = slices.DeleteFunc(snapshot.Personal, func(item memory.ProfileItem) bool {
		return !plan.NeedsInformation("personal_memory") || !valid[item.SourceMessageID] || item.Portable
	})
	snapshot.Memories = slices.DeleteFunc(snapshot.Memories, func(item memory.RecallItem) bool {
		requested := item.SubjectType == "user" && item.SubjectID == strconv.FormatInt(task.Message.SenderID, 10) && plan.NeedsInformation("personal_memory") ||
			item.SubjectType == "group" && task.Kind == "group" && item.SubjectID == strconv.FormatInt(task.TargetID, 10) && plan.NeedsInformation("group_memory")
		return !requested || !valid[item.SourceMessageID] || item.ConsentIdentity != "" || item.Memory.SourceConversationID != task.ConversationID
	})
	for _, item := range snapshot.Personal {
		evidence := participantMemory(item.Predicate, item.Value)
		evidence.EvidenceKind = item.EvidenceKind
		participant.Memories = append(participant.Memories, evidence)
	}
	for _, item := range snapshot.Memories {
		evidence := participantMemory(item.SubjectType, item.Content)
		evidence.EvidenceKind = string(item.Memory.EvidenceKind)
		participant.Memories = append(participant.Memories, evidence)
	}
	if task.Kind == "group" {
		participant.DisplayName = s.Background.participantDisplayName(ctx, req)
	}
	return participant, snapshot, nil
}

func (s *inboundPreview) generateInboundReply(ctx context.Context, result *contracts.InboundEvaluation, in domain.Input, models InboundPreviewModels, recheck, checkCall contracts.InboundRecheck, memoryAllowed bool) (contracts.InboundRecheck, error) {
	if models.Generate == nil || models.CheckGenerationRoute == nil {
		return nil, access.ErrUnavailable
	}
	var participant domain.ParticipantContext
	var data memory.CoreSnapshot
	plan := in.Task.ReplyPlan
	useMemory := memoryAllowed && in.Policy.AllowMemoryRead && s.ReplyMemory != nil &&
		(plan.NeedsInformation("personal_memory") || plan.NeedsInformation("group_memory"))
	result.ReplyEvidence = &contracts.ReplyEvidence{HistoryAllowed: in.Policy.AllowHistoryRead, HistoryMessages: len(in.Recent), MemoryAllowed: memoryAllowed && in.Policy.AllowMemoryRead, MemoryQueried: useMemory}
	if useMemory {
		var err error
		participant, data, err = s.generationParticipant(ctx, in.Task, plan)
		if err != nil {
			return nil, err
		}
	}
	check := func(ctx context.Context) error {
		if err := recheck(ctx); err != nil {
			return err
		}
		if useMemory {
			current, evidence, err := s.generationParticipant(ctx, in.Task, plan)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(participant, current) || !reflect.DeepEqual(data, evidence) {
				return access.ErrDenied
			}
		}
		return models.CheckGenerationRoute(ctx)
	}
	guard := func(ctx context.Context, send func() error) error {
		if err := check(ctx); err != nil {
			return err
		}
		if err := checkCall(ctx); err != nil {
			return err
		}
		return send()
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	input := prepareInboundReply(in)
	for _, message := range input.History {
		if message.MessageID != 0 {
			result.ReplyEvidence.MessageAliases = append(result.ReplyEvidence.MessageAliases, "m"+strconv.FormatInt(message.MessageID, 10))
		}
	}
	if useMemory {
		input.Participant = &participant
		result.ReplyEvidence.MemoryBasis = "scope_lookup"
		result.ReplyEvidence.PersonalMemoryHits = len(data.Personal)
		for _, item := range data.Memories {
			if item.SubjectType == "group" {
				result.ReplyEvidence.GroupMemoryHits++
			} else {
				result.ReplyEvidence.PersonalMemoryHits++
			}
		}
		result.GenerationMemoryHits = len(participant.Memories)
		result.ReplyEvidence.MemoryHits = result.GenerationMemoryHits
	}
	started := time.Now()
	text, usage, err := models.Generate(ctx, input, guard)
	result.Generation = inboundModelCall(models.GenerationModel, models.GenerationProtocol, usage, started)
	addInboundUsage(&result.Usage, usage)
	if err != nil {
		return nil, err
	}
	result.Reply, result.PreviewStatus = strings.TrimSpace(text), "generated"
	if result.Reply == "" {
		result.PreviewStatus = "generation_failed"
	} else {
		result.ReplyEvidence.AnswerEvidenceSupport = "not_evaluated"
	}
	return check, nil
}

func prepareInboundReply(in domain.Input) contracts.InboundReplyInput {
	input := contracts.InboundReplyInput{Task: in.Task, BotName: in.BotName}
	aliases := map[int64]int64{in.Task.BotID: 1, in.Task.Message.SenderID: 2}
	messageAliases := map[int64]int64{in.Task.Message.MessageID: 0}
	for i, msg := range in.Recent {
		if _, exists := messageAliases[msg.MessageID]; exists {
			messageAliases[msg.MessageID] = 0
		} else if msg.MessageID != 0 {
			messageAliases[msg.MessageID] = int64(i + 1)
		}
	}
	project := func(msg domain.Message) domain.Message {
		alias := aliases[msg.SenderID]
		projected := domain.Message{SenderID: alias, IsBot: alias == 1, Text: msg.Text, MessageID: messageAliases[msg.MessageID]}
		for _, segment := range msg.Segments {
			switch segment.Type {
			case ob.SegText:
				projected.Segments = append(projected.Segments, segment)
			case ob.SegReply:
				id, _ := strconv.ParseInt(segment.Data["id"], 10, 64)
				if mapped := messageAliases[id]; id != 0 && mapped != 0 {
					projected.Segments = append(projected.Segments, ob.Segment{Type: ob.SegReply, Data: map[string]string{"id": strconv.FormatInt(mapped, 10)}})
				}
			}
		}
		if strings.TrimSpace(ob.PlainText(projected.Segments)) == "" && msg.Text != "" {
			projected.Segments = append(projected.Segments, ob.Text(msg.Text))
		}
		return projected
	}
	for _, msg := range in.Recent {
		input.History = append(input.History, project(msg))
	}
	if plan := input.Task.ReplyPlan; plan != nil {
		projected := *plan
		projected.Binding = nil
		projected.TaskMaterials = nil
		projected.HistoryMaterials = nil
		for _, msg := range in.Recent {
			if id := messageAliases[msg.MessageID]; id != 0 {
				projected.HistoryMaterials = append(projected.HistoryMaterials, domain.ReplyMaterial{MessageID: id, SenderID: aliases[msg.SenderID], Role: replyEvidenceRole(in.Task, msg)})
			}
		}
		for _, ref := range plan.TaskMaterials {
			if id := messageAliases[ref.MessageID]; id != 0 {
				projected.TaskMaterials = append(projected.TaskMaterials, domain.ReplyMaterial{
					MessageID: id, SenderID: aliases[ref.SenderID], Role: ref.Role,
				})
			}
		}
		input.Task.ReplyPlan = &projected
	}
	input.Task.BotID, input.Task.TargetID, input.Task.ConversationID = 1, 2, ""
	input.Task.Message = project(in.Task.Message)
	input.Task.Segments = input.Task.Message.Segments
	return input
}

func inboundModelCall(name, protocol string, usage access.Usage, started time.Time) *contracts.InboundModelCall {
	return &contracts.InboundModelCall{Model: name, Protocol: protocol, Requests: usage.Requests, InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, LatencyMS: time.Since(started).Milliseconds()}
}

func addInboundUsage(total *access.Usage, usage access.Usage) {
	if usage.Requests <= 0 {
		return
	}
	merge := func(current, increment *int64) *int64 {
		if increment == nil || total.Requests > 0 && current == nil {
			return nil
		}
		sum := *increment
		if current != nil {
			sum += *current
		}
		return &sum
	}
	total.InputTokens = merge(total.InputTokens, usage.InputTokens)
	total.OutputTokens = merge(total.OutputTokens, usage.OutputTokens)
	total.Requests += usage.Requests
}
