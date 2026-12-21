package application

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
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
	Window                             func(domain.Input, []contracts.InteractionSnapshot) (RelationShadowInput, error)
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

type InboundGenerationDisclosure struct {
	Principal     access.Principal
	Snapshot      contracts.InboundContext
	MemorySources []int64
	MemoryReads   []memory.ReadDependency
}

type InboundPreviewOptions struct {
	SharedMemory             memory.SharedPreferencePreviewReader
	WithGenerationDisclosure func(context.Context, InboundGenerationDisclosure, func() error) error
	Source                   contracts.InboundPreviewSource
	Models                   func(context.Context, access.Scope) (InboundPreviewModels, error)
	ReplyMemory              func(context.Context, memory.ProfileRequest, int64, bool, bool) (memory.CoreSnapshot, error)
	Background               IntentBackground
	WithSemanticDisclosure   func(context.Context, InboundSemanticDisclosure, func() error) error
}

type inboundPreview struct{ InboundPreviewOptions }

func NewInboundPreview(options InboundPreviewOptions) contracts.InboundPreview {
	return &inboundPreview{options}
}

func (s *inboundPreview) EvaluateInbound(ctx context.Context, principal access.Principal, call access.Call, tuple access.Scope, rowID int64, previewReply bool) (result contracts.InboundEvaluation, verify contracts.InboundRecheck, returnErr error) {
	started := time.Now()
	defer func() { result.LatencyMS = time.Since(started).Milliseconds() }()
	result.RowID, result.SubjectResolution = rowID, domain.SubjectNone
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
	var snapshot contracts.InboundContext
	var err error
	if quoted, ok := s.Source.(contracts.InboundQuoteAuthorSource); ok && history && memoryAllowed && tuple.Kind == "group" {
		snapshot, err = quoted.ReadInboundQuoteAuthors(ctx, tuple, rowID, history, inboundSubjectScopes(principal, tuple))
	} else {
		snapshot, err = s.Source.ReadInbound(ctx, tuple, rowID, history)
	}
	if err != nil {
		return result, nil, err
	}
	in := snapshot.Input
	if principal.RecordContent {
		result.RecordedInput = in.Task.Message.Text
	}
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
	var identityRefs []ParticipantRef
	if in.Policy.ReplyMode == scope.ModeIntentBased {
		meta = ParticipationMetadata(in)
		if meta.LocalReason != "" {
			cls := LocalAddressClassification(in, meta)
			rule := domain.EvaluateParticipationRules(in, cls, meta)
			result.Outcome, result.Reason, result.DecisionSource = string(rule.Action), rule.ReasonCode, "local_address"
			participation = cls.GroupParticipation
			projectInboundParticipation(&result, rule.Action, participation)
		} else {
			recheck, err = s.evaluateSemantic(ctx, &result, in, snapshot, principal, models, recheck, memoryAllowed, &participation, &identityRefs)
			if err != nil {
				return result, nil, err
			}
		}
	}
	plan := domain.PlanReply(domain.Decision(result.Outcome), participation)
	result.ReplyPlan = contracts.ProjectReplyPlan(plan)
	if previewReply && result.Outcome == string(domain.DecisionReply) {
		in.Task.ReplyPlan, in.Task.ReplyPath = plan, plan.Path()
		generationSource, identityInput := snapshot, in
		if quoted, ok := s.Source.(contracts.InboundQuoteAuthorSource); ok && history && !memoryAllowed &&
			in.Policy.AllowHistoryRead && tuple.Kind == "group" && slices.ContainsFunc(in.Task.Segments, func(segment ob.Segment) bool {
			return segment.Type == ob.SegReply
		}) {
			if authors := inboundSubjectScopes(principal, tuple); len(authors) != 0 {
				generationSource, err = quoted.ReadInboundQuoteAuthors(ctx, tuple, rowID, history, authors)
				if err != nil {
					return result, nil, err
				}
				identityInput.Recent = generationSource.Input.Recent
				semanticRecheck := recheck
				recheck = func(ctx context.Context) error {
					if err := semanticRecheck(ctx); err != nil {
						return err
					}
					return s.Source.RecheckInbound(ctx, generationSource)
				}
			}
		}
		identityRefs = generationIdentityRefs(identityInput, snapshot.Scope, principal, identityRefs)
		if in.Policy.AllowHistoryRead {
			in.Recent = plannedReplyHistory(in.Task, in.Recent, participation, plan)
			in.Recent = slices.DeleteFunc(in.Recent, func(message domain.Message) bool {
				return !message.IsSelf(in.Task.BotID) && message.SenderID != in.Task.Message.SenderID
			})
		} else {
			in.Recent = nil
		}
		recheck, err = s.generateInboundReply(ctx, &result, in, generationSource, principal, models, recheck, checkCall, memoryAllowed, identityRefs)
		if err != nil {
			return result, nil, err
		}
	}
	if previewReply && result.PreviewStatus == "" {
		result.PreviewStatus = "silent"
	}
	return result, recheck, recheck(ctx)
}

func (s *inboundPreview) evaluateSemantic(ctx context.Context, result *contracts.InboundEvaluation, in domain.Input, snapshot contracts.InboundContext, principal access.Principal, models InboundPreviewModels, recheck contracts.InboundRecheck, memory bool, participation **domain.GroupParticipationResult, identityRefs *[]ParticipantRef) (contracts.InboundRecheck, error) {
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
	build := models.Window
	if build == nil {
		build = BuildRelationShadowInput
	}
	window, err := build(in, snapshot.Turns)
	if err != nil {
		return nil, access.ErrDenied
	}
	allowed := inboundSubjectScopes(principal, snapshot.Scope)
	*identityRefs = slices.DeleteFunc(ParticipationIdentityRefs(window), func(ref ParticipantRef) bool {
		return ref.ID != task.Message.SenderID && !slices.Contains(allowed, ref.ID)
	})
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
	var identities []domain.ParticipantIdentity
	if withParticipant || task.HasPrivatePeer() {
		identities, err = s.Background.ReadIdentities(ctx, task, *identityRefs)
		if err != nil {
			return nil, access.ErrUnavailable
		}
	}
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
		if len(identities) != 0 && !s.Background.RecheckIdentities(ctx, task, identities) {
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
		req.SetIdentities(identities)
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
		if withParticipant && len(identities) > 0 && len(review.VerifiedContinuation) > 0 {
			extra := slices.DeleteFunc(slices.Clone(review.VerifiedContinuation), func(ref ParticipantRef) bool {
				return ref.ID != task.Message.SenderID && !slices.Contains(allowed, ref.ID)
			})
			refs := MergeParticipantRefs(*identityRefs, extra)
			current, err := s.Background.ReadIdentities(ctx, task, refs)
			if err == nil {
				identities = current
				*identityRefs = refs
			}
		}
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
	projectInboundParticipation(result, rule.Action, answer.GroupParticipation)
	return check, nil
}

func projectInboundParticipation(result *contracts.InboundEvaluation, action domain.Decision, p *domain.GroupParticipationResult) {
	if p != nil {
		result.DialogueAction = contracts.ProjectDialogueAction(p)
		if action == domain.DecisionReply && p.SubjectResolution != "" {
			result.SubjectResolution = p.SubjectResolution
		}
		result.MentionRoles = p.MentionRoles
		if action == domain.DecisionReply {
			for _, subject := range p.MemorySubjects {
				result.MemorySubjects = append(result.MemorySubjects, subject.Alias)
			}
		} else if result.Final != nil {
			final := *result.Final
			final.SubjectResolution, final.MemorySubjects = domain.SubjectNone, nil
			result.Final = &final
		}
		result.Target, result.ResponseNeed, result.Relation, result.ReplyPath = p.Addressee, p.ResponseNeed, p.Relation, string(p.ReplyPath)
	}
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
	// Historical previews cannot use an impression derived from later messages.
	// 历史预览不能使用之后的消息形成的印象。
	evidence.Participant.ImpressionVersion, evidence.Participant.ImpressionSources = "", ""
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

func inboundSubjectScopes(principal access.Principal, tuple access.Scope) []int64 {
	var allowed []int64
	for _, scope := range principal.Scopes {
		if scope.BotID == tuple.BotID && scope.Kind == tuple.Kind && scope.TargetID == tuple.TargetID && scope.SenderID != tuple.SenderID &&
			!slices.Contains(allowed, scope.SenderID) {
			allowed = append(allowed, scope.SenderID)
		}
	}
	slices.Sort(allowed)
	return allowed
}

func generationIdentityRefs(in domain.Input, tuple access.Scope, principal access.Principal, previous []ParticipantRef) []ParticipantRef {
	allowed := inboundSubjectScopes(principal, tuple)
	ids := domain.ReplyParticipantIDs(in.Task, in.Recent)
	// Use aliases from the semantic window where available, without reusing another person's alias.
	// 沿用语义窗口中的别名，并避免重用属于另一人的别名。
	var out []ParticipantRef
	next := 1
	for _, id := range ids {
		if id != tuple.SenderID && !slices.Contains(allowed, id) {
			continue
		}
		alias := ""
		if idx := slices.IndexFunc(previous, func(ref ParticipantRef) bool { return ref.ID == id }); idx >= 0 {
			alias = previous[idx].Alias
		} else if i := slices.IndexFunc(in.Task.ReplyPlan.MemorySubjects, func(subject domain.MemorySubject) bool {
			return subject.UserID == id && subject.Alias != "" &&
				!slices.ContainsFunc(previous, func(ref ParticipantRef) bool { return ref.Alias == subject.Alias })
		}); i >= 0 {
			alias = in.Task.ReplyPlan.MemorySubjects[i].Alias
		}
		for alias == "" || slices.ContainsFunc(out, func(ref ParticipantRef) bool { return ref.Alias == alias }) {
			candidate := "member_" + strconv.Itoa(next)
			next++
			if !slices.ContainsFunc(previous, func(ref ParticipantRef) bool { return ref.Alias == candidate }) {
				alias = candidate
			}
		}
		out = append(out, ParticipantRef{ID: id, Alias: alias, Source: domain.ReplyParticipantSource(in.Task, in.Recent, id)})
	}
	return out
}

func adoptInboundSpeakerMemory(materials *agent.ReplyMaterials, data memory.CoreSnapshot, speakerID int64) {
	for i := range materials.Subjects {
		item := &materials.Subjects[i]
		if item.Source != agent.MaterialSpeaker && item.Source != agent.MaterialGroup {
			continue
		}
		item.Queried, item.Outcome = true, agent.MaterialNoMatch
		add := func(category, value, evidence string) {
			if value != "" && len(item.Values) < 3 && !slices.ContainsFunc(item.Values, func(entry agent.ReplyMaterialValue) bool { return entry.Value == value }) {
				item.Values = append(item.Values, agent.ReplyMaterialValue{Category: category, Value: value, EvidenceKind: evidence})
				item.Outcome = agent.MaterialMatched
			}
		}
		if item.Source == agent.MaterialSpeaker {
			for _, fact := range data.Personal {
				if agent.MatchesMaterialCategory(item.Category, fact.Predicate) {
					add(fact.Predicate, fact.Value, fact.EvidenceKind)
				}
			}
		}
		for _, fact := range data.Memories {
			if item.Source == agent.MaterialGroup && fact.SubjectType == "group" {
				add(fact.SubjectType, fact.Content, string(fact.Memory.EvidenceKind))
			} else if item.Source == agent.MaterialSpeaker && fact.SubjectType == "user" && fact.SubjectID == strconv.FormatInt(speakerID, 10) &&
				(agent.MatchesMaterialCategory(item.Category, fact.Memory.Category)) {
				add(fact.Memory.Category, fact.Content, string(fact.Memory.EvidenceKind))
			}
		}
	}
}

func (s *inboundPreview) generateInboundReply(ctx context.Context, result *contracts.InboundEvaluation, in domain.Input, snapshot contracts.InboundContext, principal access.Principal, models InboundPreviewModels, recheck, checkCall contracts.InboundRecheck, memoryAllowed bool, identityRefs []ParticipantRef) (contracts.InboundRecheck, error) {
	if models.Generate == nil || models.CheckGenerationRoute == nil {
		return nil, access.ErrUnavailable
	}
	identities, err := s.Background.ReadIdentities(ctx, in.Task, identityRefs)
	if err != nil {
		return nil, access.ErrUnavailable
	}
	var participant domain.ParticipantContext
	var data memory.CoreSnapshot
	var shared memory.SharedPreferenceResult
	var adopted []memory.SharedPreference
	plan := in.Task.ReplyPlan
	materials, request := agent.PlanReplyMaterials(in.Task)
	allowed := inboundSubjectScopes(principal, snapshot.Scope)
	request.Subjects = slices.DeleteFunc(request.Subjects, func(subject memory.SharedPreferenceSubject) bool { return !slices.Contains(allowed, subject.UserID) })
	useMemory := memoryAllowed && in.Policy.AllowMemoryRead
	speakerPlan := *plan
	speakerPlan.InformationNeeds = slices.DeleteFunc(slices.Clone(plan.InformationNeeds), func(need string) bool {
		return need == "personal_memory" && !slices.ContainsFunc(materials.Subjects, func(subject agent.ReplySubjectMaterials) bool { return subject.Source == agent.MaterialSpeaker })
	})
	useSpeaker := useMemory && s.ReplyMemory != nil && (speakerPlan.NeedsInformation("personal_memory") || speakerPlan.NeedsInformation("group_memory"))
	useShared := useMemory && s.SharedMemory != nil && len(request.Subjects) > 0
	if useSpeaker {
		participant, data, err = s.generationParticipant(ctx, in.Task, &speakerPlan)
		if err != nil {
			return nil, err
		}
		adoptInboundSpeakerMemory(&materials, data, in.Task.Message.SenderID)
	}
	if useShared {
		shared, err = s.SharedMemory.PreviewSharedPreferences(ctx, request)
		if err != nil {
			return nil, err
		}
		adopted = materials.ApplySharedPreferences(shared)
	}
	for i := range materials.Subjects {
		entry := &materials.Subjects[i]
		if entry.Source == agent.MaterialSameGroup && (!useShared || !slices.Contains(allowed, entry.UserID)) {
			entry.Outcome, entry.Queried = agent.MaterialDenied, false
		}
	}
	if plan.NeedsInformation("personal_memory") && slices.ContainsFunc(materials.Subjects, func(subject agent.ReplySubjectMaterials) bool { return subject.Source == agent.MaterialSameGroup }) || plan.SubjectResolution == domain.SubjectAmbiguous {
		in.Recent = agent.BoundQuestionHistory(in.Task, in.Recent)
	}
	check := func(ctx context.Context) error {
		if err := recheck(ctx); err != nil {
			return err
		}
		if !s.Background.RecheckIdentities(ctx, in.Task, identities) {
			return access.ErrDenied
		}
		if useSpeaker {
			current, evidence, err := s.generationParticipant(ctx, in.Task, &speakerPlan)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(participant, current) || !reflect.DeepEqual(data, evidence) {
				return access.ErrDenied
			}
		}
		if useShared {
			current, err := s.SharedMemory.PreviewSharedPreferences(ctx, request)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(shared, current) {
				return access.ErrDenied
			}
		}
		return models.CheckGenerationRoute(ctx)
	}
	var sourceIDs []int64
	var reads []memory.ReadDependency
	for _, item := range adopted {
		index := slices.IndexFunc(request.Subjects, func(subject memory.SharedPreferenceSubject) bool {
			return subject.UserID == item.UserID && memory.MatchesPreferenceScope(subject.Category, item.Category)
		})
		if index < 0 {
			return nil, access.ErrDenied
		}
		reads = append(reads, memory.ReadDependency{ID: item.ID, SharedPreference: &memory.SharedPreferenceDependency{
			Subject: request.Subjects[index], FactVersion: item.FactVersion, SourceMessageID: item.SourceMessageID,
			AuthorizationEventID: item.AuthorizationEventID, VerificationVersion: item.VerificationVersion,
		}})
	}
	for _, item := range data.Personal {
		sourceIDs = append(sourceIDs, item.SourceMessageID)
		reads = append(reads, memory.ReadDependency{ID: item.ID, UpdatedAt: item.UpdatedAt, ProfileUserID: in.Task.Message.SenderID})
	}
	for _, item := range data.Memories {
		sourceIDs = append(sourceIDs, item.SourceMessageID)
		reads = append(reads, memory.ReadDependency{ID: item.MemoryID, UpdatedAt: item.UpdatedAt, SourceMessageID: item.SourceMessageID})
	}
	disclosure := InboundGenerationDisclosure{Principal: principal, Snapshot: snapshot, MemorySources: sourceIDs, MemoryReads: reads}
	guard := func(ctx context.Context, send func() error) error {
		if err := check(ctx); err != nil {
			return err
		}
		if err := checkCall(ctx); err != nil {
			return err
		}
		if s.WithGenerationDisclosure != nil {
			return s.WithGenerationDisclosure(ctx, disclosure, send)
		}
		if useShared {
			return access.ErrUnavailable
		}
		return send()
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	input := prepareInboundReply(in, slices.Clone(identities))
	input.Materials = materials
	if useSpeaker {
		// The shared formatter renders memory only from the grouped material.
		// 共享格式化器只从已经按主体分组的资料渲染记忆。
		identity := participant
		identity.Memories = nil
		identity.QQID = ""
		input.Participant = &identity
	}
	result.ReplyEvidence = &contracts.ReplyEvidence{HistoryAllowed: in.Policy.AllowHistoryRead, HistoryMessages: len(input.History),
		MemoryAllowed: useMemory, MemoryQueried: useSpeaker || useShared}
	if useSpeaker || useShared {
		result.ReplyEvidence.MemoryBasis = "scope_lookup"
	}
	for _, message := range input.History {
		if message.MessageID != 0 {
			result.ReplyEvidence.MessageAliases = append(result.ReplyEvidence.MessageAliases, "m"+strconv.FormatInt(message.MessageID, 10))
		}
	}
	started := time.Now()
	text, usage, err := models.Generate(ctx, input, guard)
	result.Generation = inboundModelCall(models.GenerationModel, models.GenerationProtocol, usage, started)
	addInboundUsage(&result.Usage, usage)
	if err != nil {
		return nil, err
	}
	restricted := []string{strconv.FormatInt(in.Task.BotID, 10), strconv.FormatInt(in.Task.TargetID, 10), strconv.FormatInt(in.Task.Message.SenderID, 10)}
	for _, subject := range plan.MemorySubjects {
		restricted = append(restricted, strconv.FormatInt(subject.UserID, 10))
	}
	for _, identity := range identities {
		restricted = append(restricted, identity.QQID)
	}
	for _, read := range reads {
		restricted = append(restricted, read.ID)
	}
	result.Reply, result.PreviewStatus = strings.TrimSpace(redactInboundIdentifiers(text, restricted)), "generated"
	result.ReplyEvidence.SubjectMaterials = materials.Audit(result.Reply, in.Task.Message.Text)
	for _, row := range result.ReplyEvidence.SubjectMaterials {
		if row.Source == agent.MaterialGroup {
			result.ReplyEvidence.GroupMemoryHits += row.Adopted
		} else {
			result.ReplyEvidence.PersonalMemoryHits += row.Adopted
		}
		result.ReplyEvidence.MemoryHits += row.Adopted
	}
	result.GenerationMemoryHits = result.ReplyEvidence.MemoryHits
	if result.Reply == "" {
		result.PreviewStatus = "generation_failed"
	} else {
		result.ReplyEvidence.AnswerEvidenceSupport = "not_evaluated"
	}
	return check, nil
}

func redactInboundIdentifiers(text string, identifiers []string) string {
	for _, id := range identifiers {
		if id == "" {
			continue
		}
		if strings.Contains(id, "-") {
			text = strings.ReplaceAll(text, id, "[已隐去]")
			continue
		}
		var result strings.Builder
		start := 0
		for i := 0; i < len(text); {
			if text[i] < '0' || text[i] > '9' {
				i++
				continue
			}
			end := i + 1
			for end < len(text) && text[end] >= '0' && text[end] <= '9' {
				end++
			}
			if text[i:end] == id {
				result.WriteString(text[start:i])
				result.WriteString("[已隐去]")
				start = end
			}
			i = end
		}
		if start > 0 {
			result.WriteString(text[start:])
			text = result.String()
		}
	}
	return text
}

func prepareInboundReply(in domain.Input, identities []domain.ParticipantIdentity) contracts.InboundReplyInput {
	input := contracts.InboundReplyInput{Task: in.Task, BotName: in.BotName, MentionNames: map[int64]string{}, Identities: identities}
	aliases := map[int64]int64{in.Task.BotID: 1, in.Task.Message.SenderID: 2}
	for i := range identities {
		identity := &identities[i]
		id, _ := strconv.ParseInt(identity.QQID, 10, 64)
		if aliases[id] == 0 {
			aliases[id] = int64(len(aliases) + 1)
		}
		identity.ProjectedUserID = aliases[id]
		input.MentionNames[aliases[id]] = identity.Alias
	}
	for _, person := range in.Task.ReplyPlan.MemorySubjects {
		if aliases[person.UserID] == 0 {
			aliases[person.UserID] = int64(len(aliases) + 1)
		}
		input.MentionNames[aliases[person.UserID]] = person.Alias
	}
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
			case ob.SegAt:
				id, _ := strconv.ParseInt(segment.Data["qq"], 10, 64)
				if alias := aliases[id]; alias != 0 {
					projected.Segments = append(projected.Segments, ob.At(ob.UserID(alias)))
				}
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
		projected.MemorySubjects = nil
		for _, subject := range plan.MemorySubjects {
			projected.MemorySubjects = append(projected.MemorySubjects, domain.MemorySubject{
				UserID: aliases[subject.UserID], Alias: subject.Alias, Role: subject.Role,
				Category: subject.Category, EvidenceKind: subject.EvidenceKind,
			})
		}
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
