package mcpaccess

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
)

func TestManagementRequiresExplicitAdministrator(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, nil)
	for _, tc := range []struct {
		name, configured, authorization string
		want                            int
	}{
		{name: "local management", want: http.StatusForbidden},
		{name: "missing credential", configured: "test-admin", want: http.StatusUnauthorized},
		{name: "different credential", configured: "test-admin", authorization: "Bearer some-other-credential", want: http.StatusUnauthorized},
		{name: "admin reaches handler", configured: "test-admin", authorization: "Bearer test-admin", want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/clients", strings.NewReader(`{"token":"caller-supplied"}`))
			req.Header.Set("Authorization", tc.authorization)
			w := httptest.NewRecorder()
			middleware.Auth(tc.configured)(mux).ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("response status = %d, want %d (%s)", w.Code, tc.want, w.Body)
			}
			if strings.Contains(w.Body.String(), "caller-supplied") {
				t.Fatal("request credential reached response")
			}
		})
	}
}
