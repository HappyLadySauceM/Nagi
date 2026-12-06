// Package domain defines the long-term memory model with visibility levels.
// memory/domain 定义带可见性分层的长期记忆模型。
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Visibility controls which conversations may read a memory.
// Visibility 控制哪些会话可以读取一条记忆。
type Visibility string

// Supported visibility levels; bot_shared requires administrator approval.
// 支持的可见性级别；bot_shared 需要管理员批准。
const (
	VisibilityBotShared    Visibility = "bot_shared"
	VisibilityGroup        Visibility = "group"
	VisibilityPrivateUser  Visibility = "private_user"
	VisibilityConversation Visibility = "conversation"
)

// Valid reports whether the visibility is supported.
// Valid 报告可见性是否受支持。
func (v Visibility) Valid() bool {
	switch v {
	case VisibilityBotShared, VisibilityGroup, VisibilityPrivateUser, VisibilityConversation:
		return true
	}
	return false
}

// Status is the memory lifecycle state.
// Status 是记忆生命周期状态。
type Status string

// Supported statuses: candidates need approval before becoming active.
// 支持的状态：候选需审核后才激活。
const (
	StatusCandidate  Status = "candidate"
	StatusActive     Status = "active"
	StatusSuperseded Status = "superseded"
	StatusArchived   Status = "archived"
	StatusDeleted    Status = "deleted"
)

// Origin marks whether a memory was entered manually or extracted automatically.
// Origin 标记记忆来自人工录入还是自动提取。
type Origin string

const (
	OriginManual     Origin = "manual"
	OriginExtraction Origin = "extraction"
)

// Valid reports whether the origin is supported.
// Valid 报告来源类型是否受支持。
func (o Origin) Valid() bool { return o == OriginManual || o == OriginExtraction }

// SubjectType identifies what a memory's subject id refers to.
// SubjectType 标识记忆主体 ID 指代的对象。
type SubjectType string

const (
	SubjectUser         SubjectType = "user"
	SubjectGroup        SubjectType = "group"
	SubjectUnknown      SubjectType = "unknown"
	SubjectRelationship SubjectType = "relationship"
	SubjectAgent        SubjectType = "agent"
)

// Valid reports whether the subject type is supported.
// Valid 报告主体类型是否受支持。
func (t SubjectType) Valid() bool {
	return t == SubjectUser || t == SubjectGroup || t == SubjectUnknown || t == SubjectRelationship || t == SubjectAgent
}

type EvidenceKind string

const (
	EvidenceFact        EvidenceKind = "fact"
	EvidenceSelfReport  EvidenceKind = "self_report"
	EvidenceObservation EvidenceKind = "observation"
	EvidenceInference   EvidenceKind = "inference"
)

func (e EvidenceKind) Valid() bool {
	switch e {
	case EvidenceFact, EvidenceSelfReport, EvidenceObservation, EvidenceInference:
		return true
	}
	return false
}

// Valid reports whether the status is supported.
// Valid 报告状态是否受支持。
func (s Status) Valid() bool {
	switch s {
	case StatusCandidate, StatusActive, StatusSuperseded, StatusArchived, StatusDeleted:
		return true
	}
	return false
}

// Memory is one long-term memory entry.
// Memory 是一条长期记忆。
type Memory struct {
	AuthorizationVersion int64             `json:"authorization_version"`
	ConsentIdentity      string            `json:"-"`
	FactKey              string            `json:"-"`
	FactProposal         *FactProposal     `json:"-"`
	ProfileProposal      *ProfileProposal  `json:"-"`
	Learning             *LearningProposal `json:"-"`
	FactSources          []FactSource      `json:"-"`
	ID                   string
	BotID                int64
	Visibility           Visibility
	OwnerKey             string
	Content              string
	Category             string
	StructuredContent    map[string]any
	EvidenceKind         EvidenceKind
	SourceConversationID string
	SourceMessageID      int64
	Source               string
	SourceSenderID       int64
	Origin               Origin
	SubjectType          SubjectType
	SubjectID            string
	DedupeKey            string
	ReviewReason         string
	Confidence           float64
	Status               Status
	ApprovedBy           string
	Pinned               bool
	ArchivedAt           time.Time
	PurgeAfter           time.Time
	ArchiveReason        ArchiveReason
	ExpiresAt            time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// Validate checks visibility, owner and content requirements.
// Validate 校验可见性、归属与内容要求。
func (m Memory) Validate() error {
	if !m.Visibility.Valid() {
		return fmt.Errorf("memory: invalid visibility %q", m.Visibility)
	}
	if m.BotID <= 0 {
		return fmt.Errorf("memory: bot id must be positive")
	}
	// bot_shared memories must never carry a personal owner binding.
	// bot_shared 记忆不得携带个人归属。
	if m.Visibility == VisibilityBotShared && m.OwnerKey != "" {
		return fmt.Errorf("memory: bot_shared memory must not have an owner key")
	}
	if m.Visibility != VisibilityBotShared && m.OwnerKey == "" {
		return fmt.Errorf("memory: visibility %s requires an owner key", m.Visibility)
	}
	if strings.TrimSpace(m.Content) == "" {
		return fmt.Errorf("memory: content must not be empty")
	}
	if m.Confidence < 0 || m.Confidence > 1 {
		return fmt.Errorf("memory: confidence must be within [0,1]")
	}
	if m.Origin != "" && !m.Origin.Valid() {
		return fmt.Errorf("memory: invalid origin %q", m.Origin)
	}
	if m.SubjectType != "" && !m.SubjectType.Valid() {
		return fmt.Errorf("memory: invalid subject type %q", m.SubjectType)
	}
	if (m.SubjectType != "" && m.SubjectType != SubjectUnknown) && strings.TrimSpace(m.SubjectID) == "" {
		return fmt.Errorf("memory: subject id is required for subject type %s", m.SubjectType)
	}
	if m.EvidenceKind != "" && !m.EvidenceKind.Valid() {
		return fmt.Errorf("memory: invalid evidence kind %q", m.EvidenceKind)
	}
	if m.Visibility == VisibilityPrivateUser && m.SubjectType == SubjectGroup {
		return fmt.Errorf("memory: private memory cannot have a group subject")
	}
	return nil
}

// ComputeDedupeKey builds a structured, length-prefixed key from the complete
// scope, subject and exact stored content. It deliberately does not case-fold
// or collapse interior whitespace, and length prefixes prevent delimiter
// collisions between fields.
// ComputeDedupeKey 使用完整作用域、主体与精确存储内容生成长度前缀去重键；
// 刻意不做大小写折叠或内部空白折叠，长度前缀避免字段分隔符碰撞。
func ComputeDedupeKey(botID int64, visibility Visibility, ownerKey string, subjectType SubjectType, subjectID, content string) string {
	var builder strings.Builder
	writeField := func(value string) {
		builder.WriteString(strconv.Itoa(len(value)))
		builder.WriteByte(':')
		builder.WriteString(value)
	}
	writeField("v1")
	writeField(strconv.FormatInt(botID, 10))
	writeField(string(visibility))
	writeField(ownerKey)
	writeField(string(subjectType))
	writeField(subjectID)
	writeField(strings.TrimSpace(content))
	sum := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(sum[:])
}

// ExtractionUnknownSubjectID returns a stable provenance identity for an
// unknown extraction subject. The source message and sender are kept together
// so unrelated speakers with identical text cannot collapse into one subject.
// ExtractionUnknownSubjectID 返回未知提取主体的稳定出处标识；来源消息与发送者
// 一同参与，避免不同发送者的相同文本被合并为同一主体。
func ExtractionUnknownSubjectID(sourceMessageID, sourceSenderID int64) string {
	return "source:" + strconv.FormatInt(sourceMessageID, 10) + ":" + strconv.FormatInt(sourceSenderID, 10)
}

// VisibleTo reports whether the memory may be read by the given conversation.
// The caller must also verify the memory is active and unexpired.
// VisibleTo 报告该记忆是否可被指定会话读取；调用方还必须校验激活与未过期状态。
func (m Memory) VisibleTo(kind string, targetID int64, conversationID string) bool {
	switch m.Visibility {
	case VisibilityBotShared:
		return false
	case VisibilityGroup:
		return kind == "group" && m.OwnerKey == fmt.Sprint(targetID)
	case VisibilityPrivateUser:
		return kind == "private" && m.OwnerKey == fmt.Sprint(targetID)
	case VisibilityConversation:
		return conversationID != "" && m.OwnerKey == conversationID
	default:
		return false
	}
}

// SearchRequest is the visibility-filtered retrieval input; Kind is "group" or
// "private" and ConversationID optionally widens to one conversation's memories.
// SearchRequest 是经可见性过滤的检索输入；Kind 为 "group" 或 "private"，
// ConversationID 可选地扩展到单会话记忆。
type ReplyJob struct {
	ID    int64
	Claim string
}

type SearchRequest struct {
	ReplyJob        ReplyJob
	AllowCrossGroup bool
	BotID           int64
	Kind            string
	TargetID        int64
	ConversationID  string
	Query           string
	Keywords        []QueryTerm
	Limit           int
}

// ListFilter is the management listing filter.
// ListFilter 是管理端列表过滤条件。
type ListFilter struct {
	BotID      *int64
	Visibility Visibility
	OwnerKey   string
	Status     Status
	Search     string
	Page       int
	Limit      int
}

// Normalized clamps the paging fields of the filter.
// Normalized 收敛过滤条件的分页字段。
func (f ListFilter) Normalized() ListFilter {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.Limit < 1 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	return f
}

// Offset is the SQL offset for the normalized filter.
// Offset 返回规范化过滤条件的 SQL 偏移量。
func (f ListFilter) Offset() int { return (f.Page - 1) * f.Limit }

// QueryTerm is one normalized search term and its weight class.
// QueryTerm 是一个规范化检索词及其权重类别。
type QueryTerm struct {
	Term   string
	Kind   string
	Common bool
}

// KeywordLimit bounds the number of search tokens extracted from one query.
// KeywordLimit 限制单条查询提取的检索词数量。
const KeywordLimit = 8

// queryStopWords drops true stop words before scoring. Low-information words
// that still carry some context are retained as Common terms instead.
// queryStopWords 在评分前丢弃真正的停用词；仍携带少量上下文的低信息词保留为
// Common 词，而不是直接丢弃。
var queryStopWords = map[string]struct{}{
	"的是": {}, "了吗": {}, "嗯嗯": {}, "啊啊": {}, "哦哦": {},
}

// queryCommonWords marks low-information terms that cannot establish recall
// eligibility on their own; they only add a small amount to the score.
// queryCommonWords 标记不能单独建立召回资格的低信息词；它们只贡献少量分数。
var queryCommonWords = map[string]struct{}{
	"这个": {}, "那个": {}, "什么": {}, "怎么": {}, "觉得": {}, "我们": {},
	"你们": {}, "他们": {}, "可以": {}, "一下": {}, "还是": {}, "没有": {},
	"就是": {}, "不是": {}, "然后": {}, "现在": {}, "时候": {}, "那么": {},
	"这么": {}, "如果": {}, "因为": {}, "所以": {}, "但是": {}, "而且": {},
	"已经": {}, "一个": {}, "一种": {}, "能否": {}, "是否": {}, "好的": {},
	"hi": {},
}

// QueryKeywords extracts bounded keyword terms from a free-form chat query.
// Han runs become overlapping two-rune windows; ASCII/digit runs stay whole.
// The result is de-duplicated and capped by KeywordLimit.
// QueryKeywords 从自由文本查询中提取有界检索词：中文按双字滑窗，ASCII/数字整体保留；
// 结果去重并受 KeywordLimit 限制。
func QueryKeywords(query string) []QueryTerm {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	out := make([]QueryTerm, 0, KeywordLimit)
	seen := make(map[string]struct{}, KeywordLimit)
	add := func(token, kind string) {
		if token == "" || len(out) >= KeywordLimit {
			return
		}
		if _, exists := seen[token]; exists {
			return
		}
		if _, stop := queryStopWords[token]; stop {
			return
		}
		_, common := queryCommonWords[token]
		seen[token] = struct{}{}
		out = append(out, QueryTerm{Term: token, Kind: kind, Common: common})
	}
	run := make([]rune, 0, 16)
	runASCII := false
	flush := func() {
		if len(run) == 0 {
			return
		}
		if runASCII {
			if len(run) >= 2 {
				add(strings.ToLower(string(run)), "ascii")
			}
		} else {
			for i := 0; i+1 < len(run); i++ {
				add(string(run[i:i+2]), "cjk_bigram")
			}
		}
		run = run[:0]
	}
	for _, r := range query {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		ascii := r <= unicode.MaxASCII
		if len(run) > 0 && ascii != runASCII {
			flush()
		}
		runASCII = ascii
		run = append(run, r)
	}
	flush()
	return out
}

// HasRecallKeyword reports whether the query contains at least one term that
// is allowed to establish recall eligibility.
// HasRecallKeyword 报告查询是否至少包含一个可建立召回资格的词。
func HasRecallKeyword(query string) bool {
	for _, term := range QueryKeywords(query) {
		if !term.Common {
			return true
		}
	}
	return false
}
