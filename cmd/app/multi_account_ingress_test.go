package app

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/assembly"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/gorilla/websocket"
)

func TestMultiAccountGroupIngressPreservesEndpointObservations(t *testing.T) {
	cfg := &config.Config{}
	for i, bot := range []int64{101, 102} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := websocket.Upgrader{}
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			var login struct {
				Action string
				Echo   string
			}
			if err := ws.ReadJSON(&login); err != nil || login.Action != "get_login_info" {
				t.Errorf("login %+v, %v", login, err)
				return
			}
			if err := ws.WriteJSON(map[string]any{"status": "ok", "retcode": 0, "echo": login.Echo, "data": map[string]any{"user_id": bot, "nickname": "bot"}}); err != nil {
				t.Error(err)
				return
			}
			if err := ws.WriteJSON(map[string]any{"time": 100, "self_id": bot, "post_type": "message", "message_type": "group", "group_id": 456, "user_id": 789, "message_id": 200 + i, "message": "same text"}); err != nil {
				t.Error(err)
				return
			}
			_, _, _ = ws.ReadMessage()
		}))
		t.Cleanup(server.Close)
		cfg.Onebot.Endpoints = append(cfg.Onebot.Endpoints, config.OnebotEndpoint{URL: "ws" + strings.TrimPrefix(server.URL, "http"), ExpectQQ: bot})
	}
	rt, err := assembly.Assemble(context.Background(), cfg, slog.Default(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rt.Registry.Default(); ok || len(rt.Accounts) != 2 {
		t.Fatal("expected two explicit account routes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for _, account := range rt.Accounts {
		go account.Transport.Run(ctx)
		defer account.Transport.Close()
	}
	for i, account := range rt.Accounts {
		identifyAccount(ctx, slog.Default(), account)
		if got := rt.Registry.BotNickname(account.ExpectedQQ); got != "bot" {
			t.Fatalf("login verification for %d: %q", account.ExpectedQQ, got)
		}
		select {
		case frame := <-account.Client.Events():
			event, err := frame.Decode()
			if err != nil {
				t.Fatal(err)
			}
			if !event.InGroup() || int64(event.SelfID) != account.ExpectedQQ || event.GroupID != 456 || event.UserID != 789 || event.Time != 100 || int64(event.MessageID) != int64(200+i) || event.Text() != "same text" {
				t.Fatalf("unexpected observation: %+v", event)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
