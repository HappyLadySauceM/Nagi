package assembly

import (
	"context"
	"errors"
	"slices"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

type groupParticipationModel interface {
	GroupParticipation(context.Context, intentcontracts.GroupParticipationRequest) ([]byte, intentdomain.SemanticUsage, error)
}

func (r *semanticRouter) decideGroupParticipation(ctx context.Context, decider intentapp.SemanticDecider, in intentdomain.Input, dest settingscontracts.IntentDestination) (intentdomain.Classification, error) {
	model, ok := decider.(groupParticipationModel)
	if !ok || in.FixedBackground || !in.Policy.StoreMessages || in.Policy.ReplyMode != "intent_based" {
		return intentdomain.Unavailable("participation_input_unavailable", 0, 0), nil
	}
	if !r.groupParticipationCurrent(in) {
		return intentdomain.Unavailable("participation_disabled", 0, 0), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	windowInput := in
	if in.Policy.AllowHistoryRead {
		if r.relationSource == nil {
			return intentdomain.Unavailable("participation_input_unavailable", 0, 0), nil
		}
		read, active, readErr := r.relationSource(ctx, intentinfra.RelationShadowSource{
			BotID: in.Task.BotID, GroupID: in.Task.TargetID, ConversationID: in.Task.ConversationID,
			OwnerSenderID: in.Task.Message.SenderID, CurrentMessageRowID: in.Task.Message.RowID,
		}, intentapp.RelationShadowHistoryAge, intentapp.RelationShadowHistoryLimit+1)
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

func (r *semanticRouter) reviewGroupParticipation(ctx context.Context, in intentdomain.Input, window intentapp.RelationShadowInput, primary settingscontracts.IntentDestination) ([]byte, intentdomain.Classification, error) {
	unavailable := intentapp.ErrGroupParticipationReviewUnavailable
	if r.adjudication == nil || !r.groupParticipationCurrent(in) {
		return nil, intentdomain.Classification{}, unavailable
	}
	frozen := executionSettings(ctx, r.settings)
	rollout, cfg := frozen.GroupParticipation, frozen.ContinuationAdjudication
	if rollout == nil || !rollout.IndependentReview || cfg == nil || !cfg.Matches(in.Task.BotID, in.Task.Kind, in.Task.TargetID) {
		return nil, intentdomain.Classification{}, unavailable
	}
	first, dest, ok := settingsapp.ContinuationDestinations(frozen, *cfg)
	if !ok || first != primary || first == dest {
		return nil, intentdomain.Classification{}, unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resolved, err := r.adjudication.ResolveModel(settingsapp.WithModelCatalog(ctx, frozen.Models), "generation", cfg.BotID, "group", cfg.GroupID)
	if err != nil {
		return nil, intentdomain.Classification{}, err
	}
	resolved.Profile.Model = cfg.Model
	req := intentapp.GroupParticipationRequest(window, true)
	background := intentapp.IntentBackground{Scopes: r.background.Scopes, Grants: r.adjudication.ContinuationDisclosure(*cfg, primary, dest)}
	background.AllowDispatch = func() bool {
		current := r.settings.Settings().GroupParticipation
		return current != nil && current.IndependentReview && r.groupParticipationCurrent(in)
	}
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
	return []byte(raw), result, err
}

func (r *semanticRouter) groupParticipationCurrent(in intentdomain.Input) bool {
	if r.settings == nil {
		return false
	}
	g := r.settings.Settings().GroupParticipation
	return g != nil && g.Matches(in.Task.BotID, in.Task.Kind, in.Task.TargetID) &&
		(g.Enabled && in.GroupParticipation || g.Shadow && in.GroupParticipationShadow)
}

func (r *semanticRouter) dispatchGroupParticipation(ctx context.Context, model groupParticipationModel, in intentdomain.Input, dest settingscontracts.IntentDestination, build func() (intentapp.RelationShadowInput, error)) (intentdomain.Classification, error) {
	window, err := build()
	if err != nil {
		return intentdomain.Unavailable("participation_input_unavailable", 0, 0), nil
	}
	evidence := &intentdomain.BackgroundEvidence{Version: intentapp.BackgroundVersion, Destination: dest.Fingerprint, MemoryOutcome: "not_allowed"}
	var reviewResult intentdomain.Classification
	background := r.background
	background.AllowDispatch = func() bool { return r.groupParticipationCurrent(in) }
	answer, err := background.Dispatch(ctx, in, dest, evidence, func(runCtx context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		var total intentdomain.SemanticUsage
		answer, err := intentapp.RunGroupParticipation(window, func(review bool) ([]byte, error) {
			if !r.groupParticipationCurrent(in) {
				return nil, errors.New("intent: group participation disabled")
			}
			if review {
				var raw []byte
				var err error
				raw, reviewResult, err = r.reviewGroupParticipation(runCtx, in, window, dest)
				return raw, err
			}
			guard := makeGuard(runCtx)
			raw, usage, err := model.GroupParticipation(intentinfra.WithRequestGuard(runCtx, guard), intentapp.GroupParticipationRequest(window, false))
			total.InputTokens += usage.InputTokens
			total.OutputTokens += usage.OutputTokens
			total.Responses += usage.Responses
			total.InputResponses += usage.InputResponses
			total.OutputResponses += usage.OutputResponses
			return raw, account(0, guard, usage, err)
		})
		answer.Usage = total
		return answer, err
	})
	if answer.GroupParticipation != nil && in.Policy.AllowHistoryRead {
		for _, message := range in.Recent {
			if slices.Contains(answer.GroupParticipation.EvidenceMessageIDs, message.MessageID) {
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
	return answer, err
}
