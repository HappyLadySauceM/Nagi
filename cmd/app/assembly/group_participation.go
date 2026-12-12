package assembly

import (
	"bytes"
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
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

var errParticipationReplayChanged = errors.New("intent: participation replay input changed")

type groupParticipationModel interface {
	GroupParticipation(context.Context, intentcontracts.GroupParticipationRequest) ([]byte, intentdomain.SemanticUsage, error)
}

func (r *semanticRouter) decideGroupParticipation(ctx context.Context, decider intentapp.SemanticDecider, in intentdomain.Input, dest settingscontracts.IntentDestination) (intentdomain.Classification, error) {
	model, ok := decider.(groupParticipationModel)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	windowInput := in
	if in.FrozenParticipation != nil {
		if !ok {
			return intentdomain.Classification{BackgroundFailure: "participation_model_changed"}, nil
		}
		if reason := r.CheckGroupParticipationReplay(ctx, in); reason != "" {
			return intentdomain.Classification{BackgroundFailure: reason}, nil
		}
		window, _ := intentapp.RestoreParticipationWindow(in.FrozenParticipation)
		if len(in.FrozenParticipation.Images) > 0 {
			err := r.participationReplaySource(ctx, in, func(segments []ob.Segment) error {
				windowInput.Task.Segments = segments
				return nil
			})
			if err != nil {
				return intentdomain.Classification{BackgroundFailure: "participation_media_unavailable"}, nil
			}
		}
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
			return intentdomain.Unavailable("participation_input_unavailable", 0, 0), nil
		}
		read, active, readErr := r.relationSource(ctx, intentinfra.RelationShadowSource{
			BotID: in.Task.BotID, GroupID: in.Task.TargetID, ConversationID: in.Task.ConversationID,
			OwnerSenderID: in.Task.Message.SenderID, CurrentMessageRowID: in.Task.Message.RowID,
		}, intentapp.RelationShadowHistoryAge, intentapp.RelationShadowHistoryLimit+1)
		if errors.Is(readErr, intentinfra.ErrRelationShadowStale) {
			return intentdomain.Unavailable(intentdomain.ReasonParticipationTriggerStale, 0, 0), nil
		}
		if readErr != nil {
			return intentdomain.Unavailable("participation_history_unavailable", 0, 0), nil
		}
		windowInput.Recent = read.Recent
		return r.dispatchGroupParticipation(ctx, model, windowInput, dest, func() (intentapp.RelationShadowInput, error) {
			return intentapp.BuildRelationShadowInput(windowInput, active)
		})
	}
	return r.dispatchGroupParticipation(ctx, model, windowInput, dest, func() (intentapp.RelationShadowInput, error) {
		return intentapp.BuildRelationShadowInput(windowInput, nil)
	})
}

func (r *semanticRouter) participationReviewRoute(ctx context.Context, in intentdomain.Input, primary settingscontracts.IntentDestination) (*settingsdomain.ContinuationAdjudication, settingscontracts.IntentDestination, bool) {
	frozen := executionSettings(ctx, r.settings)
	cfg := frozen.ContinuationAdjudication
	if r.adjudication == nil || cfg == nil || !cfg.ParticipationReview || !cfg.Matches(in.Task.BotID, in.Task.Kind, in.Task.TargetID) {
		return cfg, settingscontracts.IntentDestination{}, false
	}
	first, dest, ok := settingsapp.ContinuationDestinations(frozen, *cfg)
	return cfg, dest, ok && first == primary && first != dest
}

func (r *semanticRouter) reviewGroupParticipation(ctx context.Context, in intentdomain.Input, window intentapp.RelationShadowInput, primary settingscontracts.IntentDestination) ([]byte, intentdomain.Classification, *intentdomain.ParticipationCall, error) {
	unavailable := intentapp.ErrGroupParticipationReviewUnavailable
	cfg, dest, ok := r.participationReviewRoute(ctx, in, primary)
	if !ok {
		return nil, intentdomain.Classification{}, nil, unavailable
	}
	frozen := executionSettings(ctx, r.settings)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resolved, err := r.adjudication.ResolveModel(settingsapp.WithModelCatalog(ctx, frozen.Models), "generation", cfg.BotID, "group", cfg.GroupID)
	if err != nil {
		return nil, intentdomain.Classification{}, nil, err
	}
	resolved.Profile.Model = cfg.Model
	var expected *intentdomain.ParticipationCall
	if in.FrozenParticipation != nil {
		expected = in.FrozenParticipation.Review
	}
	req := participationCallRequest(window, true, expected, nil)
	capture := captureParticipationCall(req, dest.Fingerprint, resolved.Profile.Protocol, resolved.Profile.Model)
	if in.FrozenParticipation != nil && !sameParticipationCall(expected, capture) {
		return nil, intentdomain.Classification{}, nil, errParticipationReplayChanged
	}
	background := intentapp.IntentBackground{Scopes: r.background.Scopes, Grants: r.adjudication.ContinuationDisclosure(*cfg, primary, dest)}

	in.ContinuationRepair = true
	var raw string
	result, err := background.Dispatch(ctx, in, dest, nil, func(run context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		guard := makeGuard(run)
		var usage intentdomain.SemanticUsage
		var callErr error
		raw, usage, callErr = requestContinuationRepair(intentinfra.WithRequestGuard(run, guard), r.transport, dest.Endpoint, resolved, req.SystemPrompt(), string(req.State))
		return intentdomain.Classification{Available: callErr == nil, Usage: usage}, account(0, guard, usage, callErr)
	})
	if !result.Available && err == nil {
		err = unavailable
	}
	captureParticipationResponse(&capture, req, []byte(raw))
	return []byte(raw), result, &capture, err
}

func (r *semanticRouter) dispatchGroupParticipation(ctx context.Context, model groupParticipationModel, in intentdomain.Input, dest settingscontracts.IntentDestination, build func() (intentapp.RelationShadowInput, error)) (intentdomain.Classification, error) {
	window, err := build()
	if err != nil {
		return intentdomain.Unavailable("participation_input_unavailable", 0, 0), nil
	}
	var reviewResult intentdomain.Classification
	background := r.background
	freeze := intentapp.FreezeParticipationWindow(window)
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
		if evidence.Participant != nil {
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
		if slices.ContainsFunc(in.Task.Segments, func(segment ob.Segment) bool { return segment.Type == ob.SegImage }) {
			if reason := background.CheckDispatch(runCtx, in, dest, dest.Endpoint, evidence); reason != "" {
				return intentdomain.Classification{BackgroundFailure: reason}, nil
			}
		}
		imageInput := in
		if in.FrozenParticipation != nil {
			imageInput.FixedBackground = false
		}
		images, err := intentinfra.CurrentIntentImages(runCtx, imageInput, r.currentImageReader)
		if err != nil {
			return intentdomain.Unavailable("participation_media_unavailable", 0, 0), err
		}
		var total intentdomain.SemanticUsage
		freeze.Images = intentapp.ParticipationImageRefs(images)
		frozen := in.FrozenParticipation
		if frozen != nil && !slices.Equal(frozen.Images, freeze.Images) {
			return intentdomain.Classification{BackgroundFailure: "participation_media_changed"}, nil
		}
		profile, _ := executionSettings(runCtx, r.settings).Models.Selected("intent", 0, "", 0)
		answer, err := intentapp.RunGroupParticipation(window, func(review bool) ([]byte, error) {
			callCtx := runCtx
			attempt := 0
			if review {
				if frozen != nil && frozen.Review == nil {
					return nil, errParticipationReplayChanged
				}
				if len(images) > 0 {
					return nil, intentapp.ErrGroupParticipationReviewUnavailable
				}
				config := executionSettings(runCtx, r.settings).ContinuationAdjudication
				if config != nil && config.BotID == in.Task.BotID && config.GroupID == in.Task.TargetID &&
					(!config.Enabled || !config.ParticipationReview) {
					return nil, intentapp.ErrGroupParticipationReviewUnavailable
				}
				if frozen == nil || frozen.Review.ModelFingerprint != dest.Fingerprint {
					raw, result, captured, err := r.reviewGroupParticipation(runCtx, in, window, dest)
					reviewResult = result
					freeze.Review = captured
					// A request attempted at the independent destination must not be
					// retried at the first model when its answer becomes unusable.
					if captured != nil || !errors.Is(err, intentapp.ErrGroupParticipationReviewUnavailable) {
						return raw, err
					}
					if frozen != nil {
						return nil, errParticipationReplayChanged
					}
					if config != nil && config.Matches(in.Task.BotID, in.Task.Kind, in.Task.TargetID) {
						return nil, intentapp.ErrGroupParticipationReviewUnavailable
					}
				}
				var cancel context.CancelFunc
				callCtx, cancel = context.WithTimeout(runCtx, 3*time.Second)
				defer cancel()
				attempt = 1
			}
			var expected *intentdomain.ParticipationCall
			if frozen != nil {
				expected = &frozen.First
				if review {
					expected = frozen.Review
				}
			}
			req := participationCallRequest(window, review, expected, in.Background.Participant)
			captured := captureParticipationCall(req, dest.Fingerprint, profile.Protocol, profile.Model)
			if frozen != nil && !sameParticipationCall(expected, captured) {
				return nil, errParticipationReplayChanged
			}
			req.CurrentImages = images
			guard := makeGuard(callCtx)
			raw, usage, err := model.GroupParticipation(intentinfra.WithRequestGuard(callCtx, guard), req)
			captureParticipationResponse(&captured, req, raw)
			if review {
				freeze.Review = &captured
			} else {
				freeze.First = captured
			}
			total.InputTokens += usage.InputTokens
			total.OutputTokens += usage.OutputTokens
			total.Responses += usage.Responses
			total.InputResponses += usage.InputResponses
			total.OutputResponses += usage.OutputResponses
			return raw, account(attempt, guard, usage, err)
		})
		answer.Usage = total
		if answer.GroupParticipation != nil {
			freeze.ReviewReason = answer.GroupParticipation.ReviewReason
			freeze.ReviewOutcome = answer.GroupParticipation.ReviewOutcome
			freeze.FinalRelation = answer.GroupParticipation.Relation
		}
		answer.ParticipationFreeze = freeze
		if errors.Is(err, errParticipationReplayChanged) || frozen != nil && err == nil && (frozen.Review == nil) != (freeze.Review == nil) {
			answer.Available = false
			answer.BackgroundFailure = "participation_replay_call_changed"
			return answer, nil
		}
		return answer, err
	})
	if answer.GroupParticipation != nil && in.Policy.AllowHistoryRead {
		for _, message := range in.Recent {
			if in.Task.QuotesMessage(message.MessageID) || slices.Contains(answer.GroupParticipation.EvidenceMessageIDs, message.MessageID) {
				answer.GroupParticipationHistory = append(answer.GroupParticipationHistory, message)
			}
		}
	}
	answer.ExternalRequests += reviewResult.ExternalRequests
	answer.UnknownRequests += reviewResult.UnknownRequests
	answer.Attempts = append(answer.Attempts, reviewResult.Attempts...)
	answer.Usage.InputTokens += reviewResult.Usage.InputTokens
	answer.Usage.OutputTokens += reviewResult.Usage.OutputTokens
	answer.Usage.Responses += reviewResult.Usage.Responses
	answer.Usage.InputResponses += reviewResult.Usage.InputResponses
	answer.Usage.OutputResponses += reviewResult.Usage.OutputResponses
	if in.FrozenParticipation != nil && reviewResult.BackgroundFailure != "" {
		answer.Available = false
		answer.BackgroundFailure = reviewResult.BackgroundFailure
	}
	if in.FrozenParticipation != nil && (errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) || !answer.Available && answer.BackgroundFailure == "") {
		answer.BackgroundFailure = "participation_replay_unusable"
		if errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
			answer.BackgroundFailure = "participation_replay_source_unavailable"
		}
	}
	if evidence.Participant != nil && in.FrozenParticipation == nil && errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
		answer.Available = false
		answer.BackgroundFailure = "participation_source_unavailable"
	}
	return answer, err
}

func participationCallRequest(window intentapp.RelationShadowInput, review bool, expected *intentdomain.ParticipationCall, participant *intentdomain.ParticipantContext) intentcontracts.GroupParticipationRequest {
	current := intentapp.GroupParticipationRequest(window, review)
	current.UsesParticipantContext = participant != nil
	current.Participant = participant
	if expected == nil || expected.RenderedPrompt == "" || len(current.Choices["addressee"]) == 0 {
		return current
	}
	var saved intentcontracts.GroupParticipationRequest
	if json.Unmarshal([]byte(expected.Request), &saved) != nil || saved.UsesParticipantContext != current.UsesParticipantContext || len(saved.Choices["relation"]) == 0 ||
		len(saved.Choices["addressee"]) != 0 || !bytes.Equal(saved.State, current.State) ||
		saved.TriggerID != current.TriggerID || !slices.Equal(saved.Refs, current.Refs) || len(saved.CurrentImages) != 0 {
		return current
	}
	// Reuse the original rendered contract only for a legacy replay with the same authorized state.
	// 只有已授权窗口一致的旧契约回放才复用原始渲染提示。
	saved.FrozenPrompt = expected.RenderedPrompt
	saved.Participant = participant
	return saved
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
		if key == "reply_path" && !req.WaitingForMaterial && value == "" {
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
	if !ok || r.participationReplaySource == nil {
		return "participation_replay_source_unavailable"
	}
	frozen := in.FrozenParticipation
	for _, m := range frozen.Messages {
		if m.Alias == window.TriggerID && (m.RowID != in.Task.Message.RowID || m.PlatformMessageID != in.Task.Message.MessageID || m.SenderID != in.Task.Message.SenderID) {
			return "participation_replay_source_unavailable"
		}
	}
	_, primary, err := r.resolveCurrent(ctx)
	if err != nil || primary.Fingerprint != frozen.First.ModelFingerprint {
		return "participation_model_changed"
	}
	if reason := r.background.CheckDispatch(ctx, in, primary, primary.Endpoint, nil); reason != "" {
		return reason
	}
	participant, reason := r.background.RestoreParticipant(ctx, in, primary, primary.Endpoint, in.FrozenBackground)
	if reason != "" {
		return reason
	}
	profile, _ := executionSettings(ctx, r.settings).Models.Selected("intent", 0, "", 0)
	first := captureParticipationCall(participationCallRequest(window, false, &frozen.First, participant), primary.Fingerprint, profile.Protocol, profile.Model)
	if !sameParticipationCall(&frozen.First, first) {
		return "participation_prompt_changed"
	}
	if frozen.Review != nil {
		dest, protocol, model := primary, profile.Protocol, profile.Model
		reviewParticipant := participant
		if frozen.Review.ModelFingerprint != primary.Fingerprint {
			cfg, review, ok := r.participationReviewRoute(ctx, in, primary)
			if !ok || review.Fingerprint != frozen.Review.ModelFingerprint {
				return "participation_review_model_changed"
			}
			background := intentapp.IntentBackground{Scopes: r.background.Scopes, Grants: r.adjudication.ContinuationDisclosure(*cfg, primary, review)}
			in.ContinuationRepair = true
			if reason := background.CheckDispatch(ctx, in, review, review.Endpoint, nil); reason != "" {
				return reason
			}
			dest, protocol, model = review, "openai", cfg.Model
			reviewParticipant = nil
		}
		captured := captureParticipationCall(participationCallRequest(window, true, frozen.Review, reviewParticipant), dest.Fingerprint, protocol, model)
		if !sameParticipationCall(frozen.Review, captured) {
			return "participation_review_prompt_changed"
		}
	}
	if err := r.participationReplaySource(ctx, in, func([]ob.Segment) error { return nil }); err != nil {
		return "participation_replay_source_unavailable"
	}
	return ""
}
