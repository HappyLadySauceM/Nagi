package assembly

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

const intentImageDeadline = 5 * time.Second

func hasIntentImages(in intentdomain.Input) bool {
	return slices.ContainsFunc(in.Task.Segments, func(s ob.Segment) bool { return s.Type == ob.SegImage })
}

func (r *semanticRouter) describeIntentImages(ctx context.Context, in intentdomain.Input) (*intentdomain.IntentImageEvidence, error) {
	if !hasIntentImages(in) {
		return nil, nil
	}
	out := &intentdomain.IntentImageEvidence{Status: intentdomain.IntentImageNotConfigured}
	resolved, err := r.models.ResolveModel(ctx, models.IntentImageDefault, 0, "", 0)
	if err != nil || !resolved.Profile.MatchesDefault(models.IntentImageDefault) || !resolved.Profile.Verified() {
		return out, nil
	}
	profile := resolved.Profile
	dest, err := settingsapp.IntentModelDestination(profile)
	if err != nil {
		return out, nil
	}
	out.Destination = dest.Fingerprint
	out.Status = intentdomain.IntentImageUnavailable
	timeout := intentImageDeadline
	if profile.TimeoutSeconds > 0 {
		timeout = min(timeout, time.Duration(profile.TimeoutSeconds)*time.Second)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	in.CurrentImageDisclosure = true
	// The image route never receives or validates text-model disclosure grants.
	// 图片用途从不读取或校验文本模型的披露授权。
	in.Background = intentdomain.SemanticBackground{}
	if r.imageSource == nil || r.imageBackground.CheckDispatch(ctx, in, dest, dest.Endpoint, nil) != "" {
		return out, nil
	}
	var segments []ob.Segment
	err = r.imageSource(ctx, in, func(source []ob.Segment) error {
		segments = source
		return nil
	})
	if err != nil {
		return out, nil
	}
	in.Task.Segments = segments
	images, err := intentinfra.CurrentIntentImages(ctx, in, r.currentImageReader)
	if err != nil || len(images) == 0 {
		return out, nil
	}
	out.Images = intentapp.ParticipationImageRefs(images)
	ctx = intentcontracts.WithReplyInputDisclosure(ctx, func(call context.Context, write func() error) error {
		return r.imageSource(call, in, func([]ob.Segment) error { return write() })
	})
	client := intentinfra.LocalClient{
		Config: intentinfra.SystemOneConfig{
			Endpoint: dest.Endpoint, APIKey: resolved.APIKey, HTTPHeaders: profile.HTTPHeaders,
			Model: profile.Model, MaxOutputTokens: 512, Timeout: timeout,
			Thinking: profile.PlainReplyReasoningEffort != "", ReasoningEffort: profile.PlainReplyReasoningEffort,
		},
		Client: &http.Client{Transport: r.transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	var description string
	var descriptionErr error
	result, err := r.imageBackground.Dispatch(ctx, in, dest, nil, func(call context.Context, makeGuard func(context.Context) *intentapp.RequestGuard, account func(int, *intentapp.RequestGuard, intentdomain.SemanticUsage, error) error) (intentdomain.Classification, error) {
		guard := makeGuard(call)
		value, usage, callErr := client.DescribeIntentImages(intentinfra.WithRequestGuard(call, guard), images)
		description, descriptionErr = value, callErr
		return intentdomain.Classification{Available: callErr == nil, Usage: usage}, account(0, guard, usage, callErr)
	})
	out.Requests, out.UnknownRequests, out.Usage = result.ExternalRequests, result.UnknownRequests, result.Usage
	out.Status = intentdomain.IntentImageRequestFailed
	switch {
	case errors.Is(descriptionErr, intentinfra.ErrImageTruncated):
		out.FailureReason = "output_truncated"
	case errors.Is(descriptionErr, intentinfra.ErrImageHTTP):
		out.FailureReason = "http_error"
	case errors.Is(descriptionErr, intentinfra.ErrImageEmpty):
		out.FailureReason = "empty_description"
	}
	if errors.Is(err, audit.ErrModelMediaStart) {
		return out, err
	}
	if err == nil && result.Available && description != "" {
		if r.imageBackground.CheckDispatch(ctx, in, dest, dest.Endpoint, nil) == "" {
			out.Status, out.Description = intentdomain.IntentImageDescribed, description
		}
	}
	return out, nil
}

func (r *semanticRouter) checkReplayImage(ctx context.Context, in intentdomain.Input, verifyBytes bool) string {
	image := in.IntentImage
	if image == nil {
		if hasIntentImages(in) || in.FrozenParticipation != nil && len(in.FrozenParticipation.Images) > 0 {
			return "intent_image_evidence_missing"
		}
		return ""
	}
	if !hasIntentImages(in) {
		return "intent_image_evidence_missing"
	}
	if image.Status != intentdomain.IntentImageDescribed {
		switch image.Status {
		case intentdomain.IntentImageDeferred, intentdomain.IntentImageNotConfigured, intentdomain.IntentImageUnavailable, intentdomain.IntentImageRequestFailed:
			return ""
		default:
			return "intent_image_evidence_missing"
		}
	}
	if len(image.Images) == 0 || image.Description == "" || r.imageSource == nil {
		return "intent_image_evidence_missing"
	}
	resolved, err := r.models.ResolveModel(ctx, models.IntentImageDefault, 0, "", 0)
	if err != nil {
		return "image_destination_changed"
	}
	dest, err := settingsapp.IntentModelDestination(resolved.Profile)
	if err != nil || dest.Fingerprint != image.Destination || r.imageBackground.CheckRoute(ctx, dest) != "" {
		return "image_destination_changed"
	}
	ctx, cancel := context.WithTimeout(ctx, intentImageDeadline)
	defer cancel()
	in.CurrentImageDisclosure = true
	if reason := r.imageBackground.CheckScope(ctx, in); reason != "" {
		return reason
	}
	if err = r.imageSource(ctx, in, func(segments []ob.Segment) error {
		in.Task.Segments = segments
		return nil
	}); err != nil {
		return "intent_image_source_unavailable"
	}
	if !verifyBytes {
		return ""
	}
	in.FixedBackground = false
	images, err := intentinfra.CurrentIntentImages(ctx, in, r.currentImageReader)
	if err != nil || !slices.Equal(image.Images, intentapp.ParticipationImageRefs(images)) {
		return "intent_image_source_unavailable"
	}
	return ""
}

func (r *semanticRouter) CheckIntentImageReplay(ctx context.Context, in intentdomain.Input) string {
	return r.checkReplayImage(ctx, in, false)
}

func (r *semanticRouter) withIntentImageDisclosure(ctx context.Context, in intentdomain.Input) context.Context {
	if in.IntentImage == nil || in.IntentImage.Status != intentdomain.IntentImageDescribed || r.imageSource == nil {
		return ctx
	}
	ctx = settingscontracts.WithIntentImageDestination(ctx, in.IntentImage.Destination)
	if intentcontracts.ReplyInputDisclosure(ctx) != nil {
		return ctx
	}
	return intentcontracts.WithReplyInputDisclosure(ctx, func(call context.Context, use func() error) error {
		return r.imageSource(call, in, func([]ob.Segment) error { return use() })
	})
}

func imageBackground(service *settingsapp.Service, main intentapp.IntentBackground) intentapp.IntentBackground {
	return intentapp.IntentBackground{Scopes: main.Scopes, Grants: service.IntentImageDisclosure()}
}
