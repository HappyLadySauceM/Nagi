import { useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'
import { FormField } from '../../../components/form-field'
import { Button } from '../../../components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../../../components/ui/dialog'
import { Input } from '../../../components/ui/input'
import { MCP_PERMISSIONS, scopeLabel, type ClientSettings, type McpClient, type McpScope } from '../mcp-access'

const EMPTY_SCOPE: McpScope = { bot_id: '', kind: 'group', target_id: '', sender_id: '' }
const scopeKinds = [['group', '群聊'], ['private', '私聊']] as const
const permissionKeys = Object.keys(MCP_PERMISSIONS) as ClientSettings['permissions']

function validID(value: string) {
  return /^[1-9]\d{0,18}$/.test(value) && BigInt(value) <= 9223372036854775807n
}

function readScope(scope: McpScope) {
  const targetID = scope.target_id.trim()
  const next = {
    ...scope,
    bot_id: scope.bot_id.trim(),
    target_id: targetID,
    sender_id: scope.kind === 'private' ? targetID : scope.sender_id.trim(),
  }
  return [next.bot_id, next.target_id, next.sender_id].every(validID) ? next : null
}

interface Props {
  client?: McpClient
  busy: boolean
  error?: string
  onClose: () => void
  onSave: (settings: ClientSettings) => void
}

export function McpClientEditor({ client, busy, error, onClose, onSave }: Props) {
  const [name, setName] = useState(client?.name ?? '')
  const [record, setRecord] = useState(client?.record_content ?? false)
  const [permissions, setPermissions] = useState(client?.permissions ?? [])
  const [scopes, setScopes] = useState(client?.scopes ?? [])
  const [scope, setScope] = useState(EMPTY_SCOPE)
  const [scopeError, setScopeError] = useState('')
  const [nameError, setNameError] = useState('')
  const scopeDirty = Boolean(scope.bot_id || scope.target_id || scope.sender_id)
  const maxScopes = scopes.length >= 100

  function updateScope(patch: Partial<McpScope>) {
    setScope((before) => ({ ...before, ...patch }))
    setScopeError('')
  }

  function validateScope() {
    const next = readScope(scope)
    if (!next) {
      setScopeError('请为每个 ID 输入有效的正整数。')
      return null
    }
    if (scopes.some((item) => scopeLabel(item) === scopeLabel(next))) {
      setScopeError('这个授权范围已添加。')
      return null
    }
    if (maxScopes) {
      setScopeError('每个客户端最多授权 100 个范围。')
      return null
    }
    return next
  }

  function addScope() {
    const next = validateScope()
    if (next) {
      setScopes((before) => [...before, next])
      setScope(EMPTY_SCOPE)
      setScopeError('')
    }
  }

  function save() {
    const trimmed = name.trim()
    if (!trimmed || Array.from(trimmed).length > 80 || /\p{Cc}/u.test(trimmed)) {
      setNameError('请输入 1–80 个字符的名称，名称中不能包含控制字符。')
      return
    }
    const next = scopeDirty ? validateScope() : null
    if (scopeDirty && !next) return
    if (permissions.includes('message_search') && !scopes.length && !next) {
      setScopeError('请为聊天消息检索添加至少一个真实会话范围。')
      return
    }
    onSave({ name: trimmed, record_content: record, permissions, scopes: next ? [...scopes, next] : scopes })
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
      <DialogContent className="max-w-2xl" onInteractOutside={(event) => event.preventDefault()}>
        <DialogHeader>
          <DialogTitle>{client ? '编辑 MCP 客户端' : '创建 MCP 客户端'}</DialogTitle>
          <DialogDescription>
            {client ? '保存后立即应用权限与授权范围。' : '新增客户端默认关闭所有权限，只开启该客户端需要的权限。'}
          </DialogDescription>
        </DialogHeader>
        <form className="mt-4 space-y-5" onSubmit={(event) => { event.preventDefault(); save() }}>
          <fieldset className="min-w-0 space-y-5" disabled={busy}>
            <FormField id="mcp-client-name" label="客户端名称" required error={nameError}>
              <Input
                id="mcp-client-name"
                value={name}
                placeholder="例如：群聊小助手"
                autoComplete="off"
                aria-invalid={Boolean(nameError)}
                aria-describedby={nameError ? 'mcp-client-name-error' : undefined}
                onChange={(event) => { setName(event.target.value); setNameError('') }}
              />
            </FormField>
            <label className="flex items-start gap-3 rounded-lg border p-3 text-sm">
              <input className="mt-1 size-4 accent-primary" type="checkbox" checked={record} onChange={(event) => setRecord(event.target.checked)} />
              <span>记录问答正文
                <span className="mt-1 block text-meta text-muted-foreground">默认仅保留摘要。检索只额外记录关键词，不另存命中正文。开启后会另存后续成功调用的触发消息和回复草稿，每段最多 4096 字，管理员可查看。关闭不会删除已保存的内容。</span>
              </span>
            </label>
            <div role="group" aria-labelledby="mcp-permission-title" className="space-y-2">
              <h3 id="mcp-permission-title" className="text-sm font-medium">调用权限</h3>
              <div className="grid gap-2 sm:grid-cols-2">
                {permissionKeys.map((permission) => {
                  const [label, hint] = MCP_PERMISSIONS[permission]
                  return (
                    <label key={permission} className="flex cursor-pointer items-start gap-2.5 rounded-md border border-border p-2.5 hover:bg-secondary/40">
                      <input
                        type="checkbox"
                        aria-describedby={`mcp-permission-${permission}`}
                        className="mt-0.5 size-4 shrink-0 accent-primary"
                        checked={permissions.includes(permission)}
                        onChange={(event) => setPermissions(event.target.checked
                          ? [...permissions, permission]
                          : permissions.filter((item) => item !== permission))}
                      />
                      <span className="space-y-0.5">
                        <span className="block text-sm leading-snug">{label}</span>
                        <span id={`mcp-permission-${permission}`} className="block text-caption text-muted-foreground">{hint}</span>
                      </span>
                    </label>
                  )
                })}
              </div>
            </div>
            <div role="group" aria-labelledby="mcp-scope-title" className="space-y-2">
              <h3 id="mcp-scope-title" className="text-sm font-medium">真实会话授权</h3>
              <p className="text-meta text-muted-foreground">
                每个范围精确匹配机器人账号、会话和发言人。私聊仅匹配该私聊对端本人。
              </p>
              {scopes.length > 0 ? (
                <ul className="divide-y divide-border rounded-md border border-border">
                  {scopes.map((item) => (
                    <li key={scopeLabel(item)} className="flex items-center justify-between gap-2 px-3 py-1.5">
                      <span className="min-w-0 break-words text-meta">{scopeLabel(item)}</span>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        aria-label={`移除授权 ${scopeLabel(item)}`}
                        onClick={() => setScopes((before) => before.filter((entry) => entry !== item))}
                      >
                        <Trash2 aria-hidden />
                      </Button>
                    </li>
                  ))}
                </ul>
              ) : <p className="text-meta text-muted-foreground">暂无已授权的真实会话。</p>}
              {!maxScopes ? (
                <div className="space-y-2 rounded-md border border-border bg-surface/40 p-3">
                  <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                    <FormField id="mcp-bot-id" label="机器人账号 ID">
                      <Input id="mcp-bot-id" inputMode="numeric" autoComplete="off" value={scope.bot_id} onChange={(event) => updateScope({ bot_id: event.target.value })} />
                    </FormField>
                    <FormField id="mcp-scope-kind" label="会话类型">
                      <select
                        id="mcp-scope-kind"
                        value={scope.kind}
                        className="h-9 w-full rounded-md border border-input bg-background px-2 text-sm"
                        onChange={(event) => updateScope({ kind: event.target.value === 'private' ? 'private' : 'group', target_id: '', sender_id: '' })}
                      >
                        {scopeKinds.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
                      </select>
                    </FormField>
                    <FormField id="mcp-target-id" label={scope.kind === 'group' ? '群号' : '私聊对端 ID'}>
                      <Input id="mcp-target-id" inputMode="numeric" autoComplete="off" value={scope.target_id} onChange={(event) => updateScope({ target_id: event.target.value })} />
                    </FormField>
                    {scope.kind === 'group' ? (
                      <FormField id="mcp-sender-id" label="发言人 ID">
                        <Input id="mcp-sender-id" inputMode="numeric" autoComplete="off" value={scope.sender_id} onChange={(event) => updateScope({ sender_id: event.target.value })} />
                      </FormField>
                    ) : null}
                  </div>
                  <Button type="button" size="sm" variant="outline" onClick={addScope} disabled={!scopeDirty || busy}>
                    <Plus aria-hidden />
                    添加授权范围
                  </Button>
                </div>
              ) : <p className="text-meta text-muted-foreground">已达到 100 个授权范围的上限。</p>}
              {scopeError ? <p role="alert" className="text-meta text-destructive">{scopeError}</p> : null}
            </div>
          </fieldset>
          {error ? <p role="alert" className="text-meta text-destructive">{error}</p> : null}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>取消</Button>
            <Button type="submit" disabled={busy}>{busy ? '保存中…' : client ? '保存客户端' : '创建客户端'}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
