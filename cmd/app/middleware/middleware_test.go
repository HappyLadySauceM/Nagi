package middleware

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAccessLogHealthProbes(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		status             int
		panics, expired    bool
		wantLog            bool
	}{
		{name: "live success", method: http.MethodGet, path: "/livez", status: http.StatusOK},
		{name: "ready success", method: http.MethodGet, path: "/readyz", status: http.StatusOK},
		{name: "live redirect", method: http.MethodGet, path: "/livez", status: http.StatusTemporaryRedirect},
		{name: "probe client error", method: http.MethodGet, path: "/livez", status: http.StatusBadRequest, wantLog: true},
		{name: "not ready", method: http.MethodGet, path: "/readyz", status: http.StatusServiceUnavailable, wantLog: true},
		{name: "panic", method: http.MethodGet, path: "/livez", status: http.StatusInternalServerError, panics: true, wantLog: true},
		{name: "timeout response", method: http.MethodGet, path: "/readyz", status: http.StatusGatewayTimeout, wantLog: true},
		{name: "expired context", method: http.MethodGet, path: "/readyz", status: http.StatusOK, expired: true, wantLog: true},
		{name: "normal request", method: http.MethodGet, path: "/api/v1/status", status: http.StatusOK, wantLog: true},
		{name: "path prefix", method: http.MethodGet, path: "/livez/other", status: http.StatusOK, wantLog: true},
		{name: "other method", method: http.MethodPost, path: "/livez", status: http.StatusOK, wantLog: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.panics {
					panic("fixture panic")
				}
				if tc.status != http.StatusOK {
					w.WriteHeader(tc.status)
				}
			}), AccessLog(logger), Recover(logger))
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.expired {
				ctx, cancel := context.WithDeadline(req.Context(), time.Time{})
				defer cancel()
				req = req.WithContext(ctx)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status = %d, want %d", res.Code, tc.status)
			}
			log := output.String()
			if !tc.wantLog {
				if log != "" {
					t.Fatalf("unexpected log: %s", log)
				}
				return
			}
			for _, want := range []string{`"level":"INFO"`, `"msg":"http request"`, `"path":` + strconv.Quote(tc.path), `"status":` + strconv.Itoa(tc.status)} {
				if !strings.Contains(log, want) {
					t.Fatalf("log missing %s: %s", want, log)
				}
			}
			if tc.panics && (!strings.Contains(log, `"level":"ERROR"`) || !strings.Contains(log, `"msg":"http handler panic"`)) {
				t.Fatalf("panic log missing: %s", log)
			}
		})
	}
}
