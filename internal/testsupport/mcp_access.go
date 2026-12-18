package testsupport

import (
	"context"
	"slices"
	"sync"

	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/domain"
)

// MCPAccessFake provides mutable in-memory clients for transport tests.
// MCPAccessFake 为传输测试提供可变的内存客户端。
type MCPAccessFake struct {
	Mutex        sync.Mutex
	Clients      map[string]access.Principal
	Calls        []MCPAudit
	StartError   error
	FinishError  error
	DiscardError error
	OnFinish     func()
}

type MCPAudit struct {
	Tool    access.Tool
	Client  int64
	Scope   *access.Scope
	Outcome access.Outcome
	Usage   access.Usage
}

func NewSyntheticMCPAccess(token string) *MCPAccessFake {
	return &MCPAccessFake{Clients: map[string]access.Principal{
		token: {ClientID: 1, Version: 1, Permissions: []access.Permission{access.SyntheticEvaluate, access.Regression, access.GenerateReply}},
	}}
}

func (f *MCPAccessFake) Authenticate(_ context.Context, token string) (access.Principal, error) {
	f.Mutex.Lock()
	defer f.Mutex.Unlock()
	p, ok := f.Clients[token]
	if !ok {
		return access.Principal{}, access.ErrUnauthorized
	}
	return p, nil
}

func (f *MCPAccessFake) Begin(_ context.Context, p access.Principal, tool access.Tool, tuple *access.Scope, extra ...access.Permission) (access.Call, error) {
	f.Mutex.Lock()
	defer f.Mutex.Unlock()
	if f.StartError != nil {
		return nil, f.StartError
	}
	required, real, known := domain.ToolPolicy(tool)
	audit := MCPAudit{Tool: tool, Client: p.ClientID, Scope: tuple}
	call := &fakeMCPCall{f: f, principal: p, audit: audit, required: append(required, extra...)}
	if !known || real != (tuple != nil) || !call.allowed(nil) {
		audit.Outcome = access.Denied
		f.Calls = append(f.Calls, audit)
		return nil, access.ErrDenied
	}
	call.index = len(f.Calls)
	f.Calls = append(f.Calls, audit)
	return call, nil
}

type fakeMCPCall struct {
	f         *MCPAccessFake
	index     int
	principal access.Principal
	audit     MCPAudit
	required  []access.Permission
}

func (c *fakeMCPCall) allowed(extra []access.Permission) bool {
	for _, current := range c.f.Clients {
		if current.ClientID == c.principal.ClientID && current.Version == c.principal.Version &&
			domain.Allows(current, c.audit.Scope, c.required) && domain.Allows(current, c.audit.Scope, extra) {
			return true
		}
	}
	return false
}

func (c *fakeMCPCall) Check(ctx context.Context, extra ...access.Permission) error {
	c.f.Mutex.Lock()
	defer c.f.Mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.allowed(extra) {
		return access.ErrDenied
	}
	return nil
}

func (c *fakeMCPCall) Finish(_ context.Context, outcome access.Outcome, usage access.Usage) error {
	c.f.Mutex.Lock()
	if c.f.FinishError != nil {
		c.f.Mutex.Unlock()
		return c.f.FinishError
	}
	if outcome == access.Succeeded && !c.allowed(nil) {
		c.f.Calls[c.index].Outcome = access.Denied
		c.f.Calls[c.index].Usage = usage
		c.f.Mutex.Unlock()
		return access.ErrDenied
	}
	c.f.Calls[c.index].Outcome, c.f.Calls[c.index].Usage = outcome, usage
	hook := c.f.OnFinish
	c.f.Mutex.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (c *fakeMCPCall) Discard(_ context.Context, outcome access.Outcome) error {
	c.f.Mutex.Lock()
	defer c.f.Mutex.Unlock()
	if c.f.DiscardError != nil {
		return c.f.DiscardError
	}
	c.f.Calls[c.index].Outcome = outcome
	return nil
}

func (f *MCPAccessFake) Audits() []MCPAudit {
	f.Mutex.Lock()
	defer f.Mutex.Unlock()
	return slices.Clone(f.Calls)
}

func (c *fakeMCPCall) RecordTurn(access.Dialogue) {}
