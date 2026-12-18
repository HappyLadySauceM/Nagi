//go:build integration

package infrastructure_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/application"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent/mcptoolaudit"
)

func TestClientCredentialTransitionsAndDurableAudit(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	repo, err := infrastructure.NewRepository(pool.Client)
	if err != nil {
		t.Fatal(err)
	}
	service, err := application.New(repo, "test-admin", "test-research")
	if err != nil {
		t.Fatal(err)
	}

	settings := contracts.ClientSettings{Name: "integration-access-" + uuid.NewString()}
	issued, err := service.Create(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Client.MCPToolAudit.Delete().Where(mcptoolaudit.ClientIDEQ(issued.Client.ID)).Exec(context.Background()); err != nil {
			t.Error(err)
		}
		if err := pool.Client.MCPClient.DeleteOneID(issued.Client.ID).Exec(context.Background()); err != nil {
			t.Error(err)
		}
	})
	stored, err := pool.Client.MCPClient.Get(ctx, issued.Client.ID)
	digest := sha256.Sum256([]byte(issued.Token))
	if err != nil || !slices.Equal(stored.TokenDigest, digest[:]) || !strings.HasPrefix(issued.Token, stored.TokenPrefix) {
		t.Fatal("only the credential digest and display prefix should be stored")
	}
	if _, err := service.Create(ctx, settings); !errors.Is(err, application.ErrConflict) {
		t.Fatalf("duplicate client name: %v", err)
	}
	principal, err := service.Authenticate(ctx, issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Begin(ctx, principal, contracts.IntentEvaluate, nil); !errors.Is(err, contracts.ErrDenied) {
		t.Fatalf("new client can evaluate without a grant: %v", err)
	}

	first := contracts.Scope{BotID: 10, Kind: "group", TargetID: 20, SenderID: 30}
	second := contracts.Scope{BotID: 10, Kind: "group", TargetID: 40, SenderID: 50}
	settings.Permissions = []contracts.Permission{contracts.RealInbound}
	settings.Scopes = []contracts.Scope{first, second}
	client, err := service.Edit(ctx, issued.Client.ID, issued.Client.Version, settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(ctx, issued.Client, nil); !errors.Is(err, application.ErrConflict) {
		t.Fatalf("stale repository write: %v", err)
	}
	if _, err := service.Begin(ctx, principal, contracts.InboundList, &first); !errors.Is(err, contracts.ErrDenied) {
		t.Fatalf("stale principal authorized: %v", err)
	}
	principal, err = service.Authenticate(ctx, issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	mixed := first
	mixed.SenderID = second.SenderID
	if _, err := service.Begin(ctx, principal, contracts.InboundList, &mixed); !errors.Is(err, contracts.ErrDenied) {
		t.Fatalf("scope fields authorized independently: %v", err)
	}
	call, err := service.Begin(ctx, principal, contracts.InboundEvaluate, &first)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := service.ListAudit(ctx, application.AuditQuery{ClientID: client.ID, Limit: 20})
	if err != nil || len(entries) != 4 || entries[0].Outcome != "started" || entries[0].Scope == nil || *entries[0].Scope != first {
		t.Fatalf("missing durable invocation start: %+v (%v)", entries, err)
	}
	if err := call.Check(ctx, contracts.RealMemory); !errors.Is(err, contracts.ErrDenied) {
		t.Fatalf("ungranted memory access: %v", err)
	}
	rotated, err := service.Rotate(ctx, client.ID, client.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, issued.Token); !errors.Is(err, contracts.ErrUnauthorized) {
		t.Fatalf("rotated credential remained active: %v", err)
	}
	if err := call.Finish(ctx, contracts.Succeeded, contracts.Usage{Requests: 2}); !errors.Is(err, contracts.ErrDenied) {
		t.Fatalf("in-flight result remained releasable: %v", err)
	}
	entries, err = service.ListAudit(ctx, application.AuditQuery{ClientID: client.ID, Limit: 1})
	if err != nil || len(entries) != 1 || entries[0].Outcome != contracts.Denied ||
		entries[0].Usage.Requests != 2 || entries[0].Usage.InputTokens != nil {
		t.Fatalf("invalid terminal audit metadata: %+v (%v)", entries, err)
	}
	client, err = service.Disable(ctx, client.ID, rotated.Client.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, rotated.Token); !errors.Is(err, contracts.ErrUnauthorized) {
		t.Fatalf("disabled credential remained active: %v", err)
	}
	enabled := true
	client, err = service.Edit(ctx, client.ID, client.Version, settings, &enabled)
	if err != nil {
		t.Fatal(err)
	}
	principal, err = service.Authenticate(ctx, rotated.Token)
	if err != nil {
		t.Fatal(err)
	}
	call, err = service.Begin(ctx, principal, contracts.InboundList, &first)
	if err != nil {
		t.Fatal(err)
	}
	if err := call.Finish(ctx, contracts.Succeeded, contracts.Usage{Requests: 4}); err != nil {
		t.Fatal(err)
	}
	revoked, err := service.Revoke(ctx, client.ID, client.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := call.Check(ctx); !errors.Is(err, contracts.ErrDenied) {
		t.Fatalf("post-audit authorization survived revocation: %v", err)
	}
	if err := call.Discard(ctx, contracts.Denied); err != nil {
		t.Fatal(err)
	}
	if err := call.Discard(ctx, contracts.Failed); !errors.Is(err, contracts.ErrUnavailable) {
		t.Fatalf("a denied terminal entry was overwritten: %v", err)
	}
	entries, err = service.ListAudit(ctx, application.AuditQuery{ClientID: client.ID, Limit: 1})
	if err != nil || len(entries) != 1 || entries[0].Outcome != contracts.Denied || entries[0].Usage.Requests != 4 {
		t.Fatalf("result discard did not preserve usage and correct the outcome: %+v (%v)", entries, err)
	}
	stored, err = pool.Client.MCPClient.Get(ctx, revoked.ID)
	if err != nil || stored.TokenDigest != nil {
		t.Fatal("revocation must remove the credential digest")
	}
	if _, err := service.Rotate(ctx, revoked.ID, revoked.Version); !errors.Is(err, application.ErrConflict) {
		t.Fatalf("revoked credential was rotated: %v", err)
	}
}

func TestConversationContentRequiresOptIn(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	repo, err := infrastructure.NewRepository(pool.Client)
	if err != nil {
		t.Fatal(err)
	}
	service, err := application.New(repo, "test-admin", "test-research")
	if err != nil {
		t.Fatal(err)
	}
	settings := contracts.ClientSettings{Name: "conversation-" + uuid.NewString()}
	issued, err := service.Create(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	id := issued.Client.ID
	t.Cleanup(func() {
		if _, err := pool.Client.MCPToolAudit.Delete().Where(mcptoolaudit.ClientIDEQ(id)).Exec(context.Background()); err != nil {
			t.Error(err)
		}
		if err := pool.Client.MCPClient.DeleteOneID(id).Exec(context.Background()); err != nil {
			t.Error(err)
		}
	})
	for i, enabled := range []bool{false, true} {
		if enabled {
			settings.RecordContent = true
			if _, err := service.Edit(ctx, id, 1, settings, nil); err != nil {
				t.Fatal(err)
			}
		}
		principal, err := service.Authenticate(ctx, issued.Token)
		if err != nil || principal.RecordContent != enabled {
			t.Fatal(err)
		}
		for range 3 {
			call, err := service.Begin(ctx, principal, contracts.Capabilities, nil)
			if err != nil {
				t.Fatal(err)
			}
			call.RecordTurn(contracts.Dialogue{Question: "摘要", Answer: "完成", Input: "测试", Output: issued.Token})
			if err := call.Finish(ctx, contracts.Succeeded, contracts.Usage{}); err != nil {
				t.Fatal(err)
			}
		}
		threads, err := service.Conversations(ctx, application.AuditQuery{ClientID: id, Limit: 10})
		if err != nil || len(threads) != i+1 || threads[0].Turns != 3 {
			t.Fatalf("threads %v %v", threads, err)
		}
		turns, err := service.ListAudit(ctx, application.AuditQuery{ConversationID: threads[0].ID, Limit: 10})
		if err != nil || len(turns) != 3 {
			t.Fatal(err)
		}
		for _, turn := range turns {
			d := turn.Dialogue
			if d == nil || d.Question != "摘要" || (d.Input != "") != enabled || strings.Contains(d.Output, issued.Token) || !enabled && d.Output != "" {
				t.Fatal("unexpected dialogue disclosure")
			}
		}
	}
}

func TestDeleteRevokedClientWithTurns(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	repo, err := infrastructure.NewRepository(pool.Client)
	if err != nil {
		t.Fatal(err)
	}
	service, err := application.New(repo, "test-admin", "test-research")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := service.Create(ctx, contracts.ClientSettings{Name: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	id := issued.Client.ID
	principal, err := service.Authenticate(ctx, issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Begin(ctx, principal, contracts.Capabilities, nil); err != nil {
		t.Fatal(err)
	}
	revoked, err := service.Revoke(ctx, id, issued.Client.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Delete(ctx, id, issued.Client.Version); !errors.Is(err, application.ErrConflict) {
		t.Fatal(err)
	}
	if err := service.Delete(ctx, id, revoked.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, id); !errors.Is(err, application.ErrNotFound) {
		t.Fatal(err)
	}
	if rows, err := service.ListAudit(ctx, application.AuditQuery{ClientID: id, Limit: 5}); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}
