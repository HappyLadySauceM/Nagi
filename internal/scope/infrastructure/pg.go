// Package infrastructure implements the scope repository on PostgreSQL.
// scope/infrastructure 在 PostgreSQL 上实现作用域仓库。
package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	pc "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent"
	sp "github.com/HappyLadySauceM/Nagi/pkg/db/ent/scopepolicy"
)

// Repo is the pgx-backed scope policy repository.
// Repo 是基于 pgx 的作用域策略仓库。
type Repo struct {
	pool *db.Pool
}

// NewRepo builds the repository; the pool must not be nil.
// NewRepo 构建仓库；pool 不能为 nil。
func NewRepo(pool *db.Pool) (*Repo, error) {
	if pool == nil {
		return nil, fmt.Errorf("scope: pool required")
	}
	return &Repo{pool: pool}, nil
}

func (r *Repo) WithPolicyRead(ctx context.Context, botID int64, kind string, use func() error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := contracts.LockPolicies(ctx, tx, false, contracts.PolicyLockKey{BotID: botID, Kind: kind}); err != nil {
		return err
	}
	return use()
}

const policyColumns = `enabled, reply_mode, store_messages, allow_memory_write, allow_memory_read, allow_history_read,
	allow_proactive, proactive_version, min_reply_interval_ms, max_replies_per_hour, tool_permissions, version, max_messages_per_run, max_chars_per_message, max_total_chars_per_run, message_interval_ms`

// Get loads one stored policy; found is false when the scope has no row.
// Get 读取单条已存储策略；作用域无行时 found 为 false。
func (r *Repo) Get(ctx context.Context, botID int64, scopeType domain.ScopeType, scopeID int64) (domain.Policy, bool, error) {
	v, err := r.pool.Client.ScopePolicy.Query().Where(sp.BotID(botID), sp.ScopeType(string(scopeType)), sp.ScopeID(scopeID)).Only(ctx)
	if ent.IsNotFound(err) {
		return domain.Policy{}, false, nil
	}
	if err != nil {
		return domain.Policy{}, false, err
	}
	p, err := policyModel(v)
	return p, err == nil, err
}

// List returns all stored policies, optionally filtered by bot.
// List 返回全部已存储策略，可按机器人过滤。
func (r *Repo) List(ctx context.Context, botID *int64) ([]domain.Policy, error) {
	q := r.pool.Client.ScopePolicy.Query()
	if botID != nil {
		q.Where(sp.BotID(*botID))
	}
	rows, err := q.Order(ent.Asc(sp.FieldScopeType, sp.FieldScopeID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := []domain.Policy{}
	for _, v := range rows {
		p, err := policyModel(v)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

type rowScanner func(dest ...any) error

// scanPolicy scans the policy value columns shared by Get and List.
// scanPolicy 扫描 Get 与 List 共用的策略值列。
func scanPolicy(scan rowScanner) (domain.Policy, error) {
	var p domain.Policy
	var replyMode string
	var rawPermissions []byte
	dest := []any{&p.Enabled, &replyMode, &p.StoreMessages, &p.AllowMemoryWrite, &p.AllowMemoryRead, &p.AllowHistoryRead,
		&p.AllowProactive, &p.ProactiveVersion, &p.MinReplyIntervalMS, &p.MaxRepliesPerHour, &rawPermissions, &p.Version, &p.MaxMessagesPerRun, &p.MaxCharsPerMessage, &p.MaxTotalCharsPerRun, &p.MessageIntervalMS}
	if err := scan(dest...); err != nil {
		return domain.Policy{}, err
	}
	permissions, err := decodeToolPermissions(rawPermissions)
	if err != nil {
		return domain.Policy{}, err
	}
	p.ReplyMode = domain.ReplyMode(replyMode)
	p.ToolPermissions = permissions
	return p, nil
}

// decodeToolPermissions converts the stored JSONB overrides; an empty object
// normalises to nil so callers can distinguish "no overrides" from explicit ones.
// decodeToolPermissions 把已存 JSONB 覆盖项转换为映射；空对象归一化为 nil，
// 使调用方能区分"无覆盖"与显式覆盖。
func decodeToolPermissions(raw []byte) (map[string]bool, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var overrides map[string]bool
	if err := json.Unmarshal(raw, &overrides); err != nil {
		return nil, fmt.Errorf("scope: decode tool permissions: %w", err)
	}
	if len(overrides) == 0 {
		return nil, nil
	}
	return overrides, nil
}

// encodeToolPermissions renders the overrides as JSONB, always emitting an
// object so the column default and the write path stay interchangeable.
// encodeToolPermissions 把覆盖项渲染为 JSONB，始终输出对象，
// 使列默认值与写入路径可以互换。
func encodeToolPermissions(overrides map[string]bool) ([]byte, error) {
	if len(overrides) == 0 {
		return []byte("{}"), nil
	}
	encoded, err := json.Marshal(overrides)
	if err != nil {
		return nil, fmt.Errorf("scope: encode tool permissions: %w", err)
	}
	return encoded, nil
}

// Upsert stores one policy row.
// Upsert 存储一条策略行。
func (r *Repo) Upsert(ctx context.Context, botID int64, policy domain.Policy) error {
	policy = policy.WithDefaults()
	permissions, err := encodeToolPermissions(policy.ToolPermissions)
	if err != nil {
		return err
	}
	tx, err := r.pool.Client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	client := tx.Client()
	if err := contracts.LockPolicies(ctx, client, true, contracts.PolicyLockKey{BotID: botID, Kind: string(policy.ScopeType)}); err != nil {
		return err
	}
	if err := lockMemoryAuthorization(ctx, client, botID, string(policy.ScopeType), policy.ScopeID); err != nil {
		return err
	}
	if policy.ExpectedTemplateVersion != nil {
		v, err := client.ScopePolicy.Query().Where(sp.BotID(botID), sp.ScopeType(string(policy.ScopeType)), sp.ScopeID(0)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		var version int64
		if v != nil {
			version = v.Version
		}
		if version != *policy.ExpectedTemplateVersion {
			return domain.ErrTemplateConflict
		}
	}
	previous, err := client.ScopePolicy.Query().Where(sp.BotID(botID), sp.ScopeType(string(policy.ScopeType)), sp.ScopeID(policy.ScopeID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	if previous == nil && policy.ScopeID != 0 {
		if err := advanceSendSelection(ctx, client, botID, string(policy.ScopeType), policy.ScopeID); err != nil {
			return err
		}
	}
	var generations map[string]string
	var proactiveVersion int64
	proactiveOnly := false
	if previous == nil && policy.AllowProactive {
		proactiveVersion = 1
	}
	if previous != nil {
		proactiveVersion = previous.ProactiveVersion
		if previous.AllowProactive != policy.AllowProactive {
			proactiveVersion++
			old, err := policyModel(previous)
			if err != nil {
				return err
			}
			proactiveOnly = sameNonProactivePolicy(old, policy)
		}
		previousOverrides, err := decodeToolPermissions(previous.ToolPermissions)
		if err != nil {
			return err
		}
		generations = pc.AdvancePermissionGenerations(previous.SendPermitGenerations, previousOverrides, policy.ToolPermissions)
		for key, changed := range map[string]bool{
			":state":   previous.Enabled != policy.Enabled || (previous.ReplyMode == string(domain.ModeObserveOnly)) != (policy.ReplyMode == domain.ModeObserveOnly),
			":store":   previous.StoreMessages != policy.StoreMessages,
			":history": previous.AllowHistoryRead != policy.AllowHistoryRead,
			":memory":  previous.AllowMemoryRead != policy.AllowMemoryRead,
		} {
			if changed {
				generations[key] = uuid.NewString()
			}
		}
	}
	var eventID int64
	if previous != nil && previous.MemoryAuthorizationEventID != nil {
		eventID = *previous.MemoryAuthorizationEventID
	}
	relevantChanged := previous == nil || previous.Enabled != policy.Enabled || previous.StoreMessages != policy.StoreMessages || previous.AllowMemoryWrite != policy.AllowMemoryWrite || previous.AllowMemoryRead != policy.AllowMemoryRead || (previous.ReplyMode == string(domain.ModeObserveOnly)) != (policy.ReplyMode == domain.ModeObserveOnly)
	eventKind := "created"
	policyVersion := int64(1)
	if previous != nil {
		eventKind = "updated"
		policyVersion = previous.Version + 1
	}
	if relevantChanged {
		authorized := policy.Enabled && policy.StoreMessages && policy.AllowMemoryWrite
		eventID, err = insertMemoryAuthorizationEvent(ctx, client, botID, string(policy.ScopeType), policy.ScopeID, eventKind, authorized, policyVersion)
		if err != nil {
			return err
		}
	}
	create := client.ScopePolicy.Create().SetBotID(botID).SetScopeType(string(policy.ScopeType)).SetScopeID(policy.ScopeID).SetEnabled(policy.Enabled).SetReplyMode(string(policy.ReplyMode)).SetStoreMessages(policy.StoreMessages).SetAllowMemoryWrite(policy.AllowMemoryWrite).SetAllowMemoryRead(policy.AllowMemoryRead).SetAllowHistoryRead(policy.AllowHistoryRead).SetAllowProactive(policy.AllowProactive).SetProactiveVersion(proactiveVersion).SetMinReplyIntervalMs(policy.MinReplyIntervalMS).SetMaxRepliesPerHour(policy.MaxRepliesPerHour).SetMaxMessagesPerRun(policy.MaxMessagesPerRun).SetMaxCharsPerMessage(policy.MaxCharsPerMessage).SetMaxTotalCharsPerRun(policy.MaxTotalCharsPerRun).SetMessageIntervalMs(policy.MessageIntervalMS).SetToolPermissions(permissions).SetUpdatedAt(time.Now())
	if eventID > 0 {
		create.SetMemoryAuthorizationEventID(eventID)
	}
	err = create.OnConflict(entsql.ConflictColumns("bot_id", "scope_type", "scope_id")).Update(func(u *ent.ScopePolicyUpsert) {
		u.UpdateEnabled()
		u.UpdateReplyMode()
		u.UpdateStoreMessages()
		u.UpdateAllowMemoryWrite()
		u.UpdateAllowMemoryRead()
		u.UpdateAllowHistoryRead()
		u.UpdateAllowProactive()
		u.UpdateProactiveVersion()
		u.UpdateMinReplyIntervalMs()
		u.UpdateMaxRepliesPerHour()
		u.UpdateMaxMessagesPerRun()
		u.UpdateMaxCharsPerMessage()
		u.UpdateMaxTotalCharsPerRun()
		u.UpdateMessageIntervalMs()
		u.UpdateToolPermissions()
		if previous != nil {
			u.SetSendPermitGenerations(generations)
		}
		if !proactiveOnly {
			u.UpdateUpdatedAt()
			u.AddVersion(1)
		}
		if relevantChanged {
			u.UpdateMemoryAuthorizationEventID()
		}
	}).Exec(ctx)
	if err != nil {
		return err
	}
	if _, err := client.ExecContext(ctx, `SELECT pg_notify('intent_live',$1::text)`, fmt.Sprint(botID)); err != nil {
		return err
	}
	return tx.Commit()
}

// sameNonProactivePolicy keeps a standalone switch change from invalidating directed replies.
// sameNonProactivePolicy 使单独切换主动参与开关时，仍可继续已定向的回复。
func sameNonProactivePolicy(stored, next domain.Policy) bool {
	if !maps.Equal(stored.ToolPermissions, next.ToolPermissions) {
		return false
	}
	stored.ToolPermissions, next.ToolPermissions = nil, nil
	next.ExpectedTemplateVersion, next.Source, next.Version, next.TemplateVersion = nil, stored.Source, stored.Version, stored.TemplateVersion
	next.AllowProactive, next.ProactiveVersion = stored.AllowProactive, stored.ProactiveVersion
	next.PermissionDefaults, next.EffectiveToolPermissions = nil, nil
	return reflect.DeepEqual(stored, next)
}

// Delete removes one stored policy and reports whether a row was deleted.
// Delete 删除一条已存策略并报告是否删除了行。
func (r *Repo) Delete(ctx context.Context, botID int64, scopeType domain.ScopeType, scopeID int64) (bool, error) {
	tx, err := r.pool.Client.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	client := tx.Client()
	if err := contracts.LockPolicies(ctx, client, true, contracts.PolicyLockKey{BotID: botID, Kind: string(scopeType)}); err != nil {
		return false, err
	}
	if err := lockMemoryAuthorization(ctx, client, botID, string(scopeType), scopeID); err != nil {
		return false, err
	}
	old, err := client.ScopePolicy.Query().Where(sp.BotID(botID), sp.ScopeType(string(scopeType)), sp.ScopeID(scopeID)).Only(ctx)
	if ent.IsNotFound(err) {
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	effective := domain.Default(scopeType, scopeID)
	if scopeID != 0 {
		template, templateErr := client.ScopePolicy.Query().Where(sp.BotID(botID), sp.ScopeType(string(scopeType)), sp.ScopeID(0)).Only(ctx)
		if templateErr != nil && !ent.IsNotFound(templateErr) {
			return false, templateErr
		}
		if template != nil {
			var effectiveErr error
			effective, effectiveErr = policyModel(template)
			if effectiveErr != nil {
				return false, effectiveErr
			}
		}
	}
	authorized := effective.Enabled && effective.StoreMessages && effective.AllowMemoryWrite
	if _, err := insertMemoryAuthorizationEvent(ctx, client, botID, string(scopeType), scopeID, "removed", authorized, old.Version+1); err != nil {
		return false, err
	}
	if _, err := client.ScopePolicy.Delete().Where(sp.BotID(botID), sp.ScopeType(string(scopeType)), sp.ScopeID(scopeID)).Exec(ctx); err != nil {
		return false, err
	}
	if scopeID != 0 {
		if err := advanceSendSelection(ctx, client, botID, string(scopeType), scopeID); err != nil {
			return false, err
		}
	}
	if _, err := client.ExecContext(ctx, `SELECT pg_notify('intent_live',$1::text)`, fmt.Sprint(botID)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// advanceSendSelection preserves the selection stamp across policy deletion.
// advanceSendSelection 在独立策略删除后仍保留精确作用域的选择代际。
func advanceSendSelection(ctx context.Context, client *ent.Client, botID int64, kind string, scopeID int64) error {
	_, err := client.ExecContext(ctx, `INSERT INTO send_scope_selections(bot_id,scope_type,scope_id) VALUES ($1,$2,$3)
 ON CONFLICT(bot_id,scope_type,scope_id) DO UPDATE SET id=gen_random_uuid()`, botID, kind, scopeID)
	return err
}

func policyModel(v *ent.ScopePolicy) (domain.Policy, error) {
	p := domain.Policy{ScopeType: domain.ScopeType(v.ScopeType), ScopeID: v.ScopeID, Version: v.Version, Enabled: v.Enabled, ReplyMode: domain.ReplyMode(v.ReplyMode), StoreMessages: v.StoreMessages, AllowMemoryWrite: v.AllowMemoryWrite, AllowMemoryRead: v.AllowMemoryRead, AllowHistoryRead: v.AllowHistoryRead, AllowProactive: v.AllowProactive, ProactiveVersion: v.ProactiveVersion, MinReplyIntervalMS: v.MinReplyIntervalMs, MaxRepliesPerHour: v.MaxRepliesPerHour, MaxMessagesPerRun: v.MaxMessagesPerRun, MaxCharsPerMessage: v.MaxCharsPerMessage, MaxTotalCharsPerRun: v.MaxTotalCharsPerRun, MessageIntervalMS: v.MessageIntervalMs}
	permissions, err := decodeToolPermissions(v.ToolPermissions)
	p.ToolPermissions = permissions
	return p, err
}
