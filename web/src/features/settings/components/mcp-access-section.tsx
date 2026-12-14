import { useState, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Clipboard, KeyRound, Plus, RefreshCw, ScrollText } from 'lucide-react'
import { toast } from 'sonner'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FeedbackState } from '../../../components/feedback-state'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../../../components/ui/dialog'
import { Input } from '../../../components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '../../../components/ui/table'
import { ApiError } from '../../../lib/api/client'
import { describeError } from '../../../lib/errors'
import { formatDateTime } from '../../../lib/format'
import {
  MCP_PAGE_LIMIT, MCP_PERMISSIONS, changeMcpClientStatus, createMcpClient, editMcpClient,
  listMcpAudit, listMcpClients, mcpWriteError, rotateMcpClient, scopeLabel,
  type ClientSettings, type McpClient,
} from '../mcp-access'
import { McpClientEditor } from './mcp-client-editor'
import { SettingsCard } from './settings-card'

const clientsKey = ['mcp-access', 'clients'] as const
const auditKey = ['mcp-access', 'audit'] as const
const statuses = {
  active: ['启用', 'success'],
  disabled: ['已停用', 'warning'],
  revoked: ['已撤销', 'destructive'],
} as const
const outcomes: Record<string, string> = {
  started: '处理中', succeeded: '成功', denied: '拒绝', failed: '失败',
  canceled: '已取消', timed_out: '超时', invalid: '参数无效',
}
const actions = {
  enable: { label: '重新启用', detail: '客户端将恢复现有授权，原有凭据重新生效。' },
  disable: { label: '停用', detail: '当前凭据将失效。重新启用后，现有权限与凭据会恢复。' },
  revoke: { label: '撤销', detail: '当前凭据将永久失效，此客户端无法重新启用。' },
  rotate: { label: '轮换凭据', detail: '当前凭据将立即失效。新凭据只显示一次，请及时复制并更新客户端配置。' },
} as const
type ClientAction = keyof typeof actions

function ReadError({ error, retry }: { error: unknown; retry: () => void }) {
  if (error instanceof ApiError && error.status === 403) {
    return <FeedbackState compact variant="unauthorized" title="MCP 管理需要管理员令牌" description="请在服务端配置管理端鉴权后重试。" onRetry={retry} />
  }
  const presentation = describeError(error)
  return <FeedbackState compact variant={presentation.variant} error={error} onRetry={retry} />
}

function CursorButtons({
  cursors, update, next, busy,
}: {
  cursors: string[]
  update: (cursors: string[]) => void
  next?: string
  busy: boolean
}) {
  if (!cursors.length && !next) return null
  return (
    <div className="flex items-center justify-end gap-2 py-2">
      <Button variant="outline" size="sm" disabled={busy || !cursors.length} onClick={() => update(cursors.slice(0, -1))}>上一页</Button>
      <span className="text-meta text-muted-foreground">第 {cursors.length + 1} 页</span>
      <Button variant="outline" size="sm" disabled={busy || !next} onClick={() => { if (next) update([...cursors, next]) }}>下一页</Button>
    </div>
  )
}

function AuditDialog({ client, onClose }: { client?: McpClient; onClose: () => void }) {
  const [cursors, setCursors] = useState<string[]>([])
  const cursor = cursors.at(-1)
  const audit = useQuery({
    queryKey: [...auditKey, client?.id, cursor],
    queryFn: ({ signal }) => listMcpAudit(client?.id, cursor, signal),
    retry: false,
  })
  const entries = audit.data ?? []
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent className="max-w-5xl">
        <DialogHeader>
          <DialogTitle>{client ? `${client.name}的调用审计` : 'MCP 调用审计'}</DialogTitle>
          <DialogDescription>查看调用时间、权限判定结果与模型用量。</DialogDescription>
        </DialogHeader>
        <div className="mt-3 flex justify-end">
          <Button variant="outline" size="sm" disabled={audit.isFetching} onClick={() => void audit.refetch()}>
            <RefreshCw aria-hidden />
            刷新审计
          </Button>
        </div>
        {audit.isLoading ? <FeedbackState compact variant="loading" /> : null}
        {audit.error ? <ReadError error={audit.error} retry={() => void audit.refetch()} /> : null}
        {!audit.isPending && !audit.error && entries.length === 0 ? (
          <FeedbackState compact variant="empty" title="暂无调用记录" />
        ) : null}
        {entries.length > 0 ? (
          <Table label="MCP 调用审计" className="mt-2">
            <TableHeader><TableRow>
              <TableHead>时间</TableHead><TableHead>客户端</TableHead><TableHead>工具与范围</TableHead>
              <TableHead>结果</TableHead><TableHead>耗时</TableHead><TableHead>模型用量</TableHead>
            </TableRow></TableHeader>
            <TableBody>
              {entries.map((entry) => (
                <TableRow key={entry.id}>
                  <TableCell className="whitespace-nowrap">{formatDateTime(entry.started_at)}</TableCell>
                  <TableCell className="whitespace-nowrap">#{entry.client_id} · v{entry.client_version}</TableCell>
                  <TableCell>
                    <code className="text-meta">{entry.tool}</code>
                    {entry.scope ? <div className="mt-1 text-meta text-muted-foreground">{scopeLabel(entry.scope)}</div> : null}
                  </TableCell>
                  <TableCell className="whitespace-nowrap">{Object.hasOwn(outcomes, entry.outcome) ? outcomes[entry.outcome] : entry.outcome}</TableCell>
                  <TableCell className="whitespace-nowrap">{entry.duration_ms} ms</TableCell>
                  <TableCell className="whitespace-nowrap">
                    <div>请求 {entry.usage.requests} 次</div>
                    <div className="text-meta text-muted-foreground">
                      输入 Token {entry.usage.input_tokens ?? '—'} · 输出 Token {entry.usage.output_tokens ?? '—'}
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ) : null}
        <CursorButtons
          cursors={cursors}
          update={setCursors}
          next={entries.length === MCP_PAGE_LIMIT ? entries.at(-1)?.id : undefined}
          busy={audit.isFetching}
        />
      </DialogContent>
    </Dialog>
  )
}

function IssuedTokenDialog({ name, token, onClose }: { name: string; token: string; onClose: () => void }) {
  const value = useRef<HTMLInputElement>(null)
  const [copied, setCopied] = useState(false)
  const [copyFailed, setCopyFailed] = useState(false)

  async function copy() {
    try {
      await navigator.clipboard.writeText(token)
      setCopied(true)
      setCopyFailed(false)
    } catch {
      value.current?.focus()
      value.current?.select()
      setCopyFailed(true)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent
        onInteractOutside={(event) => event.preventDefault()}
        onEscapeKeyDown={(event) => event.preventDefault()}
      >
        <DialogHeader>
          <DialogTitle>MCP 客户端凭据</DialogTitle>
          <DialogDescription>为「{name}」签发的凭据只显示一次。请将其保存到客户端的安全配置中。</DialogDescription>
        </DialogHeader>
        <div className="mt-4 flex gap-2">
          <Input
            ref={value}
            aria-label="MCP 客户端凭据"
            className="min-w-0 font-mono"
            value={token}
            readOnly
            autoComplete="off"
            spellCheck={false}
          />
          <Button variant="outline" onClick={() => void copy()}>
            <Clipboard aria-hidden />
            {copied ? '已复制' : '复制'}
          </Button>
        </div>
        {copyFailed ? <p role="status" className="mt-2 text-meta text-muted-foreground">已选中凭据，请手动复制。</p> : null}
        <DialogFooter><Button onClick={onClose}>关闭凭据</Button></DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function McpAccessSection() {
  const queryClient = useQueryClient()
  const [cursors, setCursors] = useState<string[]>([])
  const [editor, setEditor] = useState<{ client?: McpClient } | null>(null)
  const [audit, setAudit] = useState<{ client?: McpClient } | null>(null)
  const [pendingAction, setPendingAction] = useState<{ client: McpClient; action: ClientAction } | null>(null)
  const [issued, setIssued] = useState<{ name: string; token: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const writeInFlight = useRef(false)
  const [error, setError] = useState<string>()
  const clients = useQuery({
    queryKey: [...clientsKey, cursors.at(-1)],
    queryFn: ({ signal }) => listMcpClients(cursors.at(-1), signal),
    retry: false,
  })
  const rows = clients.data ?? []

  async function write(operation: () => Promise<void>) {
    if (writeInFlight.current) return
    writeInFlight.current = true
    setBusy(true)
    setError(undefined)
    try {
      await operation()
    } catch (failure) {
      setError(mcpWriteError(failure))
      setPendingAction(null)
    } finally {
      void queryClient.invalidateQueries({ queryKey: clientsKey })
      writeInFlight.current = false
      setBusy(false)
    }
  }

  function save(settings: ClientSettings) {
    void write(async () => {
      if (editor?.client) {
        await editMcpClient(editor.client, settings)
        toast.success('客户端已保存')
      } else {
        const result = await createMcpClient(settings)
        setIssued({ name: result.client.name, token: result.token })
        toast.success('客户端已创建')
      }
      setEditor(null)
    })
  }

  function confirm(client: McpClient, action: ClientAction) {
    void write(async () => {
      if (action === 'rotate') {
        const result = await rotateMcpClient(client)
        setIssued({ name: result.client.name, token: result.token })
        toast.success('凭据已轮换')
      } else if (action === 'enable') {
        await editMcpClient(client, { name: client.name, permissions: client.permissions, scopes: client.scopes }, true)
        toast.success('客户端已重新启用')
      } else {
        await changeMcpClientStatus(client, action)
        toast.success(action === 'disable' ? '客户端已停用' : '客户端已撤销')
      }
      setPendingAction(null)
    })
  }

  return (
    <SettingsCard id="mcp-access" title="MCP 客户端" description="签发独立的客户端凭据，配置工具权限与真实会话授权，并查看调用审计。" icon={KeyRound}>
      <div className="flex flex-wrap items-center justify-end gap-2 pb-2">
        <Button variant="outline" size="sm" disabled={busy || clients.isFetching} onClick={() => void clients.refetch()}>
          <RefreshCw aria-hidden />
          刷新列表
        </Button>
        <Button variant="outline" size="sm" disabled={busy} onClick={() => setAudit({})}>
          <ScrollText aria-hidden />
          查看调用审计
        </Button>
        <Button size="sm" disabled={busy || clients.isPending || clients.isError} onClick={() => { setError(undefined); setEditor({}) }}>
          <Plus aria-hidden />
          新建客户端
        </Button>
      </div>
      {error && !editor ? <p role="alert" className="pb-2 text-meta text-destructive">{error}</p> : null}
      {clients.isLoading ? <FeedbackState compact variant="loading" /> : null}
      {clients.error ? <ReadError error={clients.error} retry={() => void clients.refetch()} /> : null}
      {!clients.isPending && !clients.error && rows.length === 0 ? (
        <FeedbackState compact variant="empty" title={cursors.length ? '本页暂无客户端' : '暂无 MCP 客户端'} />
      ) : null}
      <ul className="divide-y divide-border">
        {rows.map((client) => {
          const [status, badge] = statuses[client.status]
          const disabled = busy || clients.isError || clients.isFetching
          return (
            <li key={client.id} className="space-y-3 py-4">
              <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2">
                <div className="min-w-0 space-y-1.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h3 className="break-all text-sm font-medium">{client.name}</h3>
                    <Badge variant={badge}>{status}</Badge>
                  </div>
                  <p className="text-meta text-muted-foreground">
                    #{client.id} · v{client.version} · 更新于 {formatDateTime(client.updated_at)}
                  </p>
                  {client.token_prefix ? <p className="text-meta text-muted-foreground">凭据前缀 <code>{client.token_prefix}</code></p> : null}
                </div>
                <div className="flex flex-wrap gap-1">
                  <Button variant="ghost" size="sm" disabled={busy} onClick={() => setAudit({ client })}>审计</Button>
                  {client.status !== 'revoked' ? (
                    <>
                      <Button variant="outline" size="sm" disabled={disabled} onClick={() => { setError(undefined); setEditor({ client }) }}>编辑</Button>
                      {([client.status === 'active' ? 'disable' : 'enable', 'rotate', 'revoke'] as const).map((action) => (
                        <Button
                          key={action}
                          variant="ghost"
                          size="sm"
                          className={action === 'revoke' ? 'text-destructive' : undefined}
                          disabled={disabled}
                          onClick={() => { setError(undefined); setPendingAction({ client, action }) }}
                        >
                          {actions[action].label}
                        </Button>
                      ))}
                    </>
                  ) : null}
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {client.permissions.length ? client.permissions.map((permission) => (
                  <Badge key={permission} variant="outline">{MCP_PERMISSIONS[permission][0]}</Badge>
                )) : <span className="text-meta text-muted-foreground">所有调用权限均关闭</span>}
              </div>
              {client.scopes.length ? (
                <details className="text-meta text-muted-foreground">
                  <summary className="cursor-pointer">真实会话授权 · {client.scopes.length} 个范围</summary>
                  <ul className="mt-1 space-y-1 pl-4">
                    {client.scopes.map((scope) => <li key={scopeLabel(scope)} className="break-words">{scopeLabel(scope)}</li>)}
                  </ul>
                </details>
              ) : <p className="text-meta text-muted-foreground">无真实会话授权</p>}
            </li>
          )
        })}
      </ul>
      <CursorButtons
        cursors={cursors}
        update={setCursors}
        next={rows.length === MCP_PAGE_LIMIT ? rows.at(-1)?.id : undefined}
        busy={clients.isFetching || busy}
      />

      {editor ? (
        <McpClientEditor
          client={editor.client}
          busy={busy}
          error={error}
          onSave={save}
          onClose={() => { setEditor(null); setError(undefined) }}
        />
      ) : null}
      {pendingAction ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => { if (!open && !busy) setPendingAction(null) }}
          title={`${actions[pendingAction.action].label}「${pendingAction.client.name}」？`}
          description={actions[pendingAction.action].detail}
          destructive={pendingAction.action !== 'enable'}
          confirmLabel={actions[pendingAction.action].label}
          pending={busy}
          onConfirm={() => confirm(pendingAction.client, pendingAction.action)}
        />
      ) : null}
      {issued ? <IssuedTokenDialog {...issued} onClose={() => setIssued(null)} /> : null}
      {audit ? <AuditDialog client={audit.client} onClose={() => setAudit(null)} /> : null}
    </SettingsCard>
  )
}
