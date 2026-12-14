// Package router assembles the management API routes and middleware chain.
// Package router 组装管理 API 的路由与中间件链。
package router

import (
	"log/slog"
	"net/http"

	auditroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/audit"
	settingsroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/settings"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	agentroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/agent"
	"github.com/HappyLadySauceM/Nagi/cmd/app/routes/directory"
	intentroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/intent"
	knowledgeroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/knowledge"
	mcpaccessroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/mcpaccess"
	memoryroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/memory"
	metricsroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/metrics"
	"github.com/HappyLadySauceM/Nagi/cmd/app/routes/scope"
	"github.com/HappyLadySauceM/Nagi/cmd/app/routes/system"
	toolsroutes "github.com/HappyLadySauceM/Nagi/cmd/app/routes/tools"
	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
)

// New builds the full management API handler chain.
// New 构建完整的管理 API 处理器链。
func New(svcCtx *svc.ServiceContext, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	system.NewHandler(svcCtx).Register(mux)
	// Database-backed management routes only exist with a configured database.
	// 依赖数据库的管理路由仅在已配置数据库时注册。
	if svcCtx.Directory != nil {
		directory.NewHandler(svcCtx).Register(mux)
	}
	if svcCtx.Scope != nil {
		scope.NewHandler(svcCtx).Register(mux)
	}
	// Memory routes are always registered: the settings endpoint is a pure
	// config read, and database-backed memory endpoints return 503 when the
	// database is absent instead of appearing as an unregistered 404.
	// 记忆路由始终注册：设置接口只读配置，数据库缺失时依赖数据库的接口返回
	// 503，而不是表现为未注册的 404。
	memoryroutes.NewHandler(svcCtx).Register(mux)
	knowledgeroutes.NewHandler(svcCtx).Register(mux)
	if svcCtx.Stats != nil {
		metricsroutes.NewHandler(svcCtx).Register(mux)
	}
	if svcCtx.Tools != nil {
		toolsroutes.NewHandler(svcCtx).Register(mux)
	}
	// The settings route is always registered: a missing database must surface
	// as 503 "database not configured", never as an unregistered 404 that looks
	// like an old binary or a typo.
	// 配置路由始终注册：缺少数据库必须表现为 503「database not configured」，
	// 而不是与旧二进制或拼写错误混淆的 404。
	settingsroutes.NewHandler(svcCtx).Register(mux)
	if svcCtx.Decisions != nil {
		intentroutes.NewHandler(svcCtx).Register(mux)
	}
	if svcCtx.Outbound != nil {
		agentroutes.NewHandler(svcCtx).Register(mux)
	}
	if svcCtx.MCPAccess != nil {
		mcpaccessroutes.Register(mux, svcCtx.MCPAccess)
	}
	if svcCtx.AIAudit != nil {
		auditroutes.NewHandler(svcCtx).Register(mux)
	}
	return middleware.Chain(mux,
		middleware.SecurityHeaders,
		middleware.RequestID,
		middleware.AccessLog(logger),
		// Audit wraps Auth so rejected (401) attempts are audited too.
		// Audit 位于 Auth 外层，使 401 拒绝尝试也进入审计。
		middleware.Audit(svcCtx.Audit, logger),
		middleware.Auth(svcCtx.Config.Server.AdminToken),
		middleware.Recover(logger),
	)
}
