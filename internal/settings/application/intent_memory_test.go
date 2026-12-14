package application

import (
	"context"
	"errors"
	"testing"
	"time"

	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

func TestIntentMemoryGrantResistsStaleAndClientWrites(t *testing.T) {
	ctx := context.Background()
	baseline := testSettings()
	profile := models.Profile{ID: "intent-fixture", Name: "测试模型", Usage: "intent", Protocol: "openai", BaseURL: "http://127.0.0.1/one", Model: "fixture", TimeoutSeconds: 10, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()}
	baseline.Models = models.Catalog{Initialized: true, Defaults: map[string]string{"intent": profile.ID}, Profiles: []models.Profile{profile}}
	repo := &fakeRepo{}
	writer, _ := newService(t, repo, baseline)
	other, _ := newService(t, repo, baseline)
	if err := writer.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := other.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := writer.IntentMemoryGrant(ctx, 1, 22)
	if err != nil || view.Destination == "" || view.DestinationName != profile.Name || !view.IntentEnabled || view.Allow || view.HasGrant {
		t.Fatalf("unexpected initial view: %+v, %v", view, err)
	}
	fp, version := view.Destination, view.Version
	if _, err := writer.SetIntentMemoryGrant(ctx, 1, 22, true, "wrong", version, "admin"); !errors.Is(err, ErrIntentMemoryDestination) {
		t.Fatalf("wrong destination = %v", err)
	}
	granted, err := writer.SetIntentMemoryGrant(ctx, 1, 22, true, fp, version, "admin")
	if err != nil {
		t.Fatal(err)
	}
	dest, _ := IntentModelDestination(profile)
	if !other.MayDiscloseIntentMemory(ctx, 1, 22, dest, dest.Endpoint) || other.MayDiscloseIntentMemory(ctx, 1, 23, dest, dest.Endpoint) || other.MayDiscloseIntentMemory(ctx, 2, 22, dest, dest.Endpoint) || other.MayDiscloseIntentMemory(ctx, 1, 22, dest, dest.Endpoint+"/other") {
		t.Fatal("durable grant must match account, group and endpoint")
	}
	if _, err := other.Replace(ctx, baseline, version, "stale", WebSearchCredentialEdit{}, LangfuseCredentialEdit{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update = %v", err)
	}
	next := baseline.Clone()
	next.Role.BotName = "edited"
	next.IntentMemoryGrants = []settingsdomain.IntentMemoryGrant{{BotID: 9, GroupID: 22, Destination: fp}}
	saved, err := other.Replace(ctx, next, granted, "ordinary", WebSearchCredentialEdit{}, LangfuseCredentialEdit{})
	if err != nil || saved.Settings.IntentMemoryGrants != nil || !writer.MayDiscloseIntentMemory(ctx, 1, 22, dest, dest.Endpoint) || writer.MayDiscloseIntentMemory(ctx, 9, 22, dest, dest.Endpoint) {
		t.Fatalf("ordinary save failed to inherit the grant: %v", err)
	}
	revoked, err := writer.SetIntentMemoryGrant(ctx, 1, 22, false, "", saved.Version, "admin")
	if err != nil {
		t.Fatal(err)
	}
	next.IntentMemoryGrants = []settingsdomain.IntentMemoryGrant{{BotID: 1, GroupID: 22, Destination: fp}}
	if _, err := other.Update(ctx, next, saved.Version, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale settings = %v", err)
	}
	if _, err := other.Update(ctx, next, revoked, "ordinary"); err != nil {
		t.Fatal(err)
	}
	if writer.MayDiscloseIntentMemory(ctx, 1, 22, dest, dest.Endpoint) || repo.revision.Settings.Role.BotName != "edited" {
		t.Fatal("grant was restored or ordinary edit lost")
	}
}

func TestIntentMemoryGrantViewAfterDefaultModelChanges(t *testing.T) {
	ctx := context.Background()
	baseline := testSettings()
	first := models.Profile{ID: "first", Name: "模型一", Usage: "intent", Protocol: "openai", BaseURL: "https://test.invalid/one", Model: "fixture", TimeoutSeconds: 10, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()}
	second := first
	second.ID, second.Name = "second", "OpenAI Decisions"
	second.Protocol, second.BaseURL, second.Model = modelhttp.OpenAIDecisionsProtocol, modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel
	baseline.Models = models.Catalog{Initialized: true, Defaults: map[string]string{"intent": first.ID}, Profiles: []models.Profile{first, second}}
	repo := &fakeRepo{}
	svc, _ := newService(t, repo, baseline)
	if err := svc.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := svc.IntentMemoryGrant(ctx, 1, 22)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := svc.SetIntentMemoryGrant(ctx, 1, 22, true, before.Destination, before.Version, "admin")
	if err != nil {
		t.Fatal(err)
	}
	active, err := svc.IntentMemoryGrant(ctx, 1, 22)
	if err != nil || !active.Allow || !active.HasGrant || active.Version != saved {
		t.Fatalf("unexpected active view: %+v, %v", active, err)
	}
	afterModels, err := svc.ConfigureModels(ctx, map[string]string{"intent": second.ID}, nil, false, saved, "admin")
	if err != nil {
		t.Fatal(err)
	}
	stale, err := svc.IntentMemoryGrant(ctx, 1, 22)
	if err != nil || stale.Allow || !stale.HasGrant || stale.Destination == before.Destination || stale.DestinationName != second.Name || stale.Version != afterModels.Version {
		t.Fatalf("unexpected stale view: %+v, %v", stale, err)
	}
	unrelated, err := svc.IntentMemoryGrant(ctx, 2, 22)
	if err != nil || unrelated.Allow || unrelated.HasGrant {
		t.Fatalf("unrelated account got a grant: %+v, %v", unrelated, err)
	}
	if _, err := svc.SetIntentMemoryGrant(ctx, 1, 22, false, "", stale.Version, "admin"); err != nil {
		t.Fatal(err)
	}
	revoked, err := svc.IntentMemoryGrant(ctx, 1, 22)
	if err != nil || revoked.Allow || revoked.HasGrant {
		t.Fatalf("unexpected revoked view: %+v, %v", revoked, err)
	}
}

func TestIntentDestinationSeparatesEffectiveRoute(t *testing.T) {
	profile := models.Profile{ID: "fixture", Version: 1, Model: "model", Protocol: "systemone", BaseURL: "https://example.invalid/first"}
	baseline, err := IntentModelDestination(profile)
	if err != nil {
		t.Fatal(err)
	}
	const existingFingerprint = "dc6e61a1ec90edc3acdcc479a4dd1bcd5ec3da2e106c0b7fc7789793bcce8384"
	if baseline.Fingerprint != existingFingerprint {
		t.Fatalf("stored grant or replay no longer matches the SystemOne route: %+v", baseline)
	}
	for _, mutate := range []func(*models.Profile){
		func(p *models.Profile) { p.BaseURL = "https://example.invalid/second" },
		func(p *models.Profile) { p.BaseURL = "https://example.invalid/%66irst" },
		func(p *models.Profile) { p.Protocol = "openai" },
		func(p *models.Profile) { p.Model = "replacement" },
		func(p *models.Profile) { p.Version++ },
		func(p *models.Profile) { p.ID = "replacement" },
	} {
		changed := profile
		mutate(&changed)
		actual, err := IntentModelDestination(changed)
		if err != nil || actual.Fingerprint == baseline.Fingerprint {
			t.Fatalf("route collapsed: %+v %v", actual, err)
		}
	}
	profile.Secret = "new-sensitive-value"
	profile.HTTPHeaders = map[string]string{"Authorization": "new-sensitive-value"}
	if after, err := IntentModelDestination(profile); err != nil || after != baseline {
		t.Fatalf("credentials changed fingerprint: %+v %v", after, err)
	}
	profile.Protocol = "jev"
	if dest, err := IntentModelDestination(profile); err == nil || dest.Fingerprint != "" {
		t.Fatalf("retired protocol produced a destination: %+v %v", dest, err)
	}
}
