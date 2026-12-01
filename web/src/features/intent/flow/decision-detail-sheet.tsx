import { useState } from 'react'
import { recordedFlow, type RunRow } from '../live-decision-data'
import { Badge } from '../../../components/ui/badge'
import { FeedbackState } from '../../../components/feedback-state'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '../../../components/ui/sheet'
import { Skeleton } from '../../../components/ui/skeleton'
import { cn } from '../../../lib/utils'
import { OutboundTimeline } from '../outbound-timeline'
import { useDecision, useInboundMessage } from '../queries'
import { DecisionConclusion } from './decision-conclusion'
import { formatDateTime } from '../../../lib/format'
import { Select } from '../../../components/ui/select'
import { Card } from '../../../components/ui/card'
import type { toInboundMessage } from '../../../lib/api/adapters/intent'
import type { DecisionDetailEntry } from '../../../lib/api/contracts'
import { DeliveryPanel } from './delivery-panel'
import { ReplayControls } from './replay-controls'
import { FlowRunView } from './flow-run-view'
import { jobStatus, segmentLabels } from './inbound-labels'
import { isSceneEngineRun } from './flow-versions'
import { LegacyStepTimeline } from './legacy-step-timeline'
import { CONTROL_TASK_TEXT, SCENE_CLASS_TEXT, SCENE_TARGET_TEXT, SCORE_V2_TEXT } from './reason-text'

const SCORE_DIMENSIONS = ['addressing', 'intent', 'context', 'value', 'penalty'] as const

/** One-screen scene-engine answer: scene tag, matched hard rule, wait state and the five-dimension score. */
function SceneSummary({ detail }: { detail: DecisionDetailEntry }) {
  const scene = detail.sceneId
  const scores = detail.scores
  const hasScores = SCORE_DIMENSIONS.some(key => typeof scores[key] === 'number')
  if (!scene && !detail.hardRule && !hasScores) return null
  return (
    <Card className="space-y-3 p-5 text-sm" aria-label="场景判定摘要">
      <h3 className="font-semibold">场景判定</h3>
      <div className="flex flex-wrap items-center gap-2">
        {scene ? <>
          <Badge variant="secondary" className="font-mono">{scene}</Badge>
          <span className="text-muted-foreground">{SCENE_CLASS_TEXT[detail.sceneClass ?? scene.charAt(0)] ?? detail.sceneClass} 类</span>
        </> : null}
        {detail.target ? <Badge variant="outline">{SCENE_TARGET_TEXT[detail.target] ?? detail.target}</Badge> : null}
        {detail.hardRule && detail.hardRule !== 'R13' ? <Badge variant="warning">命中规则 {detail.hardRule}</Badge> : null}
        {detail.controlTask ? <Badge variant="outline">{CONTROL_TASK_TEXT[detail.controlTask] ?? detail.controlTask}</Badge> : null}
        {detail.waitTimeMs && detail.waitTimeMs > 0 ? <Badge variant="warning">等待 {detail.waitTimeMs} ms 后重评</Badge> : null}
      </div>
      {detail.requestId ? <p className="break-all font-mono text-xs text-muted-foreground">等待请求 {detail.requestId}</p> : null}
      {hasScores ? (
        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
            <span className="font-medium">回复必要性评分</span>
            <span className="font-mono">总分 {typeof scores.total === 'number' ? scores.total : '—'}</span>
          </div>
          <ul className="grid gap-2 sm:grid-cols-2">
            {SCORE_DIMENSIONS.map(key => {
              const score = scores[key]
              return (
                <li key={key} className="rounded-lg border border-border px-3 py-2">
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <span>{SCORE_V2_TEXT[key]}</span>
                    <span className="font-mono">{typeof score === 'number' ? score : '—'}</span>
                  </div>
                  {typeof score === 'number' ? (
                    <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-muted">
                      <div className={cn('h-full rounded-full', key === 'penalty' ? 'bg-destructive' : 'bg-primary')} style={{ width: `${Math.max(0, Math.min(100, score))}%` }} />
                    </div>
                  ) : null}
                </li>
              )
            })}
          </ul>
        </div>
      ) : null}
    </Card>
  )
}

export function DecisionDetailSheet({
  decisionId,
  row,
  botId,
  inbound,
  onClose,
  onCloseAutoFocus,
}: {
  decisionId?: number | null
  row?: RunRow
  botId?: number
  inbound?: { botId: number; messageId: number }
  onClose: () => void
  onCloseAutoFocus?: (event: Event) => void
}) {
  const message = useInboundMessage(inbound?.botId, inbound?.messageId ?? null)
  const [selected, setSelected] = useState<{ messageId: number; botId: number; decisionId: number }>()
  const choice = selected && inbound && selected.messageId === inbound.messageId && selected.botId === inbound.botId
    ? selected.decisionId : undefined
  const current = choice ?? message.data?.decisionId
  const formalId = inbound ? current : row?.decisionId ?? decisionId
  const detail = useDecision(formalId || null)
  const open = inbound !== undefined || row !== undefined || decisionId != null
  const expectedBot = inbound?.botId ?? botId
  const loadError = message.error ?? detail.error
  const formal = !loadError && (expectedBot === undefined || detail.data?.botId === expectedBot) ? detail.data : undefined
  const [position] = useState<number>()
  const run = formal?.run
  const hasFlow = Boolean(row?.events.length || (run && run.snapshotStatus !== 'legacy'))
  const recording = row?.events.length && (position !== undefined || !run || run.snapshotStatus === 'legacy')
    ? recordedFlow(row, position)
    : undefined
  return (
    <Sheet
      open={open}
      onOpenChange={(next) => {
        if (!next) onClose()
      }}
    >
      <SheetContent side="right" onCloseAutoFocus={onCloseAutoFocus} className="w-full overflow-y-auto bg-background p-4 sm:w-[76vw] sm:max-w-6xl sm:p-6">
        <div className="border-b border-border pb-5 pr-10">
          <SheetTitle className="text-lg font-semibold">决策详情</SheetTitle>
          <SheetDescription className="mt-2 leading-relaxed">
            {row ? `${row.decisionId ? `决策 #${row.decisionId}` : '意图运行'} · ${row.conversationId} · ${formatDateTime(row.startedAt)}` : '从 QQ 入站消息查看参与判定、回复生成与最终回执。'}
          </SheetDescription>
        </div>
        {inbound && message.data && (
          <div className="flex flex-wrap items-center gap-4 pt-3">
            <a className="text-sm underline" href={`/decisions/inbound/${inbound.botId}/${inbound.messageId}`}>入站详情链接</a>
            {message.data.decisionIds.length > 1 && (
              <Select className="max-w-64" aria-label="查看哪次参与决策" value={current} onChange={event => {
                setSelected({ ...inbound, decisionId: Number(event.target.value) })
              }}>
                {message.data.decisionIds.map(id => <option key={id} value={id}>决策 #{id}</option>)}
              </Select>
            )}
          </div>
        )}
        <div className="space-y-4">
          {message.isLoading || detail.isLoading ? (
            <div role="status" aria-label="正在读取决策详情"><Skeleton className="mt-4 h-20 w-full" /></div>
          ) : loadError ? (
            <FeedbackState variant="error" title="读取决策详情失败" error={loadError}
              onRetry={() => void (message.isError ? message.refetch() : detail.refetch())} />
          ) : formal ? (
            <IngressPanel ingress={message.data ?? formal.ingress} jobId={formal.jobId} />
          ) : message.data ? (
            <>
              <IngressPanel ingress={message.data} jobId={message.data.jobId} />
              <Card className="p-5 text-sm">尚无参与决策记录</Card>
              {inbound && message.data.jobId > 0 && (
                <>
                  <OutboundTimeline botId={inbound.botId} jobId={message.data.jobId} />
                </>
              )}
            </>
          ) : null}
          {hasFlow && <FlowRunView run={run} recording={recording} showDelivery={false} showReplay={false} />}
          {formal && <>
            {run && isSceneEngineRun(run) && <SceneSummary detail={formal} />}
            {run?.snapshotStatus === 'legacy' && <DecisionConclusion run={run} />}
            {(!run || run.snapshotStatus === 'legacy') && <LegacyStepTimeline detail={formal} />}
            {!inbound && run && run.snapshotStatus !== 'legacy'
              ? <DeliveryPanel run={run} />
              : <OutboundTimeline botId={formal.botId} jobId={formal.jobId} />}
            {run && run.snapshotStatus !== 'legacy' && <ReplayControls decisionId={formal.id} />}
          </>}
        </div>
      </SheetContent>
    </Sheet>
  )
}



function IngressPanel({ ingress, jobId }: {
  ingress: (NonNullable<DecisionDetailEntry['ingress']> & Partial<Pick<ReturnType<typeof toInboundMessage>, 'attachments' | 'jobError'>>) | undefined
  jobId: number
}) {
  return <Card className="space-y-2 p-5 text-sm">
    <h3 className="font-semibold">QQ 入站消息</h3>
    {ingress ? <>
      <p className="text-muted-foreground">
        发送人 {ingress.senderId}
        {ingress.receivedAt ? ` · ${formatDateTime(ingress.receivedAt)}` : ''}
        {ingress.platformMessageId ? ` · QQ 消息 ${ingress.platformMessageId}` : ''}
      </p>
      {ingress.text && <p className="whitespace-pre-wrap break-words">{ingress.text}</p>}
      {ingress.segmentTypes.length > 0 && <p>{ingress.segmentTypes.map(type => segmentLabels[type] ?? type).join(' · ')}</p>}
      <p className="text-muted-foreground">
        已入库 · 消息 {ingress.messageId}
        {jobId > 0 ? ` · 任务 ${jobId} · ${ingress.jobError === 'archive_only' ? '仅归档' : jobStatus[ingress.jobStatus] ?? ingress.jobStatus}` : ' · 无任务记录'}
        {ingress.jobError && ingress.jobError !== 'archive_only' ? ` · ${ingress.jobError === 'model_media_audit_start_failed' ? '模型请求因审计启动失败被拦截' : ingress.jobError}` : ''}
      </p>
    </> : <p className="text-muted-foreground">入站记录不可用 · 任务 {jobId}</p>}
  </Card>
}

