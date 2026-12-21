# AGENTS.md

始终使用中文交流。

处理本仓库的编码、设计、修复、重构、测试审查或撤销任务前，先读取
[coding 技能入口](.agents/skills/coding/SKILL.md)，并按入口说明加载相关约束。
只读代码审查也适用；普通问答不必加载完整技能。

提交、改写提交（amend/rebase/squash）、创建分支或发起 PR 前，先读取
[git 技能入口](.agents/skills/git/SKILL.md)，按 Conventional Commits 约束提交信息与粒度。

涉及 OneBot 协议、上下文分层或新增业务上下文时，继续读取
[OneBot 技能入口](.agents/skills/onebot/SKILL.md)，按任务加载参考规则。

用户当前明确要求决定任务范围。技能用于约束实现质量与改动范围，不构成增加功能、
修改无关文件或扩大执行权限的授权。

替换既有功能时直接采用新策略。仅在用户明确要求时保留旁路或双轨，功能回退通过 Git 完成。

每次完成编码相关任务后执行 **`just verify`**（Fast Tier：无 PostgreSQL）。改 **Repository / 迁移**
时追加 **`just verify-repo`**（真库 integration，PR/CI 必需）。带 `dbtest.Open` 的文件为
`//go:build integration`；Application 用 `internal/testsupport` Fake，**不**用 Fake 代替仓储真库测。
FFmpeg/Ark/真实模型见 `just verify-integration`。详见
[测试金字塔](.agents/skills/coding/references/testing.md#测试金字塔nagi-版)与
[外部依赖分类](.agents/skills/coding/references/testing.md#外部依赖分类)。

需要本地后端和前端时执行 `just run`（后台启动两者，compose 未启动时先拉起；PID 与日志写入
`.run/`；后端默认 `127.0.0.1:5080`，前端默认 `127.0.0.1:5173`）。本次任务用 `just run` 拉起、
且不再需要时，执行 `just exit` 停止。更新或验证本地群测版本时，可以按需重启已运行的前端或后端。
重启后端前核对进程归属，确认旧实例退出后再执行 `just run`，避免同一账号重复接收和回复消息。
本地 OneBot 使用私有 CA 时，沿用群测环境的受信任证书包，例如
`SSL_CERT_FILE="$PWD/.remote/ca-bundle.crt" just run`。启动后核对群测账号连接状态。

## 按独立功能阶段交付

**`git push` 之前**（含更新已有 PR）：凡改动 `*.go`、`go.mod`、`go.sum` 或影响 Go 构建的文件，必须先在本机通过
**`just verify`**；改仓储/SQL 时追加 **`just verify-repo`**；与 CI 一致时再跑 **`just verify-security`**。
未跑上述检查不得推送。

功能改动按 [功能交付验证](.agents/skills/coding/references/testing.md#功能交付验证) 执行本地检查，
涉及页面行为时通过真实浏览器从正常入口试用。独立审查按任务需要安排。委派代码开发或 CI
给子智能体时，显式指定模型为 `gpt-6.2-sol`。

每个可独立交付的功能阶段通过必要检查后，核对差异仅含该阶段，再按 git 技能提交到当前任务分支、
自动发起 PR 并跟踪实际 CI 结果。CI 通过后 squash 合入 `main`，快进同步本地 `main`，
将当前实际用于群测的前端和后端更新至该版本，并核对服务健康和群测账号连接状态。

用户明确说先不要提交时，只报告检查结果。用户明确要求暂缓开 PR、合并或更新群测环境时，
停在对应步骤之前。
