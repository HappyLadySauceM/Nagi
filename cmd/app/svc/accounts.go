package svc

import (
	"fmt"
	"strings"
	"sync"
	"time"

	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	obcontracts "github.com/HappyLadySauceM/Nagi/internal/onebot/contracts"
)

// AccountConnection is one configured SnowLuma endpoint together with the
// OneBot client bound to it. The client owns the echo table and event stream,
// so two connections never share action responses or events.
// AccountConnection 是一条已配置的 SnowLuma 端点及其绑定的 OneBot 客户端。
// 客户端独占 echo 匹配表与事件流，两条连接不会共享响应或事件。
type AccountConnection struct {
	Endpoint   string
	ExpectedQQ int64
	Client     *obapp.ClientService

	mu            sync.RWMutex
	rejected      string
	nickname      string
	verifiedBotID int64
	rememberedBot int64
	setDialing    func(bool)
	dialing       func() bool
	heldOpen      bool
}

// NewAccountConnection binds an endpoint to its client.
// NewAccountConnection 将端点与客户端绑定。
func NewAccountConnection(endpoint string, expectedQQ int64, client *obapp.ClientService) *AccountConnection {
	return &AccountConnection{Endpoint: endpoint, ExpectedQQ: expectedQQ, Client: client, heldOpen: true}
}

// BindDial attaches the transport dial switch. Unbound connections stay enabled.
// BindDial 绑定传输层拨号开关。未绑定时连接保持启用。
func (c *AccountConnection) BindDial(set func(bool), current func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setDialing = set
	c.dialing = current
}

// SetDialing asks the transport to connect or stay disconnected.
// SetDialing 要求传输层连接或保持断开。
func (c *AccountConnection) SetDialing(enabled bool) {
	c.mu.Lock()
	set := c.setDialing
	if c.dialing == nil {
		c.heldOpen = enabled
	}
	c.mu.Unlock()
	if set != nil {
		set(enabled)
	}
}

// Dialing reports whether this endpoint is allowed to connect.
// Dialing 报告该端点是否允许连接。
func (c *AccountConnection) Dialing() bool {
	c.mu.RLock()
	current := c.dialing
	heldOpen := c.heldOpen
	c.mu.RUnlock()
	if current != nil {
		return current()
	}
	return heldOpen
}

// RememberBot keeps the last known account id so a held endpoint can be enabled again.
// RememberBot 记住最近的账号号，禁用后仍能按该号码重新启用。
func (c *AccountConnection) RememberBot(id int64) {
	if id <= 0 {
		return
	}
	c.mu.Lock()
	c.rememberedBot = id
	c.mu.Unlock()
}

// RememberedBot returns the id stored for a held endpoint.
// RememberedBot 返回为禁用端点记住的账号号。
func (c *AccountConnection) RememberedBot() (int64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rememberedBot, c.rememberedBot > 0
}

// Reject marks the connection unusable and records why, for example when the
// discovered account does not match expect-qq.
// Reject 标记连接不可用并记录原因，例如识别到的账号与 expect-qq 不一致。
func (c *AccountConnection) Reject(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rejected = reason
}

// Rejected returns the rejection reason, or an empty string when usable.
// Rejected 返回拒绝原因；可用时返回空字符串。
func (c *AccountConnection) Rejected() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rejected
}

// BotID returns the identity discovered from get_login_info or the first event.
// BotID 返回由 get_login_info 或首个事件识别出的账号身份。
func (c *AccountConnection) BotID() (int64, bool) {
	id, ok := c.Client.SelfID()
	return int64(id), ok
}

// SetVerifiedNickname only stores a nickname for this connection's bound account.
// SetVerifiedNickname 只保存本连接已绑定账号的昵称。
func (c *AccountConnection) SetVerifiedNickname(botID int64, nickname string) {
	id, bound := c.BotID()
	if !bound || id != botID || c.ExpectedQQ != 0 && c.ExpectedQQ != botID {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rejected == "" {
		c.verifiedBotID = botID
		c.nickname = strings.TrimSpace(nickname)
	}
}

// OwnsBotID checks the endpoint's expected or login-verified identity.
// OwnsBotID 核对端点的预期账号或登录核验身份。
func (c *AccountConnection) OwnsBotID(botID int64) bool {
	if botID <= 0 {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.rejected != "" {
		return false
	}
	if c.ExpectedQQ != 0 {
		bound, known := c.BotID()
		return botID == c.ExpectedQQ && (!known || bound == botID)
	}
	return c.verifiedBotID == botID
}

// BotNickname reads the nickname of the account bound to the inbound bot ID.
// BotNickname 按入站账号 ID 读取已绑定账号的昵称。
// BotIDs lists every connected bot account's QQ id for cross-account loop guards.
// BotIDs 列出所有已连接机器人账号的 QQ 号，供跨账号循环防护使用。
func (a *Accounts) BotIDs() []int64 {
	connections := a.List()
	out := make([]int64, 0, len(connections))
	for _, conn := range connections {
		if id, ok := conn.BotID(); ok {
			out = append(out, id)
		}
	}
	return out
}

func (a *Accounts) BotNickname(botID int64) string {
	var nickname string
	matched := false
	for _, conn := range a.List() {
		id, bound := conn.BotID()
		if !bound || id != botID {
			continue
		}
		conn.mu.RLock()
		name, rejected := conn.nickname, conn.rejected != ""
		conn.mu.RUnlock()
		if rejected || conn.ExpectedQQ != 0 && conn.ExpectedQQ != id {
			continue
		}
		if matched {
			return ""
		}
		nickname, matched = name, true
	}
	return nickname
}

// Connected reports the transport state of this endpoint only.
// Connected 仅报告本端点的传输状态。
func (c *AccountConnection) Connected() bool { return c.Client.Connected() }

// Status returns this connection's snapshot.
// Status 返回本连接的快照。
func (c *AccountConnection) Status() obcontracts.BotStatus { return c.Client.Status() }

// AccountStatus is the read-only view served by the management API.
// AccountStatus 是管理 API 提供的只读账号视图。
type AccountStatus struct {
	BotID           int64
	Endpoint        string
	ExpectedQQ      int64
	Connected       bool
	Enabled         bool
	SelfIDKnown     bool
	Rejected        string
	HeartbeatSeen   bool
	LastHeartbeatAt time.Time
}

// Accounts is the account registry: it routes sends and queries by bot id and
// defines the single-account default rule.
// Accounts 是账号注册表：按 bot id 路由发送与查询，并定义单账号默认规则。
type Accounts struct {
	mu    sync.RWMutex
	list  []*AccountConnection
	holds *ConnectionHolds
}

// NewAccounts builds an empty registry.
// NewAccounts 构建空的注册表。
func NewAccounts() *Accounts { return &Accounts{} }

// Add registers one connection; duplicate endpoints are rejected.
// Add 注册一条连接；重复端点会被拒绝。
func (a *Accounts) Add(conn *AccountConnection) error {
	if conn == nil || conn.Client == nil || conn.Endpoint == "" {
		return fmt.Errorf("svc: account connection required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, existing := range a.list {
		if existing.Endpoint == conn.Endpoint {
			return fmt.Errorf("svc: endpoint %s already registered", conn.Endpoint)
		}
	}
	a.list = append(a.list, conn)
	return nil
}

// List snapshots the configured connections in configuration order.
// List 按配置顺序返回连接的快照。
func (a *Accounts) List() []*AccountConnection {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]*AccountConnection, len(a.list))
	copy(out, a.list)
	return out
}

// Lookup resolves a connected, non-rejected connection by bot id.
// Lookup 按 bot id 解析已连接且未被拒绝的连接。
func (a *Accounts) Lookup(botID int64) (*AccountConnection, bool) {
	if botID <= 0 {
		return nil, false
	}
	for _, conn := range a.List() {
		if conn.Rejected() != "" {
			continue
		}
		if id, ok := conn.BotID(); ok && id == botID {
			return conn, true
		}
	}
	return nil, false
}

// Default returns the only configured connection. With several accounts the
// caller must name one explicitly, so no implicit route can pick the wrong bot.
// Default 返回唯一配置的连接。多账号时调用方必须显式指定，避免隐式选中错误账号。
func (a *Accounts) Default() (*AccountConnection, bool) {
	list := a.List()
	if len(list) != 1 {
		return nil, false
	}
	return list[0], true
}

// InfoReader implements directory's account-scoped reader port.
// InfoReader 实现 directory 的按账号解析查询能力端口。
func (a *Accounts) InfoReader(botID int64) (obcontracts.InfoReader, bool) {
	conn, ok := a.Lookup(botID)
	if !ok {
		return nil, false
	}
	return conn.Client, true
}

// Sender implements echo's account-scoped sending port.
// Sender 实现 echo 的按账号解析发送能力端口。
func (a *Accounts) Sender(botID int64) (obcontracts.Sender, bool) {
	conn, ok := a.Lookup(botID)
	if !ok {
		return nil, false
	}
	return conn.Client, true
}

// ReceiptSender implements the agent's account-scoped sender port.
// ReceiptSender 实现 agent 的按账号解析发送能力端口。
func (a *Accounts) ReceiptSender(botID int64) (agentapp.ReceiptSender, bool) {
	conn, ok := a.Lookup(botID)
	if !ok {
		return nil, false
	}
	return conn.Client, true
}

// ConnectedAny reports whether at least one account is connected.
// ConnectedAny 报告是否至少有一个账号已连接。
func (a *Accounts) ConnectedAny() bool {
	for _, conn := range a.List() {
		if conn.Rejected() == "" && conn.Connected() {
			return true
		}
	}
	return false
}

// Snapshot builds the API view of every configured account.
// Snapshot 构建全部已配置账号的 API 视图。
func (a *Accounts) Snapshot() []AccountStatus {
	list := a.List()
	out := make([]AccountStatus, 0, len(list))
	for _, conn := range list {
		status := conn.Status()
		botID := int64(status.SelfID)
		if botID == 0 {
			if id, ok := conn.RememberedBot(); ok {
				botID = id
			}
		}
		item := AccountStatus{
			BotID:           botID,
			Endpoint:        conn.Endpoint,
			ExpectedQQ:      conn.ExpectedQQ,
			Connected:       status.Connected,
			Enabled:         conn.Dialing(),
			SelfIDKnown:     status.SelfIDKnown,
			Rejected:        conn.Rejected(),
			HeartbeatSeen:   status.HeartbeatSeen,
			LastHeartbeatAt: status.LastHeartbeatAt,
		}
		out = append(out, item)
	}
	return out
}

// GroupAdmin implements the moderation tools' account-scoped port.
// GroupAdmin 实现管理工具所需的按账号解析端口。
func (a *Accounts) GroupAdmin(botID int64) (obcontracts.GroupAdmin, bool) {
	conn, ok := a.Lookup(botID)
	if !ok {
		return nil, false
	}
	return conn.Client, true
}
