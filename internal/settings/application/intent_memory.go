package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

var ErrIntentMemoryDestination = errors.New("settings: intent memory destination unavailable")

func IntentModelDestination(profile models.Profile) (settingscontracts.IntentDestination, error) {
	endpoint := profile.BaseURL
	switch profile.Protocol {
	case "openai":
		endpoint = strings.TrimRight(endpoint, "/") + "/chat/completions"
	case "systemone":
	case modelhttp.OpenAIDecisionsProtocol:
		if profile.Usage != "intent" || endpoint != modelhttp.OpenAIDecisionsEndpoint || profile.Model != modelhttp.OpenAIDecisionsModel {
			return settingscontracts.IntentDestination{}, ErrIntentMemoryDestination
		}
	default:
		return settingscontracts.IntentDestination{}, ErrIntentMemoryDestination
	}
	fingerprint, err := intentDestinationFingerprint(profile, endpoint)
	return settingscontracts.IntentDestination{Endpoint: endpoint, Fingerprint: fingerprint}, err
}

func intentDestinationFingerprint(profile models.Profile, endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || profile.ID == "" || profile.Version < 1 || profile.Model == "" {
		return "", ErrIntentMemoryDestination
	}
	protocolKey := profile.Protocol
	if protocolKey == "systemone" {
		// Retain the original hash input for existing disclosure grants and replay snapshots.
		// 沿用原有哈希输入，以保留已有的披露授权和回放快照。
		protocolKey = "jev"
	}
	key, err := json.Marshal([]any{profile.ID, profile.Version, protocolKey, profile.Model, u.Scheme, u.Host, u.EscapedPath()})
	if err != nil {
		return "", ErrIntentMemoryDestination
	}
	hash := sha256.Sum256(key)
	return hex.EncodeToString(hash[:]), nil
}

func (s *Service) settingsAtVersion(ctx context.Context, expected int64) (Snapshot, error) {
	current := s.provider.Current()
	if s.repo != nil {
		revision, found, err := s.repo.Load(ctx)
		if err != nil {
			return Snapshot{}, fmt.Errorf("settings: load revision: %w", err)
		}
		if !found {
			return Snapshot{}, ErrConflict
		}
		current = snapshotOf(revision)
	}
	if current.Version != expected {
		return Snapshot{}, ErrConflict
	}
	return current, nil
}

func storedIntentDestination(stored settingsdomain.Settings) (settingscontracts.IntentDestination, string, error) {
	id := stored.Models.Defaults["intent"]
	for _, profile := range stored.Models.Profiles {
		if profile.ID == id && profile.Usage == "intent" && profile.Verified() {
			destination, err := IntentModelDestination(profile)
			return destination, profile.Name, err
		}
	}
	return settingscontracts.IntentDestination{}, "", ErrIntentMemoryDestination
}

func (s *Service) IntentMemoryRouteCurrent(ctx context.Context, destination settingscontracts.IntentDestination) bool {
	if s.repo == nil || destination.Fingerprint == "" {
		return false
	}
	rev, found, err := s.repo.Load(ctx)
	if err != nil || !found || !rev.Settings.Intent.Enabled {
		return false
	}
	current, _, err := storedIntentDestination(rev.Settings)
	return err == nil && current == destination
}

func (s *Service) MayDiscloseIntentMemory(ctx context.Context, botID, groupID int64, destination settingscontracts.IntentDestination, requestEndpoint string) bool {
	if s.repo == nil || destination.Fingerprint == "" || destination.Endpoint != requestEndpoint || botID <= 0 || groupID <= 0 {
		return false
	}
	rev, found, err := s.repo.Load(ctx)
	if err != nil || !found || !rev.Settings.Intent.Enabled {
		return false
	}
	current, _, err := storedIntentDestination(rev.Settings)
	if err != nil || current != destination {
		return false
	}
	_, reason := intentDisclosureState(rev.Settings, botID, groupID, destination, true)
	return reason == ""
}

func intentGrant(stored settingsdomain.Settings, botID, groupID int64, destination string) (settingsdomain.IntentMemoryGrant, bool) {
	for _, grant := range stored.IntentMemoryGrants {
		if grant.BotID == botID && grant.GroupID == groupID && grant.Destination == destination {
			return grant, true
		}
	}
	return settingsdomain.IntentMemoryGrant{}, false
}

func intentDisclosureState(stored settingsdomain.Settings, botID, groupID int64, destination settingscontracts.IntentDestination, memory bool) (int64, string) {
	current, _, err := storedIntentDestination(stored)
	if err != nil || !stored.Intent.Enabled || current != destination {
		return 0, "background_destination_changed"
	}
	if !memory {
		return 0, ""
	}
	grant, allowed := intentGrant(stored, botID, groupID, destination.Fingerprint)
	if !allowed {
		return 0, "background_disclosure_denied"
	}
	return grant.Generation, ""
}

func (s *Service) IntentDisclosureRevision(ctx context.Context, botID, groupID int64, dest settingscontracts.IntentDestination, memory bool) (int64, string) {
	if s.repo == nil {
		return 0, "background_destination_changed"
	}
	current, found, err := s.repo.Load(ctx)
	if err != nil || !found {
		return 0, "background_destination_changed"
	}
	if reason := checkIntentImageDestination(ctx, current.Settings); reason != "" {
		return 0, reason
	}
	return intentDisclosureState(current.Settings, botID, groupID, dest, memory)
}

// CheckLockedIntentDisclosure verifies the destination and grant using the settings held by the caller's row lock.
// CheckLockedIntentDisclosure 使用调用方已锁定的设置复核模型目的地和授权。
func CheckLockedIntentDisclosure(ctx context.Context, stored settingsdomain.Settings, botID, groupID int64,
	dest settingscontracts.IntentDestination, memory bool, revision int64) string {
	if reason := checkIntentImageDestination(ctx, stored); reason != "" {
		return reason
	}
	generation, reason := intentDisclosureState(stored, botID, groupID, dest, memory)
	if reason == "" && memory && generation != revision {
		return "background_disclosure_denied"
	}
	return reason
}

func (s *Service) WithIntentDisclosure(ctx context.Context, botID, groupID int64, dest settingscontracts.IntentDestination, memory bool, revision int64, fn func() error) (reason string, err error) {
	locker, ok := s.repo.(interface {
		WithIntentSettings(context.Context, func(settingsdomain.Revision) error) error
	})
	if !ok {
		return "background_destination_changed", nil
	}
	err = locker.WithIntentSettings(ctx, func(current settingsdomain.Revision) error {
		reason = CheckLockedIntentDisclosure(ctx, current.Settings, botID, groupID, dest, memory, revision)
		if reason != "" {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn()
	})
	return reason, err
}

// IntentMemoryGrantView includes the current destination and whether an earlier grant can be revoked.
// IntentMemoryGrantView 包含当前目的地，以及是否存在可撤销的旧授权。
type IntentMemoryGrantView struct {
	Allow           bool
	HasGrant        bool
	IntentEnabled   bool
	Destination     string
	DestinationName string
	Version         int64
}

// IntentMemoryGrant reads the group grant and model configuration from one revision.
// IntentMemoryGrant 从同一修订读取群授权和模型配置。
func (s *Service) IntentMemoryGrant(ctx context.Context, botID, groupID int64) (IntentMemoryGrantView, error) {
	if s.repo == nil {
		return IntentMemoryGrantView{}, ErrIntentMemoryDestination
	}
	rev, found, err := s.repo.Load(ctx)
	if err != nil {
		return IntentMemoryGrantView{}, err
	}
	if !found {
		return IntentMemoryGrantView{}, ErrIntentMemoryDestination
	}
	view := IntentMemoryGrantView{
		IntentEnabled: rev.Settings.Intent.Enabled,
		Version:       rev.Version,
	}
	if dest, name, err := storedIntentDestination(rev.Settings); err == nil {
		view.Destination = dest.Fingerprint
		view.DestinationName = name
	}
	for _, grant := range rev.Settings.IntentMemoryGrants {
		if grant.BotID == botID && grant.GroupID == groupID {
			view.HasGrant = true
			view.Allow = view.Allow || (view.Destination != "" && grant.Destination == view.Destination)
		}
	}
	return view, nil
}

func (s *Service) SetIntentMemoryGrant(ctx context.Context, botID, groupID int64, allow bool, expectedDestination string, version int64, actor string) (int64, error) {
	if s.repo == nil || botID <= 0 || groupID <= 0 {
		return 0, ErrIntentMemoryDestination
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	current, err := s.settingsAtVersion(ctx, version)
	if err != nil {
		return 0, err
	}
	dest, _, err := storedIntentDestination(current.Settings)
	if allow && (err != nil || expectedDestination != dest.Fingerprint) {
		return 0, ErrIntentMemoryDestination
	}
	next := current.Settings.Clone()
	next.IntentMemoryGrants = slices.DeleteFunc(next.IntentMemoryGrants, func(grant settingsdomain.IntentMemoryGrant) bool {
		return grant.BotID == botID && grant.GroupID == groupID
	})
	if allow {
		grant, exists := intentGrant(current.Settings, botID, groupID, dest.Fingerprint)
		if !exists {
			grant = settingsdomain.IntentMemoryGrant{BotID: botID, GroupID: groupID, Destination: dest.Fingerprint, Generation: version + 1}
		}
		next.IntentMemoryGrants = append(next.IntentMemoryGrants, grant)
	}
	rev, applied, err := s.repo.Update(ctx, next, version, actor)
	if err != nil {
		return 0, err
	}
	if !applied {
		return 0, ErrConflict
	}
	s.provider.Store(snapshotOf(rev))
	return rev.Version, nil
}
