import type { RefObject } from 'react'
import { Activity } from 'lucide-react'
import { Input } from '../../../components/ui/input'
import { Label } from '../../../components/ui/label'
import type { SettingsLangfuse } from '../../../lib/api/contracts'
import type { SettingsErrors } from '../schema'
import { SwitchField } from './fields'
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
    <SettingsCard id="langfuse" title="站点与凭据" icon={Activity}
      description="启用后，Nagi 会将追踪数据发送到配置的 Langfuse 站点。保存后对后续运行生效。">
      <fieldset aria-label="Langfuse 配置" disabled={busy} className="space-y-4 py-3">
        {saved ? (
          <p className="text-meta text-muted-foreground">
            {`${saved.enabled ? '已启用' : '已停用'} · ${saved.secretKeyConfigured ? '已配置密钥' : '未配置密钥'}`}
          </p>
        ) : null}
        <div>
          <SwitchField
            id="langfuse-enabled"
            label="启用 Langfuse 追踪"
            description="保存后对后续运行生效。"
            checked={draft?.enabled ?? false}
            onChange={(enabled) => update({ enabled })}
          />
          <SwitchField
            id="langfuse-export-raw-content"
            label="上传消息和工具调用正文"
            description="开启后原样上传消息、模型输入输出、记忆上下文、工具参数和结果，以及真实 QQ 号。正文中的敏感信息不会脱敏。登录凭证工具结果不上传。关闭后仅上传运行指标等元数据。"
            checked={draft?.exportRawContent ?? false}
            onChange={(exportRawContent) => update({ exportRawContent })}
          />
        </div>
        <div className="space-y-2" data-field="Langfuse.Environment">
          <Label htmlFor="langfuse-environment">追踪环境</Label>
          <Input id="langfuse-environment" placeholder="留空使用 default" value={draft?.environment ?? ''}
            aria-invalid={Boolean(errors['Langfuse.Environment'])}
            onChange={(event) => update({ environment: event.currentTarget.value })} />
          {errors['Langfuse.Environment'] && <p role="alert" className="text-meta text-destructive">{errors['Langfuse.Environment']}</p>}
        </div>
        <div className="space-y-2" data-field="Langfuse.BaseURL">
          <Label htmlFor="langfuse-base-url">Langfuse 站点地址</Label>
          <Input id="langfuse-base-url" type="url" value={draft?.baseURL ?? ''} placeholder="https://langfuse.example.org"
            aria-invalid={Boolean(baseURLError)} aria-describedby={baseURLError ? 'langfuse-base-url-error' : undefined}
            onChange={(event) => update({ baseURL: event.currentTarget.value })} />
          {baseURLError && <p id="langfuse-base-url-error" role="alert" className="text-meta text-destructive">{baseURLError}</p>}
        </div>
        <div className="grid gap-x-6 gap-y-4 sm:grid-cols-2">
          <div className="space-y-2" data-field="Langfuse.PublicKey">
            <Label htmlFor="langfuse-public-key">Langfuse 公钥</Label>
            <Input id="langfuse-public-key" value={draft?.publicKey ?? ''}
              aria-invalid={Boolean(publicKeyError)} aria-describedby={publicKeyError ? 'langfuse-public-key-error' : undefined}
              onChange={(event) => update({ publicKey: event.currentTarget.value })} />
            {publicKeyError && <p id="langfuse-public-key-error" role="alert" className="text-meta text-destructive">{publicKeyError}</p>}
          </div>
          <div className="space-y-2" data-field="LangfuseSecretKey">
            <Label htmlFor="langfuse-secret-key">Langfuse 密钥</Label>
            <Input ref={secretInput} id="langfuse-secret-key" type="password" autoComplete="new-password"
              disabled={!draft || clearSecret} aria-invalid={Boolean(secretError)}
              placeholder={saved?.secretKeyConfigured ? '留空可保留已配置的密钥' : undefined}
              aria-describedby={secretError ? 'langfuse-secret-error' : saved?.secretKeyConfigured ? undefined : 'langfuse-secret-hint'}
              onChange={(event) => onSecretOperation(event.currentTarget.value.trim() ? 'replace' : 'keep')} />
            {!saved?.secretKeyConfigured && (
              <p id="langfuse-secret-hint" className="text-meta text-muted-foreground">密钥仅在保存时提交。</p>
            )}
            {secretError && <p id="langfuse-secret-error" role="alert" className="text-meta text-destructive">{secretError}</p>}
          </div>
        </div>
      </fieldset>
    </SettingsCard>
  )
}
