import type { RefObject } from 'react'
import { Activity } from 'lucide-react'
import { Button } from '../../../components/ui/button'
import { Input } from '../../../components/ui/input'
import { Label } from '../../../components/ui/label'
import { Switch } from '../../../components/ui/switch'
import type { SettingsLangfuse } from '../../../lib/api/contracts'
import type { SettingsErrors } from '../schema'
import { SettingsCard } from './settings-card'

interface LangfuseSectionProps {
  draft?: SettingsLangfuse
  saved?: SettingsLangfuse
  errors: SettingsErrors
  secretInput: RefObject<HTMLInputElement | null>
  clearSecret: boolean
  busy: boolean
  update: (patch: Partial<Omit<SettingsLangfuse, 'secretKeyConfigured'>>) => void
  onSecretOperation: (operation: 'keep' | 'replace' | 'clear') => void
}

export function LangfuseSection({ draft, saved, errors, secretInput, clearSecret, busy, update, onSecretOperation }: LangfuseSectionProps) {
  const baseURLError = errors['Langfuse.BaseURL']
  const publicKeyError = errors['Langfuse.PublicKey']
  const secretError = errors.LangfuseSecretKey
  return (
    <SettingsCard id="langfuse" title="Langfuse 追踪" icon={Activity}
      description="启用后，Nagi 会将追踪数据发送到配置的 Langfuse 站点。保存后需重启 Nagi 才会应用。">
      <fieldset aria-label="Langfuse 配置" disabled={busy} className="space-y-4 py-3">
        <p className="text-meta text-muted-foreground">
          {saved ? `已保存配置 · ${saved.enabled ? '启用' : '停用'} · ${saved.secretKeyConfigured ? '已配置密钥' : '未配置密钥'}`
            : '未在此页配置，继承服务端配置。'}
        </p>
        <div className="flex items-center gap-3">
          <Switch id="langfuse-enabled" checked={draft?.enabled ?? false} onCheckedChange={(enabled) => update({ enabled })} />
          <Label htmlFor="langfuse-enabled">启用 Langfuse 追踪</Label>
          {!draft && (
            <Button type="button" variant="outline" size="sm" onClick={() => update({ enabled: false })}>
              停用继承的追踪
            </Button>
          )}
        </div>
        <div className="space-y-1">
          <div className="flex items-center gap-3">
            <Switch id="langfuse-export-raw-content" checked={draft?.exportRawContent ?? false}
              aria-describedby="langfuse-export-raw-content-hint"
              onCheckedChange={(exportRawContent) => update({ exportRawContent })} />
            <Label htmlFor="langfuse-export-raw-content">上传消息和工具调用正文</Label>
          </div>
          <p id="langfuse-export-raw-content-hint" className="text-meta text-muted-foreground">
            默认关闭。启用追踪并打开此开关后，正文可能包含敏感信息，会发送到此处配置的追踪站点。
          </p>
        </div>
        <div className="max-w-md space-y-2" data-field="Langfuse.BaseURL">
          <Label htmlFor="langfuse-base-url">Langfuse 站点地址</Label>
          <Input id="langfuse-base-url" type="url" value={draft?.baseURL ?? ''} placeholder="https://langfuse.example.org"
            aria-invalid={Boolean(baseURLError)} aria-describedby={baseURLError ? 'langfuse-base-url-error' : undefined}
            onChange={(event) => update({ baseURL: event.currentTarget.value })} />
          {baseURLError && <p id="langfuse-base-url-error" role="alert" className="text-meta text-destructive">{baseURLError}</p>}
        </div>
        <div className="max-w-md space-y-2" data-field="Langfuse.PublicKey">
          <Label htmlFor="langfuse-public-key">Langfuse 公钥</Label>
          <Input id="langfuse-public-key" value={draft?.publicKey ?? ''}
            aria-invalid={Boolean(publicKeyError)} aria-describedby={publicKeyError ? 'langfuse-public-key-error' : undefined}
            onChange={(event) => update({ publicKey: event.currentTarget.value })} />
          {publicKeyError && <p id="langfuse-public-key-error" role="alert" className="text-meta text-destructive">{publicKeyError}</p>}
        </div>
        <div className="max-w-md space-y-2" data-field="LangfuseSecretKey">
          <Label htmlFor="langfuse-secret-key">Langfuse 密钥</Label>
          <Input ref={secretInput} id="langfuse-secret-key" type="password" autoComplete="new-password"
            disabled={!draft || clearSecret} aria-invalid={Boolean(secretError)}
            aria-describedby={secretError ? 'langfuse-secret-hint langfuse-secret-error' : 'langfuse-secret-hint'}
            onChange={(event) => onSecretOperation(event.currentTarget.value.trim() ? 'replace' : 'keep')} />
          <p id="langfuse-secret-hint" className="text-meta text-muted-foreground">
            {clearSecret ? '保存时将移除密钥。'
              : saved?.secretKeyConfigured ? '留空可保留已配置的密钥。' : '密钥仅在保存时提交。'}
          </p>
          {secretError && <p id="langfuse-secret-error" role="alert" className="text-meta text-destructive">{secretError}</p>}
          {saved?.secretKeyConfigured && (
            <Button type="button" variant="outline" size="sm" disabled={draft?.enabled && !clearSecret}
              onClick={() => {
                if (secretInput.current) secretInput.current.value = ''
                onSecretOperation(clearSecret ? 'keep' : 'clear')
              }}>
              {clearSecret ? '取消移除 Langfuse 密钥' : '移除 Langfuse 密钥'}
            </Button>
          )}
        </div>
      </fieldset>
    </SettingsCard>
  )
}
