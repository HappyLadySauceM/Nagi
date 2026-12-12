package assembly

import (
	"context"
	"errors"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

func (r *semanticRouter) dispatch(ctx context.Context, decider intentapp.SemanticDecider, in intentdomain.Input, dest settingscontracts.IntentDestination, evidence *intentdomain.BackgroundEvidence) (intentdomain.Classification, error) {
	return r.background.Dispatch(ctx, in, dest, evidence, func(runCtx context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		guard := makeGuard(runCtx)
		answer, err := decider.Decide(intentinfra.WithRequestGuard(runCtx, guard), in)
		if accountErr := account(0, guard, answer.Usage, err); accountErr != nil {
			return answer, accountErr
		}
		// 单请求回放也必须携带预算尝试行，供 held 统计与审计。
		// Single-request replays still carry one budget attempt row for held
		// accounting and audit.
		if len(answer.Attempts) == 0 {
			row := intentdomain.SemanticAttempt{Outcome: "response_unusable", CostBasis: "unknown", ReservationHeld: true}
			if err == nil {
				row.Outcome = "sent"
			}
			if result, reserved := guard.SettledBudget(err == nil); reserved {
				budget := intentdomain.SemanticAttemptBudget(result)
				row.Budget = &budget
				row.ReservationHeld = budget.RequestHeld
			}
			answer.Attempts = append(answer.Attempts, row)
		}
		return answer, nil
	})
}

func (r *semanticRouter) WithSemanticResult(ctx context.Context, in intentdomain.Input, answer intentdomain.Classification, use func() error) (string, error) {
	_, dest, _ := r.resolve(ctx)
	if in.IntentImage == nil {
		in.IntentImage = answer.IntentImage
	}
	ctx = r.withIntentImageDisclosure(ctx, in)
	if in.FrozenParticipation != nil {
		if reason := r.CheckGroupParticipationReplay(ctx, in); reason != "" {
			return reason, nil
		}
		var reason string
		err := r.participationReplaySource(ctx, in, func([]ob.Segment) error {
			var err error
			reason, err = r.background.WithSemanticResult(ctx, in, answer, dest, use)
			return err
		})
		if errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
			return "participation_replay_source_unavailable", nil
		}
		return reason, err
	}
	if answer.Available && answer.BackgroundEvidence != nil && answer.BackgroundEvidence.Participant != nil && r.participationReplaySource != nil {
		if answer.ParticipationFreeze == nil {
			return "background_evidence_missing", nil
		}
		source := in
		source.FrozenParticipation = &intentdomain.GroupParticipationFreeze{Messages: answer.ParticipationFreeze.Messages}
		if err := r.participationReplaySource(ctx, source, func([]ob.Segment) error { return nil }); err != nil {
			if errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
				return "participation_source_unavailable", nil
			}
			return "", err
		}
	}
	if fence := intentcontracts.ReplyInputDisclosure(ctx); fence != nil && in.IntentImage != nil && in.IntentImage.Status == intentdomain.IntentImageDescribed {
		// Release the source read lock before the decision transaction locks the conversation.
		// 先释放来源读锁，再由决策事务锁定会话。
		err := fence(ctx, func() error { return nil })
		if errors.Is(err, intentinfra.ErrParticipationReplaySourceUnavailable) {
			return "intent_image_source_unavailable", nil
		}
		if err != nil {
			return "", err
		}
	}
	return r.background.WithSemanticResult(ctx, in, answer, dest, use)
}
