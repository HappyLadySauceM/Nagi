package application

import (
	"context"
	"testing"
	"time"

	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

func TestIntentMemoryFollowsCurrentVerifiedModel(t *testing.T) {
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
	before, _ := IntentModelDestination(first)
	if !svc.MayDiscloseIntentMemory(ctx, 1, 22, before, before.Endpoint) || svc.MayDiscloseIntentMemory(ctx, 1, 22, before, before.Endpoint+"/other") {
		t.Fatal("incorrect endpoint")
	}
	saved, _, err := repo.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.ConfigureModels(ctx, map[string]string{"intent": second.ID}, nil, false, saved.Version, "admin"); err != nil {
		t.Fatal(err)
	}
	after, _ := IntentModelDestination(second)
	if svc.MayDiscloseIntentMemory(ctx, 1, 22, before, before.Endpoint) || !svc.MayDiscloseIntentMemory(ctx, 1, 22, after, after.Endpoint) {
		t.Fatal("model change ignored")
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
