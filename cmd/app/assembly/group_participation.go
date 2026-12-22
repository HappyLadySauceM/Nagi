package assembly

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"slices"
	"strconv"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

var errParticipationReplayChanged = errors.New("intent: participation replay input changed")

const (
	dialogueFirstTimeout  = 8 * time.Second
	dialogueReviewTimeout = 5 * time.Second
	dialogueTotalTimeout  = 10 * time.Second
)

type groupParticipationModel interface {
	GroupParticipation(context.Context, intentcontracts.GroupParticipationRequest) ([]byte, intentdomain.SemanticUsage, error)
	ParticipationModelIdentity() (protocol, model string)
}

func (r *semanticRouter) decideGroupParticipation(ctx context.Context, decider intentapp.SemanticDecider, in intentdomain.Input, dest settingscontracts.IntentDestination) (intentdomain.Classification, error) {
	model, ok := decider.(groupParticipationModel)
	windowInput := in
	if in.FrozenParticipation != nil {
		if !ok {
			return intentdomain.Classification{BackgroundFailure: "participation_model_changed"}, nil
		}
		if reason := r.CheckGroupParticipationReplay(ctx, in); reason != "" {
			return intentdomain.Classification{BackgroundFailure: reason}, nil
		}
		if reason := r.checkReplayImage(ctx, in, true); reason != "" {
			return intentdomain.Classification{BackgroundFailure: reason}, nil
		}
		window, _ := intentapp.RestoreParticipationWindow(in.FrozenParticipation)
		ctx = intentcontracts.WithReplyInputDisclosure(ctx, func(run context.Context, write func() error) error {
			return r.participationReplaySource(run, in, func([]ob.Segment) error { return write() })
		})
		answer, err := r.dispatchGroupParticipation(ctx, model, windowInput, dest, &window, nil, 0)
		if answer.Available {
			if reason := r.CheckGroupParticipationReplay(ctx, in); reason != "" {
				answer.Available = false
				answer.BackgroundFailure = reason
			}
		}
		return answer, err
	}
	if !ok || in.FixedBackground || !in.Policy.StoreMessages || in.Policy.ReplyMode != "intent_based" {
		return intentdomain.Unavailable("participation_input_unavailable", 0, 0), nil
	}
	if in.Policy.AllowHistoryRead {
		if r.relationSource == nil {
			return intentdomain.Classification{BackgroundFailure: "participation_source_unavailable"}, nil
		}
		limits := contextbudget.Default()
		if r.settings != nil {
			limits = executionSettings(ctx, r.settings).Context
		}
		budget, _ := limits.Intent(0, 0)
		if r.models != nil {
			resolved, err := r.models.ResolveModel(ctx, "intent", 0, "", 0)
			if err != nil {
				return intentdomain.Classification{}, err
			}
			budget, _ = limits.Intent(resolved.Profile.ContextWindow, resolved.Profile.MaxOutputTokens)
		}
		windowInput.ConversationTokens = budget
		readCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		age, rows := time.Duration(1<<63-1), min(65536, budget/16+1)
		if in.Task.Kind == "group" {
			age, rows = intentapp.GroupBackgroundAge, intentapp.GroupBackgroundLimit
		}
		read, active, readErr := r.relationSource(readCtx, intentinfra.RelationShadowSource{
			BotID: in.Task.BotID, Kind: in.Task.Kind, TargetID: in.Task.TargetID, ConversationID: in.Task.ConversationID,
			OwnerSenderID: in.Task.Message.SenderID, CurrentMessageRowID: in.Task.Message.RowID,
		}, age, rows)
		cancel()
		if errors.Is(readErr, intentinfra.ErrRelationShadowStale) {
			return intentdomain.Unavailable(intentdomain.ReasonParticipationTriggerStale, 0, 0), nil
		}
		if readErr != nil {
			return intentdomain.Classification{BackgroundFailure: "participation_source_unavailable"}, nil
		}
		windowInput.Recent = read.Recent
		if r.pendingReplyInputOrigin != nil && in.Task.ClaimToken != "" {
			origin, err := r.pendingReplyInputOrigin(ctx, in.Task)
			if err != nil {
				return intentdomain.Unavailable("participation_input_unavailable", 0, 0), err
			}
			if origin.JobID > 0 {
				windowInput.PendingReplyInputJobID = origin.JobID
				windowInput.PendingReplyInputRowID = origin.Message.RowID
				if !slices.ContainsFunc(windowInput.Recent, func(m intentdomain.Message) bool { return m.RowID == origin.Message.RowID }) {
					windowInput.Recent = append(slices.Clone(windowInput.Recent), origin.Message)
					slices.SortFunc(windowInput.Recent, func(a, b intentdomain.Message) int { return cmp.Compare(a.RowID, b.RowID) })
				}
			}
		}
		if in.Task.Kind == "private" && in.Policy.AllowMemoryRead && in.UseParticipantContext && in.Task.JobID > 0 {
			task := in.Task
			called, _ := intentdomain.NameCall(task.Message.Text, in.CallNames())
			early := called || in.MentionsBot()
			var quote, prior int64
			for _, m := range windowInput.Recent {
				if task.QuotesMessage(m.MessageID) {
					quote = m.RowID
					early = early || m.SenderID == task.BotID
				}
			}
			for _, a := range active {
				if !a.Expired && !a.Paused && !a.ConversationSuperseded && a.OwnerSenderID == task.Message.SenderID && len(a.CompletedTurns) > 0 {
					early = true
					turn := a.CompletedTurns[len(a.CompletedTurns)-1]
					if !turn.WithheldSharedReply && len(turn.MemorySubjects) == 1 && len(active) == 1 {
						prior = turn.MemorySubjects[0].UserID
					}
				}
			}
			if early {
				windowInput.TopicEarly = true
				memory.RecallTopics(ctx, r.background.Topics, memory.TopicQuery{ProfileRequest: memory.ProfileRequest{BotID: task.BotID, TargetID: task.TargetID, Kind: task.Kind, ConversationID: task.ConversationID, UserID: task.Message.SenderID, TriggerID: task.Message.RowID}, Stage: "intent", Quote: quote, Prior: prior})
			}
		}
		return r.dispatchGroupParticipation(ctx, model, windowInput, dest, nil, active, budget)
	}
	return r.dispatchGroupParticipation(ctx, model, windowInput, dest, nil, nil, 0)
}

func participationCost(req intentcontracts.GroupParticipationRequest, protocol, name string) (int, error) {
	state, err := req.ModelState()
	if err != nil {
		return 0, err
	}
	meter := contextbudget.For(name)
	return meter.Count(string(state)) + meter.Count(intentinfra.GroupParticipationPrompt(req, protocol)), nil
}

func (r *semanticRouter) dispatchGroupParticipation(ctx context.Context, model groupParticipationModel, in intentdomain.Input, dest settingscontracts.IntentDestination, restored *intentapp.RelationShadowInput, active []intentcontracts.InteractionSnapshot, limit int) (intentdomain.Classification, error) {
	var err error
	if in.FrozenParticipation == nil && intentapp.DeferGroupImage(in, active) {
		in.IntentImage = &intentdomain.IntentImageEvidence{Status: intentdomain.IntentImageDeferred}
	} else if in.FrozenParticipation == nil {
		in.IntentImage, err = r.describeIntentImages(ctx, in)
		if err != nil {
			return intentdomain.Classification{IntentImage: in.IntentImage}, err
		}
	}
	ctx = r.withIntentImageDisclosure(ctx, in)
	return r.participationAttempt(ctx, model, in, dest, restored, active, limit, nil)
}

func (r *semanticRouter) participationAttempt(ctx context.Context, model groupParticipationModel, in intentdomain.Input, dest settingscontracts.IntentDestination, restored *intentapp.RelationShadowInput, active []intentcontracts.InteractionSnapshot, limit int, previous *intentdomain.BackgroundParticipantEvidence) (intentdomain.Classification, error) {
	original, originalCtx := in, ctx
	var window intentapp.RelationShadowInput
	var err error
	shares := contextbudget.Default()
	if r.settings != nil {
		shares = executionSettings(ctx, r.settings).Context
	}
	background := r.background
	var evidence *intentdomain.BackgroundEvidence
	// Rebuild aliases and count the complete wire input after each history cut.
	// 每次裁剪后重新绑定别名，按包含身份和背景的完整请求计量。
	measure := func(window intentapp.RelationShadowInput) int {
		if in.IntentImage != nil {
			window.CurrentImage = in.IntentImage.ModelEvidence()
		}
		var alias string
		if r.participationReplaySource != nil {
			for _, message := range window.Messages {
				if message.ID == window.TriggerID {
					alias = message.Sender
					break
				}
			}
		}
		if evidence == nil || evidence.Participant != nil && evidence.Participant.Alias != alias {
			in.Background, evidence = background.PrepareParticipant(ctx, in, dest, alias)
			if limit > 0 {
				_, name := model.ParticipationModelIdentity()
				meter := contextbudget.For(name)
				fitParticipant(in.Background.Participant, evidence, shares, limit-meter.Count(in.Task.Message.Text), meter)
			}
		}
		privatePeer := background.ContactNickname != nil && in.Task.HasPrivatePeer() && in.Task.JobID > 0 && in.Task.ClaimToken != ""
		groupParticipants := background.MemberIdentities != nil && evidence.Participant != nil
		protocol, name := model.ParticipationModelIdentity()
		if r.participationReplaySource != nil && reviewParticipationProtocol(protocol) && (groupParticipants || privatePeer) {
			in.Background.Identities, _ = background.ReadIdentities(ctx, in.Task, intentapp.ParticipationIdentityRefs(window))
		}

		req := participationCallRequest(window, in.Background.Participant, nil)
		req.SetIdentities(in.Background.Identities)
		used, _ := participationCost(req, protocol, name)
		return used
	}
	switch {
	case restored != nil:
		window = *restored
	case limit > 0:
		if shares.IntentHistoryPercent == 0 {
			in.Recent = nil
		}
		window, err = intentapp.BudgetedWindow(in, active, limit, measure)
	default:
		window, err = intentapp.BuildRelationShadowInput(in, nil)
		if err == nil {
			measure(window)
		}
	}
	if err != nil {
		return intentdomain.Classification{BackgroundFailure: "participation_source_unavailable"}, nil
	}
	if in.IntentImage != nil {
		window.CurrentImage = in.IntentImage.ModelEvidence()
	}
	freeze := intentapp.FreezeParticipationWindow(window)
	if in.IntentImage != nil {
		freeze.Images = in.IntentImage.Images
	}
	if window.PendingRequestID != "" {
		freeze.PendingReplyInputJobID = in.PendingReplyInputJobID
	}
	if in.FrozenParticipation == nil {
		if r.participationReplaySource != nil && (in.Task.ClaimToken != "" || in.Policy.AllowHistoryRead || evidence.Participant != nil || window.PendingRequestID != "") {
			source := in
			source.FrozenParticipation = &intentdomain.GroupParticipationFreeze{Messages: freeze.Messages}
			ctx = intentcontracts.WithReplyInputDisclosure(ctx, func(run context.Context, write func() error) error {
				return r.participationReplaySource(run, source, func([]ob.Segment) error { return write() })
			})
		}
	} else {
		evidence = in.FrozenBackground
		if evidence == nil {
			evidence = &intentdomain.BackgroundEvidence{Version: intentapp.BackgroundVersion, Destination: dest.Fingerprint, MemoryOutcome: "not_allowed"}
		}
		var reason string
		in.Background.Participant, reason = background.RestoreParticipant(ctx, in, dest, dest.Endpoint, evidence)
		if reason != "" {
			return intentdomain.Classification{BackgroundFailure: reason}, nil
		}
		if usesFrozenIdentities(in.FrozenParticipation) {
			in.Background.Identities, reason = participationIdentities(ctx, background, in.Task, window, in.Background.Participant, nil)
			if reason != "" {
				return intentdomain.Classification{BackgroundFailure: reason}, nil
			}
		}
	}
	if previous != nil {
		if evidence.Participant == nil || evidence.Participant.GrantRevision != previous.GrantRevision {
			return intentdomain.Classification{BackgroundFailure: "background_disclosure_denied", IntentImage: in.IntentImage}, intentapp.ErrIntentBackgroundDenied
		}
		if evidence.Participant.ImpressionVersion == "" {
			return intentdomain.Classification{BackgroundFailure: "background_memory_unavailable", IntentImage: in.IntentImage}, intentapp.ErrIntentBackgroundDenied
		}
	}
	answer, err := background.Dispatch(ctx, in, dest, evidence, func(runCtx context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		frozen := in.FrozenParticipation
		if frozen != nil && !slices.Equal(frozen.Images, freeze.Images) {
			return intentdomain.Classification{BackgroundFailure: "participation_media_changed"}, nil
		}
		protocol, modelName := model.ParticipationModelIdentity()
		var usage intentdomain.SemanticUsage
		var sourceReadErr error
		var used, available [2]int
		var failure string
		requestDeadline := time.Now().Add(dialogueTotalTimeout)
		send := func(stage int, req intentcontracts.GroupParticipationRequest, modelWindow intentapp.RelationShadowInput, timeout time.Duration, expected *intentdomain.ParticipationCall) ([]byte, error) {
			captured := captureParticipationCall(req, dest.Fingerprint, protocol, modelName)
			if frozen != nil && !sameParticipationCall(expected, captured) {
				return nil, errParticipationReplayChanged
			}
			deadline := time.Now().Add(timeout)
			if requestDeadline.Before(deadline) {
				deadline = requestDeadline
			}
			stageCtx, cancel := context.WithDeadline(runCtx, deadline)
			defer cancel()
			guard := makeGuard(stageCtx)
			if len(req.Identities) > 0 {
				guard.VerifyIdentities = func(ctx context.Context) bool {
					return background.RecheckIdentities(ctx, in.Task, req.Identities)
				}
			}
			if r.settings != nil && r.models != nil {
				resolved, err := r.models.ResolveModel(stageCtx, "intent", 0, "", 0)
				if err != nil {
					return nil, err
				}
				profile := resolved.Profile
				available[stage], _ = executionSettings(stageCtx, r.settings).Context.Intent(profile.ContextWindow, profile.MaxOutputTokens)
				used[stage], err = participationCost(req, protocol, modelName)
				if err != nil {
					failure = "participation_input_invalid"
					return nil, err
				}
				if used[stage] > available[stage] {
					failure = "participation_budget_exceeded"
					return nil, errors.New("intent: context exceeds input budget")
				}
			}
			raw, observed, callErr := model.GroupParticipation(intentinfra.WithRequestGuard(stageCtx, guard), req)
			if errors.Is(callErr, intentinfra.ErrParticipationReplaySourceUnavailable) {
				sourceReadErr = callErr
			}
			usage.InputTokens += observed.InputTokens
			usage.OutputTokens += observed.OutputTokens
			usage.Responses += observed.Responses
			usage.InputResponses += observed.InputResponses
			usage.OutputResponses += observed.OutputResponses
			captureParticipationResponse(&captured, modelWindow, raw)
			if stage == 0 {
				freeze.First = captured
			} else {
				freeze.Review = &captured
			}
			return raw, account(stage, guard, observed, callErr)
		}
		var expectedFirst *intentdomain.ParticipationCall
		if frozen != nil {
			expectedFirst = &frozen.First
		}
		var replayChanged bool
		var review func(intentapp.ParticipationReview) ([]byte, error)
		if reviewParticipationProtocol(protocol) && (frozen == nil || frozen.Review != nil) {
			review = func(plan intentapp.ParticipationReview) ([]byte, error) {
				req := plan.Request()
				addParticipationContext(&req, in.Background.Participant)
				identities := in.Background.Identities
				if len(identities) > 0 && evidence.Participant != nil && len(plan.VerifiedContinuation) > 0 {
					if current, reason := participationIdentities(runCtx, background, in.Task, window, in.Background.Participant, plan.VerifiedContinuation); reason == "" {
						identities = current
					}
				}
				var expected *intentdomain.ParticipationCall
				if frozen != nil {
					expected = frozen.Review
				}
				if expected == nil || expected.IdentityContextHash != "" {
					req.SetIdentities(identities)
				}
				raw, err := send(1, req, plan.Window, dialogueReviewTimeout, expected)
				replayChanged = errors.Is(err, errParticipationReplayChanged)
				return raw, err
			}
		}
		answer, audit, err := intentapp.RunDialogueParticipation(window, func() ([]byte, error) {
			req := participationCallRequest(window, in.Background.Participant, frozen)
			if expectedFirst == nil || expectedFirst.IdentityContextHash != "" {
				req.SetIdentities(in.Background.Identities)
			}
			return send(0, req, window, dialogueFirstTimeout, expectedFirst)
		}, review)
		audit.InputUsed = used
		audit.InputLimit = available
		if err != nil && failure == "" {
			var status intentinfra.DecisionHTTPError
			var network interface{ Timeout() bool }
			switch {
			case errors.As(err, &status):
				failure = "participation_http_" + strconv.Itoa(int(status))
			case errors.Is(err, context.DeadlineExceeded):
				failure = "participation_timeout"
			case errors.As(err, &network):
				failure = "participation_connection_failed"
			}
		}
		if failure != "" {
			answer.FailureCode = failure
		}
		answer.Usage = usage
		freeze.Dialogue = &audit
		if answer.GroupParticipation != nil {
			freeze.FinalRelation = answer.GroupParticipation.Relation
		}
		answer.ParticipationFreeze = freeze
		if sourceReadErr != nil {
			return answer, sourceReadErr
		}
		if errors.Is(err, errParticipationReplayChanged) || replayChanged ||
			frozen != nil && reviewParticipationProtocol(protocol) && (frozen.Review != nil) != (len(audit.ConflictReasons) > 0) {
			answer.Available = false
			answer.BackgroundFailure = "participation_replay_call_changed"
			return answer, nil
		}
		return answer, err
	})
	// Rebuild the live request once, only before any possible model write.
	// 仅在确认尚未向意图模型写入时，重新装配一次实时请求。
	if previous == nil && restored == nil && !in.FixedBackground && in.FrozenParticipation == nil &&
		answer.BackgroundFailure == "background_impression_changed" && answer.ExternalRequests == 0 &&
		answer.UnknownRequests == 0 && evidence != nil && evidence.Participant != nil && ctx.Err() == nil {
		return r.participationAttempt(originalCtx, model, original, dest, restored, active, limit, evidence.Participant)
	}
	answer.IntentImage = in.IntentImage
	if answer.Available {
		intentapp.KeepImageReaction(in, window, answer.GroupParticipation)
	}
	if freeze.Dialogue != nil {
		freeze.Dialogue.SemanticRequests = answer.ExternalRequests
		freeze.Dialogue.SemanticUnknown = answer.UnknownRequests
		if in.IntentImage != nil && in.FrozenParticipation == nil {
			freeze.Dialogue.ImageRequests = in.IntentImage.Requests
			freeze.Dialogue.ImageUnknown = in.IntentImage.UnknownRequests
		}
		answer.ParticipationFreeze = freeze
	}
	if answer.GroupParticipation != nil && in.Policy.AllowHistoryRead {
		for _, message := range in.Recent {
			if in.Task.QuotesMessage(message.MessageID) || slices.Contains(answer.GroupParticipation.EvidenceMessageIDs, message.MessageID) {
				answer.GroupParticipationHistory = append(answer.GroupParticipationHistory, message)
			}
		}
	}
	if in.FrozenParticipation != nil && (errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) || !answer.Available && answer.BackgroundFailure == "") {
		answer.BackgroundFailure = "participation_replay_unusable"
		if errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
			answer.BackgroundFailure = "participation_replay_source_unavailable"
		}
	}
	if in.FrozenParticipation == nil && errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
		answer.Available = false
		answer.BackgroundFailure = "participation_source_unavailable"
	}
	if freeze.Dialogue != nil {
		switch {
		case answer.BackgroundFailure != "":
			freeze.Dialogue.Final = nil
			freeze.Dialogue.BindingKind = ""
			freeze.Dialogue.FinalStage = "discarded"
			freeze.Dialogue.DecisionSource = "discarded"
			freeze.Dialogue.FailureReason = answer.BackgroundFailure
		case !answer.Available:
			freeze.Dialogue.FailureReason = answer.FailureCode
		}
	}
	if !usesFrozenIdentities(freeze) {
		freeze.MentionSpans = nil
	}
	return answer, err
}

func usesFrozenIdentities(freeze *intentdomain.GroupParticipationFreeze) bool {
	return freeze.First.IdentityContextHash != "" || freeze.Review != nil && freeze.Review.IdentityContextHash != ""
}

func participationIdentities(ctx context.Context, background intentapp.IntentBackground, task intentdomain.Task,
	window intentapp.RelationShadowInput, participant *intentdomain.ParticipantContext, extra []intentapp.ParticipantRef,
) ([]intentdomain.ParticipantIdentity, string) {
	if participant == nil && !task.HasPrivatePeer() {
		return nil, "background_disclosure_denied"
	}
	refs := intentapp.MergeParticipantRefs(intentapp.ParticipationIdentityRefs(window), extra)
	current, err := background.ReadIdentities(ctx, task, refs)
	if err != nil || len(current) == 0 {
		return nil, "participation_replay_identity_unavailable"
	}
	return current, ""
}

func participationCallRequest(window intentapp.RelationShadowInput, participant *intentdomain.ParticipantContext, frozen *intentdomain.GroupParticipationFreeze) intentcontracts.GroupParticipationRequest {
	req := intentapp.GroupParticipationRequest(window)
	addParticipationContext(&req, participant)
	if frozen != nil && (req.LeadingNameCall || req.SpeakerBackgroundByAlias) {
		var recorded struct{ LeadingNameCall, SpeakerBackgroundByAlias bool }
		if json.Unmarshal([]byte(frozen.First.Request), &recorded) == nil {
			req.LeadingNameCall = req.LeadingNameCall && recorded.LeadingNameCall
			req.SpeakerBackgroundByAlias = req.SpeakerBackgroundByAlias && recorded.SpeakerBackgroundByAlias
		}
	}
	return req
}

func addParticipationContext(req *intentcontracts.GroupParticipationRequest, participant *intentdomain.ParticipantContext) {
	req.SpeakerBackgroundByAlias = participant != nil
	req.UsesParticipantContext = participant != nil
	req.Participant = participant
}

func captureParticipationCall(req intentcontracts.GroupParticipationRequest, destination, protocol, model string) intentdomain.ParticipationCall {
	var identityHash string
	if len(req.Identities) > 0 {
		state, err := req.ModelState()
		if err == nil {
			identityHash = intentdomain.PromptTextHash(string(state))
		}
	}
	req.Identities = nil
	raw, _ := json.Marshal(req)
	prompt, questions, options := intentinfra.ParticipationPromptStats(req, protocol)
	hash := sha256.Sum256([]byte(prompt))
	return intentdomain.ParticipationCall{QuestionCount: questions, OptionCount: options, Request: string(raw), RenderedPrompt: prompt, PromptHash: hex.EncodeToString(hash[:]), ModelFingerprint: destination, Protocol: protocol, Model: model,
		IdentityContextHash: identityHash}
}

// captureParticipationResponse keeps exact bounded classification fields along
// with the digest of responses that cannot safely be recorded as model evidence.
// captureParticipationResponse 保存有界的原始分类字段，无法安全记录的响应只保留摘要。
func captureParticipationResponse(call *intentdomain.ParticipationCall, window intentapp.RelationShadowInput, raw []byte) {
	if len(raw) == 0 {
		return
	}
	sum := sha256.Sum256(raw)
	call.ResponseHash = hex.EncodeToString(sum[:])
	if len(raw) > 4096 {
		return
	}
	if _, valid := intentapp.DecodeGroupParticipation(window, raw); valid {
		call.Response = string(raw)
	}
}

func sameParticipationCall(expected *intentdomain.ParticipationCall, current intentdomain.ParticipationCall) bool {
	return expected != nil && expected.Request == current.Request && expected.RenderedPrompt == current.RenderedPrompt && expected.PromptHash == current.PromptHash &&
		expected.ModelFingerprint == current.ModelFingerprint && expected.Protocol == current.Protocol && expected.Model == current.Model &&
		expected.IdentityContextHash == current.IdentityContextHash
}

func (r *semanticRouter) CheckGroupParticipationReplay(ctx context.Context, in intentdomain.Input) string {
	window, ok := intentapp.RestoreParticipationWindow(in.FrozenParticipation)
	if !ok || r.participationReplaySource == nil || window.ConversationKind != in.Task.Kind ||
		window.HistoryAllowed != in.Policy.AllowHistoryRead ||
		!window.HistoryAllowed && (len(window.Messages) != 1 || len(window.Interactions)+len(window.RecentExpired) != 0 || window.PendingRequestID != "") {
		return "participation_replay_source_unavailable"
	}
	frozen := in.FrozenParticipation
	if reason := r.checkReplayImage(ctx, in, false); reason != "" {
		return reason
	}
	if in.IntentImage != nil {
		window.CurrentImage = in.IntentImage.ModelEvidence()
	}
	for _, m := range frozen.Messages {
		if m.Alias == window.TriggerID && (m.RowID != in.Task.Message.RowID || m.PlatformMessageID != in.Task.Message.MessageID || m.SenderID != in.Task.Message.SenderID) {
			return "participation_replay_source_unavailable"
		}
	}
	resolved, primary, err := r.resolveCurrent(ctx)
	model, matches := resolved.(groupParticipationModel)
	if err != nil || !matches || primary.Fingerprint != frozen.First.ModelFingerprint {
		return "participation_model_changed"
	}
	if reason := r.background.CheckDispatch(ctx, in, primary, primary.Endpoint, nil); reason != "" {
		return reason
	}
	participant, reason := r.background.RestoreParticipant(ctx, in, primary, primary.Endpoint, in.FrozenBackground)
	if reason != "" {
		return reason
	}
	protocol, modelName := model.ParticipationModelIdentity()
	req := participationCallRequest(window, participant, frozen)
	if frozen.First.IdentityContextHash != "" {
		current, reason := participationIdentities(ctx, r.background, in.Task, window, participant, nil)
		if reason != "" {
			return reason
		}
		req.SetIdentities(current)
	}
	first := captureParticipationCall(req, primary.Fingerprint, protocol, modelName)
	if !sameParticipationCall(&frozen.First, first) {
		return "participation_prompt_changed"
	}
	if frozen.Review != nil {
		recorded, valid := intentapp.DecodeGroupParticipation(window, []byte(frozen.First.Response))
		if !valid || !reviewParticipationProtocol(protocol) {
			return "participation_prompt_changed"
		}
		plan := intentapp.PlanParticipationReview(window, recorded)
		if len(plan.Reasons) == 0 {
			return "participation_prompt_changed"
		}
		req := plan.Request()
		addParticipationContext(&req, participant)
		if frozen.Review.IdentityContextHash != "" {
			current, reason := participationIdentities(ctx, r.background, in.Task, window, participant, plan.VerifiedContinuation)
			if reason != "" {
				return reason
			}
			req.SetIdentities(current)
		}
		review := captureParticipationCall(req, primary.Fingerprint, protocol, modelName)
		if !sameParticipationCall(frozen.Review, review) {
			return "participation_prompt_changed"
		}
	}
	if err := r.participationReplaySource(ctx, in, func([]ob.Segment) error { return nil }); err != nil {
		return "participation_replay_source_unavailable"
	}
	return ""
}

func reviewParticipationProtocol(protocol string) bool {
	return protocol == "systemone" || protocol == modelhttp.OpenAIDecisionsProtocol
}
