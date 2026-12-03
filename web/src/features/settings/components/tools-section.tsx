import type { RefObject } from 'react'
import { ArrowDown, ArrowUp, Wrench } from 'lucide-react'
import { Button } from '../../../components/ui/button'
import { Input } from '../../../components/ui/input'
import { Label } from '../../../components/ui/label'
import { Switch } from '../../../components/ui/switch'
import { NumberField } from './fields'
import { SettingsCard } from './settings-card'
import type { SectionProps } from './types'

const SEARCH_PROVIDERS: Record<string, string> = {
  exa: 'Exa',
  keenable: 'Keenable',
  parallel: 'Parallel',
  searxng: 'SearXNG',
  deepseek: 'DeepSeek',
}

interface ToolsSectionProps extends SectionProps {
  credentialInput: RefObject<HTMLInputElement | null>
  clearCredential: boolean
  onCredentialOperation: (operation: 'keep' | 'replace' | 'clear') => void
  busy: boolean
}

export function ToolsSection({
  draft,
  errors,
  updateAgent,
  updateTools,
  providers,
  credentialInput,
  clearCredential,
  onCredentialOperation,
  busy,
}: ToolsSectionProps) {
  const search = draft.tools.webSearch
  const enabled = search.providers
  const deepSeekEnabled = enabled.includes('deepseek')
  const providersError = errors['Tools.WebSearch.Providers']
  const credentialError = errors.WebSearchCredential
  const searxngError = errors['Tools.WebSearch.SearXNGBaseURL']

  function setProviders(providers: string[]) {
    updateTools({ webSearch: { ...search, providers } })
  }

  function moveProvider(index: number, offset: number) {
    const next = [...enabled]
    const destination = index + offset
    next[index] = enabled[destination]
    next[destination] = enabled[index]
    setProviders(next)
  }

  return (
    <div className="space-y-4">
      <SettingsCard
        id="tools"
        title="工具与能力"
        description="会话能否使用工具由联系人页的「能力授权」决定。"
        icon={Wrench}
      >
        <div className="py-2">
          <Label className="text-sm">已注册的提供方</Label>
          <div className="mt-2 flex flex-wrap gap-2">
            {providers.length === 0 ? (
              <p className="text-meta text-muted-foreground">当前进程没有注册任何工具提供方。</p>
            ) : (
              providers.map((provider) => (
                <span
                  key={provider}
                  className="rounded-full border border-border bg-secondary px-3 py-1.5 font-mono text-meta text-muted-foreground"
                >
                  {provider}
                </span>
              ))
            )}
          </div>
        </div>
        <fieldset className="space-y-3 border-t border-border py-3" disabled={busy} data-field="Tools.WebSearch.Providers" aria-describedby="search-route-hint">
          <legend className="pr-2 text-sm font-medium">联网搜索服务</legend>
          <p id="search-route-hint" className="text-meta leading-relaxed text-muted-foreground">
            从上到下依次尝试，成功后停止。检索词会发送给实际尝试的已启用服务。
            默认顺序为 Exa、Keenable、Parallel。DeepSeek 默认关闭，启用后通过 api.deepseek.com 的搜索接口按次收费。
          </p>
          <ul className="divide-y divide-border">
            {[...enabled, ...Object.keys(SEARCH_PROVIDERS).filter((id) => !enabled.includes(id))].map((id, index) => {
              const active = index < enabled.length
              const label = SEARCH_PROVIDERS[id] ?? id
              return (
                <li key={id} className="flex items-center gap-3 py-2">
                  <Switch
                    id={`search-provider-${id}`}
                    checked={active}
                    onCheckedChange={(checked) => setProviders(checked ? [...enabled, id] : enabled.filter((entry) => entry !== id))}
                  />
                  <Label htmlFor={`search-provider-${id}`} className="flex-1">{label}</Label>
                  {active && (
                    <div className="flex gap-1">
                      <Button type="button" size="icon" variant="ghost" aria-label={`上移 ${label}`} onClick={() => moveProvider(index, -1)} disabled={index === 0}>
                        <ArrowUp className="size-4" aria-hidden />
                      </Button>
                      <Button type="button" size="icon" variant="ghost" aria-label={`下移 ${label}`} onClick={() => moveProvider(index, 1)} disabled={index === enabled.length - 1}>
                        <ArrowDown className="size-4" aria-hidden />
                      </Button>
                    </div>
                  )}
                </li>
              )
            })}
          </ul>
          {providersError && <p role="alert" className="text-meta text-destructive">{providersError}</p>}
          <div className="max-w-md space-y-2" data-field="Tools.WebSearch.SearXNGBaseURL">
            <Label htmlFor="searxng-base-url">SearXNG 站点地址</Label>
            <Input
              id="searxng-base-url"
              value={search.searxngBaseURL}
              placeholder="https://searxng.example.org"
              aria-describedby="searxng-url-hint"
              aria-invalid={Boolean(searxngError)}
              onChange={(event) => updateTools({ webSearch: { ...search, searxngBaseURL: event.currentTarget.value } })}
            />
            <p id="searxng-url-hint" className="text-meta text-muted-foreground">
              使用站点根地址。Nagi 服务端需能访问该站点，且站点需启用 JSON 搜索。
            </p>
            {searxngError && <p role="alert" className="text-meta text-destructive">{searxngError}</p>}
          </div>
          <div className="max-w-md space-y-2" data-field="WebSearchCredential">
            <Label htmlFor="web-search-credential">DeepSeek API 密钥</Label>
            <Input
              ref={credentialInput}
              id="web-search-credential"
              type="password"
              autoComplete="new-password"
              aria-describedby="search-credential-hint"
              aria-invalid={Boolean(credentialError)}
              disabled={clearCredential}
              onChange={(event) => onCredentialOperation(event.currentTarget.value.trim() ? 'replace' : 'keep')}
            />
            <p id="search-credential-hint" className="text-meta text-muted-foreground">
              {clearCredential ? '保存时将移除密钥。'
                : search.deepSeekCredentialSet ? '密钥已保存，留空会保留现有密钥。'
                : '尚未保存密钥。'}
              {clearCredential && deepSeekEnabled && ' 请先关闭 DeepSeek。'}
            </p>
            {credentialError && <p role="alert" className="text-meta text-destructive">{credentialError}</p>}
            {search.deepSeekCredentialSet && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={deepSeekEnabled && !clearCredential}
                onClick={() => {
                  if (credentialInput.current) credentialInput.current.value = ''
                  onCredentialOperation(clearCredential ? 'keep' : 'clear')
                }}
              >
                {clearCredential ? '取消移除密钥' : '移除 DeepSeek 密钥'}
              </Button>
            )}
          </div>
        </fieldset>
        <div className="grid gap-x-6 sm:grid-cols-3">
          <NumberField
            id="agent-max-steps"
            label="最大推理步数"
            value={draft.agent.maxSteps}
            onChange={(maxSteps) => updateAgent({ maxSteps })}
            unit="步"
            hint="ReAct 循环上限，防止工具调用反复自问自答。"
            error={errors['Agent.MaxSteps']}
          />
          <NumberField
            id="agent-max-tool-calls"
            label="最大工具调用"
            value={draft.agent.maxToolCalls}
            onChange={(maxToolCalls) => updateAgent({ maxToolCalls })}
            unit="次"
            hint="单次运行内所有工具共享的调用预算。"
            error={errors['Agent.MaxToolCalls']}
          />
          <NumberField
            id="agent-max-run-duration"
            label="单次运行时长"
            value={draft.agent.maxRunDurationSeconds}
            onChange={(maxRunDurationSeconds) => updateAgent({ maxRunDurationSeconds })}
            unit="秒"
            hint="包含模型与工具调用的总时长上限。"
            error={errors['Agent.MaxRunDurationSeconds']}
          />
        </div>
        <div className="mt-1 grid gap-x-6 sm:grid-cols-2">
          <NumberField
            id="tools-timeout"
            label="单次调用超时"
            value={draft.tools.timeoutSeconds}
            onChange={(timeoutSeconds) => updateTools({ timeoutSeconds })}
            unit="秒"
            hint="超时的调用按失败返回，不会阻塞整个回合。"
            error={errors['Tools.TimeoutSeconds']}
          />
          <NumberField
            id="tools-max-result"
            label="结果字节上限"
            value={draft.tools.maxResultBytes}
            onChange={(maxResultBytes) => updateTools({ maxResultBytes })}
            unit="字节"
            hint="超出即拒绝，避免超长结果挤占上下文。"
            error={errors['Tools.MaxResultBytes']}
          />
        </div>
      </SettingsCard>
    </div>
  )
}
