package observability

import (
	"context"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	observationTypeKey = "langfuse.observation.type"
	einoScopeName      = "github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	einoComponentKey   = "langfuse.observation.metadata.eino_component"
)

type spanNameExporter struct{ sdktrace.SpanExporter }

func (e spanNameExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	named := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, span := range spans {
		named[i] = namedSpan{ReadOnlySpan: span, name: safeSpanName(span)}
	}
	return e.SpanExporter.ExportSpans(ctx, named)
}

type namedSpan struct {
	sdktrace.ReadOnlySpan
	name string
}

func (s namedSpan) Name() string { return s.name }

const RelationShadowCaptureSpan = "nagi.intent.relation_shadow.capture"

func safeSpanName(span sdktrace.ReadOnlySpan) string {
	name := span.Name()
	if span.InstrumentationScope().Name == einoScopeName {
		return einoSpanName(name, spanString(span, einoComponentKey))
	}
	switch name {
	case "nagi.memory.extract.verify", "nagi.memory.route", "nagi.memory.image", "nagi.memory.compare", "nagi.memory.portrait", "nagi.memory.index",
		"nagi.conversation.digest", "nagi.intent.model", RelationShadowCaptureSpan, "nagi.startup", "nagi.message.receive", "nagi.ingress.scope", "nagi.message.persist",
		"nagi.message.process", "nagi.message.finalize", "nagi.agent.run", "nagi.response.validate",
		"nagi.outbound.reserve", "nagi.onebot.send", "nagi.intent.classify", "nagi.intent.load_context",
		"nagi.media.archive", "nagi.memory.rewrite", "nagi.memory.extract.model", "nagi.memory.rewrite.model", "nagi.memory.maintenance.model", "nagi.memory.core.load", "nagi.memory.lookup":
		return name
	case "nagi.tool":
		if id := safeToolID(spanString(span, "nagi.tool_id")); id != "" {
			return "nagi.tool." + id
		}
		return "nagi.tool"
	}
	switch spanString(span, observationTypeKey) {
	case "generation":
		return "nagi.model.generate"
	case "agent":
		return "nagi.agent.execute"
	case "tool":
		return "nagi.tool.invoke"
	case "chain":
		return "nagi.chain.execute"
	case "retriever":
		return "nagi.retriever.search"
	case "embedding":
		return "nagi.model.embed"
	case "event":
		return "nagi.event"
	default:
		return "nagi.operation"
	}
}

func spanString(span sdktrace.ReadOnlySpan, key attribute.Key) string {
	for _, attr := range span.Attributes() {
		if attr.Key == key && attr.Value.Type() == attribute.STRING {
			return attr.Value.AsString()
		}
	}
	return ""
}

// The pinned Eino callback emits RunInfo.Component as an attribute and uses
// RunInfo.Name as the span name. Match known pairs without forwarding either field.
func einoSpanName(name, component string) string {
	switch component {
	case "Chain":
		if name == "nagi_replier" {
			return "nagi.agent.reply_workflow"
		}
		return "nagi.agent.chain"
	case "Graph":
		if name == "ReAct" {
			return "nagi.agent.react_loop"
		}
		return "nagi.agent.graph"
	case "Lambda":
		switch name {
		case "Init":
			return "nagi.agent.initialize"
		case "ChatModel":
			return "nagi.agent.call_model"
		case "CancelCheck":
			return "nagi.agent.check_cancellation"
		case "AfterToolCallsCancelCheck":
			return "nagi.agent.check_cancellation_after_tools"
		case "AfterToolCalls":
			return "nagi.agent.after_tools"
		case "AfterAgent":
			return "nagi.agent.finalize"
		case "ToolNodeToEndConverter":
			return "nagi.agent.finish_from_tool"
		default:
			return "nagi.workflow.step"
		}
	case "ToolsNode":
		return "nagi.agent.dispatch_tools"
	case "ChatModel", "AgenticModel":
		return "nagi.model.generate"
	case "ChatTemplate", "AgenticChatTemplate":
		return "nagi.prompt.render"
	case "Tool":
		// ToBaseTools changes the built-in tool ID's dot to an underscore.
		if id := safeToolID(strings.Replace(name, "_", ".", 1)); id != "" {
			return "nagi.tool.invoke." + id
		}
		return "nagi.tool.invoke"
	case "Agent", "AgenticAgent":
		return "nagi.agent.execute"
	case "Embedding":
		return "nagi.model.embed"
	case "Retriever":
		return "nagi.retriever.search"
	case "Workflow":
		return "nagi.workflow.execute"
	default:
		return "nagi.workflow.operation"
	}
}

// Keep plug-in supplied names out of the dashboard unless the ID is a built-in operation.
func safeToolID(id string) string {
	switch id {
	case "system.current_time", "web.search", "history.search", "memory.detail", "memory.source",
		"qq.send_voice_current", "qq.send_msg", "qq.delete_msg", "qq.get_msg", "qq.get_forward_msg",
		"qq.send_like", "qq.mute_group_member", "qq.kick_group_member", "qq.leave_current_group",
		"qq.set_group_kick", "qq.set_group_ban", "qq.set_group_anonymous_ban", "qq.set_group_whole_ban",
		"qq.set_group_admin", "qq.set_group_anonymous", "qq.set_group_card", "qq.set_group_name",
		"qq.set_group_leave", "qq.set_group_special_title", "qq.set_friend_add_request", "qq.set_group_add_request",
		"qq.get_login_info", "qq.get_stranger_info", "qq.get_friend_list", "qq.get_group_info", "qq.get_group_list",
		"qq.get_group_member_info", "qq.get_group_member_list", "qq.get_group_honor_info", "qq.get_cookies",
		"qq.get_csrf_token", "qq.get_credentials", "qq.get_record", "qq.get_image", "qq.get_status",
		"qq.get_version_info", "qq.set_restart", "qq.clean_cache":
		return id
	}
	return ""
}
