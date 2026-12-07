package infrastructure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	obcontracts "github.com/HappyLadySauceM/Nagi/internal/onebot/contracts"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// recordedSinks captures frames routed by the transport.
// recordedSinks 记录传输层路由出的帧。
type recordedSinks struct {
	mu        sync.Mutex
	responses []string
	events    []obcontracts.EventFrame
}

func (r *recordedSinks) HandleResponse(echo string, payload json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responses = append(r.responses, echo)
}

func (r *recordedSinks) HandleEventFrame(event obcontracts.EventFrame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *recordedSinks) snapshot() (responses []string, events []obcontracts.EventFrame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.responses...), append([]obcontracts.EventFrame(nil), r.events...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
}

// startFakeSnowLuma upgrades connections and requires the bearer token.
// startFakeSnowLuma 升级连接并校验 Bearer token。
func startFakeSnowLuma(t *testing.T, token string, handle func(conn *websocket.Conn)) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		handle(conn)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestTransportRoutesResponsesAndEvents(t *testing.T) {
	// 验证帧解复用：带 echo 的帧交给 ResponseSink，事件帧交给 EventSink。
	sinks := &recordedSinks{}
	server := startFakeSnowLuma(t, "secret-token", func(conn *websocket.Conn) {
		eventFrame := `{"time":1,"self_id":10000,"post_type":"meta_event","meta_event_type":"heartbeat"}`
		if err := conn.WriteMessage(websocket.TextMessage, []byte(eventFrame)); err != nil {
			t.Errorf("write event: %v", err)
			return
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("read action: %v", err)
			return
		}
		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Errorf("unmarshal action: %v", err)
			return
		}
		if frame["action"] != "get_login_info" {
			t.Errorf("action = %v", frame["action"])
		}
		echo, _ := frame["echo"].(string)
		resp, _ := json.Marshal(map[string]any{
			"status": "ok", "retcode": 0, "echo": echo,
			"data": map[string]any{"user_id": 10000},
		})
		if err := conn.WriteMessage(websocket.TextMessage, resp); err != nil {
			t.Errorf("write response: %v", err)
			return
		}
		// keep serving until the client disconnects
		// 持续读取直到客户端断开
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	tr := NewTransport(Options{
		URL:              wsURL,
		AccessToken:      "secret-token",
		ReconnectInitial: 50 * time.Millisecond,
		ReconnectMax:     100 * time.Millisecond,
	}, nil)
	tr.Attach(sinks, sinks)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.Run(ctx)

	waitFor(t, tr.Connected)
	if !tr.Connected() {
		t.Fatal("transport never connected")
	}
	if err := tr.Send(ctx, obdomain.Action{Name: obdomain.ActionGetLoginInfo}, "echo-1"); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitFor(t, func() bool {
		responses, events := sinks.snapshot()
		return len(responses) == 1 && len(events) == 1
	})
	responses, events := sinks.snapshot()
	if len(responses) != 1 || responses[0] != "echo-1" {
		t.Fatalf("responses = %v", responses)
	}
	if len(events) != 1 || events[0].Route.SelfID != 10000 {
		t.Fatalf("events = %+v", events)
	}
	cancel()
}

func TestTransportReconnectsAfterDrop(t *testing.T) {
	// 验证连接被服务端断开后按退避自动重连。
	var upgrades atomic.Int64
	server := startFakeSnowLuma(t, "", func(conn *websocket.Conn) {
		upgrades.Add(1)
		_ = conn.Close()
	})
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	tr := NewTransport(Options{
		URL:              wsURL,
		ReconnectInitial: 10 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
	}, nil)
	tr.Attach(&recordedSinks{}, &recordedSinks{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.Run(ctx)

	waitFor(t, func() bool { return upgrades.Load() >= 2 })
	if upgrades.Load() < 2 {
		t.Fatalf("expected at least 2 connections, got %d", upgrades.Load())
	}
	cancel()
}

func TestTransportHoldSkipsDialUntilReleased(t *testing.T) {
	// 禁用后观察窗口内不得拨号；重新启用后应连上。
	var upgrades atomic.Int64
	server := startFakeSnowLuma(t, "", func(conn *websocket.Conn) {
		upgrades.Add(1)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	tr := NewTransport(Options{
		URL:              wsURL,
		ReconnectInitial: 10 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
	}, nil)
	tr.Attach(&recordedSinks{}, &recordedSinks{})
	tr.SetDialing(false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.Run(ctx)

	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if upgrades.Load() != 0 {
			t.Fatalf("dialed while held, upgrades = %d", upgrades.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	tr.SetDialing(true)
	waitFor(t, tr.Connected)
	if !tr.Connected() || upgrades.Load() < 1 {
		t.Fatalf("connected = %v, upgrades = %d", tr.Connected(), upgrades.Load())
	}
	tr.SetDialing(false)
	waitFor(t, func() bool { return !tr.Connected() })
	if tr.Connected() || tr.Dialing() {
		t.Fatal("expected the hold to drop the socket")
	}
	held := upgrades.Load()
	time.Sleep(80 * time.Millisecond)
	if upgrades.Load() != held {
		t.Fatalf("reconnected while held, upgrades %d -> %d", held, upgrades.Load())
	}
	cancel()
}

func TestMessageAndFileFramesDeferContentDecoding(t *testing.T) {
	sinks := &recordedSinks{}
	tr := NewTransport(Options{}, nil)
	tr.Attach(sinks, sinks)
	tr.routeFrame([]byte(`{"post_type":"message","message_type":"group","self_id":21,"group_id":22,"user_id":23,"message_id":24,"raw_message":"text","message":"[CQ:at,qq=21] text"}`))
	tr.routeFrame([]byte(`{"post_type":"notice","notice_type":"group_upload","self_id":21,"group_id":22,"user_id":23,"file":{"id":"synthetic"}}`))
	_, frames := sinks.snapshot()
	if len(frames) != 2 {
		t.Fatalf("received %d frames", len(frames))
	}
	for _, frame := range frames {
		if frame.Route.GroupID != 22 || frame.Route.UserID != 23 || frame.Route.SelfID != 21 || frame.Route.MessageID != 0 || frame.Route.RawMessage != "" || len(frame.Route.Segments) != 0 || frame.Route.Extra["file"] != nil || frame.Decode == nil {
			t.Fatalf("unexpected route %+v", frame.Route)
		}
	}
	msg, err := frames[0].Decode()
	if err != nil || msg.MessageID != 24 || len(msg.Segments) != 2 {
		t.Fatalf("message %+v, error %v", msg, err)
	}
	notice, err := frames[1].Decode()
	if err != nil || notice.NoticeType() != obdomain.NoticeGroupUpload || notice.Extra["file"] == nil {
		t.Fatalf("notice %+v, error %v", notice, err)
	}
}
