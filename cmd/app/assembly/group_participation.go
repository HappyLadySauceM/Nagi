package assembly

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

var errParticipationReplayChanged = errors.New("intent: participation replay input changed")

const (
	dialogueFirstTimeout  = 8 * time.Second
	dialogueReviewTimeout = 2 * time.Second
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
		answer, err := r.dispatchGroupParticipation(ctx, model, windowInput, dest, func() (intentapp.RelationShadowInput, error) {
			return window, nil
		})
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
		readCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		read, active, readErr := r.relationSource(readCtx, intentinfra.RelationShadowSource{
			BotID: in.Task.BotID, Kind: in.Task.Kind, TargetID: in.Task.TargetID, ConversationID: in.Task.ConversationID,
			OwnerSenderID: in.Task.Message.SenderID, CurrentMessageRowID: in.Task.Message.RowID,
		}, intentapp.RelationShadowHistoryAge, intentapp.RelationShadowHistoryLimit+1)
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
		return r.dispatchGroupParticipation(ctx, model, windowInput, dest, func() (intentapp.RelationShadowInput, error) {
			return intentapp.BuildRelationShadowInput(windowInput, active)
		})
	}
	return r.dispatchGroupParticipation(ctx, model, windowInput, dest, func() (intentapp.RelationShadowInput, error) {
		return intentapp.BuildRelationShadowInput(windowInput, nil)
	})
}

func (r *semanticRouter) dispatchGroupParticipation(ctx context.Context, model groupParticipationModel, in intentdomain.Input, dest settingscontracts.IntentDestination, build func() (intentapp.RelationShadowInput, error)) (intentdomain.Classification, error) {
	window, err := build()
	if err != nil {
		return intentdomain.Classification{BackgroundFailure: "participation_source_unavailable"}, nil
	}
	if in.FrozenParticipation == nil {
		in.IntentImage, err = r.describeIntentImages(ctx, in)
		if err != nil {
			return intentdomain.Classification{IntentImage: in.IntentImage}, err
		}
	}
	if in.IntentImage != nil {
		window.CurrentImage = in.IntentImage.ModelEvidence()
	}
	ctx = r.withIntentImageDisclosure(ctx, in)
	background := r.background
	freeze := intentapp.FreezeParticipationWindow(window)
	if in.IntentImage != nil {
		freeze.Images = in.IntentImage.Images
	}
	if window.PendingRequestID != "" {
		freeze.PendingReplyInputJobID = in.PendingReplyInputJobID
	}
	var evidence *intentdomain.BackgroundEvidence
	if in.FrozenParticipation == nil {
		var alias string
		if r.participationReplaySource != nil {
			for _, message := range window.Messages {
				if message.ID == window.TriggerID {
					alias = message.Sender
					break
				}
			}
		}
		in.Background, evidence = background.PrepareParticipant(ctx, in, dest, alias)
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
	}
	answer, err := background.Dispatch(ctx, in, dest, evidence, func(runCtx context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		frozen := in.FrozenParticipation
		if frozen != nil && !slices.Equal(frozen.Images, freeze.Images) {
			return intentdomain.Classification{BackgroundFailure: "participation_media_changed"}, nil
		}
		protocol, modelName := model.ParticipationModelIdentity()
		var usage intentdomain.SemanticUsage
		var sourceReadErr error
		requestDeadline := time.Now().Add(dialogueFirstTimeout + dialogueReviewTimeout)
		send := func(stage int, req intentcontracts.GroupParticipationRequest, timeout time.Duration, expected *intentdomain.ParticipationCall) ([]byte, error) {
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
			raw, observed, callErr := model.GroupParticipation(intentinfra.WithRequestGuard(stageCtx, guard), req)
			if errors.Is(callErr, intentinfra.ErrParticipationReplaySourceUnavailable) {
				sourceReadErr = callErr
			}
			usage.InputTokens += observed.InputTokens
			usage.OutputTokens += observed.OutputTokens
			usage.Responses += observed.Responses
			usage.InputResponses += observed.InputResponses
			usage.OutputResponses += observed.OutputResponses
			captureParticipationResponse(&captured, req, raw)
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
		if protocol == "systemone" && (frozen == nil || frozen.Review != nil) {
			review = func(plan intentapp.ParticipationReview) ([]byte, error) {
				req := plan.Request()
				addParticipationContext(&req, in.Background.Participant)
				var expected *intentdomain.ParticipationCall
				if frozen != nil {
					expected = frozen.Review
				}
				raw, err := send(1, req, dialogueReviewTimeout, expected)
				replayChanged = errors.Is(err, errParticipationReplayChanged)
				return raw, err
			}
		}
		answer, audit, err := intentapp.RunDialogueParticipation(window, func() ([]byte, error) {
			return send(0, participationCallRequest(window, in.Background.Participant, frozen), dialogueFirstTimeout, expectedFirst)
		}, review)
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
			frozen != nil && protocol == "systemone" && (frozen.Review != nil) != (len(audit.ConflictReasons) > 0) {
			answer.Available = false
			answer.BackgroundFailure = "participation_replay_call_changed"
			return answer, nil
		}
		return answer, err
	})
	answer.IntentImage = in.IntentImage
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
	return answer, err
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
	raw, _ := json.Marshal(req)
	prompt := intentinfra.GroupParticipationPrompt(req, protocol)
	hash := sha256.Sum256([]byte(prompt))
	return intentdomain.ParticipationCall{Request: string(raw), RenderedPrompt: prompt, PromptHash: hex.EncodeToString(hash[:]), ModelFingerprint: destination, Protocol: protocol, Model: model}
}

// captureParticipationResponse keeps exact bounded classification fields along
// with the digest of responses that cannot safely be recorded as model evidence.
// captureParticipationResponse 保存有界的原始分类字段，无法安全记录的响应只保留摘要。
func captureParticipationResponse(call *intentdomain.ParticipationCall, req intentcontracts.GroupParticipationRequest, raw []byte) {
	if len(raw) == 0 {
		return
	}
	sum := sha256.Sum256(raw)
	call.ResponseHash = hex.EncodeToString(sum[:])
	var fields map[string]json.RawMessage
	if len(raw) > 4096 || json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return
	}
	for key, field := range fields {
		if key == "refs" {
			var refs []string
			if json.Unmarshal(field, &refs) != nil || len(refs) > 4 ||
				slices.ContainsFunc(refs, func(ref string) bool { return !slices.Contains(req.Refs, ref) }) {
				return
			}
			continue
		}
		var value string
		if json.Unmarshal(field, &value) != nil {
			return
		}
		if key == "reply_path" && value == "" {
			continue
		}
		if !slices.Contains(req.Choices[key], value) {
			return
		}
	}
	call.Response = string(raw)
}

func sameParticipationCall(expected *intentdomain.ParticipationCall, current intentdomain.ParticipationCall) bool {
	return expected != nil && expected.Request == current.Request && expected.RenderedPrompt == current.RenderedPrompt && expected.PromptHash == current.PromptHash &&
		expected.ModelFingerprint == current.ModelFingerprint && expected.Protocol == current.Protocol && expected.Model == current.Model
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
	first := captureParticipationCall(participationCallRequest(window, participant, frozen), primary.Fingerprint, protocol, modelName)
	if !sameParticipationCall(&frozen.First, first) {
		return "participation_prompt_changed"
	}
	if frozen.Review != nil {
		recorded, valid := intentapp.DecodeGroupParticipation(window, []byte(frozen.First.Response))
		if !valid || protocol != "systemone" {
			return "participation_prompt_changed"
		}
		plan := intentapp.PlanParticipationReview(window, recorded)
		if len(plan.Reasons) == 0 {
			return "participation_prompt_changed"
		}
		req := plan.Request()
		addParticipationContext(&req, participant)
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
