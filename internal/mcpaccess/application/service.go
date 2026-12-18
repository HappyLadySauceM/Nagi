package application

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/domain"
)

var (
	ErrInvalid  = errors.New("invalid MCP access request")
	ErrNotFound = errors.New("MCP client not found")
	ErrConflict = errors.New("MCP client state conflict")
)

const (
	tokenBytes = 32
	started    = "started"
)

type Repository interface {
	Create(context.Context, contracts.ClientSettings, []byte, string) (contracts.Client, error)
	Get(context.Context, int64) (contracts.Client, error)
	ByDigest(context.Context, []byte) (contracts.Client, error)
	List(context.Context, int64, int) ([]contracts.Client, error)
	Update(context.Context, contracts.Client, []byte) (contracts.Client, error)
	Delete(context.Context, int64, int64) error
	StartAudit(context.Context, contracts.AuditEntry) (int64, error)
	FinishAudit(context.Context, int64, contracts.Outcome, time.Duration, contracts.Usage, *contracts.Dialogue) error
	DiscardAudit(context.Context, int64, contracts.Outcome) error
	Conversations(context.Context, AuditQuery) ([]contracts.Conversation, error)
	ListAudit(context.Context, AuditQuery) ([]contracts.AuditEntry, error)
}

type AuditQuery struct {
	ConversationID int64
	ClientID       int64
	BeforeID       int64
	Limit          int
}

type Service struct {
	repo      Repository
	forbidden [][sha256.Size]byte
}

var _ contracts.Access = (*Service)(nil)

func New(repo Repository, reservedCredentials ...string) (*Service, error) {
	if repo == nil {
		return nil, fmt.Errorf("%w: repository required", contracts.ErrUnavailable)
	}
	service := &Service{repo: repo}
	for _, credential := range reservedCredentials {
		if strings.HasPrefix(credential, contracts.TokenPrefix) {
			return nil, fmt.Errorf("%w: reserved MCP client credential prefix", ErrInvalid)
		}
		if credential != "" {
			service.forbidden = append(service.forbidden, sha256.Sum256([]byte(credential)))
		}
	}
	return service, nil
}

func (s *Service) Create(ctx context.Context, settings contracts.ClientSettings) (contracts.IssuedClient, error) {
	settings, err := normalize(settings)
	if err != nil {
		return contracts.IssuedClient{}, err
	}
	token, digest, err := s.issue()
	if err != nil {
		return contracts.IssuedClient{}, err
	}
	client, err := s.repo.Create(ctx, settings, digest[:], token[:len(contracts.TokenPrefix)+8])
	return issued(client, token, err)
}

func (s *Service) Get(ctx context.Context, id int64) (contracts.Client, error) {
	if id <= 0 {
		return contracts.Client{}, ErrInvalid
	}
	return s.repo.Get(ctx, id)
}

func (s *Service) List(ctx context.Context, afterID int64, limit int) ([]contracts.Client, error) {
	if afterID < 0 || limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	return s.repo.List(ctx, afterID, limit)
}

func (s *Service) Edit(ctx context.Context, id, version int64, settings contracts.ClientSettings, enabled *bool) (contracts.Client, error) {
	settings, err := normalize(settings)
	if err != nil {
		return contracts.Client{}, err
	}
	client, err := s.editable(ctx, id, version)
	if err != nil {
		return contracts.Client{}, err
	}
	client.ClientSettings = settings
	if enabled != nil {
		client.Status = string(domain.Disabled)
		if *enabled {
			client.Status = string(domain.Active)
		}
	}
	return s.repo.Update(ctx, client, nil)
}

func (s *Service) Delete(ctx context.Context, id, version int64) error {
	if id < 1 || version < 1 {
		return ErrInvalid
	}
	return s.repo.Delete(ctx, id, version)
}

func (s *Service) Disable(ctx context.Context, id, version int64) (contracts.Client, error) {
	client, err := s.editable(ctx, id, version)
	if err != nil {
		return contracts.Client{}, err
	}
	client.Status = string(domain.Disabled)
	return s.repo.Update(ctx, client, nil)
}

func (s *Service) Revoke(ctx context.Context, id, version int64) (contracts.Client, error) {
	client, err := s.editable(ctx, id, version)
	if err != nil {
		return contracts.Client{}, err
	}
	client.Status = string(domain.Revoked)
	return s.repo.Update(ctx, client, nil)
}

func (s *Service) Rotate(ctx context.Context, id, version int64) (contracts.IssuedClient, error) {
	client, err := s.editable(ctx, id, version)
	if err != nil {
		return contracts.IssuedClient{}, err
	}
	token, digest, err := s.issue()
	if err != nil {
		return contracts.IssuedClient{}, err
	}
	client.TokenPrefix = token[:len(contracts.TokenPrefix)+8]
	client, err = s.repo.Update(ctx, client, digest[:])
	return issued(client, token, err)
}

func (s *Service) editable(ctx context.Context, id, version int64) (contracts.Client, error) {
	if version <= 0 {
		return contracts.Client{}, ErrInvalid
	}
	client, err := s.Get(ctx, id)
	if err != nil {
		return contracts.Client{}, err
	}
	if client.Version != version || client.Status == string(domain.Revoked) {
		return contracts.Client{}, ErrConflict
	}
	return client, nil
}

func (s *Service) Conversations(ctx context.Context, q AuditQuery) ([]contracts.Conversation, error) {
	if q.ClientID < 0 || q.BeforeID < 0 || q.Limit < 1 || q.Limit > 100 {
		return nil, ErrInvalid
	}
	return s.repo.Conversations(ctx, q)
}

func (s *Service) ListAudit(ctx context.Context, query AuditQuery) ([]contracts.AuditEntry, error) {
	if query.ConversationID < 0 || query.ClientID < 0 || query.BeforeID < 0 || query.Limit < 1 || query.Limit > 100 {
		return nil, ErrInvalid
	}
	return s.repo.ListAudit(ctx, query)
}

func (s *Service) Authenticate(ctx context.Context, token string) (contracts.Principal, error) {
	value, ok := strings.CutPrefix(token, contracts.TokenPrefix)
	if !ok || len(value) != base64.RawURLEncoding.EncodedLen(tokenBytes) {
		return contracts.Principal{}, contracts.ErrUnauthorized
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(value); err != nil {
		return contracts.Principal{}, contracts.ErrUnauthorized
	}
	digest := sha256.Sum256([]byte(token))
	if s.reserved(digest) {
		return contracts.Principal{}, contracts.ErrUnauthorized
	}
	client, err := s.repo.ByDigest(ctx, digest[:])
	switch {
	case errors.Is(err, ErrNotFound):
		return contracts.Principal{}, contracts.ErrUnauthorized
	case err != nil:
		return contracts.Principal{}, contracts.ErrUnavailable
	case client.Status != string(domain.Active):
		return contracts.Principal{}, contracts.ErrUnauthorized
	}
	return principal(client), nil
}

func (s *Service) Begin(ctx context.Context, authenticated contracts.Principal, tool contracts.Tool, scope *contracts.Scope, extra ...contracts.Permission) (contracts.Call, error) {
	client, err := s.repo.Get(ctx, authenticated.ClientID)
	if errors.Is(err, ErrNotFound) {
		return nil, contracts.ErrDenied
	}
	if err != nil {
		return nil, contracts.ErrUnavailable
	}
	required, real, known := domain.ToolPolicy(tool)
	if !known {
		tool = "unknown"
	}
	var exact *contracts.Scope
	if scope != nil && domain.ValidScope(*scope) {
		value := *scope
		exact = &value
	}
	required = append(required, extra...)
	allowed := known && real == (scope != nil) && (scope == nil || exact != nil) &&
		client.Status == string(domain.Active) && client.Version == authenticated.Version &&
		domain.Allows(principal(client), exact, required)
	entry := contracts.AuditEntry{
		ClientID: client.ID, Version: authenticated.Version, Tool: tool, Scope: exact,
		Outcome: started, StartedAt: time.Now(),
	}
	if !allowed {
		entry.Outcome = contracts.Denied
	}
	id, err := s.repo.StartAudit(ctx, entry)
	if err != nil {
		return nil, contracts.ErrUnavailable
	}
	if !allowed {
		return nil, contracts.ErrDenied
	}
	call := &invocation{recordContent: client.RecordContent, service: s, entry: entry, id: id, required: required}
	if err := call.Check(ctx); err != nil {
		outcome := contracts.Failed
		switch {
		case errors.Is(err, contracts.ErrDenied):
			outcome = contracts.Denied
		case errors.Is(err, context.DeadlineExceeded):
			outcome = contracts.TimedOut
		case errors.Is(err, context.Canceled):
			outcome = contracts.Canceled
		}
		if finishErr := call.Finish(ctx, outcome, contracts.Usage{}); finishErr != nil {
			return nil, finishErr
		}
		return nil, err
	}
	return call, nil
}

type invocation struct {
	recordContent bool
	service       *Service
	entry         contracts.AuditEntry
	id            int64
	required      []contracts.Permission
}

func (c *invocation) Check(ctx context.Context, extra ...contracts.Permission) error {
	client, err := c.service.repo.Get(ctx, c.entry.ClientID)
	if stopped := ctx.Err(); stopped != nil {
		return stopped
	}
	if errors.Is(err, ErrNotFound) {
		return contracts.ErrDenied
	}
	if err != nil {
		return contracts.ErrUnavailable
	}
	p := principal(client)
	if client.Status != string(domain.Active) || client.Version != c.entry.Version ||
		!domain.Allows(p, c.entry.Scope, c.required) || !domain.Allows(p, c.entry.Scope, extra) {
		return contracts.ErrDenied
	}
	return nil
}

var mcpSecret = regexp.MustCompile("nagi_mcp_[A-Za-z0-9_-]+")

func recordedText(raw string) string {
	text := mcpSecret.ReplaceAllString(observability.RedactString(strings.ReplaceAll(raw, "\x00", "")), "[已隐藏]")
	if utf8.RuneCountInString(text) > 4096 {
		return string([]rune(text)[:4096]) + "…"
	}
	return text
}

func (c *invocation) RecordTurn(turn contracts.Dialogue) {
	if c.recordContent {
		turn.Input, turn.Output = recordedText(turn.Input), recordedText(turn.Output)
	} else {
		turn.Input, turn.Output = "", ""
	}
	c.entry.Dialogue = &turn
}

func (c *invocation) Finish(ctx context.Context, outcome contracts.Outcome, usage contracts.Usage) error {
	switch outcome {
	case contracts.Succeeded, contracts.Denied, contracts.Failed, contracts.Canceled, contracts.TimedOut, contracts.Invalid:
	default:
		return ErrInvalid
	}
	if usage.Requests < 0 || (usage.InputTokens != nil && *usage.InputTokens < 0) ||
		(usage.OutputTokens != nil && *usage.OutputTokens < 0) {
		return ErrInvalid
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var checkErr error
	if outcome == contracts.Succeeded {
		checkErr = c.Check(auditCtx)
		switch {
		case errors.Is(checkErr, contracts.ErrDenied):
			outcome = contracts.Denied
		case checkErr != nil:
			outcome = contracts.Failed
		case ctx.Err() != nil:
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				outcome = contracts.TimedOut
			} else {
				outcome = contracts.Canceled
			}
			checkErr = ctx.Err()
		}
	}
	if outcome != contracts.Succeeded {
		c.entry.Dialogue = nil
	}
	if err := c.service.repo.FinishAudit(auditCtx, c.id, outcome, time.Since(c.entry.StartedAt), usage, c.entry.Dialogue); err != nil {
		return contracts.ErrUnavailable
	}
	return checkErr
}

func (c *invocation) Discard(ctx context.Context, outcome contracts.Outcome) error {
	switch outcome {
	case contracts.Denied, contracts.Failed, contracts.Canceled, contracts.TimedOut:
	default:
		return ErrInvalid
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := c.service.repo.DiscardAudit(auditCtx, c.id, outcome); err != nil {
		return contracts.ErrUnavailable
	}
	return nil
}

func principal(client contracts.Client) contracts.Principal {
	return contracts.Principal{
		ClientID: client.ID, Version: client.Version,
		RecordContent: client.RecordContent, Permissions: slices.Clone(client.Permissions), Scopes: slices.Clone(client.Scopes),
	}
}

func (s *Service) issue() (string, [sha256.Size]byte, error) {
	var buffer [tokenBytes]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return "", [sha256.Size]byte{}, contracts.ErrUnavailable
	}
	token := contracts.TokenPrefix + base64.RawURLEncoding.EncodeToString(buffer[:])
	digest := sha256.Sum256([]byte(token))
	if s.reserved(digest) {
		return "", [sha256.Size]byte{}, contracts.ErrUnavailable
	}
	return token, digest, nil
}

func (s *Service) reserved(digest [sha256.Size]byte) bool {
	for _, forbidden := range s.forbidden {
		if subtle.ConstantTimeCompare(digest[:], forbidden[:]) == 1 {
			return true
		}
	}
	return false
}

func issued(client contracts.Client, token string, err error) (contracts.IssuedClient, error) {
	if err != nil {
		return contracts.IssuedClient{}, err
	}
	return contracts.IssuedClient{Client: client, Token: token}, nil
}

func normalize(settings contracts.ClientSettings) (contracts.ClientSettings, error) {
	settings.Name = strings.TrimSpace(settings.Name)
	if settings.Name == "" || !utf8.ValidString(settings.Name) || utf8.RuneCountInString(settings.Name) > 80 ||
		strings.ContainsFunc(settings.Name, unicode.IsControl) || len(settings.Scopes) > 100 {
		return contracts.ClientSettings{}, ErrInvalid
	}
	permissions := []contracts.Permission{}
	for _, permission := range settings.Permissions {
		if !domain.ValidPermission(permission) || slices.Contains(permissions, permission) {
			return contracts.ClientSettings{}, ErrInvalid
		}
		permissions = append(permissions, permission)
	}
	scopes := []contracts.Scope{}
	for _, scope := range settings.Scopes {
		if !domain.ValidScope(scope) || slices.Contains(scopes, scope) {
			return contracts.ClientSettings{}, ErrInvalid
		}
		scopes = append(scopes, scope)
	}
	settings.Permissions, settings.Scopes = permissions, scopes
	return settings, nil
}
