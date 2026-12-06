// Built-in memory read tools. They are exposed only when the run's scope has
// allow_memory_read; original source text additionally requires
// allow_history_read and an exact stored source message in the same conversation.
// 内置记忆读取工具。仅当运行作用域具备 allow_memory_read 时暴露；
// 原始来源文本还要求 allow_history_read，并且来源消息必须位于同一会话。
package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
)

// MemoryReader is the narrow memory-detail surface this provider needs.
// MemoryReader 是本提供方需要的窄记忆详情接口。
type MemoryReader interface {
	RecallDetail(ctx context.Context, req memorycontracts.DetailRequest) (memorycontracts.Memory, bool, error)
}

// SourceMessageReader returns one exact source message only for its own bot.
// SourceMessageReader 仅返回属于自身机器人的一条确切来源消息。
type SourceMessageReader interface {
	MessageSource(ctx context.Context, botID, messageID int64) (conversationID string, text string, found bool, err error)
}

// Tool result budgets keep a single memory call from flooding the model even
// when the stored entry or source message is unusually large. The guard also
// applies its configured byte limit.
// 工具结果预算避免单次记忆调用用超长条目或来源消息淹没模型；
// 守卫本身还会应用配置的字节上限。
const (
	maxMemoryToolContentRunes = 1200
	maxMemoryToolSourceRunes  = 600
)

// boundToolText truncates a tool field with an ellipsis at the rune budget.
// boundToolText 按字数预算截断工具字段并追加省略号。
func boundToolText(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

type memoryProvider struct {
	memories MemoryReader
	sources  SourceMessageReader
}

// NewMemoryProvider builds the provider.
// NewMemoryProvider 构建提供方。
func NewMemoryProvider(memories MemoryReader, sources SourceMessageReader) contracts.ToolProvider {
	return memoryProvider{memories: memories, sources: sources}
}

// Manifest identifies the provider.
// Manifest 标识提供方。
func (memoryProvider) Manifest() contracts.Manifest {
	return contracts.Manifest{ID: "builtin.memory", Version: "1", Description: "当前会话的长期记忆检索、来源与后台学习"}
}

// Tools exposes scoped memory reads and a request to queue learning.
// Tools 提供会话内的记忆读取和后台学习申请。
func (p memoryProvider) Tools(context.Context) ([]contracts.RegisteredTool, error) {
	tools := []contracts.RegisteredTool{
		{
			Descriptor: contracts.ToolDescriptor{
				ID:          contracts.MemoryDetailToolID,
				Description: "读取一条当前会话可见的长期记忆详情和已存来源信息；参数 memory_id",
				Category:    contracts.CategoryMemory,
				RiskLevel:   contracts.RiskRead,
				ReadOnly:    true,
				Parameters: map[string]contracts.Parameter{
					"memory_id": {Type: "string", Description: "记忆 ID", Required: true},
				},
			},
			Invoke: p.detail,
		},
		{
			Descriptor: contracts.ToolDescriptor{
				ID:          contracts.MemorySourceToolID,
				Description: "读取一条长期记忆的原始来源文本；仅在同一会话且已授权历史读取时可用；参数 memory_id",
				Category:    contracts.CategoryMemory,
				RiskLevel:   contracts.RiskRead,
				ReadOnly:    true,
				Parameters: map[string]contracts.Parameter{
					"memory_id": {Type: "string", Description: "记忆 ID", Required: true},
				},
			},
			Invoke: p.source,
		},
	}
	if _, ok := p.memories.(memorySearcher); ok {
		tools = append(tools, contracts.RegisteredTool{
			Descriptor: contracts.ToolDescriptor{
				ID: contracts.MemorySearchToolID, Category: contracts.CategoryMemory, RiskLevel: contracts.RiskRead, ReadOnly: true,
				Description: "按需搜索当前会话可用的长期记忆，先看摘要和记忆 ID，必要时再读详情。subject 可为 current_user、relationship 或 conversation",
				Parameters: map[string]contracts.Parameter{
					"query":   {Type: "string", Required: true, Description: "要检索的事实或经历"},
					"subject": {Type: "string", Description: "current_user、relationship 或 conversation，默认 conversation"},
				},
			},
			Invoke: p.search,
		})
	}
	if _, ok := p.memories.(memoryLearningQueue); ok {
		tools = append(tools, contracts.RegisteredTool{
			Descriptor: contracts.ToolDescriptor{
				ID: contracts.MemoryProposeToolID, Category: contracts.CategoryMemory, RiskLevel: contracts.RiskWrite,
				Description: "安排后台学习器核对当前实际发言中的记忆变更。",
				Permission:  "memory.propose_update",
			},
			Invoke: p.propose,
		})
	}
	return tools, nil
}

// Close is a no-op for the built-in provider.
// Close 对内置提供方是空操作。
func (memoryProvider) Close(context.Context) error { return nil }

func (p memoryProvider) detail(ctx context.Context, argumentsInJSON string) (string, error) {
	scope, ok := pluginsapp.ScopeFrom(ctx)
	if !ok {
		return "", fmt.Errorf("memory tool: missing run scope")
	}
	if !scope.AllowMemoryRead {
		return "error: 未授权读取长期记忆", nil
	}
	item, found, err := p.lookup(ctx, scope, argumentsInJSON)
	if err != nil {
		return "", err
	}
	if !found {
		return "error: 记忆不可见或已失效", nil
	}
	out := map[string]any{
		"id":         item.ID,
		"content":    boundToolText(item.Content, maxMemoryToolContentRunes),
		"visibility": item.Visibility,
	}
	if !item.UpdatedAt.IsZero() {
		out["updated_at"] = item.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z07:00")
	}
	if strings.TrimSpace(item.Source) != "" {
		out["source"] = boundToolText(item.Source, maxMemoryToolSourceRunes)
	}
	if item.SourceMessageID != 0 {
		out["source_message_id"] = item.SourceMessageID
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("memory tool: marshal detail: %w", err)
	}
	if item.ConsentIdentity != "" {
		observability.SuppressContent(ctx)
	}
	p.track(ctx, scope, item, contracts.MemoryDetailToolID)
	return string(payload), nil
}

func (p memoryProvider) source(ctx context.Context, argumentsInJSON string) (string, error) {
	scope, ok := pluginsapp.ScopeFrom(ctx)
	if !ok {
		return "", fmt.Errorf("memory tool: missing run scope")
	}
	if !scope.AllowMemoryRead {
		return "error: 未授权读取长期记忆", nil
	}
	if !scope.AllowHistoryRead {
		return "error: 未授权读取历史原文", nil
	}
	item, found, err := p.lookup(ctx, scope, argumentsInJSON)
	if err != nil {
		return "", err
	}
	if !found {
		return "error: 记忆不可见或已失效", nil
	}
	if item.SourceMessageID == 0 {
		return "error: 该记忆没有确切来源", nil
	}
	if p.sources == nil {
		return "error: 来源读取不可用", nil
	}
	conversationID, text, found, err := p.sources.MessageSource(ctx, scope.BotID, item.SourceMessageID)
	if err != nil {
		return "", fmt.Errorf("memory tool: read source: %w", err)
	}
	if !found {
		return "error: 来源原文不可用（可能已删除或超过留存期）", nil
	}
	if conversationID != scope.ConversationID {
		return "error: 来源原文不在当前会话的历史读取范围", nil
	}
	p.track(ctx, scope, item, contracts.MemorySourceToolID)
	return boundToolText(text, maxMemoryToolSourceRunes), nil
}

func (p memoryProvider) lookup(ctx context.Context, scope pluginsapp.Scope, argumentsInJSON string) (memorycontracts.Memory, bool, error) {
	if p.memories == nil {
		return memorycontracts.Memory{}, false, nil
	}
	var args struct {
		MemoryID string `json:"memory_id"`
	}
	if err := json.Unmarshal([]byte(argumentsInJSON), &args); err != nil {
		return memorycontracts.Memory{}, false, fmt.Errorf("memory tool: invalid arguments: %w", err)
	}
	args.MemoryID = strings.TrimSpace(args.MemoryID)
	if args.MemoryID == "" {
		return memorycontracts.Memory{}, false, fmt.Errorf("memory tool: memory_id is required")
	}
	if _, err := uuid.Parse(args.MemoryID); err != nil {
		return memorycontracts.Memory{}, false, fmt.Errorf("memory tool: memory_id is invalid")
	}
	return p.memories.RecallDetail(ctx, memorycontracts.DetailRequest{
		BotID: scope.BotID, Kind: scope.Kind, TargetID: scope.TargetID,
		ConversationID: scope.ConversationID, MemoryID: args.MemoryID, SenderID: scope.SenderID,
	})
}

func (p memoryProvider) track(ctx context.Context, scope pluginsapp.Scope, item memorycontracts.Memory, toolID string) {
	track := memorycontracts.TrackVersionedRead
	if toolID == contracts.MemorySourceToolID {
		track = memorycontracts.TrackHistorySourceRead
	}
	track(ctx, p.memories, memorycontracts.DetailRequest{
		BotID: scope.BotID, Kind: scope.Kind, TargetID: scope.TargetID, ConversationID: scope.ConversationID,
		SenderID: scope.SenderID, MemoryID: item.ID,
	}, item, func(call context.Context) error {
		if scope.Reauthorize == nil {
			return memorycontracts.ErrReadChanged
		}
		if err := scope.Reauthorize(call, contracts.ToolDescriptor{ID: toolID, Category: contracts.CategoryMemory, RiskLevel: contracts.RiskRead, ReadOnly: true}); err != nil {
			return err
		}
		if toolID == contracts.MemorySourceToolID {
			if scope.AuthorizeHistory == nil {
				return memorycontracts.ErrReadChanged
			}
			if err := scope.AuthorizeHistory(call); err != nil {
				return err
			}
			conversationID, _, found, err := p.sources.MessageSource(call, scope.BotID, item.SourceMessageID)
			if err != nil || !found || conversationID != scope.ConversationID {
				return memorycontracts.ErrReadChanged
			}
		}
		return nil
	})
}

type memorySearcher interface {
	Recall(context.Context, memorycontracts.RecallRequest) (memorycontracts.RecallResult, error)
}

type memoryLearningQueue interface {
	QueueCurrentLearning(context.Context, memorycontracts.LearningRequest) (bool, error)
}

func (p memoryProvider) search(ctx context.Context, arguments string) (string, error) {
	scope, ok := pluginsapp.ScopeFrom(ctx)
	searcher, available := p.memories.(memorySearcher)
	if !ok || !available || !scope.AllowMemoryRead {
		return "error: 未授权检索长期记忆", nil
	}
	var in struct {
		Query   string `json:"query"`
		Subject string `json:"subject"`
	}
	if err := json.Unmarshal([]byte(arguments), &in); err != nil {
		return "", fmt.Errorf("memory search: invalid arguments")
	}
	query := strings.TrimSpace(in.Query)
	if query == "" || utf8.RuneCountInString(query) > 256 {
		return "", fmt.Errorf("memory search: invalid query length")
	}
	req := memorycontracts.RecallRequest{BotID: scope.BotID, Kind: scope.Kind, TargetID: scope.TargetID, ConversationID: scope.ConversationID,
		Query: query, AllowRewrite: true, Limit: 3, SpeakerType: "user", SpeakerID: strconv.FormatInt(scope.SenderID, 10)}
	switch in.Subject {
	case "current_user":
		req.SubjectType, req.SubjectID, req.SubjectSource = "user", req.SpeakerID, "self"
	case "relationship":
		req.SubjectType, req.SubjectID, req.SubjectSource = "relationship", fmt.Sprintf("%d:%d", scope.BotID, scope.SenderID), "self"
	case "conversation", "":
		if scope.Kind == "group" {
			req.SubjectType, req.SubjectID, req.SubjectSource = "group", strconv.FormatInt(scope.TargetID, 10), "explicit_group"
		} else {
			req.SubjectType, req.SubjectID, req.SubjectSource = "user", req.SpeakerID, "self"
		}
	default:
		return "", fmt.Errorf("memory search: invalid subject")
	}
	result, err := searcher.Recall(ctx, req)
	if err != nil {
		return "", fmt.Errorf("memory search failed")
	}
	type preview struct {
		ID      string `json:"memory_id"`
		Content string `json:"content"`
	}
	items := make([]preview, 0, len(result.Items))
	for _, hit := range result.Items {
		item := memorycontracts.Memory{ID: hit.MemoryID, AuthorizationVersion: hit.AuthorizationVersion, UpdatedAt: hit.UpdatedAt,
			SourceMessageID: hit.SourceMessageID, SourceSenderID: hit.SourceSenderID, ConsentIdentity: hit.ConsentIdentity}
		if item.ConsentIdentity != "" {
			observability.SuppressContent(ctx)
		}
		p.track(ctx, scope, item, contracts.MemorySearchToolID)
		items = append(items, preview{ID: item.ID, Content: boundToolText(hit.Content, 380)})
	}
	data, err := json.Marshal(items)
	return string(data), err
}

func (p memoryProvider) propose(ctx context.Context, _ string) (string, error) {
	scope, ok := pluginsapp.ScopeFrom(ctx)
	queue, available := p.memories.(memoryLearningQueue)
	if !ok || !available || !scope.AllowMemoryWrite {
		return "error: 未授权后台学习", nil
	}
	queued, err := queue.QueueCurrentLearning(ctx, memorycontracts.LearningRequest{BotID: scope.BotID, TargetID: scope.TargetID,
		UserID: scope.SenderID, JobID: scope.JobID, Kind: scope.Kind, ConversationID: scope.ConversationID, ClaimToken: scope.ClaimToken})
	if err != nil {
		return "", fmt.Errorf("memory update scheduling failed")
	}
	if !queued {
		return "error: 当前发言已失效或未获学习授权", nil
	}
	return "已受理当前发言的后台学习请求。", nil
}
