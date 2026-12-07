package system

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	"github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

type dialStub struct {
	connected atomic.Bool
	enabled   atomic.Bool
}

func (d *dialStub) Send(context.Context, domain.Action, string) error { return nil }
func (d *dialStub) Connected() bool                                   { return d.connected.Load() }
func (d *dialStub) Close() error                                      { return nil }

func TestSetConnectionPersistsHold(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	wire := &dialStub{}
	wire.enabled.Store(true)
	wire.connected.Store(true)
	client := obapp.NewClientService(wire, time.Second, logger)
	if err := client.BindIdentity(domain.BotID(10001)); err != nil {
		t.Fatal(err)
	}
	conn := svc.NewAccountConnection("ws://snowluma.example/onebot", 10001, client)
	conn.BindDial(func(enabled bool) {
		wire.enabled.Store(enabled)
		if !enabled {
			wire.connected.Store(false)
		}
	}, wire.enabled.Load)
	accounts := svc.NewAccounts()
	if err := accounts.Add(conn); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "connection-enabled.json")
	holds, err := svc.LoadConnectionHolds(path)
	if err != nil {
		t.Fatal(err)
	}
	accounts.ApplyHolds(holds)

	handler := NewHandler(&svc.ServiceContext{Logger: logger, Accounts: accounts})
	mux := http.NewServeMux()
	handler.Register(mux)
	request := httptest.NewRequest(http.MethodPut, "/api/v1/accounts/10001/connection", strings.NewReader(`{"enabled":false}`))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope struct {
		Data struct {
			Enabled   bool  `json:"enabled"`
			Connected bool  `json:"connected"`
			BotID     int64 `json:"bot_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Enabled || envelope.Data.Connected || envelope.Data.BotID != 10001 {
		t.Fatalf("response = %+v", envelope.Data)
	}
	if wire.enabled.Load() || wire.connected.Load() {
		t.Fatal("transport kept dialing after disable")
	}

	reloaded, err := svc.LoadConnectionHolds(path)
	if err != nil {
		t.Fatal(err)
	}
	freshWire := &dialStub{}
	freshWire.enabled.Store(true)
	fresh := svc.NewAccountConnection("ws://snowluma.example/onebot", 10001, obapp.NewClientService(freshWire, time.Second, logger))
	fresh.BindDial(func(enabled bool) { freshWire.enabled.Store(enabled) }, freshWire.enabled.Load)
	registry := svc.NewAccounts()
	if err := registry.Add(fresh); err != nil {
		t.Fatal(err)
	}
	registry.ApplyHolds(reloaded)
	snapshot := registry.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Enabled || snapshot[0].BotID != 10001 || freshWire.enabled.Load() {
		t.Fatalf("reloaded snapshot = %+v, dialing = %v", snapshot, freshWire.enabled.Load())
	}
}
