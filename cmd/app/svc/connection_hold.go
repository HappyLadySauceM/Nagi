package svc

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// shortcut: single-replica home file, move into system settings when more than one api replica can hold the same endpoint.
// shortcut：单副本家目录文件；多个 api 副本都要禁用同一端点时改存系统配置。

// ErrAccountNotFound means the bot id is not one of the configured endpoints.
// ErrAccountNotFound 表示该 bot id 不属于已配置端点。
var ErrAccountNotFound = errors.New("svc: bot account not configured")

type connectionHold struct {
	Enabled bool  `json:"enabled"`
	BotID   int64 `json:"bot_id,omitempty"`
}

// ConnectionHolds persists which endpoints must stay disconnected.
// ConnectionHolds 持久化需要保持断开的端点。
type ConnectionHolds struct {
	path  string
	mu    sync.Mutex
	items map[string]connectionHold
}

// LoadConnectionHolds reads the home-directory file. A missing file is an empty set.
// LoadConnectionHolds 读取家目录文件。文件不存在时视为没有禁用记录。
func LoadConnectionHolds(path string) (*ConnectionHolds, error) {
	if path == "" {
		path = defaultConnectionHoldsPath()
	}
	holds := &ConnectionHolds{path: path, items: map[string]connectionHold{}}
	if path == "" {
		return holds, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return holds, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return holds, nil
	}
	if err := json.Unmarshal(data, &holds.items); err != nil {
		return nil, err
	}
	if holds.items == nil {
		holds.items = map[string]connectionHold{}
	}
	return holds, nil
}

func defaultConnectionHoldsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "nagi", "connection-enabled.json")
}

func (h *ConnectionHolds) get(endpoint string) (connectionHold, bool) {
	if h == nil {
		return connectionHold{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	rec, ok := h.items[endpoint]
	return rec, ok
}

func (h *ConnectionHolds) set(endpoint string, enabled bool, botID int64) error {
	if h == nil || h.path == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.items == nil {
		h.items = map[string]connectionHold{}
	}
	if enabled {
		delete(h.items, endpoint)
	} else {
		h.items[endpoint] = connectionHold{Enabled: false, BotID: botID}
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(h.items)
	if err != nil {
		return err
	}
	return os.WriteFile(h.path, data, 0o600)
}

// ApplyHolds stops dialing for endpoints saved as disabled.
// ApplyHolds 对已保存为禁用的端点停止拨号。
func (a *Accounts) ApplyHolds(holds *ConnectionHolds) {
	a.mu.Lock()
	a.holds = holds
	list := append([]*AccountConnection(nil), a.list...)
	a.mu.Unlock()
	if holds == nil {
		return
	}
	for _, conn := range list {
		rec, ok := holds.get(conn.Endpoint)
		if !ok || rec.Enabled {
			continue
		}
		conn.RememberBot(rec.BotID)
		conn.SetDialing(false)
	}
}

// SetConnectionEnabled disconnects or resumes one account and records the choice.
// SetConnectionEnabled 断开或恢复一个账号，并记下这次选择。
func (a *Accounts) SetConnectionEnabled(botID int64, enabled bool) error {
	conn, ok := a.connectionByBot(botID)
	if !ok {
		return ErrAccountNotFound
	}
	remembered := botID
	if id, known := conn.BotID(); known {
		remembered = id
	}
	conn.RememberBot(remembered)
	conn.SetDialing(enabled)
	a.mu.RLock()
	holds := a.holds
	a.mu.RUnlock()
	if err := holds.set(conn.Endpoint, enabled, remembered); err != nil {
		conn.SetDialing(!enabled)
		return err
	}
	return nil
}

func (a *Accounts) connectionByBot(botID int64) (*AccountConnection, bool) {
	if botID <= 0 {
		return nil, false
	}
	for _, conn := range a.List() {
		if id, ok := conn.BotID(); ok && id == botID {
			return conn, true
		}
		if id, ok := conn.RememberedBot(); ok && id == botID {
			return conn, true
		}
	}
	return nil, false
}
