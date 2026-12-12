package infrastructure

import (
	"cmp"
	"context"
	"entgo.io/ent/dialect/sql"
	"fmt"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent"
	c "github.com/HappyLadySauceM/Nagi/pkg/db/ent/conversation"
	m "github.com/HappyLadySauceM/Nagi/pkg/db/ent/memory"
	msg "github.com/HappyLadySauceM/Nagi/pkg/db/ent/message"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent/predicate"
	"github.com/google/uuid"
	"slices"
	"time"
)

type Repo struct {
	pool        *db.Pool
	maintenance config.MemoryMaintenance
	recallUses  chan maintenanceUse
}

func NewRepo(pool *db.Pool, options ...config.MemoryMaintenance) (*Repo, error) {
	if pool == nil {
		return nil, fmt.Errorf("memory: pool required")
	}
	maintenance := config.DefaultMemoryMaintenance()
	if len(options) > 0 && options[0] != (config.MemoryMaintenance{}) {
		maintenance = options[0]
	}
	return &Repo{pool: pool, maintenance: maintenance}, nil
}
func uuidNewString() string { return uuid.NewString() }
func (r *Repo) Insert(ctx context.Context, v domain.Memory) (string, error) {
	id := v.ID
	if id == "" {
		id = uuidNewString()
	}
	key, err := uuid.Parse(id)
	if err != nil {
		return "", err
	}
	origin := v.Origin
	if origin == "" {
		origin = domain.OriginManual
	}
	b := r.pool.Client.Memory.Create().SetID(key).SetBotID(v.BotID).SetVisibility(string(v.Visibility)).SetOwnerKey(v.OwnerKey).SetContent(v.Content).SetSource(v.Source).SetConfidence(float32(v.Confidence)).SetStatus(string(v.Status)).SetApprovedBy(v.ApprovedBy).SetOrigin(string(origin)).SetReviewReason(v.ReviewReason)
	if v.Category != "" {
		b.SetCategory(v.Category)
	}
	if v.StructuredContent != nil {
		b.SetStructuredContent(v.StructuredContent)
	}
	if v.EvidenceKind != "" {
		b.SetEvidenceKind(string(v.EvidenceKind))
	}
	if v.SourceConversationID != "" {
		conversationID, err := uuid.Parse(v.SourceConversationID)
		if err != nil {
			return "", err
		}
		b.SetSourceConversationID(conversationID)
	}
	if v.SourceMessageID != 0 {
		b.SetSourceMessageID(v.SourceMessageID)
	}
	if v.SourceSenderID != 0 {
		b.SetSourceSenderID(v.SourceSenderID)
	}
	if v.SubjectType != "" {
		b.SetSubjectType(string(v.SubjectType))
	}
	if v.SubjectID != "" {
		b.SetSubjectID(v.SubjectID)
	}
	if v.DedupeKey != "" {
		b.SetDedupeKey(v.DedupeKey)
	}
	if !v.ExpiresAt.IsZero() {
		b.SetExpiresAt(v.ExpiresAt)
	}
	if err := b.Exec(ctx); err != nil {
		return "", err
	}
	return id, nil
}
func (r *Repo) Get(ctx context.Context, id string) (domain.Memory, bool, error) {
	key, err := uuid.Parse(id)
	if err != nil {
		return domain.Memory{}, false, err
	}
	v, err := r.pool.Client.Memory.Get(ctx, key)
	if ent.IsNotFound(err) {
		return domain.Memory{}, false, nil
	}
	if err != nil {
		return domain.Memory{}, false, err
	}
	return memoryModel(v), true, nil
}
func (r *Repo) Update(ctx context.Context, v domain.Memory) error {
	current, found, err := r.Get(ctx, v.ID)
	if err != nil {
		return err
	}
	if !found {
		return memoryapp.ErrMemoryNotFound
	}
	if current.Status != v.Status || current.ApprovedBy != v.ApprovedBy {
		return memoryapp.ErrMemoryStatusConflict
	}
	v.BotID = current.BotID
	return r.UpdateMemoryLocked(ctx, v)
}
func (r *Repo) Delete(ctx context.Context, id string) (bool, error) { return r.DeleteMemory(ctx, id) }
func (r *Repo) List(ctx context.Context, f domain.ListFilter) ([]domain.Memory, int64, error) {
	q := r.pool.Client.Memory.Query().Where(m.StatusNEQ("archived"))
	if f.BotID != nil {
		q.Where(m.BotID(*f.BotID))
	}
	if f.Visibility != "" {
		q.Where(m.Visibility(string(f.Visibility)))
	}
	if f.OwnerKey != "" {
		q.Where(m.OwnerKey(f.OwnerKey))
	}
	if f.Status != "" {
		q.Where(m.Status(string(f.Status)))
	}
	if f.Search != "" {
		q.Where(m.ContentContainsFold(f.Search))
	}
	n, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Order(ent.Desc(m.FieldUpdatedAt)).Limit(f.Limit).Offset(f.Offset()).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	items := memoryModels(rows)
	for i := range items {
		if items[i].FactKey == "" {
			continue
		}
		sources, err := readFactSources(ctx, r.pool, items[i])
		if err != nil {
			return nil, 0, err
		}
		projectFactSources(&items[i], sources)
		if len(sources) == 0 {
			items[i].Content = ""
		}
	}
	return items, int64(n), nil
}

// FindByDedupeKey returns an existing candidate or active memory sharing the
// complete structured key.
// FindByDedupeKey 返回共享完整结构化键的既有候选或激活记忆。
func (r *Repo) FindByDedupeKey(ctx context.Context, key string) (domain.Memory, bool, error) {
	v, err := r.pool.Client.Memory.Query().Where(m.DedupeKey(key), m.StatusIn("candidate", "active")).First(ctx)
	if ent.IsNotFound(err) {
		return domain.Memory{}, false, nil
	}
	if err != nil {
		return domain.Memory{}, false, err
	}
	return memoryModel(v), true, nil
}

func (r *Repo) FindSame(ctx context.Context, bot int64, visibility domain.Visibility, owner, content string) (domain.Memory, bool, error) {
	v, err := r.pool.Client.Memory.Query().Where(m.BotID(bot), m.Visibility(string(visibility)), m.OwnerKey(owner), m.Content(content), m.StatusIn("candidate", "active")).Order(ent.Desc(m.FieldCreatedAt)).First(ctx)
	if ent.IsNotFound(err) {
		return domain.Memory{}, false, nil
	}
	if err != nil {
		return domain.Memory{}, false, err
	}
	return memoryModel(v), true, nil
}
func (r *Repo) SearchVisible(ctx context.Context, in domain.SearchRequest) ([]domain.Memory, error) {
	q := r.visibleMemories(in)
	keywords := in.Keywords
	if keywords == nil {
		keywords = domain.QueryKeywords(in.Query)
	}
	if len(keywords) > 0 {
		matches := make([]predicate.Memory, 0, len(keywords))
		for _, keyword := range keywords {
			matches = append(matches, m.ContentContainsFold(keyword.Term))
		}
		q.Where(m.Or(matches...))
	}
	q = q.Order(ent.Desc(m.FieldConfidence, m.FieldUpdatedAt))
	if in.Limit > 0 {
		q = q.Limit(in.Limit)
	}
	rows, err := q.All(ctx)
	if err != nil {
		return nil, err
	}
	local, err := r.projectVisibleFacts(ctx, rows)
	if err != nil {
		return nil, err
	}
	if !validConsentRead(in) {
		return local, nil
	}
	cross, err := r.consentRead(ctx, in, "", keywords)
	if err != nil {
		return nil, err
	}
	all := append(local, cross...)
	slices.SortStableFunc(all, func(a, b domain.Memory) int {
		if rank := cmp.Compare(b.Confidence, a.Confidence); rank != 0 {
			return rank
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	if in.Limit > 0 && len(all) > in.Limit {
		all = all[:in.Limit]
	}
	return all, nil
}

// ReadVisible uses the same scope predicate as retrieval, without keyword or ranking filters.
// ReadVisible 使用与检索相同的作用域谓词，不套用关键词和排序过滤。
func (r *Repo) ReadVisible(ctx context.Context, in domain.SearchRequest, id string) (domain.Memory, bool, error) {
	key, err := uuid.Parse(id)
	if err != nil {
		return domain.Memory{}, false, err
	}
	row, err := r.visibleMemories(in).Where(m.ID(key)).Only(ctx)
	if ent.IsNotFound(err) {
		cross, err := r.consentRead(ctx, in, id, nil)
		if len(cross) == 1 {
			return cross[0], true, err
		}
		return domain.Memory{}, false, err
	}
	if err != nil {
		return domain.Memory{}, false, err
	}
	items, err := r.projectVisibleFacts(ctx, []*ent.Memory{row})
	if err != nil || len(items) == 0 {
		return domain.Memory{}, false, err
	}
	return items[0], true, nil
}

func (r *Repo) visibleMemories(in domain.SearchRequest) *ent.MemoryQuery {
	return r.visibleMemoriesForTrigger(in, 0)
}

func (r *Repo) visibleMemoriesForTrigger(in domain.SearchRequest, triggerID int64) *ent.MemoryQuery {
	q := r.pool.Client.Memory.Query().Where(m.BotID(in.BotID), m.Status("active"), m.Or(m.ExpiresAtIsNil(), m.ExpiresAtGT(time.Now())))
	if in.BotID <= 0 || in.TargetID <= 0 || in.Kind != "group" && in.Kind != "private" {
		return q.Where(m.BotID(0))
	}
	if in.Kind == "private" {
		q.Where(m.Or(m.SubjectTypeIsNil(), m.SubjectTypeNotIn(string(domain.SubjectUser), string(domain.SubjectRelationship)),
			m.And(m.SubjectType(string(domain.SubjectUser)), m.SubjectID(fmt.Sprint(in.TargetID))),
			m.And(m.SubjectType(string(domain.SubjectRelationship)), m.SubjectID(fmt.Sprintf("%d:%d", in.BotID, in.TargetID)))))
	} else {
		personal := m.And(m.SubjectTypeIn(string(domain.SubjectUser), string(domain.SubjectRelationship)), func(sel *sql.Selector) {
			conversation, conversationErr := uuid.Parse(in.ConversationID)
			claim, claimErr := uuid.Parse(in.ReplyJob.Claim)
			if conversationErr != nil || triggerID == 0 && (in.ReplyJob.ID <= 0 || claimErr != nil) {
				sel.Where(sql.False())
				return
			}
			sel.Where(sql.P(func(b *sql.Builder) {
				b.WriteString(`EXISTS (SELECT 1 FROM messages s
 JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id WHERE `)
				if triggerID > 0 {
					b.WriteString(`s.id=`).Arg(triggerID).WriteString(`
 AND NOT EXISTS(SELECT 1 FROM group_source_recalls g WHERE g.bot_id=c.bot_id AND g.group_id=c.target_id
  AND g.platform_message_id=s.platform_message_id AND g.sender_id=s.sender_id)`)
				} else {
					b.WriteString(`EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=s.id
 AND j.id=`).Arg(in.ReplyJob.ID).WriteString(` AND j.claim_token=`).Arg(claim).WriteString(`
 AND j.status='processing' AND j.lease_expires_at>clock_timestamp()
 AND NOT j.source_recalled AND j.source_kind='incoming')`)
				}
				b.WriteString(` AND s.direction='incoming' AND s.control_kind=''
 AND s.sender_id>0 AND s.sender_id<>s.bot_id
 AND c.id=`).Arg(conversation).WriteString(" AND c.bot_id=").Arg(in.BotID).WriteString(
					" AND c.kind='group' AND c.target_id=").Arg(in.TargetID).WriteString(
					" AND (CASE WHEN ").Ident(sel.C(m.FieldSubjectType)).WriteString("='relationship' THEN concat(s.bot_id,':',s.sender_id) ELSE s.sender_id::text END)=").Ident(sel.C(m.FieldSubjectID)).WriteByte(')')
			}))
		})
		q.Where(m.Or(m.SubjectTypeIsNil(), m.SubjectTypeNotIn(string(domain.SubjectUser), string(domain.SubjectRelationship)), personal))
	}
	visibility := "group"
	if in.Kind == "private" {
		visibility = "private_user"
	}
	visible := []predicate.Memory{m.And(m.Visibility(visibility), m.OwnerKey(fmt.Sprint(in.TargetID)))}
	if key, err := uuid.Parse(in.ConversationID); err == nil {
		visible = append(visible, m.And(m.Visibility("conversation"), m.OwnerKey(key.String())))
		visible = append(visible, m.And(m.Visibility("bot_shared"), m.ApprovedByNEQ(""), func(sel *sql.Selector) {
			source := sql.Table(msg.Table)
			scope := sql.Table(c.Table)
			match := sql.Select(source.C(msg.FieldID)).From(source).Join(scope).On(source.C(msg.FieldConversationID), scope.C(c.FieldID)).Where(sql.And(
				sql.ColumnsEQ(source.C(msg.FieldID), sel.C(m.FieldSourceMessageID)),
				sql.EQ(source.C(msg.FieldDirection), "incoming"), sql.EQ(source.C(msg.FieldBotID), in.BotID),
				sql.GT(source.C(msg.FieldSenderID), 0), sql.NEQ(source.C(msg.FieldSenderID), in.BotID),
				sql.Or(sql.IsNull(sel.C(m.FieldSourceSenderID)), sql.ColumnsEQ(source.C(msg.FieldSenderID), sel.C(m.FieldSourceSenderID))),
				sql.EQ(scope.C(c.FieldID), key), sql.EQ(scope.C(c.FieldBotID), in.BotID),
				sql.EQ(scope.C(c.FieldKind), in.Kind), sql.EQ(scope.C(c.FieldTargetID), in.TargetID),
			))
			if in.Kind == "private" {
				match.Where(sql.ColumnsEQ(source.C(msg.FieldSenderID), scope.C(c.FieldTargetID)))
			}
			sel.Where(sql.Exists(match))
		}))
	}
	return q.Where(func(sel *sql.Selector) {
		sel.Where(sql.ExprP("NOT COALESCE(" + sel.TableName() + ".structured_content @> '{\"profile\":true}',false)"))
		sel.Where(sql.ExprP("COALESCE(" + sel.TableName() + ".structured_content->>'confirmation','')<>'pending'"))
		sel.Where(sql.ExprP(localExtractionSourceAllowed(sel.TableName())))
	}, m.Or(visible...), m.Or(m.VisibilityNEQ("group"), func(sel *sql.Selector) {
		sel.Where(sql.ExprP(groupMemorySourceAllowed(sel.TableName())))
	}), m.Or(m.FactKeyIsNil(), m.And(m.ApprovedByNEQ(""), func(sel *sql.Selector) {
		sel.Where(sql.ExprP(FactSupportPredicate(sel.TableName())))
	})))
}

func memoryModel(v *ent.Memory) domain.Memory {
	out := domain.Memory{AuthorizationVersion: v.AuthorizationVersion, ID: v.ID.String(), BotID: v.BotID, Visibility: domain.Visibility(v.Visibility), OwnerKey: v.OwnerKey, Content: v.Content, Source: v.Source, Origin: domain.Origin(v.Origin), ReviewReason: v.ReviewReason, Confidence: float64(v.Confidence), Status: domain.Status(v.Status), ApprovedBy: v.ApprovedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	out.StructuredContent = v.StructuredContent
	if v.Category != nil {
		out.Category = *v.Category
	}
	if v.EvidenceKind != nil {
		out.EvidenceKind = domain.EvidenceKind(*v.EvidenceKind)
	}
	if v.SourceConversationID != nil {
		out.SourceConversationID = v.SourceConversationID.String()
	}
	if v.SourceMessageID != nil {
		out.SourceMessageID = *v.SourceMessageID
	}
	if v.SourceSenderID != nil {
		out.SourceSenderID = *v.SourceSenderID
	}
	if v.SubjectType != nil {
		out.SubjectType = domain.SubjectType(*v.SubjectType)
	}
	if v.SubjectID != nil {
		out.SubjectID = *v.SubjectID
	}
	if v.DedupeKey != nil {
		out.DedupeKey = *v.DedupeKey
	}
	if v.FactKey != nil {
		out.FactKey = *v.FactKey
	}
	out.Pinned = v.Pinned
	if v.ArchivedAt != nil {
		out.ArchivedAt = *v.ArchivedAt
	}
	if v.PurgeAfter != nil {
		out.PurgeAfter = *v.PurgeAfter
	}
	if v.ArchiveReason != nil {
		out.ArchiveReason = domain.ArchiveReason(*v.ArchiveReason)
	}
	if v.ExpiresAt != nil {
		out.ExpiresAt = *v.ExpiresAt
	}
	return out
}
func memoryModels(rows []*ent.Memory) []domain.Memory {
	out := make([]domain.Memory, 0, len(rows))
	for _, v := range rows {
		out = append(out, memoryModel(v))
	}
	return out
}

func (r *Repo) projectVisibleFacts(ctx context.Context, rows []*ent.Memory) ([]domain.Memory, error) {
	out := make([]domain.Memory, 0, len(rows))
	for _, row := range rows {
		item := memoryModel(row)
		if item.FactKey != "" {
			sources, err := readFactSources(ctx, r.pool, item)
			if err != nil {
				return nil, err
			}
			if len(sources) == 0 {
				continue
			}
			projectFactSources(&item, sources)
		}
		out = append(out, item)
	}
	return out, nil
}
