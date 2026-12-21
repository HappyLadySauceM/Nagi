// AIIngress handler: fast scope check and atomic ingest, never blocking work.
// AIIngress 处理器：快速作用域检查与原子入库，绝不执行阻塞工作。
package infrastructure

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/trace"

	botcontracts "github.com/HappyLadySauceM/Nagi/internal/bot/contracts"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	memorydomain "github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
)

// Ingress implements bot/contracts.Handler. Match stays cheap; Handle only
// resolves the scope and persists authorized messages before returning.
// Ingress 实现 bot/contracts.Handler。Match 保持廉价；Handle 仅解析作用域
// 并在返回前持久化已授权消息。
type Ingress struct {
	ingest application.Ingestor
	scopes scopecontracts.Authorizer
	// identities may be nil when neither raw mode nor a pseudonym secret is
	// configured; traces then carry no user dimension at all.
	// 未启用原始模式且未配置假名密钥时 identities 可为 nil；
	// 此时 trace 不携带用户维度。
	identities      *observability.Identities
	logger          *slog.Logger
	fileNotices     bool
	nameCall        func(int64, string) bool
	researchIngress memorycontracts.ResearchIngress
	researchEnabled bool
	wake            func()
}

// NewIngress validates dependencies and builds the handler. The originating
// account arrives with each event, so no connection-level status is needed.
// NewIngress 校验依赖并构建处理器。账号身份随事件传入，因此不需要连接级状态。
func NewIngress(ingest application.Ingestor, scopes scopecontracts.Authorizer, identities *observability.Identities, logger *slog.Logger) (*Ingress, error) {
	if ingest == nil || scopes == nil || logger == nil {
		return nil, fmt.Errorf("conversation: ingress dependencies required")
	}
	return &Ingress{ingest: ingest, scopes: scopes, identities: identities, logger: logger}, nil
}

// SetJobWakeup connects the local worker before ingress starts.
// SetJobWakeup 在入站启动前连接本地工作器。
func (h *Ingress) SetJobWakeup(wake func()) { h.wake = wake }

// Name identifies the handler in logs and status output.
// Name 标识处理器，用于日志与状态输出。
func (h *Ingress) Name() string { return "ai_ingress" }

// Match selects messages and supported notices without side effects.
// Match 无副作用地匹配消息及受支持的通知。
func (h *Ingress) Match(event obdomain.Event) bool {
	notice := event.NoticeType()
	return event.IsMessage() || notice == obdomain.NoticeGroupRecall || notice == obdomain.NoticeFriendRecall || h.fileNotices && isFileNotice(event)
}

func (h *Ingress) EnableFileNotices() {
	h.fileNotices = true
}

// SetNameCallMatcher configures a local match against the receiving account's call names.
// SetNameCallMatcher 配置接收账号称呼的本地匹配。
func (h *Ingress) SetNameCallMatcher(match func(int64, string) bool) {
	h.nameCall = match
}

// SetResearchIngress binds the separate, pre-telemetry research proof handler.
// SetResearchIngress 绑定在遥测之前执行的独立研究证明处理端口。
func (h *Ingress) SetResearchIngress(ingress memorycontracts.ResearchIngress, enabled bool) {
	h.researchIngress, h.researchEnabled = ingress, enabled
}

func (h *Ingress) directText(botID int64, segments []obdomain.Segment) bool {
	for _, seg := range segments {
		if seg.Type != obdomain.SegText && seg.Type != obdomain.SegAt {
			return false
		}
	}
	_, _, _, text, foreign, mentioned := routeSignals(segments, botID)
	if foreign || text == "" {
		return false
	}
	if mentioned {
		return true
	}
	return h.nameCall != nil && h.nameCall(botID, text)
}

// Handle resolves the scope and ingests authorized messages. Unauthorized content
// is dropped before any persistence or telemetry; database failures fail closed.
// Handle 解析作用域并入库已授权消息。未授权内容在任何持久化或遥测之前被丢弃；
// 数据库故障按关闭处理。
func (h *Ingress) Handle(ctx context.Context, bot obdomain.BotID, event obdomain.Event) error {
	receivedAt := time.Now()
	botID := int64(bot)
	if botID <= 0 {
		return nil
	}
	switch event.NoticeType() {
	case obdomain.NoticeGroupRecall:
		return h.recallGroupSource(ctx, botID, event, receivedAt)
	case obdomain.NoticeFriendRecall:
		return h.recallPrivateSource(ctx, botID, event, receivedAt)
	}
	archiveOnly := !event.IsMessage()
	var scopeType scopedomain.ScopeType
	var targetID int64
	if archiveOnly {
		if !h.fileNotices || !isFileNotice(event) || event.UserID <= 0 || int64(event.UserID) == botID {
			return nil
		}
		if event.GroupID > 0 {
			scopeType, targetID = scopedomain.ScopeGroup, int64(event.GroupID)
		} else if event.NoticeType() == "offline_file" {
			scopeType, targetID = scopedomain.ScopePrivate, int64(event.UserID)
		} else {
			return nil
		}
	} else {
		if event.Sender.ID <= 0 {
			event.Sender.ID = event.UserID
		}
		if event.Sender.ID <= 0 || int64(event.Sender.ID) == botID {
			return nil
		}
		switch event.Type {
		case obdomain.TypeGroup:
			scopeType, targetID = scopedomain.ScopeGroup, int64(event.GroupID)
		case obdomain.TypePrivate:
			if event.Sender.ID != event.UserID {
				return nil
			}
			scopeType, targetID = scopedomain.ScopePrivate, int64(event.UserID)
		}
	}
	if targetID <= 0 {
		return nil
	}
	if !archiveOnly {
		if control, reserved := memorycontracts.ParseResearchControl(event.Text()); reserved {
			if h.researchIngress != nil && (h.researchEnabled || control.Withdraw) &&
				scopeType == scopedomain.ScopePrivate && int64(event.Sender.ID) == targetID &&
				event.MessageID != 0 && (len(event.Segments) == 0 ||
				len(event.Segments) == 1 && event.Segments[0].Type == obdomain.SegText) {
				if err := h.researchIngress.ApplyResearchProof(ctx, memorycontracts.ResearchProof{
					BotID: botID, SubjectID: targetID, PlatformMessageID: int64(event.MessageID), Control: control,
				}); err != nil {
					h.logger.Warn("memory research proof processing failed")
				}
			}
			return nil
		}
	}
	policy, err := h.scopes.Resolve(ctx, botID, scopeType, targetID)
	if err != nil {
		h.logger.Warn("ingress scope lookup failed")
		return nil
	}
	if !policy.Enabled {
		return nil
	}
	if archiveOnly {
		var ok bool
		event, ok = fileNoticeMessage(event)
		if !ok {
			return nil
		}
	}
	// OneBot events begin a server-owned trace rather than inheriting a caller's span.
	// OneBot 事件开启服务端自己的 trace，不继承调用方的 span。
	ctx = trace.ContextWithSpanContext(baggage.ContextWithoutBaggage(ctx), trace.SpanContext{})
	ctx = observability.WithTraceName(ctx, "nagi.message.receive")
	ctx, span := tracer().Start(ctx, "nagi.message.receive")
	defer span.End()
	observability.SetTraceName(span, "nagi.message.receive")
	span.SetAttributes(attribute.Bool("in_group", event.InGroup()))
	observation := map[string]any{
		"message_id": int64(event.MessageID),
		"in_group":   event.InGroup(),
		"segments":   len(event.Segments),
	}
	defer func() {
		observability.RecordObservationSecure(ctx, span, "langfuse.observation.input", observation)
	}()

	// Account, sender and target are known before persistence, so they are
	// attached here and ride the context into the scope/persist children. The
	// session id only exists after the row is written and stays on the root.
	// 账号、发送者与目标在落库前就已知，因此在此写入并随上下文传给
	// scope/persist 子 span；会话 ID 只在写库后存在，仅落在根 span。
	var identity observability.Identity
	if policy.StoreMessages && !observability.CredentialsUsed(ctx) {
		identity = h.identities.For(botID, int64(event.Sender.ID), targetID)
	}
	ctx = observability.WithIdentity(ctx, identity)
	observability.SetIdentity(span, identity)

	_, scopeSpan := tracer().Start(ctx, "nagi.ingress.scope")
	scopeSpan.SetAttributes(attribute.String("nagi.scope_type", string(scopeType)))
	observability.SetIdentity(scopeSpan, identity)
	scopeSpan.SetAttributes(
		attribute.Bool("nagi.scope_enabled", policy.Enabled),
		attribute.Bool("nagi.scope_store_messages", policy.StoreMessages),
	)
	observability.RecordObservation(scopeSpan, "langfuse.observation.output", map[string]any{
		"enabled":        policy.Enabled,
		"store_messages": policy.StoreMessages,
		"reply_mode":     string(policy.ReplyMode),
	})
	scopeSpan.End()
	if !policy.StoreMessages {
		if counter, ok := h.ingest.(interface{ CountBlockedIngress(int64) }); ok {
			counter.CountBlockedIngress(botID)
		}
		// Default deny: scopes without explicit enablement and storage consent
		// never persist or process message content.
		// 默认拒绝：未显式开启并同意存储的作用域，绝不持久化或处理消息内容。
		observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
			"dropped": "scope_disabled",
		})
		return nil
	}

	text := event.Text()
	_, control, _ := memorydomain.ParseConsentCommand(botID, event.Segments, text)
	input := domain.IngestInput{
		ReceivedAt:        receivedAt,
		ConsentControl:    !archiveOnly && control,
		ArchiveOnly:       archiveOnly,
		DirectText:        scopeType == scopedomain.ScopeGroup && !archiveOnly && !control && h.directText(botID, event.Segments),
		BotID:             botID,
		Kind:              domain.Kind(scopeType),
		TargetID:          targetID,
		PlatformMessageID: int64(event.MessageID),
		SenderID:          int64(event.Sender.ID),
		Text:              text,
		Segments:          event.Segments,
	}
	kind := trace.SpanKindInternal
	if !input.ConsentControl && !input.ArchiveOnly {
		kind = trace.SpanKindProducer
	}
	persistCtx, persistSpan := tracer().Start(ctx, "nagi.message.persist", trace.WithSpanKind(kind))
	// Store the producer span in the same transaction as the message and job.
	// 在消息和任务的同一事务中保存生产者 span。
	traceCtx := observability.Current(persistCtx)
	input.TraceParent, input.TraceState = traceCtx.TraceParent, traceCtx.TraceState
	observability.SetIdentity(persistSpan, identity)
	result, err := h.ingest.Ingest(persistCtx, input)
	if err != nil {
		persistSpan.RecordError(err)
		persistSpan.End()
		h.logger.Warn("ai ingress persist failed", "error", err, "bot_id", botID)
		return nil
	}
	if h.wake != nil && result.JobID > 0 && !result.Duplicate && !result.SourceRecalled {
		h.wake()
	}
	persistSpan.SetAttributes(
		attribute.Int64("nagi.message_id", result.MessageID),
		attribute.Int64("nagi.job_id", result.JobID),
		attribute.Bool("nagi.duplicate", result.Duplicate),
	)
	observability.RecordObservation(persistSpan, "langfuse.observation.output", map[string]any{
		"message_id": result.MessageID,
		"job_id":     result.JobID,
		"duplicate":  result.Duplicate,
	})
	persistSpan.End()
	if !result.Duplicate && !result.SourceRecalled && !archiveOnly && observability.ContentEnabled() {
		// Export text without CQ metadata such as inline attachments.
		// 仅导出文本，排除内联附件等 CQ 元数据。
		if len(event.Segments) > 0 {
			text = obdomain.PlainText(event.Segments)
		} else {
			text = obdomain.PlainText(obdomain.ParseCQ(text))
		}
		observation["text"] = text
		if text != "" {
			observability.RecordObservationSecure(ctx, span, "langfuse.trace.input", map[string]string{"role": "user", "content": text})
		}
	}

	// Session and message ids are only known after the row exists; attributes
	// can still be added to the open receive span, and Langfuse keeps them for
	// Sessions/Users.
	// 会话与消息 ID 只有在落库后才知道；属性仍可在根 span 结束前追加，
	// Langfuse 会保留它们供 Sessions/Users 使用。
	span.SetAttributes(
		attribute.String("nagi.conversation_id", result.ConversationID),
		attribute.Int64("nagi.message_id", result.MessageID),
		attribute.Int64("nagi.job_id", result.JobID),
	)
	observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
		"stored":          true,
		"conversation_id": result.ConversationID,
		"message_id":      result.MessageID,
		"job_id":          result.JobID,
		"duplicate":       result.Duplicate,
	})
	identity.SessionID = result.ConversationID
	observability.SetIdentity(span, identity)
	return nil
}

func (h *Ingress) recallGroupSource(ctx context.Context, botID int64, event obdomain.Event, receivedAt time.Time) error {
	if event.GroupID <= 0 || event.MessageID == 0 || event.UserID <= 0 || int64(event.UserID) == botID || event.OperatorID() <= 0 {
		return nil
	}
	recaller, ok := h.ingest.(application.GroupSourceRecaller)
	if !ok {
		return fmt.Errorf("conversation: recall ingress unavailable")
	}
	return recaller.RecallGroupSource(ctx, domain.GroupRecall{
		BotID: botID, GroupID: int64(event.GroupID), PlatformMessageID: int64(event.MessageID),
		SenderID: int64(event.UserID), OperatorID: int64(event.OperatorID()), ReceivedAt: receivedAt,
	})
}

func (h *Ingress) recallPrivateSource(ctx context.Context, botID int64, event obdomain.Event, receivedAt time.Time) error {
	peer := int64(event.UserID)
	if peer <= 0 || peer == botID || event.GroupID != 0 || event.MessageID == 0 {
		return nil
	}
	recaller, ok := h.ingest.(application.PrivateSourceRecaller)
	if !ok {
		return fmt.Errorf("conversation: private recall ingress unavailable")
	}
	return recaller.RecallPrivateSource(ctx, domain.PrivateRecall{
		BotID: botID, PeerID: peer, PlatformMessageID: int64(event.MessageID), ReceivedAt: receivedAt,
	})
}

var _ botcontracts.Handler = (*Ingress)(nil)

// tracer returns the shared no-op-safe tracer.
// tracer 返回共享的、无 SDK 时为 no-op 的 tracer。
func tracer() trace.Tracer {
	return otel.Tracer("github.com/HappyLadySauceM/Nagi/internal/conversation")
}
