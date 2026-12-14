import { useEffect, useRef, type MutableRefObject } from 'react'
import { Input } from '../../components/ui/input'
import { Textarea } from '../../components/ui/textarea'
import type {
  ManagedPromptContent,
  ManagedPromptKind,
  ManagedPromptProvider,
  ManagedPromptScope,
} from '../../lib/api/contracts'

/** Fixed classification contract of the scene engine; question sets are server-owned now.
 * 场景引擎的分类契约固定；问题集已由服务端固定，不再展示或编辑。 */
export const CLASSIFICATION_CONTRACT_NOTE =
  '参与决策已切换为场景分类引擎，分类契约固定为 6 个服务端问题：primary_scene、target、message_state、control、already_resolved、confidence。历史版本中的问题集不再展示或编辑。'

/** Read-only render of one Prompt content. The intent classification contract is
 * fixed server-side, so its stored question set is not rendered.
 * 只读展示一份 Prompt 内容。意图分类契约固定在服务端，不渲染已存储的问题集。
 */
export function PromptContentView({
  kind,
  provider,
  content,
}: {
  kind: ManagedPromptKind
  provider: ManagedPromptProvider
  content: ManagedPromptContent
  scope?: ManagedPromptScope
}) {
  if (kind === 'intent_participation' && provider === 'systemone') {
    return (
      <p className="rounded-md border border-border bg-muted/30 p-3 text-sm leading-relaxed text-muted-foreground">
        {CLASSIFICATION_CONTRACT_NOTE}
      </p>
    )
  }
  const openai = content.openai
  return (
    <div className="space-y-3 text-sm">
      <div>
        <div className="text-xs text-muted-foreground">System Prompt</div>
        <pre className="mt-1 whitespace-pre-wrap break-words rounded-md bg-muted/40 p-3 text-xs leading-relaxed">
          {openai?.systemPrompt || '未记录'}
        </pre>
      </div>
      {kind === 'chat_reply' && content.intentContext ? (
        <section className="space-y-1 rounded-md border border-border p-3 text-xs">
          <p className="font-medium">意图判断背景</p>
          {content.intentContext.identity ? <p>{content.intentContext.identity}</p> : null}
          {content.intentContext.responsibilities?.map((item, index) => <p key={`responsibility-${index}`}>{item}</p>)}
          {content.intentContext.groupConventions?.length ? (
            <div>
              <p>群聊参与约定适用于此账号所有群。</p>
              <ul className="list-disc pl-4">
                {content.intentContext.groupConventions.map((item, index) => <li key={`convention-${index}`}>{item}</li>)}
              </ul>
            </div>
          ) : null}
        </section>
      ) : null}
      {openai?.replyStyle ? (
        <div>
          <div className="text-xs text-muted-foreground">回复风格</div>
          <p className="mt-1 whitespace-pre-wrap break-words text-xs">{openai.replyStyle}</p>
        </div>
      ) : null}
      {openai?.userTemplate !== undefined ? (
        <div>
          <div className="text-xs text-muted-foreground">UserTemplate</div>
          <pre className="mt-1 whitespace-pre-wrap break-words rounded-md bg-muted/40 p-3 text-xs leading-relaxed">
            {openai.userTemplate || '未记录'}
          </pre>
        </div>
      ) : null}
      {openai?.responseShape !== undefined ? (
        <div className="text-xs text-muted-foreground">
          ResponseShape：<span className="font-mono text-foreground">{openai.responseShape}</span>
        </div>
      ) : null}
    </div>
  )
}

/** Callback that inserts a token into whichever Prompt textarea last held focus.
 * 把 token 插入到最后聚焦的 Prompt 文本域的回调。
 */
export type InsertToken = (token: string) => boolean

interface PromptEditorProps {
  kind: ManagedPromptKind
  provider: ManagedPromptProvider
  scope: ManagedPromptScope
  content: ManagedPromptContent
  onChange: (content: ManagedPromptContent) => void
  /** Optional: receives an insert callback so a variables panel can inject {{name}}.
   * 可选：接收插入回调，供变量面板注入 {{name}}。
   */
  insertRef?: MutableRefObject<InsertToken | null>
}

function updateOpenAI(
  content: ManagedPromptContent,
  patch: Partial<NonNullable<ManagedPromptContent['openai']>>,
): ManagedPromptContent {
  return { ...content, openai: { ...(content.openai ?? {}), ...patch } }
}

/** Editable Prompt content. Supplement layers only expose append-only fields.
 * The intent participation contract is fixed server-side; its stored questions
 * are neither shown nor edited.
 * 可编辑的 Prompt 内容；补充层只暴露追加字段。意图参与契约固定在服务端，
 * 已存储的问题集既不展示也不编辑。
 */
export function PromptEditor({ kind, provider, scope, content, onChange, insertRef }: PromptEditorProps) {
  const account = scope === 'account'
  const isSystemOne = kind === 'intent_participation' && provider === 'systemone'
  // Keep the latest props reachable from the stable insert callback.
  // 让稳定的插入回调始终能读到最新的 props。
  const latest = useRef({ content, onChange, defaultField: 'systemPrompt' })
  latest.current = { content, onChange, defaultField: 'systemPrompt' }
  const focusedField = useRef<string | null>(null)
  const elements = useRef(new Map<string, HTMLInputElement | HTMLTextAreaElement>())

  useEffect(() => {
    if (!insertRef) {
      return
    }
    const insert: InsertToken = (token) => {
      // Template-only variables belong to UserTemplate even when System Prompt held focus.
      // 模板专用变量必须写入 UserTemplate，即使当前聚焦的是 System Prompt。
      const templateOnly = ['{{messages_json}}', '{{state}}', '{{question}}']
      let field = focusedField.current ?? latest.current.defaultField
      if (templateOnly.includes(token) && elements.current.has('userTemplate')) {
        field = 'userTemplate'
      }
      const element = elements.current.get(field)
      const current = latest.current.content
      const value = element?.value ?? ''
      const start = element?.selectionStart ?? value.length
      const end = element?.selectionEnd ?? start
      const nextValue = value.slice(0, start) + token + value.slice(end)
      latest.current.onChange(updateOpenAI(current, { [field]: nextValue }))
      if (element) {
        element.focus()
        const caret = start + token.length
        window.setTimeout(() => {
          element.selectionStart = caret
          element.selectionEnd = caret
        }, 0)
      }
      return true
    }
    insertRef.current = insert
    return () => {
      insertRef.current = null
    }
  }, [insertRef])

  const fieldProps = (field: string) => ({
    ref: (element: HTMLInputElement | HTMLTextAreaElement | null) => {
      if (element) {
        elements.current.set(field, element)
      } else {
        elements.current.delete(field)
      }
    },
    onFocus: () => {
      focusedField.current = field
    },
  })

  if (isSystemOne) {
    return (
      <p className="rounded-md border border-border bg-muted/30 p-3 text-sm leading-relaxed text-muted-foreground">
        {CLASSIFICATION_CONTRACT_NOTE}
      </p>
    )
  }

  const openai = content.openai ?? {}
  return (
    <div className="space-y-4">
      <label className="block space-y-1">
        <span className="text-sm font-medium">{account ? 'System Prompt' : 'System Prompt 补充文本'}</span>
        <Textarea
          aria-label="System Prompt"
          value={openai.systemPrompt ?? ''}
          {...fieldProps('systemPrompt')}
          onChange={(event) => onChange(updateOpenAI(content, { systemPrompt: event.target.value }))}
          rows={8}
        />
        {!account ? (
          <span className="block text-xs text-muted-foreground">补充层只追加文本，不覆盖账号默认内容。</span>
        ) : null}
      </label>
      {kind === 'chat_reply' && (account || scope === 'group') ? (
        <fieldset className="space-y-3 rounded-md border border-border p-3">
          <legend className="px-1 text-sm font-medium">意图判断背景</legend>
          <p className="text-xs text-muted-foreground">
            {account ? '发布后供此账号的群聊意图判断参考。' : '适用于此账号所有群。单个群的约定可在本群记忆中审批。'}
          </p>
          {account ? (
            <label className="block space-y-1 text-sm">
              <span>角色身份</span>
              <Input
                value={content.intentContext?.identity ?? ''}
                onChange={(event) => onChange({ ...content, intentContext: { ...content.intentContext, identity: event.target.value } })}
              />
            </label>
          ) : null}
          <label className="block space-y-1 text-sm">
            <span>{account ? '角色职责' : '群聊参与约定'}</span>
            <Textarea
              rows={3}
              placeholder="每行一项，最多六项"
              value={(account ? content.intentContext?.responsibilities : content.intentContext?.groupConventions)?.join('\n') ?? ''}
              onChange={(event) => onChange({
                ...content,
                intentContext: {
                  ...content.intentContext,
                  [account ? 'responsibilities' : 'groupConventions']: event.target.value.split('\n'),
                },
              })}
            />
          </label>
        </fieldset>
      ) : null}
      {kind === 'chat_reply' && account ? (
        <label className="block space-y-1">
          <span className="text-sm font-medium">回复风格</span>
          <Textarea
            aria-label="回复风格"
            rows={2}
            placeholder="用简体中文、自然口语、简洁回复"
            value={openai.replyStyle ?? ''}
            {...fieldProps('replyStyle')}
            onChange={(event) => onChange(updateOpenAI(content, { replyStyle: event.target.value }))}
          />
        </label>
      ) : null}
      {kind === 'intent_participation' && provider === 'openai' && account ? (
        <label className="block space-y-1">
          <span className="text-sm font-medium">UserTemplate</span>
          <Input
            aria-label="UserTemplate"
            value={openai.userTemplate ?? ''}
            {...fieldProps('userTemplate')}
            onChange={(event) => onChange(updateOpenAI(content, { userTemplate: event.target.value }))}
          />
          <span className="block text-xs text-muted-foreground">
            必须且只能包含一次 {'{{state}}'} 与一次 {'{{question}}'}。
          </span>
        </label>
      ) : null}
      {kind === 'intent_participation' && provider === 'openai' ? (
        <p className="text-xs text-muted-foreground">
          ResponseShape 固定为 <code className="font-mono">single-letter</code>，不可修改。
        </p>
      ) : null}
      {kind === 'memory_extraction' && account ? (
        <label className="block space-y-1">
          <span className="text-sm font-medium">UserTemplate</span>
          <Input
            aria-label="UserTemplate"
            value={openai.userTemplate ?? ''}
            {...fieldProps('userTemplate')}
            onChange={(event) => onChange(updateOpenAI(content, { userTemplate: event.target.value }))}
          />
          <span className="block text-xs text-muted-foreground">
            必须且只能包含一次 {'{{messages_json}}'}。
          </span>
        </label>
      ) : null}
    </div>
  )
}
