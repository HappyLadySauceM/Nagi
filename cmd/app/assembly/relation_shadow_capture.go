package assembly

import (
	"context"
	"errors"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

func relationShadowObserver(pair *config.RelationShadowCapture, settings *settingsapp.Provider, capture func(context.Context, intentinfra.RelationShadowSource) (intentapp.RelationShadowInput, error)) func(context.Context, context.Context, conversation.Job) {
	if pair == nil || pair.BotID <= 0 || pair.GroupID <= 0 {
		return nil
	}
	botID, groupID := pair.BotID, pair.GroupID
	allows := func(s settingsdomain.Settings) bool {
		return (s.Langfuse == nil || s.Langfuse.Enabled) &&
			slices.Contains(s.SemanticV3Groups, settingsdomain.SemanticV3Group{BotID: botID, GroupID: groupID})
	}
	slot := make(chan struct{}, 1)
	return func(jobCtx, shutdown context.Context, job conversation.Job) {
		parent := trace.SpanFromContext(jobCtx)
		if !parent.IsRecording() || job.Kind != conversation.KindGroup || job.BotID != botID || job.TargetID != groupID ||
			job.ConsentProposalID != "" || !allows(executionSettings(jobCtx, settings)) {
			return
		}
		live := settings.Current().Settings
		if !allows(live) || observability.ContentSuppressed(jobCtx) {
			return
		}
		source := intentinfra.RelationShadowSource{BotID: botID, Kind: "group", TargetID: groupID, ConversationID: job.ConversationID,
			CurrentMessageRowID: job.Message.ID, OwnerSenderID: job.Message.SenderID}
		triggerAt := job.Message.CreatedAt
		recordingContext := trace.ContextWithSpanContext(shutdown, parent.SpanContext())
		tracer := parent.TracerProvider().Tracer("nagi")
		select {
		case slot <- struct{}{}:
		default:
			parent.SetAttributes(attribute.Bool("nagi.relation_shadow.dropped_busy", true))
			return
		}
		go func() {
			defer func() { <-slot }()
			ctx, cancel := context.WithTimeout(recordingContext, 500*time.Millisecond)
			defer cancel()
			if ctx.Err() != nil || !allows(settings.Current().Settings) {
				return
			}
			ctx, span := tracer.Start(ctx, observability.RelationShadowCaptureSpan,
				trace.WithAttributes(attribute.String("langfuse.observation.type", "span"),
					attribute.Int64("nagi.relation_shadow.capture_delay_ms", max(0, time.Since(triggerAt).Milliseconds()))))
			defer span.End()
			window, err := capture(ctx, source)
			latest := settings.Current().Settings
			status := "captured"
			switch {
			case ctx.Err() != nil:
				status = "unavailable"
			case !allows(latest):
				status = "unavailable"
			case errors.Is(err, intentinfra.ErrRelationShadowStale):
				status = "stale"
			case err != nil:
				status = "unavailable"
			default:
				offsets := make([]int64, 0, len(window.Messages))
				for _, m := range window.Messages {
					offsets = append(offsets, m.AtMS)
				}
				turns := 0
				for _, interaction := range window.Interactions {
					turns += len(interaction.Turns)
				}
				span.SetAttributes(attribute.Int("nagi.relation_shadow.message_count", len(offsets)),
					attribute.Int("nagi.relation_shadow.interaction_count", len(window.Interactions)),
					attribute.Int("nagi.relation_shadow.turn_count", turns),
					attribute.Int64Slice("nagi.relation_shadow.offset_ms", offsets),
					attribute.Bool("nagi.relation_shadow.history_gap", window.HistoryGap))
			}
			// Capture deliberately exports no history bodies under either OTLP content setting.
			// 无论 OTLP 正文开关状态如何，此采集都不导出历史正文。
			span.SetAttributes(attribute.String("nagi.relation_shadow.result", status))
		}()
	}
}
