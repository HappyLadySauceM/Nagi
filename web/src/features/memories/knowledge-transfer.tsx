import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Download, Upload } from 'lucide-react'
import { z } from 'zod'
import { Button } from '../../components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../../components/ui/dialog'
import { Input } from '../../components/ui/input'
import { apiRequest } from '../../lib/api/client'

const archive = z.object({ Payload: z.string().min(1), SHA256: z.string().regex(/^[a-f0-9]{64}$/) }).strict()
const count = z.number().int().nonnegative()
const report = z.object({
  Facts: count, Observations: count, Relations: count, Portraits: count,
  Messages: count, Skipped: count, Unavailable: count,
})
type Report = z.infer<typeof report>
type Archive = z.infer<typeof archive>
const metrics = [
  ['Facts', '长期记忆'], ['Observations', '阶段与行为观察'], ['Portraits', '画像摘要'],
  ['Relations', '互动关系'], ['Messages', '新增证据消息'], ['Skipped', '跳过条目'],
] as const

export function KnowledgeTransfer({ bot }: { bot?: number }) {
  const client = useQueryClient()
  const [mode, setMode] = useState<'export' | 'import'>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [file, setFile] = useState<Archive>()
  const [result, setResult] = useState<Report>()
  const [done, setDone] = useState(false)

  function reset() {
    setError('')
    setFile(undefined)
    setResult(undefined)
    setDone(false)
  }

  async function run(action: 'export' | 'preview' | 'import', selected?: File) {
    setBusy(true)
    setError('')
    try {
      let body = file
      if (action === 'preview') {
        if (!selected || selected.size > 17 * 1024 * 1024) throw new Error('请选择不超过 17 MB 的迁移文件。')
        body = archive.parse(JSON.parse(await selected.text()))
      }
      const data = await apiRequest(`/api/v1/knowledge/transfer/${action}?bot_id=${bot}`, {
        method: 'POST', body: body ?? {}, timeoutMs: 30000, sensitiveResponse: true,
      })
      if (action === 'export') {
        const url = URL.createObjectURL(new Blob([JSON.stringify(archive.parse(data))], { type: 'application/json' }))
        const link = document.createElement('a')
        link.href = url
        link.download = `nagi-memory-${bot}-${Date.now()}.json`
        link.click()
        window.setTimeout(() => URL.revokeObjectURL(url), 1000)
        setMode(undefined)
      } else {
        setResult(report.parse(data))
        if (action === 'preview') setFile(body)
        else {
          setDone(true)
          setFile(undefined)
          void client.invalidateQueries()
        }
      }
    } catch (err) {
      setError(err instanceof SyntaxError || err instanceof z.ZodError ? '迁移文件格式不正确，请使用 Nagi 导出的原始文件。'
        : action === 'preview' ? '预览失败，请检查文件大小、版本、完整性和机器人 QQ 号。'
          : action === 'export' ? '导出失败，请检查账号、权限和数据量。' : '未能确认导入结果，请重新预览后再试。')
    } finally {
      setBusy(false)
    }
  }

  const exporting = mode === 'export'
  return <Dialog open={!!mode} onOpenChange={open => {
    if (!open && !busy) { reset(); setMode(undefined) }
  }}>
    <Button disabled={!bot} variant="outline" onClick={() => setMode('export')}><Download aria-hidden />导出记忆</Button>
    <Button disabled={!bot} variant="outline" onClick={() => setMode('import')}><Upload aria-hidden />导入记忆</Button>
    <DialogContent>
      <DialogHeader>
        <DialogTitle>{exporting ? '导出记忆与画像' : done ? '导入完成' : '导入记忆与画像'}</DialogTitle>
        <DialogDescription>机器人 QQ {bot} · 仅限同一机器人迁移</DialogDescription>
      </DialogHeader>
      {exporting ? <div className="space-y-3 text-sm">
        <p>包含已授权的生效记忆、阶段与行为观察、互动关系、画像摘要和关联消息。不会导出完整聊天、模型密钥或系统配置。</p>
        <p className="rounded-md bg-muted p-3">文件含私聊和群聊原文，未加密。请妥善保管，仅上传到可信的 Nagi 控制台。</p>
      </div> : <div className="space-y-4 text-sm">
        {!done && <>
          <p>只选择可信来源的文件。选择后先预览，确认后再写入。已有记录优先，不会覆盖目标端设置或恢复已关闭的权限。</p>
          <Input type="file" accept=".json" aria-label="记忆迁移文件" disabled={busy} onChange={event => {
            reset()
            const selected = event.target.files?.[0]
            if (selected) void run('preview', selected)
          }} />
        </>}
        {result && <section className="space-y-3" aria-live="polite">
          <h3 className="font-medium">{done ? '实际导入' : '导入预览 · 尚未写入'}</h3>
          <dl className="grid grid-cols-2 gap-2">
            {metrics.map(([key, label]) => <div key={key} className="rounded-md border p-3">
              <dt className="text-xs text-muted-foreground">{label}</dt><dd className="mt-1 text-lg font-semibold">{result[key]}</dd>
            </div>)}
          </dl>
          {result.Skipped > 0 && <p className="text-xs text-muted-foreground">跳过重复、冲突、失效或依据不一致的条目。其中 {result.Unavailable} 条来源不可用，请检查目标会话的聊天历史和记忆读写权限。</p>}
        </section>}
      </div>}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
      <DialogFooter>
        <Button disabled={busy} variant="outline" onClick={() => { reset(); setMode(undefined) }}>{done ? '完成' : '取消'}</Button>
        {!done && <Button disabled={busy || (!exporting && (!result || !file || !(result.Facts + result.Relations + result.Portraits + result.Observations)))}
          onClick={() => void run(exporting ? 'export' : 'import')}>
          {busy ? '处理中…' : exporting ? '下载文件' : '确认导入'}
        </Button>}
      </DialogFooter>
    </DialogContent>
  </Dialog>
}
