import { toDialogueAction, toReplyPlan } from '../../../lib/api/adapters/intent'
import { useState, type ReactNode } from 'react'
import { AlertTriangle, CheckCircle2, CircleHelp, MinusCircle, XCircle } from 'lucide-react'
import { Badge } from '../../../components/ui/badge'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '../../../components/ui/sheet'
import { cn } from '../../../lib/utils'
import type {
  IntentFlowNode,
  IntentRun,
  IntentRunNode,
  IntentSnapshotStatus,
  ReplyMode,
} from '../../../lib/api/contracts'
import { CooldownNodeEvidence } from './cooldown-evidence'
import { REPLY_MODE_LABELS } from '../../../lib/api/contracts'
import {
  ADDRESS_REASONS,
  BRANCH_TEXT,
  CONTROL_INTENT_TEXT,
  CONTROL_TASK_TEXT,
  GROUP_RELATIONS,
  GROUP_STATUSES,
  HARD_RULE_TEXT,
  INTENT_CATEGORY_TEXT,
  PARTICIPATION_ADDRESSEES,
  PARTICIPATION_CONTROLS,
  PARTICIPATION_RELATIONS,
  PARTICIPATION_REPLY_PATHS,
  PARTICIPATION_RESPONSE_NEEDS,
  REPLY_MODE_TEXT,
  RULE_ACTION_TEXT,
  SCENE_CLASS_TEXT,
  SCENE_STATE_TEXT,
  SCENE_TARGET_TEXT,
  SCOPE_KIND_TEXT,
  SCORE_TEXT,
  SCORE_V2_TEXT,
  dialogueActionRows,
  replyPlanRows,
  reasonText,
  decisionSubjectLabels,
  subjectDiagnosticRows,
} from './reason-text'

const STATUS_META: Record<
  IntentRunNode['status'],
  { label: string; variant: 'success' | 'secondary' | 'destructive' | 'warning' | 'outline'; icon: typeof CheckCircle2; className: string }
> = {
  executed: { label: '实际执行', variant: 'success', icon: CheckCircle2, className: 'border-success/30 bg-success/10 text-success' },
  skipped: { label: '跳过', variant: 'secondary', icon: MinusCircle, className: 'border-border bg-muted/40 text-muted-foreground' },
  failed: { label: '失败', variant: 'destructive', icon: XCircle, className: 'border-destructive/30 bg-destructive/10 text-destructive' },
  degraded: { label: '降级', variant: 'warning', icon: AlertTriangle, className: 'border-warning/30 bg-warning/10 text-warning' },
  unknown: { label: '未记录', variant: 'outline', icon: CircleHelp, className: 'border-dashed text-muted-foreground' },
}

const SNAPSHOT_WARNING: Record<IntentSnapshotStatus, string> = {
  complete: '',
  partial: '该历史记录的流程快照不完整，未记录字段不会被推测补齐。',
  missing: '该历史记录没有流程快照，节点与分支均不可还原。',
  legacy: '该历史记录产生于流程快照上线前，只保留最终结论。',
}

const SOURCE_LABELS: Record<string, string> = {
  default: '默认模板',
  template: '跟随模板',
  independent: '独立策略',
  builtin: '内置',
  local: '本地',
  langfuse: 'Langfuse（可选）',
}

const STATUS_LABELS: Record<string, string> = {
  prepared: '待发送',
  sending: '发送中',
  sent: '已送达',
  failed: '发送失败',
  unknown: '结果不明，请人工核对，勿重复发送',
  cancelled: '已取消',
  denied: '被拒绝',
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function valueText(value: unknown): string {
  if (value === null || value === undefined || value === '') return '—'
  if (typeof value === 'boolean') return value ? '是' : '否'
  if (typeof value === 'number') return String(value)
  if (typeof value === 'string') return value
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}

function FieldGrid({ rows, columns = 2, loose = false }: { rows: Array<[string, unknown]>; columns?: 1 | 2; loose?: boolean }) {
  const visible = rows.filter(([, value]) => value !== undefined)
  if (visible.length === 0) return null
  return (
    <dl className={cn('grid grid-cols-1 text-sm', loose ? 'gap-x-8 gap-y-4' : 'gap-x-4 gap-y-2', columns === 2 && 'sm:grid-cols-2')}>
      {visible.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className={cn('truncate text-muted-foreground', loose && 'py-1')}>{label}</dt>
          <dd className={cn('break-words font-mono text-xs leading-relaxed', loose && 'py-1')}>{valueText(value)}</dd>
        </div>
      ))}
    </dl>
  )
}

function Section({ title, children, loose = false }: { title: string; children: ReactNode; loose?: boolean }) {
  return (
    <section className={cn('border-t border-border first:border-t-0 first:pt-0', loose ? 'space-y-4 pt-8' : 'space-y-3 pt-4')}>
      <h3 className="text-sm font-semibold">{title}</h3>
      {children}
    </section>
  )
}

function StatusBadge({ status }: { status: IntentRunNode['status'] }) {
  const meta = STATUS_META[status]
  const Icon = meta.icon
  return (
    <Badge variant={meta.variant} className="gap-1">
      <Icon className="size-3.5" aria-hidden />
      {meta.label}
    </Badge>
  )
}

function replyModePresentation(value: unknown) {
  const code = typeof value === 'string' ? value : ''
  const known = REPLY_MODE_TEXT[code]
  if (known) return known
  if (code in REPLY_MODE_LABELS) {
    return { label: REPLY_MODE_LABELS[code as ReplyMode], hint: '' }
  }
  return { label: valueText(value), hint: '' }
}

function PolicyDetail({ detail }: { detail: Record<string, unknown> }) {
  const mode = replyModePresentation(detail.ReplyMode)
  const scopeKind = typeof detail.ScopeType === 'string' ? SCOPE_KIND_TEXT[detail.ScopeType] ?? detail.ScopeType : ''
  return (
    <Section title="策略与权限">
      <FieldGrid
        rows={[
          ['生效策略来源', SOURCE_LABELS[String(detail.Source ?? '')] ?? detail.Source],
          ['策略版本', detail.PolicyVersion],
          ['模板版本', detail.TemplateVersion],
          ['作用域', scopeKind && detail.ScopeID !== undefined ? `${scopeKind} ${String(detail.ScopeID)}` : undefined],
          ['启用', detail.Enabled],
          ['回复模式', mode.label],
          ['最小回复间隔', detail.MinReplyIntervalMS === undefined ? undefined : `${String(detail.MinReplyIntervalMS)} ms`],
          ['每小时上限', detail.MaxRepliesPerHour === 0 ? '不限' : detail.MaxRepliesPerHour],
        ]}
      />
      {mode.hint ? <p className="text-xs leading-relaxed text-muted-foreground">{mode.hint}</p> : null}
    </Section>
  )
}

function contextMessages(value: unknown) {
  if (!Array.isArray(value)) return []
  return value.filter(isRecord).map((item) => ({
    id: typeof item.MessageID === 'number' ? item.MessageID : 0,
    senderId: typeof item.SenderID === 'number' ? item.SenderID : 0,
    isBot: item.IsBot === true,
    text: typeof item.Text === 'string' && item.Text !== '' ? item.Text : '（无文本）',
    current: item.Current === true,
  }))
}

function authState(value: unknown) {
  if (value === undefined) return '未记录'
  return value === true ? '已授权' : '未授权'
}

function contextAuthRows(detail: Record<string, unknown>): Array<[string, string]> {
  const historySource = detail.HistorySource === 'database' ? '会话消息' : detail.HistorySource === 'none' ? '未读取' : valueText(detail.HistorySource)
  return [
    ['历史读取', authState(detail.AllowHistoryRead)],
    ['记忆读取权限', authState(detail.AllowMemoryRead)],
    ['记忆写入', authState(detail.AllowMemoryWrite)],
    ['历史来源', historySource],
    ['历史条数', detail.HistoryCount === undefined ? '—' : String(detail.HistoryCount)],
    ...(Array.isArray(detail.TopicCandidates) ? [['候选话题', detail.TopicCandidates.join('、') || '无'] as [string, string]] : []),
    ['本次判定使用的记忆条数', detail.MemoryCount === undefined ? '—' : String(detail.MemoryCount)],
    ['跳过', valueText(detail.Skipped)],
    ['降级', valueText(detail.Degraded)],
  ]
}

function ContextMessages({ detail, dialogue }: { detail: Record<string, unknown>; dialogue?: boolean }) {
  const [openKey, setOpenKey] = useState<string | null>(null)
  const messages = contextMessages(detail.Messages)
  return (
    <section className="min-w-0 space-y-2">
      <h3 className="text-sm font-semibold">引用消息</h3>
      {messages.length > 0 ? (
        <ul className="divide-y divide-border overflow-hidden rounded-lg border border-border">
          {messages.map((message, index) => {
            const key = `${message.id}-${index}`
            const open = openKey === key
            const speaker = message.isBot ? '机器人' : message.senderId ? `用户 ${message.senderId}` : '发言者'
            return (
              <li key={key} className={message.current ? 'bg-accent/30' : undefined}>
                <button
                  type="button"
                  aria-expanded={open}
                  onClick={() => setOpenKey(open ? null : key)}
                  className="w-full px-3 py-2.5 text-left hover:bg-muted/40"
                >
                  <span className="flex items-center gap-2 text-xs">
                    <span className="font-medium">{speaker}</span>
                    {message.current ? <Badge variant="accent">正在判定</Badge> : null}
                    <span className="ml-auto text-muted-foreground">{open ? '收起' : '查看原文'}</span>
                  </span>
                  <span className={cn('mt-1 block text-sm leading-relaxed', open ? 'whitespace-pre-wrap break-words' : 'line-clamp-3')}>
                    {message.text}
                  </span>
                </button>
              </li>
            )
          })}
        </ul>
      ) : (
        <p className="text-xs leading-relaxed text-muted-foreground">
          {!dialogue && typeof detail.HistoryCount === 'number' && detail.HistoryCount > 0
            ? `当时引用了 ${detail.HistoryCount} 条上下文，这次详情没有带上正文。`
            : '这条决策没有可展示的上下文正文。'}
        </p>
      )}
    </section>
  )
}

const HARD_GATES: Array<{ code: string; name: string; passed: string; failed: string }> = [
  { code: 'policy_disabled', name: '作用域已启用', passed: '作用域开着，可以继续', failed: '作用域关闭，直接沉默' },
  { code: 'observe_only', name: '不是仅观察', passed: '允许发言', failed: '仅观察，只记录不回复' },
  { code: 'cooldown', name: '冷却已结束', passed: '距上次回复已超过最小间隔', failed: '还在冷却，直接沉默' },
  { code: 'rate_limited', name: '未达每小时上限', passed: '本小时发言次数未超限', failed: '达到每小时上限，直接沉默' },
  { code: 'not_addressed', name: '符合指向要求', passed: '回复模式允许这条消息继续', failed: '仅响应 @ 与引用，这条没有指向机器人' },
]

// gateState infers each hard gate from the first blocking reason. Later gates
// did not run; an unknown block reason does not invent a failed gate.
// gateState 根据第一个拦截原因推断每条硬规则。后面的规则没有执行；
// 未知拦截原因不会被写成某一条硬规则失败。
function gateState(blocked: boolean, reason: string, code: string) {
  if (!blocked) return 'passed' as const
  const hit = HARD_GATES.findIndex((item) => item.code === reason)
  const index = HARD_GATES.findIndex((item) => item.code === code)
  if (hit < 0) return 'passed' as const
  if (index < hit) return 'passed' as const
  if (index === hit) return 'failed' as const
  return 'skipped' as const
}

function ruleReason(detail: Record<string, unknown>, reasonCode: string) {
  return typeof detail.ReasonCode === 'string' && detail.ReasonCode ? detail.ReasonCode : reasonCode
}

function ruleOutcome(detail: Record<string, unknown>, reasonCode: string) {
  if (detail.Blocked === true) {
    const code = ruleReason(detail, reasonCode)
    return code ? reasonText(code) : '硬规则已拦截'
  }
  if (detail.Explicit === true) return '消息明确 @ 或引用了机器人，不再做语义判定'
  if (detail.AlwaysReply === true) return '回复模式要求每条都回复，不再做语义判定'
  if (detail.NeedSemantic === true && detail.BotNameMentioned === true) return '已由名称唤醒，交给语义判定是否发言'
  if (detail.NeedSemantic === true) return '没有明确指向，交给语义判定决定要不要插话'
  if (detail.Matched === true) return '版本化规则已经给出结论'
  return '内置规则没有拦截，也没有要求语义判定'
}

function storedField(record: Record<string, unknown>, ...keys: string[]) {
  for (const key of keys) {
    if (record[key] !== undefined) return record[key]
  }
  return undefined
}

function matchText(match: unknown) {
  if (!isRecord(match)) return '未记录条件'
  const parts: string[] = []
  const replyMode = storedField(match, 'reply_mode', 'ReplyMode')
  const kind = storedField(match, 'kind', 'Kind')
  const explicit = storedField(match, 'explicit', 'Explicit')
  const text = storedField(match, 'text_contains', 'TextContains')
  const seconds = storedField(match, 'min_seconds_since_reply', 'MinSecondsSinceReply')
  if (typeof replyMode === 'string' && replyMode) {
    parts.push(`回复模式是「${replyModePresentation(replyMode).label}」`)
  }
  if (kind === 'group' || kind === 'private') parts.push(SCOPE_KIND_TEXT[kind])
  if (explicit === true) parts.push('明确指向机器人')
  if (explicit === false) parts.push('没有明确指向')
  if (typeof text === 'string' && text) parts.push(`正文包含「${text}」`)
  if (typeof seconds === 'number' && seconds > 0) parts.push(`距上次回复至少 ${seconds} 秒`)
  return parts.length > 0 ? parts.join('，') : '任意消息'
}

function actionText(action: unknown) {
  if (!isRecord(action)) return ''
  const type = storedField(action, 'type', 'Type')
  if (typeof type !== 'string' || type === '') return ''
  return RULE_ACTION_TEXT[type] ?? type
}

function DecisionQuestions({ detail }: { detail: Record<string, unknown> }) {
  const questions = Array.isArray(detail.Questions) ? detail.Questions.filter(isRecord) : []
  return (
    <div className="space-y-2">
      <h4 className="text-xs font-medium text-muted-foreground">决策问题</h4>
      {questions.length === 0 ? (
        <p className="text-xs text-muted-foreground">这次没有记录决策问题。</p>
      ) : (
        <ul className="space-y-1.5">
          {questions.map((question, index) => {
            const key = typeof question.Key === 'string' ? question.Key : String(index)
            const title = typeof question.Title === 'string' && question.Title.trim() ? question.Title.trim() : key
            const action = question.Action === 'reply' ? '回复' : question.Action === 'silent' ? '沉默' : '未记录动作'
            const scope = question.Scope === 'group' ? '仅群聊' : question.Scope === 'private' ? '仅私聊' : question.Scope === 'all' ? '群聊和私聊' : '未记录范围'
            const trigger = `阈值 ${String(question.Threshold ?? '—')}`
            return (
              <li key={key} className="flex items-start justify-between gap-3 rounded-md border border-border px-3 py-2 text-xs">
                <span>
                  <span className="font-medium">{title}</span>
                  <span className="mt-0.5 block text-muted-foreground">{scope} · {trigger} · {action}</span>
                </span>
                <Badge variant={question.Applicable === false ? 'secondary' : 'success'}>{question.Applicable === false ? '范围不符' : '本次适用'}</Badge>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}

function RuleDetail({ detail, reasonCode }: { detail: Record<string, unknown>; reasonCode: string }) {
  const rawEvaluations = Array.isArray(detail.Evaluations) ? detail.Evaluations : detail.evaluations
  const evaluations = Array.isArray(rawEvaluations) ? rawEvaluations.filter(isRecord) : []
  const blocked = detail.Blocked === true
  const reason = ruleReason(detail, reasonCode)
  return (
    <Section title="规则求值">
      <p className="text-sm leading-relaxed">{ruleOutcome(detail, reasonCode)}</p>
      <FieldGrid rows={[[ '正文命中机器人名称', detail.BotNameMentioned ]]} />
      <div className="space-y-2">
        <h4 className="text-xs font-medium text-muted-foreground">内置硬规则</h4>
        <ul className="space-y-1.5">
          {HARD_GATES.map((gate) => {
            const state = gateState(blocked, reason, gate.code)
            return (
              <li key={gate.code} className="flex items-start justify-between gap-3 rounded-md border border-border px-3 py-2 text-xs">
                <span>
                  <span className="font-medium">{gate.name}</span>
                  <span className="mt-0.5 block text-muted-foreground">{state === 'failed' ? gate.failed : state === 'skipped' ? '前面的规则已拦截，这条没有执行' : gate.passed}</span>
                </span>
                <Badge variant={state === 'failed' ? 'destructive' : state === 'skipped' ? 'secondary' : 'success'}>
                  {state === 'failed' ? '拦截' : state === 'skipped' ? '未执行' : '通过'}
                </Badge>
              </li>
            )
          })}
        </ul>
      </div>
      <DecisionQuestions detail={detail} />
      <div className="space-y-2">
        <h4 className="text-xs font-medium text-muted-foreground">版本化规则</h4>
        {evaluations.length > 0 ? (
          <div className="overflow-x-auto rounded-lg border border-border">
            <table className="w-full min-w-[640px] text-left text-xs">
              <thead className="bg-muted/50 text-muted-foreground">
                <tr>
                  <th className="px-3 py-2 font-medium">范围</th>
                  <th className="px-3 py-2 font-medium">优先级</th>
                  <th className="px-3 py-2 font-medium">什么时候命中</th>
                  <th className="px-3 py-2 font-medium">命中后</th>
                  <th className="px-3 py-2 font-medium">本次结果</th>
                </tr>
              </thead>
              <tbody>
                {evaluations.map((evaluation, index) => (
                  <tr key={index} className="border-t border-border/70 align-top">
                    <td className="px-3 py-2">
                      {evaluation.Scope === 'specific' ? '当前会话' : evaluation.Scope === 'global' ? '全局' : '未记录范围'}
                      {evaluation.RulesetID ? (
                        <span className="mt-0.5 block text-muted-foreground">#{String(evaluation.RulesetID)} · v{String(evaluation.Version ?? '—')}</span>
                      ) : null}
                    </td>
                    <td className="px-3 py-2">{String(evaluation.Priority ?? '—')}</td>
                    <td className="px-3 py-2 leading-relaxed">{matchText(evaluation.Match)}</td>
                    <td className="px-3 py-2">{actionText(evaluation.Action) || reasonText(String(evaluation.ReasonCode ?? ''))}</td>
                    <td className="px-3 py-2">
                      <Badge variant={evaluation.Status === 'matched' ? 'success' : evaluation.Status === 'disabled' ? 'secondary' : 'outline'}>
                        {evaluation.Status === 'matched' ? '命中' : evaluation.Status === 'disabled' ? '已关闭' : '未命中'}
                      </Badge>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p className="text-xs leading-relaxed text-muted-foreground">这次没有版本化规则参与，只走了上面的内置规则。</p>
        )}
      </div>
    </Section>
  )
}

function scoreNumber(value: unknown) {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined
}

function comparisonEffect(name: string, satisfied: boolean, action: string) {
  if (name === 'addressed_to_other') {
    return satisfied
      ? { label: '会抑制', hint: '达到后，群聊优先保持沉默', variant: 'destructive' as const, bar: 'bg-destructive' }
      : { label: '不抑制', hint: '未达到，不因此沉默', variant: 'outline' as const, bar: 'bg-muted-foreground/50' }
  }
  if (action === 'silent') {
    return satisfied
      ? { label: '会沉默', hint: '达到后保持沉默', variant: 'destructive' as const, bar: 'bg-destructive' }
      : { label: '不沉默', hint: '未达到，不因此沉默', variant: 'outline' as const, bar: 'bg-muted-foreground/50' }
  }
  return satisfied
    ? { label: '成立', hint: '达到后，群聊可以因此回复', variant: 'success' as const, bar: 'bg-success' }
    : { label: '不成立', hint: '未达到群聊开口条件', variant: 'secondary' as const, bar: 'bg-muted-foreground/50' }
}

function semanticVerdict(reasonCode: string, category: string) {
  if (reasonCode !== 'private_normal') return ''
  const kind = INTENT_CATEGORY_TEXT[category] ?? (category || '普通聊天')
  const because = category === 'closing' ? '告别时保持沉默已关闭，所以仍然回复。' : '不是告别，所以仍然回复。'
  return `这些分数只按群聊阈值标记，没有用来决定这次是否开口。这是私聊，聊天功能是「${kind}」，${because}`
}

function SemanticDetail({ detail, reasonCode }: { detail: Record<string, unknown>; reasonCode: string }) {
  const scores = isRecord(detail.Scores) ? detail.Scores : {}
  const thresholds = isRecord(detail.Thresholds) ? detail.Thresholds : {}
  const comparisons = Array.isArray(detail.Comparisons) ? detail.Comparisons.filter(isRecord) : []
  const category = typeof detail.intent_category === 'string' ? detail.intent_category : ''
  const called = detail.Called === true
  const available = detail.Available === true
  const skip = typeof detail.SkipReason === 'string' ? detail.SkipReason : ''
  const thresholdFor = (name: string) => {
    if (name === 'appropriate_to_join') return scoreNumber(thresholds.Interjection)
    if (name === 'addressed_to_other') return scoreNumber(thresholds.AddressedOtherMax)
    return scoreNumber(thresholds.Continuation)
  }
  const verdict = semanticVerdict(reasonCode, category)
  return (
    <Section title="语义判定">
      {verdict ? <p className="rounded-lg border border-primary/30 bg-primary/10 px-3 py-2 text-sm leading-relaxed">{verdict}</p> : null}
      <p className="text-sm leading-relaxed">
        {!called
          ? `没有调用语义模型。${skip ? reasonText(skip) : '规则已经足够决定是否开口'}`
          : available
            ? '语义模型返回了可用结果。分数从 0 到 1。群聊先看是不是在跟别人说话，再看是否延续话题、插话是否自然、是否在跟机器人说话。私聊除告别外不靠这些阈值决定开口。'
            : `语义模型不可用。${typeof detail.FailureCode === 'string' && detail.FailureCode ? reasonText(detail.FailureCode) : skip ? reasonText(skip) : '群聊因此不会自动插话，私聊仍按一对一策略回复'}`}
      </p>
      {category ? (
        <p className="text-sm">
          聊天功能：<span className="font-medium">{INTENT_CATEGORY_TEXT[category] ?? category}</span>
          {category === 'closing' ? '。告别或结束会优先保持沉默。' : ''}
        </p>
      ) : null}
      {comparisons.length > 0 ? (
        <ul className="space-y-2">
          {comparisons.map((row, index) => {
            const name = String(row.Name ?? '')
            const title = typeof row.Title === 'string' && row.Title.trim() ? row.Title.trim() : (SCORE_TEXT[name] ?? name)
            const value = scoreNumber(row.Value)
            const threshold = scoreNumber(row.Threshold) ?? thresholdFor(name)
            const action = typeof row.Action === 'string' ? row.Action : ''
            const effect = comparisonEffect(name, row.Satisfied === true, action)
            const width = value === undefined ? 0 : Math.max(0, Math.min(100, Math.round(value * 100)))
            return (
              <li key={index} className="rounded-lg border border-border px-3 py-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <span className="font-medium">{title}</span>
                  <span className="flex items-center gap-2">
                    <span className="font-mono">{value === undefined ? '—' : value.toFixed(2)}</span>
                    <span className="text-muted-foreground">阈值 {threshold === undefined ? '—' : threshold.toFixed(2)}</span>
                    <Badge variant={effect.variant}>{effect.label}</Badge>
                  </span>
                </div>
                <p className="mt-1 text-[11px] text-muted-foreground">{effect.hint}</p>
                <div className="mt-2 h-1.5 overflow-hidden rounded-full bg-muted">
                  <div className={cn('h-full rounded-full', effect.bar)} style={{ width: `${width}%` }} />
                </div>
              </li>
            )
          })}
        </ul>
      ) : Object.keys(scores).length > 0 ? (
        <ul className="space-y-2">
          {Object.entries(scores).map(([key, value]) => (
            <li key={key} className="flex justify-between gap-3 text-xs">
              <span>{SCORE_TEXT[key] ?? key}</span>
              <span className="font-mono">{valueText(value)}</span>
            </li>
          ))}
        </ul>
      ) : null}
      <FieldGrid
        rows={[
          ['是否调用', called],
          ['是否可用', available],
          ['模型', detail.Model],
          ['Prompt 版本', detail.PromptVersion === undefined ? undefined : `v${String(detail.PromptVersion)}`],
          ['Prompt 来源', SOURCE_LABELS[String(detail.PromptSource ?? '')] ?? detail.PromptSource],
          ['语义耗时', detail.LatencyMS === undefined ? undefined : `${String(detail.LatencyMS)} ms`],
        ]}
      />
    </Section>
  )
}

function sceneLabel(map: Record<string, string>, value: unknown) {
  if (typeof value !== 'string' || value === '') return undefined
  return map[value] ?? value
}

function resolvedText(value: unknown) {
  if (typeof value !== 'number' || !Number.isFinite(value)) return undefined
  if (value === 1) return '是'
  if (value === 0) return '否'
  return `${Math.round(value * 100)}%`
}

function PreprocessDetail({ detail }: { detail: Record<string, unknown> }) {
  return (
    <Section title="事件预处理">
      <FieldGrid
        rows={[
          ['明确指向机器人', detail.Explicit],
          ['机器人自身消息', detail.SelfMessage],
          ['处于静默范围', detail.Silenced],
          ['重复事件', detail.Duplicate],
        ]}
      />
    </Section>
  )
}

function ClassifyDetail({ detail }: { detail: Record<string, unknown> }) {
  if (detail.GroupParticipation === true) {
    return (
      <Section title="群聊语义判定">
        <FieldGrid rows={[
          ['判定状态', sceneLabel(GROUP_STATUSES, detail.ParticipationStatus) ?? (detail.Available === false ? GROUP_STATUSES.unavailable : undefined)],
          ['当前发言归属', sceneLabel(GROUP_RELATIONS, detail.ParticipationRelation) ?? detail.ParticipationRelation],
          ['当前收话人', sceneLabel(PARTICIPATION_ADDRESSEES, detail.Addressee) ?? detail.Addressee],
          ['回复需求', sceneLabel(PARTICIPATION_RESPONSE_NEEDS, detail.ResponseNeed) ?? detail.ResponseNeed],
          ['回合关系', sceneLabel(PARTICIPATION_RELATIONS, detail.SemanticRelation) ?? detail.SemanticRelation],
          ['消息状态', sceneLabel(SCENE_STATE_TEXT, detail.MessageState) ?? detail.MessageState],
          ['控制意图', sceneLabel(CONTROL_INTENT_TEXT, detail.Control) ?? detail.Control],
        ]} />
      </Section>
    )
  }
  const scene = typeof detail.Scene === 'string' && detail.Scene ? detail.Scene : undefined
  const confidence = typeof detail.Confidence === 'number' && Number.isFinite(detail.Confidence) ? detail.Confidence : undefined
  return (
    <Section title="场景分类">
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="secondary" className="font-mono">{scene ?? '未记录场景'}</Badge>
        {scene ? <span className="text-sm text-muted-foreground">{SCENE_CLASS_TEXT[scene.charAt(0)] ?? scene.charAt(0)} 类</span> : null}
      </div>
      <FieldGrid
        rows={[
          ['接收者', sceneLabel(SCENE_TARGET_TEXT, detail.Target) ?? detail.Target],
          ['消息状态', sceneLabel(SCENE_STATE_TEXT, detail.MessageState) ?? detail.MessageState],
          ['控制意图', sceneLabel(CONTROL_INTENT_TEXT, detail.Control) ?? detail.Control],
          ['问题已被解决', resolvedText(detail.AlreadyResolved)],
          ['分类置信度', confidence === undefined ? undefined : `${Math.round(confidence * 100)}%`],
        ]}
      />
    </Section>
  )
}

const SCORE_DIMENSIONS: Array<{ key: keyof typeof SCORE_V2_TEXT; negative?: boolean }> = [
  { key: 'addressing' },
  { key: 'intent' },
  { key: 'context' },
  { key: 'value' },
  { key: 'penalty', negative: true },
]

function ScoreDetail({ detail }: { detail: Record<string, unknown> }) {
  const reasons = Array.isArray(detail.Reasons) ? detail.Reasons.filter((item): item is string => typeof item === 'string') : []
  return (
    <Section title="回复必要性评分">
      <ul className="space-y-2">
        {SCORE_DIMENSIONS.map(({ key, negative }) => {
          const score = scoreNumber(detail[key.charAt(0).toUpperCase() + key.slice(1)])
          return (
            <li key={key} className="rounded-lg border border-border px-3 py-2">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="font-medium">{SCORE_V2_TEXT[key]}</span>
                <span className="font-mono">{score ?? '—'}</span>
              </div>
              {score !== undefined ? (
                <div className="mt-2 h-1.5 overflow-hidden rounded-full bg-muted">
                  <div className={cn('h-full rounded-full', negative ? 'bg-destructive' : 'bg-primary')} style={{ width: `${Math.max(0, Math.min(100, score))}%` }} />
                </div>
              ) : null}
            </li>
          )
        })}
      </ul>
      <p className="text-sm">
        {SCORE_V2_TEXT.total}:<span className="font-mono font-medium">{scoreNumber(detail.Total) ?? '—'}</span>
        <span className="ml-2 text-meta text-muted-foreground">S = A + I + C + V − P，显示各项证据的分值。</span>
      </p>
      {reasons.length > 0 ? (
        <ul className="list-disc space-y-1 pl-5 text-xs leading-relaxed text-muted-foreground">
          {reasons.map(reason => <li key={reason}>{reasonText('', reason)}</li>)}
        </ul>
      ) : null}
    </Section>
  )
}

function SceneRulesDetail({ detail, reasonCode }: { detail: Record<string, unknown>; reasonCode: string }) {
  const ruleId = typeof detail.RuleID === 'string' ? detail.RuleID : ''
  const matched = ruleId !== '' && ruleId !== 'R13'
  return (
    <Section title="强制规则">
      <p className="text-sm leading-relaxed">
        {matched ? `命中强制规则 ${ruleId}，直接给出结论。` : '没有强制规则命中，进入评分。'}
      </p>
      <FieldGrid
        rows={[
          ['规则编号', ruleId || undefined],
          ['规则内容', matched ? HARD_RULE_TEXT[ruleId] : undefined],
          ['控制动作', sceneLabel(CONTROL_TASK_TEXT, detail.TaskAction)],
          ['原因', reasonCode ? reasonText(reasonCode) : undefined],
        ]}
      />
    </Section>
  )
}

const TOPIC_ACTION_TEXT: Record<string, string> = {
  opened: '开启话题',
  reopened: '重新开启',
  waiting: '等待补充材料',
  follow_up: '追问并续期',
  contribution: '有效补充并续期',
  personal_exit: '个人退出',
  close: '结束话题',
}

const TOPIC_SOURCE_TEXT: Record<string, string> = {
  decision: '参与决策',
  quote: '引用消息',
  supplement: '收到约定的补充',
  semantic: '语义归属',
}

function DecisionDetail({ detail, sceneEngine }: { detail: Record<string, unknown>; sceneEngine?: boolean }) {
  const topic = isRecord(detail.Topic) ? detail.Topic : null
  const code = typeof detail.ReasonCode === 'string' ? detail.ReasonCode : ''
  const text = typeof detail.ReasonText === 'string' ? detail.ReasonText : undefined
  return (
    <Section title="最终判定">
      <FieldGrid
        rows={[
          ['决策', typeof detail.Decision === 'string' ? BRANCH_TEXT[detail.Decision] ?? detail.Decision : detail.Decision],
          ['原因', code || text ? reasonText(code, text) : undefined],
          ...(sceneEngine ? [
            ['控制动作', sceneLabel(CONTROL_TASK_TEXT, detail.ControlTask)],
          ] as Array<[string, unknown]> : []),
        ]}
      />
      {topic ? (
        <FieldGrid
          rows={[
            ['话题 ID', topic.ID],
            ['话题变化', TOPIC_ACTION_TEXT[String(topic.Action)] ?? topic.Action],
            ['关联依据', TOPIC_SOURCE_TEXT[String(topic.Source)] ?? topic.Source],
            ['跳过短冷却', topic.CooldownBypassed],
          ]}
        />
      ) : null}
    </Section>
  )
}

function GenericDetail({ detail }: { detail: Record<string, unknown> }) {
  return (
    <Section title="节点明细">
      <FieldGrid rows={Object.entries(detail).map(([key, value]) => [key, value])} />
    </Section>
  )
}

const DIALOGUE_STATES: Record<string, string> = {
  active: '当前发言者有有效交谈',
  no_verified_turn: '无可核实的当前回合',
  evidence_incomplete: '存在候选交谈，证据不足以确认回合',
  history_denied: '未授权读取历史',
}

const DIALOGUE_TURNS: Record<string, string> = {
  general: '普通回复',
  invitation: '已送达邀请',
  clarification: '已请求补充',
}

const DIALOGUE_CONFLICTS: Record<string, string> = {
  subject_conflict: '查询主体与可核验的提及、引用或任务依据不一致',
  unredirected_active_turn: '当前发言者仍在交谈，首判指向他人',
  unanswered_invitation: '当前发言可能回应已送达的邀请或补充请求',
  confirmed_bot_quote: 'QQ 引用已核实为机器人的回复',
  speaker_preference_path: '当前问题可能需要查阅发言者的偏好',
  response_obligation: '首判与已核实的回应义务冲突',
  history_reply_path: '旧版首判的资料查询与回复路径不一致',
}

const DIALOGUE_OBLIGATIONS: Record<string, string> = {
  direct_name: '直接称呼机器人并提出待答问题或请求',
  protocol: '@ 或引用已核实指向机器人，且有待答问题或请求',
  delivered_turn: '延续已送达的交谈，且有待答问题或请求',
  private: '私聊中提出待答问题或请求',
}

const DIALOGUE_OBLIGATION_BLOCKS: Record<string, string> = {
  recipient_redirect: '正文明确改向他人或面向群体',
  reported_speech: '正文是转述',
  closed_or_rhetorical: '正文明确结束交谈或问题已解决',
  rhetorical: '正文属于反问',
  competing_exchange: '存在相竞争的交谈线索',
  ambiguous_protocol: '协议指向不明确',
}

const DIALOGUE_REVIEW_VETOES: Record<string, string> = {
  unverified_recipient: '复核改判收话人，缺少可核验的依据',
  unverified_no_response: '复核判定无需回应，缺少可核验的依据',
  history_path_conflict: '复核路径未满足查阅历史或记忆的需求',
  task_relation_conflict: '复核采用的任务关系与证据不符',
  control_not_allowed: '复核提出的控制动作超出允许范围',
}

const DIALOGUE_DECISION_SOURCES: Record<string, string> = {
  first: '模型首判',
  review: '模型复核',
  evidence: '服务端依据证据修正',
  discarded: '丢弃语义结论后按固定规则处理',
  none: '固定规则降级',
}

const DIALOGUE_BRANCHES: Record<string, string> = {
  not_needed: '没有触发冲突',
  blocked: '复核中断',
  not_supported: '当前通道未提供复核',
  first_skipped: '跳过首判',
  first_unavailable: '首判不可用',
  applied: '复核通过',
  rejected: '复核未通过一致性校验',
  unavailable: '复核调用失败',
  timeout: '复核超时',
  invalid_answer: '复核答案无效',
  unrecorded: '未记录',
}

function DialogueEvidence({ node }: { node: IntentRunNode }) {
  if (node.evidence.length === 0) return null
  return (
    <Section title="获准查看的证据">
      <ul className="space-y-2">
        {node.evidence.map((item, index) => (
          <li key={`${item.kind}-${index}`} className="rounded-md border px-3 py-2 text-sm">
            <span className="mr-2 font-mono text-xs text-muted-foreground">{item.kind}</span>
            <span className="whitespace-pre-wrap break-words">{item.text}</span>
          </li>
        ))}
      </ul>
    </Section>
  )
}

function DialogueJudgment({ value, title, sources, labels }: { labels?: unknown; value: unknown; title: string; sources?: unknown }) {
  if (!isRecord(value)) return null
  const previous = isRecord(value.previous_task_effect) ? value.previous_task_effect : undefined
  const action = typeof value.action === 'string' ? toDialogueAction({
    ...value,
    action: value.action.split('@')[0],
    previous_task_effect: previous?.effect,
  }) : undefined
  return (
    <Section title={title}>
      <FieldGrid rows={[
        ...subjectDiagnosticRows(value, sources, labels),
        ...(action ? dialogueActionRows(action) : [
          ['回合关系', sceneLabel(PARTICIPATION_RELATIONS, value.relation) ?? value.relation],
          ['回复需求', sceneLabel(PARTICIPATION_RESPONSE_NEEDS, value.response_need) ?? value.response_need],
        ] as [string, unknown][]),
        ['回复路径', sceneLabel(PARTICIPATION_REPLY_PATHS, value.reply_path) ?? value.reply_path],
        ['控制意图', sceneLabel(PARTICIPATION_CONTROLS, value.control)],
      ]} />
    </Section>
  )
}

function DialogueDetail({ node, labels }: { node: IntentRunNode; labels?: unknown }) {
  const detail = node.detail
  switch (node.nodeId) {
    case 'preprocess':
      return <PreprocessDetail detail={detail} />
    case 'context':
      return (
        <>
          <Section title="发言者的交谈状态" loose>
            <FieldGrid loose rows={[
              ['会话类型', detail.ConversationKind === 'private' ? '私聊 · 默认与机器人交谈' : detail.ConversationKind === 'group' ? '群聊 · 按发言者分别维护' : undefined],
              ['交谈状态', sceneLabel(DIALOGUE_STATES, detail.ConversationState)],
              ['已送达回合', sceneLabel(DIALOGUE_TURNS, detail.TurnKind)],
              ['期间有他人插话', detail.Interrupted],
              ['已送达回复允许换题', detail.TopicSwitchAllowed],
              ['历史读取', detail.HistoryAllowed],
              ['语义窗口内的历史消息数', detail.DialogueHistoryCount],
            ]} />
          </Section>
          <DialogueEvidence node={node} />
        </>
      )
    case 'classify':
      return (
        <>
          {typeof detail.InputLimit === 'number' && detail.InputLimit > 0 && (
            <FieldGrid rows={[['输入用量（tokens）', detail.InputUsed], ['输入预算（tokens）', detail.InputLimit]]} />
          )}
          <DialogueJudgment labels={labels} value={detail.Judgment} title="模型首判原结论" />
          <DialogueEvidence node={node} />
        </>
      )
    case 'review': {
      const conflicts = Array.isArray(detail.ConflictReasons)
        ? detail.ConflictReasons.filter((reason): reason is string => typeof reason === 'string') : []
      return (
        <>
          {conflicts.length > 0 ? (
            <Section title="触发复核的冲突">
              <ul className="list-disc space-y-1 pl-5 text-sm">
                {conflicts.map(reason => <li key={reason}>{DIALOGUE_CONFLICTS[reason] ?? reason}</li>)}
              </ul>
            </Section>
          ) : null}
          {typeof detail.ConsistencyChecked === 'boolean' && (
            <Section title="一致性校验">
              <FieldGrid rows={[
                ['校验状态', detail.ConsistencyChecked ? '已执行' : '无可用首判'],
                ['复核否决理由', sceneLabel(DIALOGUE_REVIEW_VETOES, detail.ReviewVeto)],
              ]} />
            </Section>
          )}
          {typeof detail.InputLimit === 'number' && detail.InputLimit > 0 && (
            <FieldGrid rows={[['输入用量（tokens）', detail.InputUsed], ['输入预算（tokens）', detail.InputLimit]]} />
          )}
          <DialogueJudgment labels={labels} value={detail.Judgment} title="模型复核原结论" />
          <DialogueEvidence node={node} />
        </>
      )
    }
    case 'rules':
      return (
        <Section title="生效规则">
          <FieldGrid rows={[
            ['规则编号', detail.RuleID || undefined],
            ['控制动作', sceneLabel(CONTROL_TASK_TEXT, detail.TaskAction)],
            ['原因', node.reasonCode ? reasonText(node.reasonCode) : undefined],
          ]} />
        </Section>
      )
    case 'decision': {
      const action = toDialogueAction(detail.DialogueAction)
      const plan = toReplyPlan(detail.ReplyPlan)
      const consistencyRecorded = typeof detail.ConsistencyChecked === 'boolean'
      return (
        <>
          <DecisionDetail detail={detail} sceneEngine />
          {action ? (
            <Section title="最终采用的语义结论">
              <FieldGrid rows={[
                ...subjectDiagnosticRows(detail.Judgment, detail.SubjectSources, labels),
                ...dialogueActionRows(action, !plan),
              ]} />
            </Section>
          ) : <DialogueJudgment labels={labels} value={detail.Judgment} title="最终采用的语义结论" sources={detail.SubjectSources} />}
          {plan && <Section title="回复计划">
            <FieldGrid rows={replyPlanRows(plan)} />
          </Section>}
          <Section title="决策依据与请求">
            {!consistencyRecorded && typeof detail.FinalStage === 'string' && (
              <p className="text-xs text-muted-foreground">此历史记录没有按当前一致性规则校验，无法直接比较。</p>
            )}
            <FieldGrid rows={[
              ['语义裁决来源', sceneLabel(DIALOGUE_DECISION_SOURCES, detail.DecisionSource ?? detail.FinalStage)],
              ['最终动作规则', detail.RuleID || undefined],
              ['回应义务', consistencyRecorded ? sceneLabel(DIALOGUE_OBLIGATIONS, detail.ResponseObligation) ?? '未建立' : undefined],
              ['义务排除依据', sceneLabel(DIALOGUE_OBLIGATION_BLOCKS, detail.ObligationBlock)],
              ['任务衔接', sceneLabel({ same_request: '延续同一请求', new_request: '开启新请求，不继承旧任务材料' }, detail.TaskScope)],
              ['收话人依据', sceneLabel(ADDRESS_REASONS, detail.AddressReason) ?? detail.AddressReason],
              ['降级原因', detail.FailureReason ? reasonText(String(detail.FailureReason)) : undefined],
              ['实际语义请求 / 预算', typeof detail.SemanticRequests === 'number' ? `${detail.SemanticRequests} / ${detail.SemanticLimit ?? '未记录'}` : undefined],
              ['语义请求状态未知', detail.SemanticUnknown],
              ['实际图片模型请求', detail.ImageRequests],
              ['图片请求状态未知', detail.ImageUnknown],
            ]} />
          </Section>
          <DialogueEvidence node={node} />
        </>
      )
    }
    default:
      return null
  }
}

function NodeRunBody({
  node,
  runNode,
  run,
  contextSheet,
  sceneEngine,
}: {
  node?: IntentFlowNode
  runNode: IntentRunNode
  run?: IntentRun
  contextSheet: boolean
  sceneEngine?: boolean
}) {
  const dialogueFlow = run?.flowVersion === 'intent-flow-v3'
  const rulesNode = runNode.nodeId === 'rules' || node?.kind === 'rules'
  const summary = runNode.reasonCode && runNode.summary ? reasonText(runNode.reasonCode, runNode.summary) : runNode.summary
  const reason = runNode.reasonCode ? reasonText(runNode.reasonCode) : undefined
  const conclusionRows: Array<[string, unknown]> = [
    ['状态', runNode.branch === 'live_interrupted' ? '中断' : runNode.branch === 'live_unknown' ? '结果未知' : runNode.branch === 'live_started' ? '进行中' : STATUS_META[runNode.status].label],
    ['版本', `v${runNode.version}`],
    ['分支', (dialogueFlow ? DIALOGUE_BRANCHES[runNode.branch] : undefined) ?? BRANCH_TEXT[runNode.branch] ?? runNode.branch],
    ['原因', !rulesNode && reason !== summary ? reason : undefined],
    ['耗时', dialogueFlow && runNode.status === 'skipped' ? undefined
      : dialogueFlow && !['classify', 'review'].includes(runNode.nodeId) ? undefined
        : runNode.nodeId === 'semantic' && runNode.status === 'unknown' ? '未知' : `${runNode.durationMs} ms`],
  ]
  const conclusion = (
    <Section title="节点结论" loose={contextSheet}>
      <p className="text-sm leading-relaxed">{summary || '未记录节点摘要。'}</p>
      <FieldGrid rows={conclusionRows} loose={contextSheet} />
    </Section>
  )
  const detail = dialogueFlow ? <DialogueDetail node={runNode} labels={decisionSubjectLabels(run)} /> : runNode.nodeId === 'policy' || node?.kind === 'policy'
    ? <PolicyDetail detail={runNode.detail} />
    : runNode.nodeId === 'preprocess' || node?.kind === 'preprocess'
      ? <PreprocessDetail detail={runNode.detail} />
      : runNode.nodeId === 'classify' || node?.kind === 'classify'
        ? <ClassifyDetail detail={runNode.detail} />
        : rulesNode
          ? sceneEngine
            ? <SceneRulesDetail detail={runNode.detail} reasonCode={runNode.reasonCode} />
            : <>
              <RuleDetail detail={runNode.detail} reasonCode={runNode.reasonCode} />
              {(run && run.decisionId > 0) || Array.isArray(runNode.detail.RuleEvents) ? <Section title="冷却判定"><CooldownNodeEvidence detail={runNode.detail} /></Section> : null}
            </>
          : runNode.nodeId === 'score' || node?.kind === 'score'
            ? <ScoreDetail detail={runNode.detail} />
            : runNode.nodeId === 'semantic' || node?.kind === 'semantic'
              ? <SemanticDetail detail={runNode.detail} reasonCode={run?.summary.reasonCode ?? ''} />
              : runNode.nodeId === 'decision' || node?.kind === 'decision'
                ? <DecisionDetail detail={runNode.detail} sceneEngine={sceneEngine} />
                : runNode.nodeId === 'context' || node?.kind === 'context'
                  ? null
                  : <GenericDetail detail={runNode.detail} />
  if (contextSheet) {
    return (
      <div className="grid items-start gap-5">
        <ContextMessages detail={runNode.detail} dialogue={dialogueFlow} />
        <div className="min-w-0">
          {conclusion}
          {dialogueFlow ? detail : (
            <Section title="输入授权与引用上下文" loose>
              <FieldGrid rows={contextAuthRows(runNode.detail)} loose />
            </Section>
          )}
        </div>
      </div>
    )
  }
  return (
    <>
      {conclusion}
      {detail}
    </>
  )
}

export function FlowNodeDetail({
  open,
  onOpenChange,
  node,
  runNode,
  run,
  sceneEngine = false,
  showSnapshotStatus = true,
  onCloseAutoFocus,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  node?: IntentFlowNode
  runNode?: IntentRunNode
  run?: IntentRun
  /** True when the run belongs to the scene engine; selects the v2 node panels.
   * 运行属于场景引擎时为 true；用于选择 v2 节点明细面板。 */
  sceneEngine?: boolean
  showSnapshotStatus?: boolean
  onCloseAutoFocus?: (event: Event) => void
}) {
  const status = runNode?.status ?? 'unknown'
  const snapshotWarning = showSnapshotStatus && run ? SNAPSHOT_WARNING[run.snapshotStatus] : ''
  const contextSheet = node?.kind === 'context' || runNode?.nodeId === 'context'
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" onCloseAutoFocus={onCloseAutoFocus} className="w-full overflow-y-auto bg-background p-4 sm:max-w-2xl sm:p-6">
        <div className="border-b border-border pb-5 pr-10">
          <div className="flex flex-wrap items-center gap-2">
            <SheetTitle className="text-lg font-semibold">{node?.title ?? '节点详情'}</SheetTitle>
            {runNode ? <StatusBadge status={status} /> : <Badge variant="outline">未记录</Badge>}
          </div>
          <SheetDescription className="mt-2 leading-relaxed">
            {node?.description || '该节点未在当前流程定义中登记。'}
          </SheetDescription>
          <p className="mt-2 font-mono text-xs text-muted-foreground">
            {node?.nodeId ?? runNode?.nodeId ?? '—'} · {run?.flowVersion ?? '—'}
          </p>
        </div>
        <div className="mt-5 space-y-5">
          {snapshotWarning ? (
            <p role="status" className="flex items-start gap-2 rounded-md border border-warning/30 bg-warning/10 px-3 py-2 text-xs leading-relaxed text-warning">
              <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
              <span>{snapshotWarning}</span>
            </p>
          ) : null}
          {runNode ? (
            <NodeRunBody
              node={node}
              runNode={runNode}
              run={run}
              contextSheet={contextSheet}
              sceneEngine={sceneEngine || node?.kind === 'preprocess' || node?.kind === 'classify' || node?.kind === 'score'}
            />
          ) : (
            <Section title="历史记录">
              <p className="text-sm leading-relaxed text-muted-foreground">{snapshotWarning || '该节点没有可展示的运行结果。'}</p>
            </Section>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}

export { STATUS_LABELS }
