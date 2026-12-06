package assembly

import (
	"context"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func (r *semanticRouter) classifyReplyInput(ctx context.Context, task intentdomain.Task, prior []intentdomain.Message, update intentdomain.Message) (bool, intentdomain.ReplyPath, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	decider, dest, err := r.resolve(ctx)
	if err != nil {
		return false, "", nil
	}
	model, ok := decider.(groupParticipationModel)
	if !ok {
		return false, "", nil
	}
	policy, err := r.background.Scopes.Resolve(ctx, task.BotID, scope.ScopeType(task.Kind), task.TargetID)
	if err != nil {
		return false, "", err
	}
	if !policy.Enabled || !policy.StoreMessages || !policy.AllowHistoryRead || policy.ReplyMode != scope.ModeIntentBased {
		return false, "", intentcontracts.ErrReplyInputPolicyChanged
	}
	var accepted bool
	var path intentdomain.ReplyPath
	in := intentdomain.Input{Task: task, Policy: policy, GroupParticipation: true}
	decision, err := r.background.Dispatch(ctx, in, dest, nil, func(callCtx context.Context, guard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		var err error
		attempt := 0
		accepted, path, err = intentapp.ReviewReplyInput(task, prior, update, func(req intentcontracts.GroupParticipationRequest) ([]byte, error) {
			g := guard(callCtx)
			raw, usage, callErr := model.GroupParticipation(intentinfra.WithRequestGuard(callCtx, g), req)
			settleErr := account(attempt, g, usage, callErr)
			attempt++
			if settleErr != nil {
				return nil, settleErr
			}
			return raw, callErr
		})
		return intentdomain.Classification{Available: err == nil}, err
	})
	if err != nil || !decision.Available {
		return false, "", nil
	}
	return accepted, path, nil
}
