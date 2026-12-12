package application

import (
	"context"

	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

type intentImageDisclosure struct{ service *Service }

// IntentImageDisclosure checks the independent image route under the settings fence.
// IntentImageDisclosure 在设置锁内核对独立图片目的地。
func (s *Service) IntentImageDisclosure() settingscontracts.IntentMemoryDisclosure {
	return intentImageDisclosure{service: s}
}

func currentImageDestination(s settingsdomain.Settings, dest settingscontracts.IntentDestination) bool {
	current, ok := selectedImageDestination(s)
	return ok && current == dest
}

func selectedImageDestination(s settingsdomain.Settings) (settingscontracts.IntentDestination, bool) {
	p, ok := s.Models.Selected(models.IntentImageDefault, 0, "", 0)
	if !ok || !s.Intent.Enabled {
		return settingscontracts.IntentDestination{}, false
	}
	current, err := IntentModelDestination(p)
	return current, err == nil
}

func checkIntentImageDestination(ctx context.Context, stored settingsdomain.Settings) string {
	if expected := settingscontracts.IntentImageDestination(ctx); expected != "" {
		current, ok := selectedImageDestination(stored)
		if !ok || current.Fingerprint != expected {
			return "image_destination_changed"
		}
	}
	return ""
}

func (d intentImageDisclosure) IntentMemoryRouteCurrent(ctx context.Context, dest settingscontracts.IntentDestination) bool {
	if d.service.repo == nil {
		return false
	}
	rev, found, err := d.service.repo.Load(ctx)
	return err == nil && found && currentImageDestination(rev.Settings, dest)
}

func (d intentImageDisclosure) MayDiscloseIntentMemory(context.Context, int64, int64, settingscontracts.IntentDestination, string) bool {
	return false
}

func (d intentImageDisclosure) IntentDisclosureRevision(ctx context.Context, botID, targetID int64, dest settingscontracts.IntentDestination, memory bool) (int64, string) {
	if memory || botID <= 0 || targetID <= 0 || !d.IntentMemoryRouteCurrent(ctx, dest) {
		return 0, "image_destination_changed"
	}
	return 0, ""
}

func (d intentImageDisclosure) WithIntentDisclosure(ctx context.Context, botID, targetID int64, dest settingscontracts.IntentDestination, memory bool, _ int64, write func() error) (string, error) {
	locker, ok := d.service.repo.(interface {
		WithIntentSettings(context.Context, func(settingsdomain.Revision) error) error
	})
	if !ok || memory || botID <= 0 || targetID <= 0 {
		return "image_destination_changed", nil
	}
	var reason string
	err := locker.WithIntentSettings(ctx, func(rev settingsdomain.Revision) error {
		if !currentImageDestination(rev.Settings, dest) {
			reason = "image_destination_changed"
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return write()
	})
	return reason, err
}
