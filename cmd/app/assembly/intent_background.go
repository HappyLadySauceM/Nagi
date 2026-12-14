package assembly

import (
	"context"
	"errors"

	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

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
	if answer.Available && r.participationReplaySource != nil && (in.GroupParticipation && (in.Task.ClaimToken != "" || in.Policy.AllowHistoryRead) ||
		answer.BackgroundEvidence != nil && answer.BackgroundEvidence.Participant != nil) {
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
