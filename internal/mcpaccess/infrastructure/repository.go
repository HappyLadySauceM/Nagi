package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/application"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent/mcpclient"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent/mcptoolaudit"
)

type Repository struct {
	db *ent.Client
}

var _ application.Repository = (*Repository)(nil)

func NewRepository(db *ent.Client) (*Repository, error) {
	if db == nil {
		return nil, fmt.Errorf("MCP access repository requires an Ent client")
	}
	return &Repository{db: db}, nil
}

// LockCurrentClient verifies and holds the authenticated policy version until dispatch.
// LockCurrentClient 复核并锁定已认证的授权版本，直至请求写出。
func LockCurrentClient(ctx context.Context, tx *sql.Tx, p contracts.Principal) error {
	var id int64
	err := tx.QueryRowContext(ctx, "SELECT id FROM mcp_clients WHERE id=$1 AND version=$2 AND status=$3 FOR SHARE NOWAIT",
		p.ClientID, p.Version, string(domain.Active)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return contracts.ErrDenied
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return contracts.ErrUnavailable
	}
	return nil
}

func (r *Repository) Create(ctx context.Context, settings contracts.ClientSettings, digest []byte, prefix string) (contracts.Client, error) {
	permissions, scopes, err := marshalSettings(settings)
	if err != nil {
		return contracts.Client{}, err
	}
	row, err := r.db.MCPClient.Create().SetName(settings.Name).SetRecordContent(settings.RecordContent).SetTokenDigest(digest).SetTokenPrefix(prefix).
		SetPermissions(permissions).SetScopes(scopes).Save(ctx)
	return decodeClient(row, writeError(err))
}

func (r *Repository) Get(ctx context.Context, id int64) (contracts.Client, error) {
	row, err := r.db.MCPClient.Get(ctx, id)
	return decodeClient(row, readError(err))
}

func (r *Repository) ByDigest(ctx context.Context, digest []byte) (contracts.Client, error) {
	row, err := r.db.MCPClient.Query().Where(mcpclient.TokenDigestEQ(digest)).Only(ctx)
	return decodeClient(row, readError(err))
}

func (r *Repository) List(ctx context.Context, afterID int64, limit int) ([]contracts.Client, error) {
	rows, err := r.db.MCPClient.Query().Where(mcpclient.IDGT(afterID)).Order(mcpclient.ByID()).Limit(limit).All(ctx)
	if err != nil {
		return nil, contracts.ErrUnavailable
	}
	clients := make([]contracts.Client, 0, len(rows))
	for _, row := range rows {
		client, err := decodeClient(row, nil)
		if err != nil {
			return nil, err
		}
		clients = append(clients, client)
	}
	return clients, nil
}

func (r *Repository) Update(ctx context.Context, client contracts.Client, digest []byte) (contracts.Client, error) {
	permissions, scopes, err := marshalSettings(client.ClientSettings)
	if err != nil {
		return contracts.Client{}, err
	}
	update := r.db.MCPClient.UpdateOneID(client.ID).
		Where(mcpclient.VersionEQ(client.Version), mcpclient.StatusNEQ(string(domain.Revoked))).
		SetName(client.Name).SetRecordContent(client.RecordContent).SetPermissions(permissions).SetScopes(scopes).
		SetTokenPrefix(client.TokenPrefix).SetStatus(client.Status).SetVersion(client.Version + 1)
	switch {
	case client.Status == string(domain.Revoked):
		update.ClearTokenDigest()
	case len(digest) > 0:
		update.SetTokenDigest(digest)
	}
	row, err := update.Save(ctx)
	return decodeClient(row, writeError(err))
}

func (r *Repository) StartAudit(ctx context.Context, audit contracts.AuditEntry) (int64, error) {
	// Serialize only the assignment of a turn, never the tool execution.
	// 只串行化同一客户端的轮次归属，执行工具时不持锁。
	tx, err := r.db.Tx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = tx.MCPClient.Query().Where(mcpclient.IDEQ(audit.ClientID)).ForUpdate().OnlyID(ctx); err != nil {
		return 0, err
	}
	create := tx.MCPToolAudit.Create().SetClientID(audit.ClientID).SetClientVersion(audit.Version).
		SetTool(string(audit.Tool)).SetStartedAt(audit.StartedAt).SetOutcome(string(audit.Outcome))
	var key []byte
	if audit.Scope != nil {
		scope, err := json.Marshal(audit.Scope)
		if err != nil {
			return 0, contracts.ErrUnavailable
		}
		create.SetScope(scope)
		key = scope
	}
	rows, err := tx.Client().QueryContext(ctx, `SELECT coalesce((SELECT conversation_id FROM mcp_tool_audits
 WHERE client_id=$1 AND client_version=$2 AND scope IS NOT DISTINCT FROM $3::jsonb
 AND started_at >= $4 ORDER BY id DESC LIMIT 1),0)`, audit.ClientID, audit.Version, key, audit.StartedAt.Add(-30*time.Minute))
	if err != nil {
		return 0, err
	}
	var thread int64
	if !rows.Next() || rows.Scan(&thread) != nil {
		rows.Close()
		return 0, contracts.ErrUnavailable
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if thread > 0 {
		create.SetConversationID(thread)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return 0, contracts.ErrUnavailable
	}
	if thread == 0 {
		if err := tx.MCPToolAudit.UpdateOneID(row.ID).SetConversationID(row.ID).Exec(ctx); err != nil {
			return 0, err
		}
	}
	return row.ID, tx.Commit()
}

func (r *Repository) FinishAudit(ctx context.Context, id int64, outcome contracts.Outcome, elapsed time.Duration, usage contracts.Usage, turn *contracts.Dialogue) error {
	update := r.db.MCPToolAudit.UpdateOneID(id).Where(mcptoolaudit.OutcomeEQ("started")).
		SetOutcome(string(outcome)).SetDurationMs(elapsed.Milliseconds()).SetRequests(usage.Requests).
		SetNillableInputTokens(usage.InputTokens).SetNillableOutputTokens(usage.OutputTokens)
	if turn != nil {
		raw, err := json.Marshal(turn)
		if err != nil {
			return err
		}
		update.SetDialogue(raw)
	}
	if err := update.Exec(ctx); err != nil {
		return contracts.ErrUnavailable
	}
	return nil
}

func (r *Repository) DiscardAudit(ctx context.Context, id int64, outcome contracts.Outcome) error {
	err := r.db.MCPToolAudit.UpdateOneID(id).
		Where(mcptoolaudit.OutcomeIn(string(contracts.Succeeded), string(contracts.Failed))).
		ClearDialogue().SetOutcome(string(outcome)).Exec(ctx)
	if err != nil {
		return contracts.ErrUnavailable
	}
	return nil
}

func (r *Repository) ListAudit(ctx context.Context, query application.AuditQuery) ([]contracts.AuditEntry, error) {
	audits := r.db.MCPToolAudit.Query().Order(ent.Desc(mcptoolaudit.FieldID)).Limit(query.Limit)
	if query.ConversationID > 0 {
		audits.Where(mcptoolaudit.ConversationIDEQ(query.ConversationID))
	}
	if query.ClientID != 0 {
		audits.Where(mcptoolaudit.ClientIDEQ(query.ClientID))
	}
	if query.BeforeID != 0 {
		audits.Where(mcptoolaudit.IDLT(query.BeforeID))
	}
	rows, err := audits.All(ctx)
	if err != nil {
		return nil, contracts.ErrUnavailable
	}
	entries := make([]contracts.AuditEntry, 0, len(rows))
	for _, row := range rows {
		entry := contracts.AuditEntry{
			ID: row.ID, ClientID: row.ClientID, Version: row.ClientVersion, StartedAt: row.StartedAt,
			Tool: contracts.Tool(row.Tool), Outcome: contracts.Outcome(row.Outcome), DurationMS: row.DurationMs,
			Usage: contracts.Usage{Requests: row.Requests, InputTokens: row.InputTokens, OutputTokens: row.OutputTokens},
		}
		if query.ConversationID > 0 && len(row.Dialogue) > 0 {
			if err := json.Unmarshal(row.Dialogue, &entry.Dialogue); err != nil {
				return nil, err
			}
		}
		if len(row.Scope) != 0 {
			entry.Scope = new(contracts.Scope)
			if err := json.Unmarshal(row.Scope, entry.Scope); err != nil {
				return nil, contracts.ErrUnavailable
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func decodeClient(row *ent.MCPClient, err error) (contracts.Client, error) {
	if err != nil {
		return contracts.Client{}, err
	}
	client := contracts.Client{
		ClientSettings: contracts.ClientSettings{Name: row.Name, RecordContent: row.RecordContent},
		ID:             row.ID, Status: row.Status, Version: row.Version, TokenPrefix: row.TokenPrefix,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if json.Unmarshal(row.Permissions, &client.Permissions) != nil || json.Unmarshal(row.Scopes, &client.Scopes) != nil {
		return contracts.Client{}, contracts.ErrUnavailable
	}
	return client, nil
}

func marshalSettings(settings contracts.ClientSettings) (jsontext.Value, jsontext.Value, error) {
	permissions, err := json.Marshal(settings.Permissions)
	if err != nil {
		return nil, nil, contracts.ErrUnavailable
	}
	scopes, err := json.Marshal(settings.Scopes)
	if err != nil {
		return nil, nil, contracts.ErrUnavailable
	}
	return permissions, scopes, nil
}

func readError(err error) error {
	switch {
	case err == nil:
		return nil
	case ent.IsNotFound(err):
		return application.ErrNotFound
	default:
		return contracts.ErrUnavailable
	}
}

func writeError(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return nil
	case ent.IsNotFound(err), errors.As(err, &pgErr) && pgErr.Code == "23505":
		return application.ErrConflict
	default:
		return contracts.ErrUnavailable
	}
}

func (r *Repository) Conversations(ctx context.Context, q application.AuditQuery) ([]contracts.Conversation, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT a.conversation_id,a.client_id,c.name,a.client_version,a.scope,count(*),
 count(*) FILTER(WHERE a.outcome NOT IN ('succeeded','started')),max(a.started_at),sum(a.requests)
 FROM mcp_tool_audits a JOIN mcp_clients c ON c.id=a.client_id
 WHERE a.conversation_id IS NOT NULL AND ($1::bigint=0 OR a.client_id=$1) AND ($2::bigint=0 OR a.conversation_id<$2)
 GROUP BY a.conversation_id,a.client_id,c.name,a.client_version,a.scope
 ORDER BY a.conversation_id DESC LIMIT $3`, q.ClientID, q.BeforeID, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]contracts.Conversation, 0, q.Limit)
	for rows.Next() {
		var item contracts.Conversation
		var scope []byte
		if err := rows.Scan(&item.ID, &item.ClientID, &item.Name, &item.Version, &scope, &item.Turns, &item.Issues, &item.LastAt, &item.Requests); err != nil {
			return nil, err
		}
		if len(scope) > 0 {
			if err := json.Unmarshal(scope, &item.Scope); err != nil {
				return nil, err
			}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// Delete locks the same client as StartAudit so no turns can appear between deletes.
// Delete 与 StartAudit 锁定同一客户端，防止清理期间插入新轮次。
func (r *Repository) Delete(ctx context.Context, id, version int64) error {
	tx, err := r.db.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := tx.MCPClient.Query().Where(mcpclient.IDEQ(id)).ForUpdate().Only(ctx)
	if err != nil {
		return readError(err)
	}
	if row.Version != version {
		return application.ErrConflict
	}
	if _, err := tx.MCPToolAudit.Delete().Where(mcptoolaudit.ClientIDEQ(id)).Exec(ctx); err != nil {
		return err
	}
	if err := tx.MCPClient.DeleteOneID(id).Exec(ctx); err != nil {
		return err
	}
	return tx.Commit()
}
