import type { IntentRun, IntentRunNode, IntentRunEdge } from '../../lib/api/contracts'
import { reasonText } from './flow/reason-text'
import { apiRequest } from '../../lib/api/client'
import { asArray, asRecord, contractError, readNumber, readOptionalNumber, readString } from '../../lib/api/adapters/guard'

export const RUN_SNAPSHOT = '/api/v1/intent/decision-runs/snapshot'
export const RUN_STREAM = '/api/v1/intent/decision-runs/stream'

export type RunEvent = ReturnType<typeof readEvent>
export type RunRow = ReturnType<typeof readRow>

function readEvent(raw: unknown) {
  const event = asRecord(raw, RUN_STREAM, 'event')
  const data = asRecord(event.Data, RUN_STREAM, 'event metadata')
  const sequence = readNumber(event, 'Sequence', RUN_STREAM)
  if (!Number.isSafeInteger(sequence) || sequence < 1) throw contractError(RUN_STREAM, '无效的步骤序号')
  return {
    runId: readString(event, 'RunID', RUN_STREAM),
    conversationId: readString(event, 'ConversationID', RUN_STREAM),
    startedAt: readString(event, 'StartedAt', RUN_STREAM),
    at: readString(event, 'At', RUN_STREAM),
    sequence,
    kind: readString(event, 'Kind', RUN_STREAM),
    state: readString(data, 'State', RUN_STREAM, ''),
    decisionId: readNumber(data, 'DecisionID', RUN_STREAM, 0),
    decision: readString(data, 'Decision', RUN_STREAM, ''),
    reason: readString(data, 'ReasonCode', RUN_STREAM, ''),
    branch: readString(data, 'Branch', RUN_STREAM, ''),
    ruleId: readString(data, 'RuleID', RUN_STREAM, ''),
    elapsed: readOptionalNumber(data, 'ElapsedMS', RUN_STREAM),
    threshold: readOptionalNumber(data, 'ThresholdMS', RUN_STREAM),
    latency: readOptionalNumber(data, 'LatencyMS', RUN_STREAM),
  }
}

function readRow(raw: unknown) {
  const row = asRecord(raw, RUN_SNAPSHOT, 'run')
  const events = asArray(row.Events ?? [], RUN_SNAPSHOT, 'Events').map(readEvent)
  const end = events.find(event => event.kind === 'end')
  return {
    runId: readString(row, 'RunID', RUN_SNAPSHOT),
    conversationId: readString(row, 'ConversationID', RUN_SNAPSHOT),
    decisionId: readNumber(row, 'DecisionID', RUN_SNAPSHOT),
    startedAt: readString(row, 'StartedAt', RUN_SNAPSHOT),
    state: readString(row, 'State', RUN_SNAPSHOT),
    decision: readString(row, 'Decision', RUN_SNAPSHOT),
    reason: end?.reason || readString(row, 'ReasonCode', RUN_SNAPSHOT),
    events,
  }
}

function readLease(row: Record<string, unknown>, endpoint: string) {
  const lease = readNumber(row, 'LeaseMS', endpoint)
  if (lease <= 0 || lease > 10_000) throw contractError(endpoint, '无效的授权租期')
  return lease
}

export async function loadRunSnapshot(botId: number, signal: AbortSignal, before?: string, selected?: string) {
  const params = new URLSearchParams({ bot_id: String(botId) })
  if (before) params.set('before', before)
  else if (selected) params.set('selected', selected)
  const page = asRecord(await apiRequest(`${RUN_SNAPSHOT}?${params}`, { signal }), RUN_SNAPSHOT, 'snapshot')
  return {
    rows: asArray(page.Rows, RUN_SNAPSHOT, 'Rows').map(readRow),
    cursor: readString(page, 'Cursor', RUN_SNAPSHOT),
    next: readString(page, 'Next', RUN_SNAPSHOT),
    lease: readLease(page, RUN_SNAPSHOT),
  }
}

export function readRunBatch(data: string) {
  const batch = asRecord(JSON.parse(data), RUN_STREAM, 'batch')
  return { events: asArray(batch.Events, RUN_STREAM, 'Events').map(readEvent), lease: readLease(batch, RUN_STREAM) }
}

export function rowKey(row: RunRow) {
  return row.runId ? `r:${row.runId}` : `d:${row.decisionId}`
}

export function compareRunRows(a: RunRow, b: RunRow) {
  return Date.parse(b.startedAt) - Date.parse(a.startedAt) || rowKey(b).localeCompare(rowKey(a))
}

const branches: Record<string, string> = {
  blocked: '直接拦截', deferred: '候选话题暂缓', bypassed: '合格续接，绕过冷却', restored: '恢复冷却并拦截',
  equal: '间隔等于阈值，放行', disabled: '冷却已关闭', input_missing: '间隔输入不可用', passed: '间隔超过阈值，放行',
  not_executed: '冷却未执行', not_revisited: '其他规则结束判定，冷却未恢复',
  decision_persistence_failed: '决策记录写入失败', decision_failed: '判断失败', decision_cancelled: '判断取消',
  claim_lost: '任务领取已失效', semantic_result_unknown: '中断，语义结果未知',
}

export function runReasonText(reason: string) {
  return branches[reason] ?? reasonText(reason)
}

export function mergeRunRows(rows: RunRow[], incoming: RunRow[]) {
  const byKey = new Map(rows.map(row => [rowKey(row), row]))
  for (const row of incoming) {
    const key = rowKey(row)
    const previous = byKey.get(key)
    if (!previous) {
      byKey.set(key, row)
      continue
    }
    const stages = new Map(row.events.map(event => [event.sequence, event]))
    for (const event of previous.events) stages.set(event.sequence, event)
    const events = [...stages.values()].sort((a, b) => a.sequence - b.sequence)
    const end = events.find(event => event.kind === 'end')
    const authoritative = previous.state !== 'running' ? previous : row
    byKey.set(key, {
      ...authoritative, events,
      state: end?.state || authoritative.state,
      decisionId: end?.decisionId || authoritative.decisionId || row.decisionId,
      decision: end?.decision || authoritative.decision || row.decision,
      reason: end?.reason || authoritative.reason || row.reason,
    })
  }
  return [...byKey.values()].sort(compareRunRows)
}

export function mergeRunEvents(rows: RunRow[], events: RunEvent[]) {
  if (!events.length) return rows
  const byKey = new Map(rows.map(row => [rowKey(row), row]))
  for (const event of events) {
    const key = `r:${event.runId}`
    const old = byKey.get(key)
    if (old?.events.some(item => item.sequence === event.sequence)) continue
    const ordered = [...(old?.events ?? []), event].sort((a, b) => a.sequence - b.sequence)
    const end = ordered.find(item => item.kind === 'end')
    byKey.set(key, {
      runId: event.runId, conversationId: event.conversationId, startedAt: event.startedAt,
      events: ordered, decisionId: end?.decisionId ?? old?.decisionId ?? 0,
      state: end?.state || old?.state || 'running',
      decision: end?.decision ?? old?.decision ?? '', reason: end?.reason ?? old?.reason ?? '',
    })
  }
  return [...byKey.values()].sort(compareRunRows)
}

const stages: Record<string, string> = {
  start: '开始意图判断', preprocess: '预处理已完成', context: '上下文已准备',
  classify: '场景分类已开始', rules: '规则已判断', score: '评分已完成',
  semantic_started: '语义判断已开始', semantic: '语义阶段已结束',
  cooldown_resolved: '冷却规则已复核', end: '运行已结束',
}

export function stageLabel(event: RunEvent) {
  return stages[event.kind] ?? '阶段未知'
}

const legacyNodeByStage: Record<string, string> = {
  start: 'policy', context: 'context', rules: 'rules', semantic_started: 'semantic',
  semantic: 'semantic', cooldown_resolved: 'rules', end: 'decision',
}

const sceneNodeByStage: Record<string, string> = {
  preprocess: 'preprocess', context: 'context', classify: 'classify',
  rules: 'rules', score: 'score', end: 'decision',
}

// Live events of the scene engine always carry the preprocess stage; retired
// v1 rows never do. // 场景引擎的实时事件总带 preprocess 阶段；v1 历史行没有。
function isSceneRow(row: RunRow) {
  return row.events.some(event => event.kind === 'preprocess')
}

export function recordedFlow(row: RunRow, through?: number): Pick<IntentRun, 'nodes' | 'edges'> {
  return isSceneRow(row) ? sceneRecordedFlow(row, through) : legacyRecordedFlow(row, through)
}

/** Projects committed live stages of one retired v1 run onto the v1 node set. */
function legacyRecordedFlow(row: RunRow, through?: number): Pick<IntentRun, 'nodes' | 'edges'> {
  const nodes = new Map<string, IntentRunNode>()
  const edges = new Map<string, IntentRunEdge>()
  const take = (edgeId: string) => edges.set(edgeId, { edgeId, status: 'taken' })
  const cooldownEvents: Record<string, unknown>[] = []
  const ended = row.events.find(event => event.kind === 'end')
  for (const event of row.events) {
    if (through !== undefined && event.sequence > through) break
    const nodeId = legacyNodeByStage[event.kind]
    if (!nodeId) continue
    const status = event.kind === 'end' ? (event.state === 'completed' ? 'executed' : 'failed')
      : event.kind === 'semantic' && event.branch === 'skipped' ? 'skipped'
        : event.kind === 'semantic' && event.branch === 'degraded' ? 'degraded' : 'executed'
    const branch = event.kind === 'semantic_started' ? (ended?.state === 'interrupted' ? 'live_interrupted' : ended ? 'live_unknown' : 'live_started')
      : event.kind === 'end' && event.state === 'interrupted' ? 'live_interrupted' : event.branch
    const nodeStatus = event.kind === 'semantic_started' ? 'unknown' : status
    if (event.ruleId === 'cooldown' && (event.kind === 'rules' || event.kind === 'cooldown_resolved')) {
      cooldownEvents.push({ RuleID: event.ruleId, Version: 'cooldown-v1', Sequence: event.sequence,
        Branch: event.branch, ElapsedMS: event.elapsed, ThresholdMS: event.threshold, Operator: '<' })
    }
    const detail: Record<string, unknown> = { Sequence: event.sequence }
    if (nodeId === 'rules' && cooldownEvents.length) detail.RuleEvents = [...cooldownEvents]
    if (event.kind === 'semantic' && event.latency !== undefined) detail.LatencyMS = event.latency
    nodes.set(nodeId, {
      nodeId, version: 1, status: nodeStatus, branch, reasonCode: event.reason,
      summary: stageLabel(event), detail, evidence: [], durationMs: event.latency ?? 0,
    })
    if (event.kind === 'context') take('e_policy_context')
    if (event.kind === 'rules') take('e_context_rules')
    if (event.kind === 'semantic_started') take('e_rules_semantic')
    if (event.kind === 'semantic' && event.branch !== 'skipped') take('e_rules_semantic')
    if (event.kind === 'end' && event.state === 'completed') {
      take(edges.has('e_rules_semantic') ? 'e_semantic_decision' : 'e_rules_decision')
    }
  }
  return { nodes: [...nodes.values()], edges: [...edges.values()] }
}

/**
 * Projects committed live stages of one scene-engine run onto the v2 node set.
 * The classify event precedes the model call, so until an end event commits the
 * run it stays a live marker like the retired semantic_started one.
 * 把场景引擎一次运行的已提交实时阶段投影到 v2 节点集。分类事件在模型调用前写入，
 * 因此在 end 事件提交前，它像旧的 semantic_started 一样作为进行中标记。
 */
function sceneRecordedFlow(row: RunRow, through?: number): Pick<IntentRun, 'nodes' | 'edges'> {
  const nodes = new Map<string, IntentRunNode>()
  const edges = new Map<string, IntentRunEdge>()
  const take = (edgeId: string) => edges.set(edgeId, { edgeId, status: 'taken' })
  const ended = row.events.find(event => event.kind === 'end')
  let classifySeen = false
  let rulesSeen = false
  let scoreSeen = false
  let sawEnd = false
  for (const event of row.events) {
    if (through !== undefined && event.sequence > through) break
    const nodeId = sceneNodeByStage[event.kind]
    if (!nodeId) continue
    if (event.kind === 'classify') classifySeen = true
    if (event.kind === 'rules') rulesSeen = true
    if (event.kind === 'score') scoreSeen = true
    if (event.kind === 'end') sawEnd = true
    const status = event.kind === 'end' ? (event.state === 'completed' ? 'executed' : 'failed') : 'executed'
    const branch = event.kind === 'classify' ? (ended?.state === 'interrupted' ? 'live_interrupted' : ended ? 'live_unknown' : 'live_started')
      : event.kind === 'end' && event.state === 'interrupted' ? 'live_interrupted' : event.branch
    nodes.set(nodeId, {
      nodeId, version: 1, status, branch, reasonCode: event.reason,
      summary: stageLabel(event), detail: { Sequence: event.sequence }, evidence: [],
      durationMs: event.latency ?? 0,
    })
    if (event.kind === 'context') take('e_preprocess_context')
    if (event.kind === 'classify') take('e_context_classify')
    if (event.kind === 'rules' && !classifySeen) take('e_context_decision')
    if (event.kind === 'rules' && classifySeen) take('e_classify_rules')
    if (event.kind === 'score') take('e_rules_score')
    if (event.kind === 'end' && event.state === 'completed') {
      if (scoreSeen) take('e_score_decision')
      else if (rulesSeen) take('e_rules_decision')
      else take('e_context_decision')
    }
  }
  // The scene engine has no separate "classification finished" event; commit the
  // classify node once the end event proves the run completed.
  // 场景引擎没有单独的“分类完成”事件；end 事件证明运行完成后提交分类节点。
  const classify = nodes.get('classify')
  if (classify && sawEnd && ended?.state === 'completed') {
    nodes.set('classify', { ...classify, status: 'executed', branch: 'executed' })
  }
  return { nodes: [...nodes.values()], edges: [...edges.values()] }
}


