import { useState } from 'react'
import { recordedFlow, type RunRow } from '../live-decision-data'
import { Badge } from '../../../components/ui/badge'
import { FeedbackState } from '../../../components/feedback-state'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '../../../components/ui/sheet'
import { Skeleton } from '../../../components/ui/skeleton'
import { cn } from '../../../lib/utils'
import { AuditTimeline } from '../audit-timeline'
import { OutboundTimeline } from '../outbound-timeline'
import { useDecision, useInboundMessage } from '../queries'
import { DecisionConclusion } from './decision-conclusion'
import { formatDateTime } from '../../../lib/format'
import { Select } from '../../../components/ui/select'
import { Card } from '../../../components/ui/card'
import type { toInboundMessage } from '../../../lib/api/adapters/intent'
import { DECISION_KIND_LABELS, type DecisionDetailEntry } from '../../../lib/api/contracts'
import { DeliveryPanel } from './delivery-panel'
import { ReplayControls } from './replay-controls'
import { ReplayEvaluationsPanel } from './replay-evaluations-panel'
import { FlowRunView } from './flow-run-view'
import { jobStatus, segmentLabels } from './inbound-labels'
import { isSceneEngineRun } from './flow-versions'
import { LegacyStepTimeline } from './legacy-step-timeline'
import {
  ADDRESS_REASONS,
  CONTROL_TASK_TEXT,
  GROUP_RELATIONS,
  GROUP_STATUSES,
  PARTICIPATION_ADDRESSEES,
  PARTICIPATION_CONTROLS,
  PARTICIPATION_RELATIONS,
  PARTICIPATION_REPLY_PATHS,
  PARTICIPATION_RESPONSE_NEEDS,
  SCENE_CLASS_TEXT,
  SCENE_TARGET_TEXT,
  SCORE_V2_TEXT,
  dialogueActionRows,
  replyPlanRows,
  reasonText,
  decisionSubjectLabels,
  subjectDiagnosticRows,
} from './reason-text'

const SCORE_DIMENSIONS = ['addressing', 'intent', 'context', 'value', 'penalty'] as const
function botLabel(name?: string) {
  return name?.trim() || '机器人'
}

const NAME_POSITIONS: Record<string, string> = {
  start: '句首', middle: '句中', end: '句尾',
}
const interactionStates: Record<string, string> = {
  open: '开放', collecting: '收集中', claimed: '已认领', frozen: '待核对回执',
  consumed: '已消费', closed: '已关闭', expired: '已过期',
}

const interactionReasons: Record<string, string> = {
  confirmed_delivery: '已确认送达', explicit_reply: '明确引用',
  delivery_failed: '确认未送达', delivery_unknown: '送达结果未知', deadline: '超过时限',
  source_recalled: '来源消息被撤回',
  permission_revoked: '会话授权变更', stop_requested: '发言者要求停止', focus_closed: '发言者结束交互',
}

function InteractionChanges({ detail }: { detail: DecisionDetailEntry }) {
  if (!detail.interactionChanges?.length) return null

  return (
    <section className="space-y-2">
      <h3 className="text-sm font-medium">交互变化</h3>
      <ul className="space-y-2">
        {detail.interactionChanges.map((change, index) => (
          <li key={`${change.interactionId}:${index}`} className="rounded-md border px-3 py-2 text-sm">
            <div>{change.previous && `${interactionStates[change.previous] ?? change.previous} → `}{interactionStates[change.state] ?? change.state}</div>
            <div className="text-muted-foreground">
              {interactionReasons[change.reason] ?? reasonText(change.reason)} · 发言者 {change.ownerSenderId} · 轮次消息 #{change.sourceMessageRowId}
              {!!change.operatorId && ` · 撤回操作者 ${change.operatorId}`}
              {change.topicId != null && ` · 话题 #${change.topicId}`}
              {change.messageRowId > 0 && ` · 依据消息 #${change.messageRowId}`}
              {change.at && ` · ${formatDateTime(change.at)}`}
            </div>
            <div className="break-all text-xs text-muted-foreground">
              交互 {change.interactionId}{change.outboundId && ` · 回执 ${change.outboundId}`}
            </div>
          </li>
        ))}
      </ul>
    </section>
  )
}

function DialogueSubjectSummary({ run }: { run: NonNullable<DecisionDetailEntry['run']> }) {
  const conclusion = run.nodes.find(node => node.nodeId === 'decision')?.detail
  const context = run.nodes.find(node => node.nodeId === 'context')?.detail
  const rows = subjectDiagnosticRows(conclusion?.Judgment, conclusion?.SubjectSources, decisionSubjectLabels(run))
  return <Card className="space-y-3 p-5 text-sm" aria-label="提及与查询主体">
    <h3 className="font-semibold">提及与查询主体</h3>
    {rows.length === 1 && rows[0][0] === '提及与查询主体' ? (
      <p className="text-muted-foreground">{!conclusion?.Judgment && context?.HistoryAllowed === false ? '当前无权查看' : rows[0][1]}</p>
    ) : (
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2">
        {rows.map(([label, value]) => (
          <div className="contents" key={label}>
            <dt className="text-muted-foreground">{label}</dt>
            <dd className="break-words">{value}</dd>
          </div>
        ))}
      </dl>
    )}
  </Card>
}

function GroupParticipationSummary({ detail }: { detail: DecisionDetailEntry }) {
  const participation = detail.groupParticipation
  if (!participation) return null
  const bot = botLabel(participation.botName)
  const relations: Record<string, string> = { ...GROUP_RELATIONS, directed_to_nagi: `本轮发言指向 ${bot}` }
  const addressees: Record<string, string> = { ...PARTICIPATION_ADDRESSEES, bot, nagi: bot }
  const shadow = participation.shadowDecision
  const subjects = !shadow && detail.run?.flowVersion !== 'intent-flow-v3' ? subjectDiagnosticRows(undefined) : []
  return (
    <Card className="space-y-3 p-5 text-sm" aria-label="群聊参与归属">
      <div className="flex items-center gap-2">
        <h3 className="font-semibold">群聊参与归属</h3>
        {shadow && <Badge variant="outline">历史旁路记录</Badge>}
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2">
        {participation.expiredCandidateId && <>
          <dt className="text-muted-foreground">过期候选</dt>
          <dd>{participation.expiredCandidateId} · 已到期</dd>
        </>}
        <dt className="text-muted-foreground">{shadow ? '旁路候选归属' : '当前发言归属'}</dt>
        <dd>{relations[participation.relation] ?? (participation.relation || GROUP_STATUSES[participation.status] || participation.status)}</dd>
        {participation.matchedName && <>
          <dt className="text-muted-foreground">命中称呼</dt>
          <dd className="break-words">{participation.matchedName}</dd>
        </>}
        {participation.namePosition && <>
          <dt className="text-muted-foreground">称呼位置</dt>
          <dd>{NAME_POSITIONS[participation.namePosition] ?? participation.namePosition}</dd>
        </>}
        {participation.modelAddressee && <>
          <dt className="text-muted-foreground">模型判断的收话人</dt>
          <dd>{addressees[participation.modelAddressee] ?? participation.modelAddressee}</dd>
        </>}
        {participation.addressee && <>
          <dt className="text-muted-foreground">{participation.addressReason || participation.modelAddressee ? '核实后的收话人' : '当前收话人'}</dt>
          <dd>{addressees[participation.addressee] ?? participation.addressee}</dd>
        </>}
        {participation.addressReason && <>
          <dt className="text-muted-foreground">核实依据</dt>
          <dd>{ADDRESS_REASONS[participation.addressReason] ?? participation.addressReason}</dd>
        </>}
        {[...subjects, ...dialogueActionRows(participation.dialogueAction, !participation.replyPlan), ...(participation.replyPlan ? replyPlanRows(participation.replyPlan) : [])].map(([label, value]) => (
          <div className="contents" key={label}>
            <dt className="text-muted-foreground">{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
        {!participation.dialogueAction && participation.semanticRelation && <>
          <dt className="text-muted-foreground">回合关系</dt>
          <dd>{PARTICIPATION_RELATIONS[participation.semanticRelation] ?? participation.semanticRelation}</dd>
        </>}
        {!participation.dialogueAction && participation.responseNeed && <>
          <dt className="text-muted-foreground">当前回复需求</dt>
          <dd>{PARTICIPATION_RESPONSE_NEEDS[participation.responseNeed] ?? participation.responseNeed}</dd>
        </>}
        {!participation.replyPlan && participation.replyPath && <>
          <dt className="text-muted-foreground">回复路径</dt>
          <dd>{PARTICIPATION_REPLY_PATHS[participation.replyPath] ?? participation.replyPath}</dd>
        </>}
        {participation.control && PARTICIPATION_CONTROLS[participation.control] && <>
          <dt className="text-muted-foreground">控制意图</dt>
          <dd>{PARTICIPATION_CONTROLS[participation.control]}</dd>
        </>}
        {participation.candidateId && <>
          <dt className="text-muted-foreground">{shadow ? '旁路所选对话' : '所选对话'}</dt>
          <dd className="font-mono">{participation.candidateId}</dd>
        </>}
        {shadow && <>
          <dt className="text-muted-foreground">旁路候选动作</dt>
          <dd>
            {DECISION_KIND_LABELS[shadow]}
            {participation.shadowReason && <span className="text-muted-foreground"> · {reasonText(participation.shadowReason, undefined, participation.botName)}</span>}
          </dd>
        </>}
        <dt className="text-muted-foreground">{shadow ? '实际最终动作' : '最终动作'}</dt>
        <dd>{DECISION_KIND_LABELS[detail.decision]}</dd>
      </dl>
      <div className="space-y-2">
        <h4 className="font-medium">{shadow ? '旁路服务端证据消息' : '服务端证据消息'}</h4>
        {participation.evidence.length > 0 ? (
          <ul className="space-y-2">
            {participation.evidence.map(({ ref, text }) => (
              <li key={ref} className="rounded-lg border border-border p-2">
                <span className="font-mono text-xs text-muted-foreground">{ref}</span>
                {text && <p className="whitespace-pre-wrap break-words">{text}</p>}
              </li>
            ))}
          </ul>
        ) : <p className="text-muted-foreground">暂无可查看的证据消息</p>}
      </div>
    </Card>
  )
}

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
      </div>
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
  const dialogue = run?.flowVersion === 'intent-flow-v3'
  const conversationKind = dialogue ? run.nodes.find(node => node.nodeId === 'context')?.detail.ConversationKind : undefined
  const hasFlow = Boolean(row?.events.length || (run && (dialogue || run.snapshotStatus !== 'legacy')))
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
          {formal && (
            <Card className="grid gap-3 p-5 text-sm sm:grid-cols-2">
              <dl>
                <dt className="text-muted-foreground">{dialogue ? `${conversationKind === 'private' ? '私聊' : conversationKind === 'group' ? '群聊' : '交谈'}语义判定耗时` : '语义判定耗时'}</dt>
                <dd>{formal.latencyMs > 0 ? `${formal.latencyMs} ms` : '未调用或未记录'}</dd>
              </dl>
              <dl>
                <dt className="text-muted-foreground">入站至首条 QQ 回执</dt>
                <dd>{formal.firstQQReceiptMs !== undefined ? `${formal.firstQQReceiptMs} ms` : '暂不可用'}</dd>
              </dl>
            </Card>
          )}
          {formal && <GroupParticipationSummary detail={formal} />}
          {dialogue && <DialogueSubjectSummary run={run} />}
          {formal?.awaitingJobId && <p className="text-sm text-muted-foreground">
            关联任务 #{formal.awaitingJobId} · {formal.ingress?.jobError === 'reply_draft_invalidated'
              ? '等待补充消息后恢复失败，草稿依据已失效'
              : formal.ingress?.jobStatus === 'pending' ? '等待补充消息判定或恢复' : '已等待补充消息判定'}
          </p>}
          {formal?.ingress?.media?.atIngress?.images.some(image => image.status === 'archive_disabled') &&
            <p className="text-sm text-muted-foreground">入站时图片归档未开启</p>}
          {formal && <InteractionChanges detail={formal} />}
          {hasFlow && <FlowRunView run={run} recording={recording} showDelivery={false} showReplay={false} />}
          {formal && (formal.groupParticipation?.replyPlan || run?.nodes.some(node => node.nodeId === 'decision' && node.detail.ReplyPlan)) &&
            <AuditTimeline botId={formal.botId} jobId={formal.jobId} decisionRunId={run?.runId} labels={decisionSubjectLabels(run)} evidenceOnly />}
          {formal && <>
            {run && isSceneEngineRun(run) && (!formal.groupParticipation || formal.groupParticipation.shadowDecision) && <SceneSummary detail={formal} />}
            {run?.snapshotStatus === 'legacy' && <DecisionConclusion run={run} />}
            {(!run || run.snapshotStatus === 'legacy') && <LegacyStepTimeline detail={formal} />}
            {!inbound && run && run.snapshotStatus !== 'legacy'
              ? <DeliveryPanel run={run} />
              : <OutboundTimeline botId={formal.botId} jobId={formal.jobId} />}
            {run && run.snapshotStatus !== 'legacy' && (
              formal.groupParticipation?.shadowDecision
                ? <ReplayEvaluationsPanel decisionId={formal.id} />
                : <ReplayControls decisionId={formal.id} />
            )}
          </>}
        </div>
      </SheetContent>
    </Sheet>
  )
}



function IngressPanel({ ingress, jobId }: {
  ingress: (NonNullable<DecisionDetailEntry['ingress']> & Partial<Pick<ReturnType<typeof toInboundMessage>, 'attachments' | 'recallOperatorId'>>) | undefined
  jobId: number
}) {
  const attachments = ingress?.segmentTypes.filter(type => type !== 'at') ?? []
  const jobError = ingress?.jobError === 'source_recalled' || ingress?.jobError === 'reply_address_corrected'
    ? reasonText(ingress.jobError)
    : ingress?.jobError
  return <Card className="space-y-2 p-5 text-sm">
    <h3 className="font-semibold">QQ 入站消息</h3>
    {ingress ? <>
      <p className="text-muted-foreground">
        发送人 {ingress.senderId}
        {ingress.receivedAt ? ` · ${formatDateTime(ingress.receivedAt)}` : ''}
        {ingress.platformMessageId ? ` · QQ 消息 ${ingress.platformMessageId}` : ''}
      </p>
      {ingress.text && <p className="whitespace-pre-wrap break-words">{ingress.text}</p>}
      {attachments.length > 0 && <p>{attachments.map(type => segmentLabels[type] ?? type).join(' · ')}</p>}
      <p className="text-muted-foreground">
        已入库 · 消息 {ingress.messageId}
        {jobId > 0 ? ` · 任务 ${jobId} · ${ingress.jobError === 'archive_only' ? '仅归档' : jobStatus[ingress.jobStatus] ?? ingress.jobStatus}` : ' · 无任务记录'}
        {!!ingress.recallOperatorId && ` · 撤回操作者 ${ingress.recallOperatorId}`}
        {ingress.jobError && ingress.jobError !== 'archive_only' ? ` · ${ingress.jobError === 'model_media_audit_start_failed' ? '模型请求因审计启动失败被拦截' : jobError}` : ''}
      </p>
    </> : <p className="text-muted-foreground">入站记录不可用 · 任务 {jobId}</p>}
  </Card>
}

