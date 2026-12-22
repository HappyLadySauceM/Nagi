package assembly

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

type intentImageFixtureModels map[string]models.Resolved

func (m intentImageFixtureModels) ResolveModel(_ context.Context, slot string, _ int64, _ string, _ int64) (models.Resolved, error) {
	profile, ok := m[slot]
	if !ok {
		return profile, fmt.Errorf("fixture model not configured")
	}
	return profile, nil
}

func (m intentImageFixtureModels) BilibiliCredential(context.Context) (string, error) { return "", nil }

type intentImageFixtureReader func(context.Context, int64, string, []ob.Segment, string) ([]media.Part, error)

func (f intentImageFixtureReader) Parts(ctx context.Context, botID int64, conversation string, segments []ob.Segment, text string) ([]media.Part, error) {
	return f(ctx, botID, conversation, segments, text)
}

func TestIntentImageRoutes(t *testing.T) {
	fixture, err := os.ReadFile("../../../internal/models/infrastructure/testdata/probe.png")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, kind, outcome                     string
		pending, pure                           bool
		configured, withImage, timeout, revoked bool
	}{
		{name: "group image only", pure: true, kind: "group", outcome: intentdomain.IntentImageDeferred, configured: true, withImage: true},
		{name: "ordinary mixed", kind: "group", outcome: intentdomain.IntentImageDeferred, configured: true, withImage: true},
		{name: "pending mixed", pending: true, kind: "group", outcome: intentdomain.IntentImageDeferred, configured: true, withImage: true},
		{name: "pending image", pending: true, pure: true, kind: "group", outcome: intentdomain.IntentImageDescribed, configured: true, withImage: true},
		{name: "private", kind: "private", outcome: intentdomain.IntentImageDescribed, configured: true, withImage: true},
		{name: "private timeout", kind: "private", outcome: intentdomain.IntentImageRequestFailed, configured: true, withImage: true, timeout: true},
		{name: "disabled image route", pending: true, pure: true, kind: "group", outcome: intentdomain.IntentImageNotConfigured, withImage: true},
		{name: "text only", kind: "private", configured: true},
		{name: "image route revoked", kind: "private", outcome: intentdomain.IntentImageRequestFailed, configured: true, withImage: true, revoked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var visionCalls, systemOneCalls, imageReads atomic.Int32
			policy := scopedomain.Policy{Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased}
			visionAccess := &backgroundProbe{policy: policy}
			vision := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				visionCalls.Add(1)
				body, err := io.ReadAll(req.Body)
				if err != nil || !strings.Contains(string(body), "data:image/png;base64,") || !strings.Contains(string(body), `"reasoning_effort":"no_think"`) ||
					strings.Contains(string(body), "SYNTH_PRIVATE_TEXT") || strings.Contains(string(body), "fixture_conversation") ||
					strings.Contains(string(body), "SYNTH_ROLE") || strings.Contains(string(body), "SYNTH_FACT") {
					t.Error("vision request received an invalid input shape")
				}
				if test.timeout {
					<-req.Context().Done()
					return
				}
				if test.revoked {
					visionAccess.route.Store(&settingscontracts.IntentDestination{Fingerprint: "revoked"})
				}
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"合成图片说明"}}],"usage":{"prompt_tokens":10,"completion_tokens":3}}`)
			}))
			defer vision.Close()
			systemOne := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				systemOneCalls.Add(1)
				body, err := io.ReadAll(req.Body)
				got := string(body)
				if err != nil || strings.Contains(got, "base64,") || !test.pure && !strings.Contains(got, "SYNTH_PRIVATE_TEXT") ||
					strings.Contains(got, "合成图片说明") != (test.outcome == intentdomain.IntentImageDescribed) ||
					test.outcome != "" && !strings.Contains(got, test.outcome) {
					t.Error("SystemOne request did not contain just the expected text evidence")
				}
				_, _ = io.WriteString(w, `{"answers":{},"usage":{"prompt_tokens":7}}`)
			}))
			defer systemOne.Close()
			systemOneProfile := models.Profile{ID: "systemone", Usage: "intent", Protocol: "systemone", Model: "fixture", BaseURL: systemOne.URL, Version: 1, TimeoutSeconds: 1}
			catalog := models.Catalog{Defaults: map[string]string{"intent": systemOneProfile.ID}, Profiles: []models.Profile{systemOneProfile}}
			resolver := intentImageFixtureModels{"intent": {Profile: systemOneProfile}}
			if test.configured {
				resolver[models.IntentImageDefault] = models.Resolved{Profile: models.Profile{ID: "vision", Usage: "generation",
					Protocol: "openai", Model: "fixture-vision", BaseURL: vision.URL, Images: true, PlainReplyReasoningEffort: "no_think",
					Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now(), TimeoutSeconds: 1}}
			}
			router := newSemanticRouter(settingsapp.NewProvider(settingsapp.Snapshot{Settings: settingsdomain.Settings{Models: catalog}}),
				resolver, slog.New(slog.NewTextHandler(io.Discard, nil)))
			main := &backgroundProbe{policy: policy}
			router.background = intentapp.IntentBackground{Grants: main, Scopes: main}
			router.imageBackground = intentapp.IntentBackground{Grants: visionAccess, Scopes: visionAccess}
			router.imageSource = func(_ context.Context, in intentdomain.Input, use func([]ob.Segment) error) error {
				return use(in.Task.Segments)
			}
			router.currentImageReader = intentImageFixtureReader(func(context.Context, int64, string, []ob.Segment, string) ([]media.Part, error) {
				imageReads.Add(1)
				index := 1
				if test.pure {
					index = 0
				}
				return []media.Part{{PictureSegment: &index, MIME: "image/png", Base64: base64.StdEncoding.EncodeToString(fixture)}}, nil
			})
			created := time.Now().Add(-time.Second)
			segments := []ob.Segment{{Type: ob.SegText, Data: map[string]string{"text": "SYNTH_PRIVATE_TEXT"}}}
			if test.withImage {
				segments = append(segments, ob.Segment{Type: ob.SegImage, Data: map[string]string{"file": "fixture"}})
			}
			in := intentdomain.Input{Policy: policy, Now: time.Now(), GroupParticipation: true,
				Task: intentdomain.Task{BotID: 1, TargetID: 2, ConversationID: "fixture_conversation", Kind: test.kind, Segments: segments,
					Message: intentdomain.Message{RowID: 1, MessageID: 3, SenderID: 2, CreatedAt: created, Text: "SYNTH_PRIVATE_TEXT"}}}
			if test.pending {
				in.PendingReplyInputJobID = 10
			}
			if test.pure {
				in.Task.Segments = segments[1:]
				in.Task.Message.Text = "[CQ:image,file=fixture]"
			}
			answer, _ := router.Decide(context.Background(), in)
			expectedVision := int32(0)
			if test.withImage && test.configured && test.outcome != intentdomain.IntentImageDeferred {
				expectedVision = 1
			}
			if visionCalls.Load() != expectedVision || imageReads.Load() != expectedVision || systemOneCalls.Load() != 1 {
				t.Fatalf("unexpected call counts: image=%d read=%d SystemOne=%d", visionCalls.Load(), imageReads.Load(), systemOneCalls.Load())
			}
			if test.outcome == "" {
				if answer.IntentImage != nil {
					t.Fatal("text-only input acquired an image state")
				}
			} else if answer.IntentImage == nil || answer.IntentImage.Status != test.outcome || answer.IntentImage.Requests != int(expectedVision) {
				t.Fatal("image evidence did not retain its separate outcome and accounting")
			}
		})
	}
}
