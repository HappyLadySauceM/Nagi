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
	row, err := r.db.MCPClient.Create().SetName(settings.Name).SetTokenDigest(digest).SetTokenPrefix(prefix).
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
		SetName(client.Name).SetPermissions(permissions).SetScopes(scopes).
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
	create := r.db.MCPToolAudit.Create().SetClientID(audit.ClientID).SetClientVersion(audit.Version).
		SetTool(string(audit.Tool)).SetStartedAt(audit.StartedAt).SetOutcome(string(audit.Outcome))
	if audit.Scope != nil {
		scope, err := json.Marshal(audit.Scope)
		if err != nil {
			return 0, contracts.ErrUnavailable
		}
		create.SetScope(scope)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return 0, contracts.ErrUnavailable
	}
	return row.ID, nil
}

func (r *Repository) FinishAudit(ctx context.Context, id int64, outcome contracts.Outcome, elapsed time.Duration, usage contracts.Usage) error {
	err := r.db.MCPToolAudit.UpdateOneID(id).Where(mcptoolaudit.OutcomeEQ("started")).
		SetOutcome(string(outcome)).SetDurationMs(elapsed.Milliseconds()).SetRequests(usage.Requests).
		SetNillableInputTokens(usage.InputTokens).SetNillableOutputTokens(usage.OutputTokens).Exec(ctx)
	if err != nil {
		return contracts.ErrUnavailable
	}
	return nil
}

func (r *Repository) DiscardAudit(ctx context.Context, id int64, outcome contracts.Outcome) error {
	err := r.db.MCPToolAudit.UpdateOneID(id).
		Where(mcptoolaudit.OutcomeIn(string(contracts.Succeeded), string(contracts.Failed))).
		SetOutcome(string(outcome)).Exec(ctx)
	if err != nil {
		return contracts.ErrUnavailable
	}
	return nil
}

func (r *Repository) ListAudit(ctx context.Context, query application.AuditQuery) ([]contracts.AuditEntry, error) {
	audits := r.db.MCPToolAudit.Query().Order(ent.Desc(mcptoolaudit.FieldID)).Limit(query.Limit)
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
		ClientSettings: contracts.ClientSettings{Name: row.Name},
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
