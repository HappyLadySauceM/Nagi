package application

import (
	"context"
	"slices"

	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

// ContinuationDestinations binds both models to the selected profiles in one snapshot.
// ContinuationDestinations 将两个模型同时绑定到同一快照选定的配置。
func ContinuationDestinations(s settingsdomain.Settings, c settingsdomain.ContinuationAdjudication) (primary, repair settingscontracts.IntentDestination, ok bool) {
	if !s.Intent.Enabled || !c.Matches(c.BotID, "group", c.GroupID) || c.PrimaryModel == "" || c.Model == "" || c.PrimaryModel == c.Model ||
		!slices.Contains(s.SemanticV3Groups, settingsdomain.SemanticV3Group{BotID: c.BotID, GroupID: c.GroupID}) {
		return primary, repair, false
	}
	first, verified := s.Models.Selected("intent", 0, "", 0)
	if !verified || first.Protocol != "jev" || first.Model != c.PrimaryModel {
		return primary, repair, false
	}
	generation, verified := s.Models.Selected("generation", c.BotID, "group", c.GroupID)
	if !verified || generation.Protocol != "openai" {
		return primary, repair, false
	}
	primary, err := IntentModelDestination(first)
	if err != nil {
		return primary, repair, false
	}
	generation.Model = c.Model
	repair, err = IntentModelDestination(generation)
	return primary, repair, err == nil
}

// ContinuationDisclosure rechecks the frozen routes against the durable settings at dispatch.
// ContinuationDisclosure 在发送时用持久设置重新检查已冻结的路由。
type ContinuationDisclosure struct {
	service *Service
	config  settingsdomain.ContinuationAdjudication
	primary settingscontracts.IntentDestination
	repair  settingscontracts.IntentDestination
}

func (s *Service) ContinuationDisclosure(c settingsdomain.ContinuationAdjudication, primary, repair settingscontracts.IntentDestination) ContinuationDisclosure {
	return ContinuationDisclosure{service: s, config: c, primary: primary, repair: repair}
}

func (g ContinuationDisclosure) allows(current settingsdomain.Settings, dest settingscontracts.IntentDestination) bool {
	if current.ContinuationAdjudication == nil || *current.ContinuationAdjudication != g.config || dest != g.repair {
		return false
	}
	primary, repair, ok := ContinuationDestinations(current, g.config)
	return ok && primary == g.primary && repair == g.repair
}

func (g ContinuationDisclosure) IntentMemoryRouteCurrent(ctx context.Context, dest settingscontracts.IntentDestination) bool {
	if g.service.repo == nil {
		return false
	}
	cur, found, err := g.service.repo.Load(ctx)
	return err == nil && found && g.allows(cur.Settings, dest)
}

func (g ContinuationDisclosure) MayDiscloseIntentMemory(context.Context, int64, int64, settingscontracts.IntentDestination, string) bool {
	return false
}

func (g ContinuationDisclosure) IntentDisclosureRevision(ctx context.Context, botID, groupID int64, dest settingscontracts.IntentDestination, memory bool) (int64, string) {
	if memory || !g.config.Matches(botID, "group", groupID) || !g.IntentMemoryRouteCurrent(ctx, dest) {
		return 0, "continuation_repair_denied"
	}
	return 0, ""
}

func (g ContinuationDisclosure) WithIntentDisclosure(ctx context.Context, botID, groupID int64, dest settingscontracts.IntentDestination, memory bool, _ int64, write func() error) (string, error) {
	locker, ok := g.service.repo.(interface {
		WithIntentSettings(context.Context, func(settingsdomain.Revision) error) error
	})
	if !ok || memory || !g.config.Matches(botID, "group", groupID) {
		return "continuation_repair_denied", nil
	}
	var reason string
	err := locker.WithIntentSettings(ctx, func(current settingsdomain.Revision) error {
		if !g.allows(current.Settings, dest) {
			reason = "continuation_repair_denied"
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return write()
	})
	return reason, err
}
