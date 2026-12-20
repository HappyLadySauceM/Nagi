import { useState, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Clipboard, KeyRound, Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FeedbackState } from '../../../components/feedback-state'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '../../../components/ui/dialog'
import { Input } from '../../../components/ui/input'
import { MessageExamples } from './message-examples'
import { McpConversations } from './mcp-conversations'
import { CursorButtons, ReadError } from './mcp-list-controls'
import { formatDateTime } from '../../../lib/format'
import {
  MCP_PAGE_LIMIT, MCP_PERMISSIONS, changeMcpClientStatus, createMcpClient, editMcpClient,
  deleteMcpClient, listMcpClients, mcpWriteError, rotateMcpClient, scopeLabel,
  type ClientSettings, type McpClient,
} from '../mcp-access'
import { McpClientEditor } from './mcp-client-editor'
import { SettingsCard } from './settings-card'

const clientsKey = ['mcp-access', 'clients'] as const
const statuses = {
  active: ['启用', 'success'],
  disabled: ['已停用', 'warning'],
  revoked: ['已撤销', 'destructive'],
} as const
const actions = {
  delete: { label: '删除客户端', detail: '将永久删除此客户端和全部关联对话、调用记录，凭据立即失效。此操作无法撤销，不影响 QQ 原始消息。' },
  enable: { label: '重新启用', detail: '客户端将恢复现有授权，原有凭据重新生效。' },
  disable: { label: '停用', detail: '当前凭据将失效。重新启用后，现有权限与凭据会恢复。' },
  revoke: { label: '撤销', detail: '当前凭据将永久失效，此客户端无法重新启用。' },
  rotate: { label: '轮换凭据', detail: '当前凭据将立即失效。新凭据只显示一次，请及时复制并更新客户端配置。' },
} as const
type ClientAction = keyof typeof actions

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
  const [selectedID, select] = useState<string>()
  const [pendingAction, setPendingAction] = useState<{ client: McpClient; action: ClientAction } | null>(null)
  const [issued, setIssued] = useState<{ name: string; token: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const writeInFlight = useRef(false)
  const [error, setError] = useState<string>()
  const clients = useQuery({
    queryKey: [...clientsKey, cursors.at(-1)],
    queryFn: ({ signal }) => listMcpClients(cursors.at(-1), signal),
    retry: false, refetchInterval: 15000,
  })
  const rows = clients.data ?? []

  const selected = rows.find((item) => item.id === selectedID) ?? rows[0]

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
      if (action === 'delete') {
        await deleteMcpClient(client)
        queryClient.removeQueries({ queryKey: ['mcp-access', 'turns'] })
        queryClient.removeQueries({ queryKey: ['mcp-access', 'conversations', client.id] })
        if (rows.length === 1 && cursors.length) setCursors(cursors.slice(0, -1))
        select(undefined)
        toast.success('客户端及其对话已删除')
      } else if (action === 'rotate') {
        const result = await rotateMcpClient(client)
        setIssued({ name: result.client.name, token: result.token })
        toast.success('凭据已轮换')
      } else if (action === 'enable') {
        await editMcpClient(client, { name: client.name, permissions: client.permissions, scopes: client.scopes, record_content: client.record_content }, true)
        toast.success('客户端已重新启用')
      } else {
        await changeMcpClientStatus(client, action)
        toast.success(action === 'disable' ? '客户端已停用' : '客户端已撤销')
      }
      setPendingAction(null)
    })
  }

  return (
    <SettingsCard id="mcp-access" title="MCP 客户端" description="签发独立的客户端凭据，配置工具权限与真实会话授权，并查看对话记录。" icon={KeyRound}>
      <div className="flex flex-wrap items-center justify-between gap-3 pb-4">
        <Dialog>
          <DialogTrigger asChild>
            <Button variant="outline" size="sm">查看接入示例</Button>
          </DialogTrigger>
          <DialogContent className="max-w-4xl">
            <DialogHeader>
              <DialogTitle>接入示例</DialogTitle>
              <DialogDescription>复制示例，在已接入 Nagi 的助手中使用。</DialogDescription>
            </DialogHeader>
            <div className="mt-4"><MessageExamples /></div>
          </DialogContent>
        </Dialog>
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
      {rows.length === 0 ? (
        <CursorButtons cursors={cursors} update={setCursors} busy={clients.isFetching || busy} />
      ) : (
        <div className="grid min-w-0 gap-4 lg:h-[max(24rem,calc(100dvh-18rem))] lg:grid-rows-[minmax(0,1fr)] lg:grid-cols-[minmax(17rem,32%)_minmax(0,1fr)]">
          <aside className="flex min-h-0 min-w-0 flex-col gap-2">
            <ul className="max-h-72 divide-y overflow-auto rounded-lg border lg:max-h-none lg:flex-1">
              {rows.map((client) => {
                const [status, badge] = statuses[client.status]
                return <li key={client.id}>
                  <button type="button" aria-pressed={client.id === selected?.id} onClick={() => select(client.id)}
                    className="block w-full border-l-2 border-transparent p-3 text-left hover:bg-muted aria-pressed:border-primary aria-pressed:bg-primary/10">
                    <span className="flex items-center justify-between gap-2">
                      <span className="truncate text-sm font-medium" title={client.name}>{client.name}</span>
                      <Badge variant={badge}>{status}</Badge>
                    </span>
                    <span className="mt-2 block text-meta text-muted-foreground">#{client.id} · {client.scopes.length} 个授权范围 · {client.record_content ? '记录正文' : '仅摘要'}</span>
                  </button>
                </li>
              })}
            </ul>
            <CursorButtons cursors={cursors} update={setCursors} next={rows.length === MCP_PAGE_LIMIT ? rows.at(-1)?.id : undefined} busy={clients.isFetching || busy} />
          </aside>
          {selected && <section key={selected.id} className="flex min-h-0 min-w-0 flex-col gap-3 overflow-y-auto rounded-lg border p-4">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <h3 className="break-all text-base font-semibold">{selected.name}</h3>
              <div className="flex flex-wrap gap-1">
                {selected.status !== 'revoked' && <>
                  <Button variant="outline" size="sm" disabled={busy} onClick={() => { setError(undefined); setEditor({ client: selected }) }}>编辑</Button>
                  {([selected.status === 'active' ? 'disable' : 'enable', 'rotate', 'revoke'] as const).map((action) =>
                    <Button key={action} variant="ghost" size="sm" disabled={busy} onClick={() => setPendingAction({ client: selected, action })}>{actions[action].label}</Button>)}
                </>}
                <Button variant="ghost" size="sm" className="text-destructive" disabled={busy} onClick={() => setPendingAction({ client: selected, action: 'delete' })}><Trash2 />删除</Button>
              </div>
            </div>
            <details className="text-meta text-muted-foreground">
              <summary className="cursor-pointer">授权详情 · v{selected.version} · 更新于 {formatDateTime(selected.updated_at)}</summary>
              <p className="mt-2 break-all">凭据前缀 {selected.token_prefix || '—'}</p>
              <div className="my-2 flex flex-wrap gap-2">{selected.permissions.map((key) => <Badge key={key} variant="outline">{MCP_PERMISSIONS[key][0]}</Badge>)}</div>
              {selected.scopes.map((scope) => <p key={scopeLabel(scope)}>{scopeLabel(scope)}</p>)}
            </details>
            <McpConversations client={selected} />
          </section>}
        </div>
      )}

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
    </SettingsCard>
  )
}
