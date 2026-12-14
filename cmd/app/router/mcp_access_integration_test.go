//go:build integration

package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	mcpapp "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/application"
	mcp "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	mcpinfra "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent/mcptoolaudit"
)

func TestMCPConsoleUpdatesStoredToolAccess(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := mcpinfra.NewRepository(pool.Client)
	if err != nil {
		t.Fatal(err)
	}
	const adminToken = "fixture-admin"
	const researchToken = "fixture-research"
	service, err := mcpapp.New(repo, adminToken, researchToken)
	if err != nil {
		t.Fatal(err)
	}
	svcCtx := testContext()
	svcCtx.MCPAccess = service
	request := func(handler http.Handler, method, path, token, body string, wantStatus int) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var envelope struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s %s returned invalid JSON: %v", method, path, err)
		}
		if w.Code != wantStatus || envelope.Code != wantStatus {
			t.Fatalf("%s %s status = %d / %d, want %d", method, path, w.Code, envelope.Code, wantStatus)
		}
		return envelope.Data
	}
	const base = "/api/v1/mcp/clients"
	request(New(svcCtx, svcCtx.Logger), http.MethodGet, base, "", "", http.StatusForbidden)
	svcCtx.Config.Server.AdminToken = adminToken
	handler := New(svcCtx, svcCtx.Logger)
	request(handler, http.MethodGet, base, researchToken, "", http.StatusUnauthorized)

	name := "console-" + uuid.NewString()
	var issued mcp.IssuedClient
	create := fmt.Sprintf(`{"name":%q,"permissions":[],"scopes":[]}`, name)
	if err := json.Unmarshal(request(handler, http.MethodPost, base, adminToken, create, http.StatusOK), &issued); err != nil ||
		issued.Client.Status != "active" || issued.Token == "" || issued.Client.Scopes == nil || issued.Client.Permissions == nil {
		t.Fatalf("invalid issued client response: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if _, err := pool.Client.MCPToolAudit.Delete().Where(mcptoolaudit.ClientIDEQ(issued.Client.ID)).Exec(ctx); err != nil {
			t.Error(err)
		}
		if err := pool.Client.MCPClient.DeleteOneID(issued.Client.ID).Exec(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	principal, err := service.Authenticate(ctx, issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	target := mcp.Scope{BotID: 10, Kind: "group", TargetID: 20, SenderID: 30}
	if _, err := service.Begin(ctx, principal, mcp.InboundList, &target); !errors.Is(err, mcp.ErrDenied) {
		t.Fatalf("new client should have no real access: %v", err)
	}

	clientPath := fmt.Sprintf("%s/%d", base, issued.Client.ID)
	edit := fmt.Sprintf(`{"name":%q,"permissions":["real_inbound"],"scopes":[{"bot_id":"10","kind":"group","target_id":"20","sender_id":"30"}],"version":%d}`,
		name, issued.Client.Version)
	var updated mcp.Client
	if err := json.Unmarshal(request(handler, http.MethodPut, clientPath, adminToken, edit, http.StatusOK), &updated); err != nil ||
		len(updated.Scopes) != 1 || updated.Scopes[0] != target || updated.Version == issued.Client.Version {
		t.Fatalf("client update did not return the saved scope and a new version: %v", err)
	}
	request(handler, http.MethodPut, clientPath, adminToken, edit, http.StatusConflict)
	detail := request(handler, http.MethodGet, clientPath, adminToken, "", http.StatusOK)
	if strings.Contains(string(detail), issued.Token) || strings.Contains(string(detail), "token_digest") {
		t.Fatal("client detail included credential material")
	}
	principal, err = service.Authenticate(ctx, issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	call, err := service.Begin(ctx, principal, mcp.InboundList, &target)
	if err != nil {
		t.Fatal(err)
	}
	disable := fmt.Sprintf(`{"version":%d}`, updated.Version)
	request(handler, http.MethodPost, clientPath+"/disable", adminToken, disable, http.StatusOK)
	if err := call.Finish(ctx, mcp.Succeeded, mcp.Usage{}); !errors.Is(err, mcp.ErrDenied) {
		t.Fatalf("console change did not invalidate the open call: %v", err)
	}
	if _, err := service.Authenticate(ctx, issued.Token); !errors.Is(err, mcp.ErrUnauthorized) {
		t.Fatalf("disabled client still authenticates: %v", err)
	}

	auditPath := fmt.Sprintf("/api/v1/mcp/audit?client_id=%d&limit=20", issued.Client.ID)
	var rows []mcp.AuditEntry
	if err := json.Unmarshal(request(handler, http.MethodGet, auditPath, adminToken, "", http.StatusOK), &rows); err != nil ||
		len(rows) != 2 || rows[0].Outcome != mcp.Denied || rows[0].Scope == nil || *rows[0].Scope != target ||
		rows[0].Usage.InputTokens != nil {
		t.Fatalf("audit query did not return both denied events with exact scope and optional usage: %v", err)
	}
}
