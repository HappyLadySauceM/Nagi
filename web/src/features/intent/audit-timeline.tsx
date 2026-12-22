import { useQuery } from '@tanstack/react-query'
import { apiRequest } from '../../lib/api/client'
import { asArray, asRecord, isRecord, readNumber, readOptionalString, readString } from '../../lib/api/adapters/guard'
import { formatDateTime } from '../../lib/format'
import { FeedbackState } from '../../components/feedback-state'
import { SUBJECT_CATEGORIES, SUBJECT_EVIDENCE, subjectAliasLabel, subjectCodeLabel } from './flow/reason-text'

const endpoint = '/api/v1/audit/runs'

const statuses: Record<string, string> = {
  running: '运行中', started: '已开始', succeeded: '成功', done: '已完成',
  failed: '失败', unknown: '待核查', skipped: '跳过', blocked: '已拦截',
}
const stages: Record<string, string> = {
  'memory.topics': '语义话题召回', 'worker.process': '任务执行', 'intent.decision': '参与决策', 'agent.context': '准备上下文与媒体', 'agent.generation': '生成回复',
  'agent.material_use': '送达后的取材记录', 'tool.execute': '调用工具', 'outbound.deliver': '尝试投递到 QQ',
  'media.voice.transcribe': '转写语音', 'media.voice.synthesize': '合成语音',
}

const recallOutcomes: Record<string, string> = {
  direct_after_timeout: '语义超时，已核实直接证据', direct_after_failure: '降级命中', interrupted: '流式响应中断', canceled: '已取消', matched: '已命中', empty: '无候选', no_match: '无匹配', timeout: '召回超时', unavailable: '召回服务不可用',
  denied: '敏感内容已跳过', invalid: '结果无效', stale: '来源失效', truncated: '模型输出达到上限', budget: '输入预算不足', ambiguous: '人物不明确',
}

const routeNames: Record<string, string> = {
  quote: '直接引用', person: '人物', continuation: '追问', literal: '原文词项',
  concept: '语义扩展', session: '当前会话', relation: '多人互动',
}

const recallFailures: Record<string, string> = {
  build_timeout: '构建上下文超时', first_timeout: '等待首个有效片段超时',
  idle_timeout: '片段间空闲超时', total_timeout: '召回总预算耗尽',
  model_timeout: '模型请求超时', interrupted: '流式响应中断',
  canceled: '请求取消', truncated: '输出被截断', invalid: '结果校验失败',
}

const recallSteps: Record<string, string> = {
  identity: '人物核实', retrieve: '检索与取证', sort: '候选排序',
  prompt: '提示词组装', build: '构建合计', request: '发起请求（距开始）',
  first: '首个有效片段', reason: '首个推理片段', text: '首个正文片段',
  stream: '流结束', restore: '证据复核',
}

function RecallTiming({ data }: { data: Record<string, unknown> }) {
  const times = data.timings
  if (!isRecord(times)) return null
  const failure = recallFailures[String(data.failure)]
  const fallback = data.fallback === 'person_entity' ? '人物与明确实体' : routeNames[String(data.fallback)]
  const span = (start: string, end: string) =>
    typeof times[start] === 'number' && typeof times[end] === 'number'
      ? (Number(times[end]) - Number(times[start])) + ' ms'
      : '未报告'
  return <div className="space-y-2 border-t pt-2 text-xs">
    {failure && <p className="text-amber-500">{failure} · {fallback && Number(data.hits) > 0 ? '降级依据为' + fallback : '未采用降级证据'}</p>}
    <p className="text-muted-foreground">首片段与流结束均从发起模型请求时计时</p>
    <dl className="grid grid-cols-2 gap-2 lg:grid-cols-3">
      {Object.entries(recallSteps).map(([key, title]) => typeof times[key] === 'number' &&
        <div key={key} className="flex flex-wrap justify-between gap-1 rounded bg-muted/50 p-2">
          <dt>{title}</dt><dd className="font-mono tabular-nums">{Number(times[key])} ms</dd>
        </div>)}
    </dl>
    {typeof times.stream === 'number' && <>
      <p>可见推理跨度 {span('reason', 'lastReason')} · 正文跨度 {span('text', 'lastText')}</p>
      <p>输入 {Number(data.inputTokens) || '未报告'} · 输出 {Number(data.outputTokens) || '未报告'} · 推理 {Number(data.reasoningTokens) || '未报告'} Tokens</p>
    </>}
  </div>
}

const imageStates: Record<string, string> = {
  deferred_to_reply: '意图阶段跳过看图，回复时按需识别',
  described: '已生成图片说明', image_unavailable: '图片不可用，未取得说明',
  request_failed: '图片说明请求失败', not_configured: '未配置可用的图片说明模型',
}

function metric(value: unknown, unit = '') {
  return typeof value === 'number' && Number.isFinite(value) ? value + unit : '未记录'
}

function TopicRecall({ data }: { data: Record<string, unknown> }) {
  const sources = Array.isArray(data.sources) ? data.sources.filter(isRecord) : []
  return <section className="space-y-2 rounded-lg border bg-muted/20 p-3 text-sm">
    <h4 className="font-medium">语义话题召回 · {recallOutcomes[String(data.outcome)] ?? '未记录'}</h4>
    <p>{data.phase === 'intent' ? '意图判断前' : data.phase === 'explore' ? '主动补查 · 第 ' + metric(data.round) + ' 轮' : data.phase === 'reply' ? '回复生成前' : '阶段未记录'} · {metric(data.ms, ' ms')} · 候选 {metric(data.candidates)} · 命中 {metric(data.hits)}</p>
    <p className="text-muted-foreground">{String(data.model ?? '')} · {data.tokens ? String(data.tokens) + ' Tokens' : '用量未返回'}</p>
    <RecallTiming data={data} />
    {isRecord(data.routes) && <div className="space-y-2 border-t pt-2">
      <div className="flex flex-wrap gap-2">
        {Object.entries(data.routes).map(([name, count]) => <span key={name} className="rounded-md border px-2 py-1 tabular-nums">
          {routeNames[name] ?? name} {Number(count)}
        </span>)}
      </div>
      <p>候选输入估算 {tokens(Number(data.used))} / {tokens(Number(data.budget))} Tokens · 各路命中可重叠</p>
      <p className="text-muted-foreground">人物不符 {Number(data.excluded)} 个话题 · 无效来源 {Number(data.filtered)} 条 · 预算或证据不足 {Math.max(0, Number(data.pool) - Number(data.candidates))} 个话题</p>
    </div>}
    {Array.from(new Set(sources.map(s => s.Root))).map(root => <details key={String(root)}>
      <summary className="cursor-pointer">话题 #{String(root)} · 查看来源</summary>
      {sources.filter(s => s.Root === root).map(s => <p key={String(s.ID)} className="mt-1 break-all">#{String(s.ID)} · {String(s.Speaker)} · {String(s.Text)}</p>)}
    </details>)}
    {Number(data.hits) > 0 && !sources.length && <p>当前无法查看来源</p>}
  </section>
}

const memoryOutcomes: Record<string, string> = {
  authorization_denied: '未获授权', unavailable: '不可用', subject_unresolved: '未确认查询主体',
  lookup_failed: '查询失败', no_usable_evidence: '没有可用资料', matched: '找到可用资料',
}

const evidenceKinds: Record<string, string> = {
  fact: '事实', self_report: '本人陈述', observation: '观察', inference: '推测', unspecified: '未标明种类',
}

type Artifact = { id: string; kind: string; status: string; contentType: string }

function tokens(value: number) {
  if (value === 1048576) return '1M'
  return value > 0 && value % 1024 === 0 ? `${value / 1024}K` : value.toLocaleString('zh-CN')
}

function budgetDetails(stage: string, output: Record<string, unknown>) {
  const { context_requested: requested, context_window: window, input_budget: limit, peak_input: peak, input_usage: usage } = output
  if (stage === 'agent.context' && typeof output.summary_tokens === 'number' && output.summary_tokens > 0) {
    return `已使用话题摘要 · ${tokens(output.summary_tokens)} tokens · 第 ${Number(output.summary_revision)} 版`
  }
  if (stage !== 'agent.generation' || typeof window !== 'number' || window <= 0 || typeof limit !== 'number' || typeof peak !== 'number') return ''
  const capped = typeof requested === 'number' && requested > window ? `（设置 ${tokens(requested)}，受模型窗口或默认上限限制）` : ''
  const method = output.meter_method === 'conservative-estimate' ? '保守估算' : '分词估算'
  const billed = typeof usage === 'number' && usage > 0 ? `模型返回累计输入 ${tokens(usage)}` : '模型未返回用量'
  return `有效窗口 ${tokens(window)}${capped} · 单次输入上限 ${tokens(limit)} · 峰值${method} ${tokens(peak)} · ${billed} tokens`
}

function eventMetadata(raw: unknown): Record<string, unknown> {
  // Audit payloads are JSON bytes encoded as base64 by the API.
  // 审计接口用 base64 编码 JSON 字节。
  if (typeof raw !== 'string' || raw === '') return {}
  try {
    const json = new TextDecoder().decode(Uint8Array.from(atob(raw), character => character.charCodeAt(0)))
    const value: unknown = JSON.parse(json)
    return asRecord(value, endpoint, 'event metadata')
  } catch {
    return {}
  }
}

const subjectSources: Readonly<Record<string, string>> = {
  speaker: '发言人记忆', same_group_member: '个人共享记忆', group: '群聊记忆', unresolved: '主体待确认',
}

const subjectOutcomes: Readonly<Record<string, string>> = {
  not_queried: '未查询', authorization_denied: '无权读取', no_match: '无命中',
  unverified_subject: '未核验', matched: '已命中', lookup_failed: '查询失败',
}

type SubjectMaterial = {
  alias?: string
  subject: string
  source: string
  outcome: string
  category?: string
  evidence?: string
  counts: string
  adopted: number
  literalReuse: number
}

function subjectMaterials(raw: unknown, confirmed: boolean, retained: boolean): SubjectMaterial[] | undefined {
  if (!Array.isArray(raw)) return undefined
  return raw.filter(isRecord).flatMap(item => {
    const source = subjectCodeLabel(subjectSources, item.source)
    if (!source) return []
    const alias = retained && item.source === 'speaker' ? 'speaker'
      : retained && item.source === 'same_group_member' && typeof item.alias === 'string' ? item.alias : undefined
    const subject = item.source === 'speaker' ? '当前发言人'
      : item.source === 'group' ? '当前群'
        : item.source === 'unresolved' ? '待确认主体' : '同群成员'
    const outcome = item.source === 'unresolved' ? '主体不清'
      : !retained && item.outcome === 'matched' ? '未核验'
        : subjectCodeLabel(subjectOutcomes, item.outcome) ?? (item.queried === false ? '未查询' : '状态未记录')
    return [{
      alias,
      subject,
      source,
      outcome,
      category: subjectCodeLabel(SUBJECT_CATEGORIES, item.category),
      evidence: subjectCodeLabel(SUBJECT_EVIDENCE, item.evidence_kind),
      counts: retained ? [['本人自述', item.self_report_count], ['阶段进度', item.progress_count], ['经历', item.episode_count]]
        .flatMap(([label, count]) => typeof count === 'number' && count > 0 ? [label + ' ' + count] : []).join(' · ') : '',
      adopted: retained && typeof item.adopted === 'number' && Number.isSafeInteger(item.adopted) && item.adopted > 0 ? item.adopted : 0,
      literalReuse: retained && confirmed && typeof item.literal_reuse === 'number' && Number.isSafeInteger(item.literal_reuse) && item.literal_reuse > 0
        ? item.literal_reuse : 0,
    }]
  })
}

function SubjectMaterials({ materials, confirmed, labels }: { labels?: unknown; materials: SubjectMaterial[]; confirmed: boolean }) {
  if (materials.length === 0) return <p className="text-muted-foreground">本次没有按人取材。</p>
  return <div className="space-y-2">
    <h4 className="font-medium">{confirmed ? '送达后核对取材' : '按人取材'}</h4>
    <ul className="grid gap-2 sm:grid-cols-2">
      {materials.map((material, index) => (
        <li key={`${material.subject}-${material.source}-${index}`} className="space-y-1 rounded-md border px-3 py-2">
          <div className="flex flex-wrap items-center justify-between gap-1">
            <span className="font-medium">{subjectAliasLabel(material.alias, labels) ?? material.subject}</span>
            <span>{material.outcome}</span>
          </div>
          <p className="break-words text-xs text-muted-foreground">
            {[material.source, material.category, material.evidence].filter(Boolean).join(' · ')}
          </p>
          {!confirmed && material.counts && <p>{material.counts}</p>}
          {!confirmed && material.adopted > 0 && <p>实际提供 {material.adopted} 条</p>}
          {confirmed && material.adopted > 0 && <p>字面复用 {material.literalReuse} 条</p>}
        </li>
      ))}
    </ul>
  </div>
}

type EvidenceEvent = {
  historyRequested: boolean
  historyAllowed: boolean
  evidenceRetained: boolean
  memoryReads: Record<string, unknown>[]
  answerEvidenceSupport: boolean
  subjectMaterials?: SubjectMaterial[]
  materialUseConfirmed: boolean
}

function renderEvidence(event: EvidenceEvent, labels?: unknown) {
  return <>
      {event.historyRequested && <p>聊天历史查询 · {event.historyAllowed ? '获准读取' : '当前不可查看'}</p>}
      {event.memoryReads.map(read => {
          const label = read.need === 'personal_memory' ? '个人记忆' : '群聊记忆'
          const outcome = typeof read.outcome === 'string' ? memoryOutcomes[read.outcome] : undefined
          const strengths = Array.isArray(read.evidence_strength)
            ? read.evidence_strength.flatMap(value => typeof value === 'string' && evidenceKinds[value] ? [evidenceKinds[value]] : []) : []
          return <p key={label}>{label} · {read.allowed === true ? '获准读取' : '未获授权'} · {read.queried ? '已查询' : '未查询'}
          {outcome && ` · ${outcome}`}
          {read.queried === true && event.evidenceRetained && ` · 命中 ${typeof read.hits === 'number' ? read.hits : 0} 条，匹配主体 ${typeof read.subject_hits === 'number' ? read.subject_hits : 0} 条，送入生成 ${typeof read.usable === 'number' ? read.usable : 0} 条`}
          {read.queried === true && !event.evidenceRetained && ' · 依据已脱敏'}
            {strengths.length > 0 && ` · 依据类型 ${strengths.join('、')}`}
          </p>
        })}
      {event.subjectMaterials && <SubjectMaterials labels={labels} materials={event.subjectMaterials} confirmed={event.materialUseConfirmed} />}
      {event.answerEvidenceSupport && <p>回复是否受到证据支持 · 未核验</p>}
  </>
}

export function AuditTimeline({ botId, jobId, decisionRunId, labels, evidenceOnly = false }: {
  botId: number; jobId: number; decisionRunId?: string; labels?: unknown; evidenceOnly?: boolean
}) {
  const query = useQuery({
    queryKey: ['audit', 'runs', botId, jobId],
    queryFn: async ({ signal }) => {
      const page = asRecord(await apiRequest(`${endpoint}?bot_id=${botId}&job_id=${jobId}`, { signal }), endpoint, 'page')
      const runs = asArray(page.items, endpoint, 'items')
      return Promise.all(runs.map(async value => {
        const summary = asRecord(value, endpoint, 'run')
        const id = readString(summary, 'ID', endpoint)
        const run = asRecord(await apiRequest(`${endpoint}/${encodeURIComponent(id)}`, { signal }), endpoint, 'run')
        return {
          id, status: readString(run, 'Status', endpoint), error: readString(run, 'ErrorCode', endpoint, ''),
          traceId: readString(run, 'TraceID', endpoint, ''), version: readNumber(run, 'ConfigVersion', endpoint, 0),
          events: asArray(run.Events ?? [], endpoint, 'Events').map(raw => {
            const event = asRecord(raw, endpoint, 'event')
            const output = eventMetadata(event.Output)
            const input = eventMetadata(event.Input)
            const stage = readString(event, 'Stage', endpoint)
            const status = readString(event, 'Status', endpoint)
            const materialUseConfirmed = stage === 'agent.material_use' && status === 'succeeded'
            const evidenceRetained = output.evidence_retained !== false
            const materials = stage === 'agent.context' || materialUseConfirmed
              ? subjectMaterials(output.subject_materials, materialUseConfirmed, evidenceRetained) : undefined
            const startedAt = readOptionalString(event, 'StartedAt', endpoint)
            const finishedAt = readOptionalString(event, 'FinishedAt', endpoint)
            const elapsed = startedAt && finishedAt ? Date.parse(finishedAt) - Date.parse(startedAt) : NaN
            return {
              imageState: stage === 'intent.decision' && isRecord(output.decision) ? imageStates[String(output.decision.ImageStatus)] : undefined,
              topics: stage === 'memory.topics' ? output : undefined,
              id: readString(event, 'ID', endpoint), stage,
              status, error: readString(event, 'ErrorCode', endpoint, ''),
              startedAt, durationMs: Number.isFinite(elapsed) && elapsed >= 0 ? elapsed : undefined,
              decisionRunId: typeof output.decision === 'object' && output.decision !== null && 'RunID' in output.decision && typeof output.decision.RunID === 'string' ? output.decision.RunID : '',
              budget: budgetDetails(stage, output),
              historyIds: Array.isArray(output.history_message_ids) ? output.history_message_ids.filter((id): id is number => typeof id === 'number') : [],
              historyRequested: output.history_requested === true,
              historyAllowed: output.history_allowed === true,
              evidenceRetained,
              memoryReads: Array.isArray(output.memory_reads) ? output.memory_reads.filter(isRecord) : [],
              answerEvidenceSupport: output.answer_evidence_support === 'not_evaluated',
              subjectMaterials: materials,
              materialUseConfirmed,
              model: typeof output.model === 'string' ? output.model : '',
              tool: typeof input.tool === 'string' ? input.tool : '',
              inputUsage: typeof output.input_usage === 'number' ? output.input_usage : undefined,
              outputUsage: typeof output.output_usage === 'number' ? output.output_usage : undefined,
            }
          }),
          artifacts: asArray(run.Artifacts ?? [], endpoint, 'Artifacts').map(raw => {
            const artifact = asRecord(raw, endpoint, 'artifact')
            return {
              id: readString(artifact, 'ID', endpoint), kind: readString(artifact, 'Kind', endpoint),
              status: readString(artifact, 'Status', endpoint), contentType: readString(artifact, 'ContentType', endpoint),
            }
          }),
        }
      }))
    },
  })
  if (query.isError) return <FeedbackState variant="error" title="读取运行审计失败" error={query.error} onRetry={() => void query.refetch()} />
  if (query.isLoading) return <p role="status">正在读取运行审计…</p>
  if (evidenceOnly) {
    const events = (query.data ?? [])
      .filter(run => !decisionRunId || run.events.some(event => event.decisionRunId === decisionRunId))
      .flatMap(run => run.events)
      .filter(event => event.imageState || event.topics || event.budget || event.historyIds.length || event.historyRequested || event.memoryReads.length > 0 || event.answerEvidenceSupport || event.subjectMaterials)
    const hasSubjectMaterials = events.some(event => event.subjectMaterials)
    return <section aria-label="回复取材记录" className="space-y-2 rounded-lg border p-4 text-sm">
      <h3 className="font-semibold">回复取材记录</h3>
      {!hasSubjectMaterials && <p className="text-muted-foreground">此记录未保存按人取材状态。</p>}
      {events.map(event => <div className="space-y-2" key={event.id}>
        {event.imageState && <p>意图图片 · {event.imageState}</p>}
        {event.topics && <TopicRecall data={event.topics} />}
        {event.budget && <p className="text-muted-foreground">{event.budget}</p>}
        {event.historyIds.length > 0 && <details>
          <summary className="cursor-pointer">历史消息来源</summary>
          <p className="break-all text-muted-foreground">{event.historyIds.join('、')}</p>
        </details>}
        {renderEvidence(event, labels)}
      </div>)}
    </section>
  }
  return <section className="mt-5 space-y-3" aria-label="回复执行记录">
    <h3 className="font-semibold">回复执行记录</h3>
    <p className="text-sm text-muted-foreground">同一入站消息可以有多次执行。QQ 回执汇总于下方的任务投递记录。</p>
    {query.data?.length === 0 ? <p className="text-sm text-muted-foreground">此任务没有回复执行记录记录，历史任务不会补造记录。</p> : query.data?.map(run => <article key={run.id} className="space-y-2 rounded-lg border p-3 text-sm">
      <p>{statuses[run.status] ?? run.status} · 配置修订 {run.version}
        {decisionRunId && (run.events.some(event => event.decisionRunId === decisionRunId)
          ? ' · 当前选中决策所属批次'
          : ' · 同一入站消息的执行批次')}
      </p>
      <p className="break-all font-mono text-xs">运行：{run.id}</p>
      {run.traceId && <p className="break-all font-mono text-xs">Trace：{run.traceId}</p>}
      {run.error && <p role="alert">原因：{run.error}</p>}
      <ol className="space-y-2">{run.events.map(event => <li key={event.id} className="rounded-md border p-2">
        <p>{stages[event.stage] ?? event.stage} · {statuses[event.status] ?? event.status}{event.error ? ` · ${event.error}` : ''}</p>
        {event.startedAt && <time className="text-xs text-muted-foreground" dateTime={event.startedAt}>{formatDateTime(event.startedAt)}</time>}
        {event.durationMs !== undefined && <span className="text-xs text-muted-foreground"> · {event.durationMs} ms</span>}
        {event.topics && <TopicRecall data={event.topics} />}
        {event.stage === 'agent.generation' && (event.model || event.inputUsage !== undefined || event.outputUsage !== undefined) &&
          <p>{[event.model, event.inputUsage === undefined ? '' : `输入 ${event.inputUsage} token`, event.outputUsage === undefined ? '' : `输出 ${event.outputUsage} token`].filter(Boolean).join(' · ')}</p>}
        {event.stage === 'agent.context' && event.historyIds.length > 0 && <p>历史消息 ID {event.historyIds.join('、')}</p>}
        {renderEvidence(event)}
        {event.stage === 'tool.execute'  && event.tool && <p>{event.tool}</p>}
      </li>)}</ol>
      {run.artifacts.length > 0 ? <section className="space-y-2 border-t pt-3" aria-label="审计媒体回放">
        <h4 className="font-medium">媒体回放</h4>
        <p className="text-xs text-muted-foreground">链接按需签发，有效期为 5 分钟；媒体到期后仍保留处理记录。</p>
        <div className="grid gap-3 sm:grid-cols-2">{run.artifacts.map(artifact => <ArtifactReplay key={artifact.id} artifact={artifact} />)}</div>
      </section> : null}
    </article>)}
  </section>
}

function ArtifactReplay({ artifact }: { artifact: Artifact }) {
  const query = useQuery({
    queryKey: ['audit', 'artifact', artifact.id],
    enabled: artifact.status === 'uploaded',
    refetchOnMount: 'always',
    queryFn: async ({ signal }) => {
      const value = asRecord(await apiRequest(`/api/v1/audit/artifacts/${encodeURIComponent(artifact.id)}`, { signal }), endpoint, 'artifact replay')
      return readString(value, 'url', endpoint, '')
    },
  })
  const title = artifact.kind || artifact.contentType || '媒体'
  if (artifact.status !== 'uploaded') return <div className="rounded-md border p-3 text-xs text-muted-foreground">{title} · {artifact.status === 'expired' ? '已过期' : artifact.status === 'redacted' ? '已脱敏' : artifact.status === 'failed' ? '归档失败' : '等待归档'}</div>
  if (query.isLoading) return <div className="rounded-md border p-3 text-xs text-muted-foreground">{title} · 正在签发回放链接…</div>
  if (query.isError || !query.data) return <div className="rounded-md border p-3 text-xs text-muted-foreground">{title} · 回放链接暂不可用</div>
  return <figure className="rounded-md border p-3">
    <figcaption className="mb-2 truncate text-xs text-muted-foreground">{title}</figcaption>
    {artifact.contentType.startsWith('image/')
      ? <img className="max-h-64 w-full rounded object-contain" src={query.data} alt={title} loading="lazy" referrerPolicy="no-referrer" />
      : <audio className="w-full" controls preload="metadata" src={query.data}>浏览器不支持音频回放。</audio>}
  </figure>
}
