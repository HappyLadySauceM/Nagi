import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { DecisionDetailSheet } from '../decision-detail-sheet'

const response = (data: unknown) =>
  new Response(JSON.stringify({ code: 200, message: 'success', data }), {
    headers: { 'Content-Type': 'application/json' },
  })

const run = {
  DecisionID: 42,
  JobID: 9,
  RunID: 'run-42',
  FlowVersion: 'intent-flow-v1',
  Provider: 'systemone',
  Model: 'decision-model',
  RulesetVersion: 'v1',
  SnapshotStatus: 'complete',
  MissingFields: [],
  Summary: { Decision: 'reply', ReasonCode: 'private_normal', ReasonText: '私聊正常回复' },
  Nodes: [
    { NodeID: 'policy', Version: 1, Status: 'executed', Branch: 'authorized', ReasonCode: '', Summary: '通过', Detail: {}, Evidence: [], DurationMS: 0 },
    { NodeID: 'decision', Version: 1, Status: 'executed', Branch: '', ReasonCode: 'private_normal', Summary: '回复', Detail: {}, Evidence: [], DurationMS: 0 },
  ],
  Edges: [{ EdgeID: 'e1', Status: 'taken' }],
  Delivery: { Outcome: 'completed', Reason: '', Denied: 0, Items: [] },
  Scores: {},
  LatencyMS: 10,
  CreatedAt: '2026-11-12T08:00:00Z',
}

const flow = {
  FlowVersion: 'intent-flow-v1',
  Nodes: [
    { NodeID: 'policy', Kind: 'policy', Title: '策略与权限', Description: '检查策略', StageIndex: 0, Version: 1 },
    { NodeID: 'decision', Kind: 'decision', Title: '最终决策', Description: '给出结论', StageIndex: 1, Version: 1 },
  ],
  Edges: [{ EdgeID: 'e1', FromNodeID: 'policy', ToNodeID: 'decision', Label: '继续', Condition: '策略通过' }],
}

const detail = {
  ID: 42,
  JobID: 9,
  BotID: 1,
  ConversationID: 'conv-42',
  Decision: 'reply',
  ReasonCode: 'private_normal',
  Provider: 'systemone',
  Model: 'decision-model',
  RulesetVersion: 'v1',
  LatencyMS: 10,
  CreatedAt: '2026-11-12T08:00:00Z',
  Scores: {},
  Steps: [],
  Run: run,
}

function Harness() {
  const [id, setId] = useState<number | null>(42)
  return <DecisionDetailSheet decisionId={id} onClose={() => setId(null)} />
}

beforeEach(() => {
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe = vi.fn()
      unobserve = vi.fn()
      disconnect = vi.fn()
    },
  )
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('opens a second-level node drawer and Escape closes only the topmost layer', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: string) => {
      const url = new URL(String(input), 'http://localhost')
      if (url.pathname === '/api/v1/intent/decisions/42') return Promise.resolve(response(detail))
      if (url.pathname === '/api/v1/intent/flow') return Promise.resolve(response(flow))
      if (url.pathname === '/api/v1/intent/replay-evaluations') {
        return Promise.resolve(response({ Items: [], Limit: 20 }))
      }
      if (url.pathname === '/api/v1/audit/runs') return Promise.resolve(response({ Items: [] }))
      throw new Error(`Unexpected request ${url.pathname}`)
    }),
  )

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  )

  expect(await screen.findByText('决策详情')).toBeVisible()
  fireEvent.click(await screen.findByRole('button', { name: '策略与权限 实际执行' }))
  expect(screen.queryByLabelText('群聊参与归属')).toBeNull()
  expect(await screen.findByText('节点结论')).toBeVisible()
  const drawers = screen.getAllByRole('dialog', { hidden: true })
  expect(drawers).toHaveLength(2)
  expect(within(drawers[1]).getByText('版本')).toBeVisible()
  expect(within(drawers[1]).getByText('v1', { exact: true })).toBeVisible()

  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByText('节点结论')).toBeNull())
  expect(screen.getByText('决策详情')).toBeVisible()

  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByText('决策详情')).toBeNull())
  client.clear()
})

it.each([false, true])('shows verified group participation and the stored final decision (shadow=%s)', async shadow => {
  vi.stubGlobal('fetch', vi.fn((input: string) => {
    const url = new URL(String(input), 'http://localhost')
    if (url.pathname === '/api/v1/intent/decisions/42') {
      return Promise.resolve(response({
        ...detail,
        Decision: 'silent',
        LatencyMS: 460,
        FirstQQReceiptMS: 7250,
        Run: { ...run, Summary: { Decision: 'silent', ReasonCode: 'focus_other_recipient', ReasonText: 'focus_other_recipient' } },
        GroupParticipation: {
          BotName: '小雪',
          Status: 'complete',
          Relation: 'same_speaker_continuation',
          CandidateID: 'i2',
          Evidence: [{ Ref: 'm2', Text: '可以继续帮你确认。' }],
          ...(shadow ? { ShadowDecision: 'reply', ShadowReason: 'focus_followup' } : {
            ExpiredCandidateID: 'h1',
            Addressee: 'bot',
            SemanticRelation: 'supplement',
            ReplyPath: 'history_or_memory',
            ResponseNeed: 'needed',
          }),
        },
      }))
    }
    if (url.pathname === '/api/v1/intent/flow') return Promise.resolve(response(flow))
    return Promise.resolve(response({ Items: [], Limit: 20 }))
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Harness /></QueryClientProvider>)

  const card = within(await screen.findByLabelText('群聊参与归属'))
  expect(card.getByText('同一发言者接续与智能体的对话')).toBeVisible()
  expect(card.getByText('可以继续帮你确认。')).toBeVisible()
  expect(card.getByText(shadow ? '旁路所选对话' : '所选对话').nextElementSibling).toHaveTextContent('i2')
  expect(card.getByText('沉默')).toBeVisible()
  expect(screen.getByRole('heading', { name: '判断这句话在问其他群友' })).toBeVisible()
  expect(screen.queryByText('focus_other_recipient')).toBeNull()
  expect(screen.getByText('语义判定耗时').nextElementSibling).toHaveTextContent('460 ms')
  expect(screen.getByText('入站至首条 QQ 回执').nextElementSibling).toHaveTextContent('7250 ms')
  expect(card.queryByText('命中称呼')).toBeNull()
  expect(card.queryByText('模型判断的收话人')).toBeNull()
  expect(card.queryByText('核实依据')).toBeNull()
  if (!shadow) {
    expect(card.getByText('过期候选').nextElementSibling).toHaveTextContent('h1 · 已到期')
    expect(card.getByText('当前收话人').nextElementSibling).toHaveTextContent('小雪')
    expect(card.getByText('当前回复需求').nextElementSibling).toHaveTextContent('需要回应')
    expect(card.getByText('回合关系').nextElementSibling).toHaveTextContent('补充')
    expect(card.getByText('回复路径').nextElementSibling).toHaveTextContent('需要历史或记忆')
    expect(card.queryByText('独立复核')).toBeNull()
    expect(card.getByText('提及与查询主体').nextElementSibling).toHaveTextContent('快照未记录')
  }
  if (shadow) {
    expect(card.getByText('历史旁路记录')).toBeVisible()
    expect(card.getByText(/同一位群友继续向 小雪 提问/)).toBeVisible()
    expect(card.getByText('旁路候选动作').nextElementSibling).toHaveTextContent('回复')
    expect(card.getByText('实际最终动作')).toBeVisible()
    expect(screen.queryByRole('button', { name: '按当前策略重算' })).toBeNull()
    expect(screen.getByText('已保存的回放评估')).toBeVisible()
  }
  client.clear()
})

it('explains the verified group recipient and displays the group result on the flow node', async () => {
  const classify = {
    GroupParticipation: true, ParticipationStatus: 'complete', ParticipationRelation: 'directed_to_nagi',
    Addressee: 'bot', ResponseNeed: 'needed', SemanticRelation: 'new',
  }
  vi.stubGlobal('fetch', vi.fn((input: string) => {
    const path = new URL(String(input), 'http://localhost').pathname
    if (path === '/api/v1/intent/decisions/42') return Promise.resolve(response({
      ...detail,
      GroupParticipation: {
        BotName: '群名片', MatchedName: '小折', NamePosition: 'middle', ModelAddressee: 'other',
        Addressee: 'bot', AddressReason: 'direct_name', ResponseNeed: 'needed',
        Status: 'complete', Relation: 'directed_to_nagi', Evidence: [],
      },
      Steps: [{ Index: 2, Phase: 'classify', Detail: classify }],
      Run: {
        ...run, FlowVersion: 'intent-flow-v2', Nodes: [{
          NodeID: 'classify', Version: 1, Status: 'executed', Branch: 'executed', ReasonCode: '',
          Summary: '群聊收话人：本机器人 · 需要回应', Detail: classify, DurationMS: 15,
        }],
      },
    }))
    if (path === '/api/v1/intent/flow') return Promise.resolve(response({
      FlowVersion: 'intent-flow-v2', Edges: [], Nodes: [{
        NodeID: 'classify', Kind: 'classify', Title: '场景分类', Description: '语义判定', StageIndex: 0, Version: 1,
      }],
    }))
    return Promise.resolve(response({ Items: [], Limit: 20 }))
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Harness /></QueryClientProvider>)

  const card = within(await screen.findByLabelText('群聊参与归属'))
  expect(card.getByText('命中称呼').nextElementSibling).toHaveTextContent('小折')
  expect(card.getByText('称呼位置').nextElementSibling).toHaveTextContent('句中')
  expect(card.getByText('模型判断的收话人').nextElementSibling).toHaveTextContent('其他群友')
  expect(card.getByText('核实后的收话人').nextElementSibling).toHaveTextContent('群名片')
  expect(card.getByText('核实依据').nextElementSibling).toHaveTextContent('正文直接称呼机器人')
  expect(card.getByText('暂无可查看的证据消息')).toBeVisible()

  const node = await screen.findByRole('button', { name: '场景分类 实际执行' })
  expect(node).toHaveTextContent('群聊收话人：本机器人 · 需要回应')
  fireEvent.click(node)
  expect(await screen.findByRole('heading', { name: '群聊语义判定' })).toBeVisible()
  const drawer = within(screen.getByRole('dialog'))
  expect(drawer.getByText('回复需求').nextElementSibling).toHaveTextContent('需要回应')
  expect(drawer.queryByText('U00')).toBeNull()
  expect(drawer.queryByText('分类置信度')).toBeNull()
  client.clear()
})

it('shows dialogue roles, verified subject sources, and redacted material-use statuses', async () => {
  const judgment = {
    action: 'new_to_bot', addressee: 'bot', memory_category: 'leisure',
    subject_resolution: 'resolved', memory_subjects: ['member_2', '765432109'],
    mention_roles: { member_2: 'referent', '765432109': 'both' },
  }
  const subjects = [
    { alias: 'member_2', source: 'same_group_member', category: 'leisure', evidence_kind: 'mention',
      outcome: 'matched', queried: true, adopted: 1, fact: 'private-value' },
    { alias: '765432109', source: 'same_group_member', outcome: 'authorization_denied', queried: false, adopted: 0 },
    { source: 'unresolved', outcome: 'unverified_subject', queried: false, adopted: 0 },
    { source: 'speaker', outcome: 'no_match', queried: true, adopted: 0 },
  ]
  const safeEvent = (id: string, stage: string, output: unknown) => ({
    ID: id, Stage: stage, Status: 'succeeded', Output: btoa(JSON.stringify(output)),
  })
  const dialogueNodes = [
    { NodeID: 'classify', Title: '语义首判', Detail: { Judgment: { ...judgment, addressee: 'other', mention_roles: { member_2: 'both' } } } },
    { NodeID: 'review', Title: '一致性复核', Detail: { Judgment: judgment, ConflictReasons: ['subject_conflict'], ConsistencyChecked: true } },
    { NodeID: 'decision', Title: '最终决策', Detail: { SubjectLabels: { member_2: '小青（123456）' }, Judgment: judgment, SubjectSources: {
      member_2: { category: 'leisure', kind: 'continuation', original_kind: 'mention' },
    }, ReplyPlan: { participation: 'required' }, FinalStage: 'review', DecisionSource: 'review', ConsistencyChecked: true } },
  ]
  vi.stubGlobal('fetch', vi.fn((input: string) => {
    const path = new URL(String(input), 'http://localhost').pathname
    if (path === '/api/v1/intent/decisions/42') return Promise.resolve(response({
      ...detail,
      Run: { ...run, FlowVersion: 'intent-flow-v3', Edges: [],
        Nodes: dialogueNodes.map(node => ({ ...node, Version: 1, Status: 'executed', Branch: 'executed', ReasonCode: '', Summary: node.Title, Evidence: [] })) },
    }))
    if (path === '/api/v1/intent/flow') return Promise.resolve(response({
      FlowVersion: 'intent-flow-v3', Edges: [],
      Nodes: dialogueNodes.map((node, index) => ({ NodeID: node.NodeID, Kind: node.NodeID, Title: node.Title,
        Description: node.Title, StageIndex: index, Version: 1 })),
    }))
    if (path === '/api/v1/audit/runs') return Promise.resolve(response({ items: [{ ID: 'audit-1' }] }))
    if (path === '/api/v1/audit/runs/audit-1') return Promise.resolve(response({
      Status: 'succeeded',
      Events: [
        safeEvent('intent', 'intent.decision', { decision: { RunID: 'run-42', ImageStatus: 'image_unavailable' } }),
        safeEvent('topics', 'memory.topics', { phase: 'intent', candidates: 0 }),
        safeEvent('context', 'agent.context', { subject_materials: subjects, summary_tokens: 750, summary_revision: 2 }),
        safeEvent('generation', 'agent.generation', { context_window: 32768, context_requested: 262144, input_budget: 29600, peak_input: 12000, input_usage: 11800 }),
        safeEvent('tool', 'tool.execute', { subject_materials: [{ ...subjects[0], alias: 'member_555', adopted: 7 }] }),
        safeEvent('redacted', 'agent.context', { evidence_retained: false, subject_materials: [
          { ...subjects[0], alias: 'member_777' },
          { alias: 'member_3', source: 'same_group_member', outcome: 'not_queried', queried: false },
          { alias: 'member_4', source: 'same_group_member', outcome: 'lookup_failed', queried: true },
        ] }),
        safeEvent('use', 'agent.material_use', { subject_materials: [{ ...subjects[0], literal_reuse: 1 }] }),
      ],
    }))
    return Promise.resolve(response({ Items: [], Limit: 20 }))
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Harness /></QueryClientProvider>)

  const card = within(await screen.findByLabelText('提及与查询主体'))
  expect(card.getByText('发言指向').nextElementSibling).toHaveTextContent('当前发言人 → 本机器人')
  expect(card.getByText('讨论对象').nextElementSibling).toHaveTextContent('小青（123456）')
  expect(card.getByText('查询主体').nextElementSibling).toHaveTextContent('小青（123456） · 休闲偏好 · 延续同一任务 · 原始依据 消息中的 @')
  const evidence = within(await screen.findByLabelText('回复取材记录'))
  expect(evidence.getByText(/意图判断前 · 未记录 · 候选 0 · 命中 未记录/)).toBeVisible()
  expect(evidence.getByText(/图片不可用，未取得说明/)).toBeVisible()
  expect(evidence.getByText(/有效窗口 32K（设置 256K/)).toBeVisible()
  expect(evidence.getByText(/已使用话题摘要 · 750 tokens · 第 2 版/)).toBeVisible()
  expect(evidence.getAllByText('小青（123456）')).toHaveLength(2)
  expect(evidence.getByText('主体不清')).toBeVisible()
  expect(evidence.getByText('无权读取')).toBeVisible()
  expect(evidence.getByText('无命中')).toBeVisible()
  expect(evidence.getByText('未核验')).toBeVisible()
  expect(evidence.getByText('未查询')).toBeVisible()
  expect(evidence.getByText('查询失败')).toBeVisible()
  expect(evidence.getAllByText(/休闲偏好/).length).toBeGreaterThan(0)
  expect(evidence.getByText('字面复用 1 条')).toBeVisible()
  expect(screen.queryByText(/private-value|765432109|成员 555|成员 777/)).toBeNull()

  fireEvent.click(await screen.findByRole('button', { name: '语义首判 实际执行' }))
  expect(await screen.findByText('模型首判原结论')).toBeVisible()
  expect(within(screen.getByRole('dialog')).getByText('发言指向').nextElementSibling).toHaveTextContent('当前发言人 → 小青（123456）')
  expect(within(screen.getByRole('dialog')).getByText('提及角色').nextElementSibling).toHaveTextContent('小青（123456） · 收话人兼讨论对象')
  fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
  fireEvent.click(await screen.findByRole('button', { name: '一致性复核 实际执行' }))
  expect(await screen.findByText('查询主体与可核验的提及、引用或任务依据不一致')).toBeVisible()
  expect(screen.getByText('模型复核原结论')).toBeVisible()
  client.clear()
})

it('explains reply mode, cited context, matched rules and semantic scores in Chinese', async () => {
  const explainedRun = {
    ...run,
    Nodes: [
      {
        NodeID: 'policy',
        Version: 1,
        Status: 'executed',
        Branch: 'authorized',
        ReasonCode: '',
        Summary: '策略通过',
        Detail: { ReplyMode: 'intent_based', ScopeType: 'private', ScopeID: 8, MaxRepliesPerHour: 0 },
        Evidence: [],
        DurationMS: 0,
      },
      {
        NodeID: 'context',
        Version: 1,
        Status: 'executed',
        Branch: 'history_read',
        ReasonCode: '',
        Summary: '读取上下文',
        Detail: {
          HistorySource: 'database',
          Messages: [{ MessageID: 8, SenderID: 3, IsBot: false, Text: '你好呀，有什么想聊的？', Current: true }],
        },
        Evidence: [],
        DurationMS: 0,
      },
      {
        NodeID: 'rules',
        Version: 1,
        Status: 'executed',
        Branch: 'semantic',
        ReasonCode: '',
        Summary: '交给语义',
        Detail: {
          NeedSemantic: true,
          Questions: [
            { Key: 'intent', Order: 10, Scope: 'all', Action: 'silent', Threshold: 0.8, Applicable: true },
          ],
          Evaluations: [
            {
              RulesetID: 4,
              Version: 2,
              Scope: 'specific',
              Priority: 1,
              Match: { reply_mode: 'intent_based', text_contains: '你好' },
              Action: { type: 'require_semantic', reason_code: 'ask_model' },
              Status: 'matched',
              ReasonCode: 'ask_model',
            },
          ],
        },
        Evidence: [],
        DurationMS: 0,
      },
      {
        NodeID: 'semantic',
        Version: 1,
        Status: 'executed',
        Branch: 'available',
        ReasonCode: '',
        Summary: '语义可用',
        Detail: {
          Called: true,
          Available: true,
          intent_category: 'question',
          Comparisons: [
            { Name: 'directed_to_bot', Value: 0.9, Threshold: 0.8, Satisfied: true },
            { Name: 'intent', Value: 0.9, Threshold: 0.8, Action: 'silent', Satisfied: true },
            { Name: 'addressed_to_other', Value: 0.2, Threshold: 0.6, Satisfied: false },
          ],
        },
        Evidence: [],
        DurationMS: 4,
      },
    ],
  }
  const explainedFlow = {
    FlowVersion: 'intent-flow-v1',
    Nodes: [
      { NodeID: 'policy', Kind: 'policy', Title: '策略与权限', Description: '检查策略', StageIndex: 0, Version: 1 },
      { NodeID: 'context', Kind: 'context', Title: '上下文', Description: '读取上下文', StageIndex: 1, Version: 1 },
      { NodeID: 'rules', Kind: 'rules', Title: '规则', Description: '执行规则', StageIndex: 2, Version: 1 },
      { NodeID: 'semantic', Kind: 'semantic', Title: '语义判定', Description: '模型判断', StageIndex: 3, Version: 1 },
    ],
    Edges: [],
  }
  vi.stubGlobal(
    'fetch',
    vi.fn((input: string) => {
      const url = new URL(String(input), 'http://localhost')
      if (url.pathname === '/api/v1/intent/decisions/42') return Promise.resolve(response({ ...detail, Run: explainedRun }))
      if (url.pathname === '/api/v1/intent/flow') return Promise.resolve(response(explainedFlow))
      if (url.pathname === '/api/v1/intent/replay-evaluations') return Promise.resolve(response({ Items: [], Limit: 20 }))
      if (url.pathname === '/api/v1/audit/runs') return Promise.resolve(response({ Items: [] }))
      throw new Error(`Unexpected request ${url.pathname}`)
    }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  )

  fireEvent.click(await screen.findByRole('button', { name: '策略与权限 实际执行' }))
  expect(await screen.findByText('由意图判定是否插话')).toBeVisible()
  expect(screen.getByText('没有被点名时，由语义判定决定要不要插话。')).toBeVisible()
  expect(screen.getByText('不限')).toBeVisible()

  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByText('由意图判定是否插话')).toBeNull())
  fireEvent.click(await screen.findByRole('button', { name: '上下文 实际执行' }))
  fireEvent.click(await screen.findByRole('button', { name: /查看原文/ }))
  expect(screen.getByText('你好呀，有什么想聊的？')).toBeVisible()
  expect(screen.getByText('收起')).toBeVisible()

  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByText('查看原文')).toBeNull())
  fireEvent.click(await screen.findByRole('button', { name: '规则 实际执行' }))
  expect(await screen.findByText('没有明确指向，交给语义判定决定要不要插话')).toBeVisible()
  expect(screen.getByText('intent')).toBeVisible()
  expect(screen.getByText('群聊和私聊 · 阈值 0.8 · 沉默')).toBeVisible()
  expect(screen.getByText('本次适用')).toBeVisible()
  expect(screen.getByText('回复模式是「由意图判定是否插话」，正文包含「你好」')).toBeVisible()
  expect(screen.getByText('交给语义判定')).toBeVisible()
  expect(screen.getByText('命中')).toBeVisible()

  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByText('交给语义判定')).toBeNull())
  fireEvent.click(await screen.findByRole('button', { name: '语义判定 实际执行' }))
  expect(await screen.findByText('求助或提问')).toBeVisible()
  expect(screen.getByText('是否在跟机器人说话')).toBeVisible()
  expect(screen.getByText('成立')).toBeVisible()
  expect(screen.getByText('是否在告别或结束')).toBeVisible()
  expect(screen.getByText('会沉默')).toBeVisible()
  expect(screen.getByText('是否主要在跟另一位真人说话')).toBeVisible()
  expect(screen.getByText('不抑制')).toBeVisible()
  expect(screen.getByText(/这是私聊，聊天功能是「求助或提问」，不是告别，所以仍然回复/)).toBeVisible()
  client.clear()
})

it('shows the blocking hard gate and does not call a closing private chat a non-goodbye', async () => {
  const blockedRun = {
    ...run,
    Summary: { Decision: 'reply', ReasonCode: 'private_normal', ReasonText: '私聊正常回复' },
    Nodes: [
      {
        NodeID: 'rules',
        Version: 1,
        Status: 'executed',
        Branch: 'blocked',
        ReasonCode: 'cooldown',
        Summary: '规则拦截',
        Detail: { Blocked: true, BuiltinRules: {}, RuleEvents: [{ RuleID: 'cooldown', Version: 'cooldown-v1', Sequence: 1, Branch: 'blocked', ElapsedMS: 2000, ThresholdMS: 10000, Operator: '<' }] },
        Evidence: [],
        DurationMS: 0,
      },
      {
        NodeID: 'semantic',
        Version: 1,
        Status: 'executed',
        Branch: 'available',
        ReasonCode: '',
        Summary: '语义可用',
        Detail: { Called: true, Available: true, intent_category: 'closing', Comparisons: [] },
        Evidence: [],
        DurationMS: 1,
      },
    ],
  }
  const blockedFlow = {
    FlowVersion: 'intent-flow-v1',
    Nodes: [
      { NodeID: 'rules', Kind: 'rules', Title: '规则', Description: '执行规则', StageIndex: 0, Version: 1 },
      { NodeID: 'semantic', Kind: 'semantic', Title: '语义判定', Description: '模型判断', StageIndex: 1, Version: 1 },
    ],
    Edges: [],
  }
  vi.stubGlobal(
    'fetch',
    vi.fn((input: string) => {
      const url = new URL(String(input), 'http://localhost')
      if (url.pathname === '/api/v1/intent/decisions/42') return Promise.resolve(response({ ...detail, Run: blockedRun }))
      if (url.pathname === '/api/v1/intent/flow') return Promise.resolve(response(blockedFlow))
      if (url.pathname === '/api/v1/intent/replay-evaluations') return Promise.resolve(response({ Items: [], Limit: 20 }))
      if (url.pathname === '/api/v1/audit/runs') return Promise.resolve(response({ Items: [] }))
      throw new Error(`Unexpected request ${url.pathname}`)
    }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  )
  fireEvent.click(await screen.findByRole('button', { name: '规则 实际执行' }))
  expect(await screen.findByText('未达到最小回复间隔')).toBeVisible()
  expect(screen.getByText('还在冷却，直接沉默')).toBeVisible()
  expect(screen.getByText('拦截')).toBeVisible()
  expect(screen.getByText('实际间隔')).toBeVisible()
  expect(screen.getByText('2000 ms < 10000 ms')).toBeVisible()
  expect(screen.getByText('直接拦截')).toBeVisible()
  expect(screen.queryByText('冷却判定回放')).toBeNull()
  expect(screen.queryByRole('button', { name: '从头播放' })).toBeNull()
  expect(screen.getAllByText('未执行').length).toBeGreaterThan(0)

  fireEvent.keyDown(document, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByText('还在冷却，直接沉默')).toBeNull())
  fireEvent.click(await screen.findByRole('button', { name: '语义判定 实际执行' }))
  expect(await screen.findByText(/聊天功能是「告别或结束」，告别时保持沉默已关闭，所以仍然回复/)).toBeVisible()
  expect(screen.queryByText(/不是告别/)).toBeNull()
  client.clear()
})

it.each([
  { text: 'Nagi在吗？', segmentTypes: [], reply: true },
  { text: 'Nagi你能看看我下面发的这个内容嘛？', segmentTypes: [], reply: false },
  { text: '', segmentTypes: ['image'], reply: false },
  { text: '你看看这个呢', segmentTypes: ['at', 'image'], reply: true },
])('follows the group message from QQ ingress to its recorded result ($text)', async ({ text, segmentTypes, reply }) => {
  const receipt = reply ? [{ ID: 'out-1', Sequence: 1, Status: 'sent', Text: '看到啦', PlatformMessageID: -1832829040, ErrorCode: '' }] : []
  const events = [
    { ID: 'e1', Stage: 'worker.process', Status: 'succeeded' },
    { ID: 'e2', Stage: 'intent.decision', Status: 'succeeded' },
    ...(reply ? [
      { ID: 'e3', Stage: 'agent.generation', Status: 'succeeded', Output: btoa(JSON.stringify({ model: 'reply-model', input_usage: 2291, output_usage: 36 })) },
      { ID: 'e4', Stage: 'outbound.deliver', Status: 'succeeded' },
    ] : []),
  ]
  vi.stubGlobal('fetch', vi.fn((input: string) => {
    const url = new URL(String(input), 'http://localhost')
    if (url.pathname === '/api/v1/intent/decisions/42') return Promise.resolve(response({
      ...detail,
      Ingress: { MessageID: 7, PlatformMessageID: -400, SenderID: 8, Text: text, SegmentTypes: segmentTypes, JobStatus: 'done' },
      Run: {
        ...run,
        Summary: { ...run.Summary, Decision: reply ? 'reply' : 'silent' },
        Delivery: { ...run.Delivery, Outcome: reply ? 'completed' : '', Items: receipt },
      },
    }))
    if (url.pathname === '/api/v1/intent/flow') return Promise.resolve(response(flow))
    if (url.pathname === '/api/v1/intent/replay-evaluations') return Promise.resolve(response({ Items: [], Limit: 20 }))
    if (url.pathname === '/api/v1/audit/runs') return Promise.resolve(response({ items: [{ ID: 'run-1' }] }))
    if (url.pathname === '/api/v1/audit/runs/run-1') return Promise.resolve(response({ Status: 'done', Events: events }))
    throw new Error(`Unexpected request ${url.pathname}`)
  }))

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Harness /></QueryClientProvider>)
  const ingress = await screen.findByRole('heading', { name: 'QQ 入站消息' })
  // 任务执行/回复执行记录已从详情面板移除；面板只保留入站消息、判定流程与实际发送。
  const delivery = await screen.findByRole('heading', { name: '实际发送' })
  expect(ingress.compareDocumentPosition(delivery) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(screen.getByText(/已入库 · 消息 7/)).toBeVisible()
  if (text) expect(screen.getByText(text)).toBeVisible()
  if (segmentTypes.includes('image')) expect(screen.getByText(/图片$/)).toBeVisible()
  if (reply) {
    expect(screen.getByText('回执 -1832829040')).toBeVisible()
  } else {
    expect(screen.getByText('无法确认此任务是否发送。', { exact: true })).toBeVisible()
  }
  client.clear()
})

it('shows the applied dialogue action in the decision and the recorded run', async () => {
  const action = {
    action: 'new_to_bot', participation: 'required', previous_task_effect: 'pause',
    information_needs: ['history'], capability_needs: ['tool'], task_effect_target_bound: true,
  }
  const plan = {
    participation: 'required', reply_style: 'answer_question', information_needs: ['history'],
    capability_needs: ['tool'], task_bound: false, task_material_count: 0,
  }
  const finalNode = {
    ...run.Nodes[1],
    Detail: { Decision: 'reply', DialogueAction: action, ReplyPlan: plan, Judgment: { addressee: 'bot' } },
  }
  vi.stubGlobal('fetch', vi.fn((input: string) => {
    const path = new URL(String(input), 'http://localhost').pathname
    if (path === '/api/v1/intent/decisions/42') return Promise.resolve(response({
      ...detail,
      GroupParticipation: {
        Status: 'complete', Relation: 'directed_to_nagi', Evidence: [], ReplyPlan: plan,
        SemanticRelation: 'new', ResponseNeed: 'needed', DialogueAction: action,
      },
      Run: { ...run, FlowVersion: 'intent-flow-v3', Nodes: [finalNode], Edges: [] },
    }))
    if (path === '/api/v1/intent/flow') return Promise.resolve(response({
      FlowVersion: 'intent-flow-v3', Edges: [], Nodes: [flow.Nodes[1]],
    }))
    return Promise.resolve(response({ Items: [], Limit: 20 }))
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Harness /></QueryClientProvider>)

  const card = within(await screen.findByLabelText('群聊参与归属'))
  expect(card.getByText('对话动作').nextElementSibling).toHaveTextContent('向机器人提出新请求')
  expect(card.getByText('对旧任务的影响').nextElementSibling).toHaveTextContent('暂停旧任务')
  expect(card.getByText('旧任务定位').nextElementSibling).toHaveTextContent('已核对')
  expect(card.queryByText('回合关系')).toBeNull()

  fireEvent.click(await screen.findByRole('button', { name: '最终决策 实际执行' }))
  const drawer = within((await screen.findAllByRole('dialog', { hidden: true })).at(-1)!)
  expect(drawer.getByText('对话动作').nextElementSibling).toHaveTextContent('向机器人提出新请求')
  expect(drawer.getByText('回复方式').nextElementSibling).toHaveTextContent('回答问题')
  expect(drawer.getByText('参与方式').nextElementSibling).toHaveTextContent('应当回应')
  expect(drawer.getByText('所需信息').nextElementSibling).toHaveTextContent('聊天历史')
  expect(drawer.getByText('所需能力').nextElementSibling).toHaveTextContent('工具')
  client.clear()
})
