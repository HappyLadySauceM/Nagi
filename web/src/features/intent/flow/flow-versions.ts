import type { IntentFlow } from '../../../lib/api/contracts'

/**
 * Definition of the retired v1 flow for historical decisions.
 * 历史决策使用的 v1 流程定义。
 */
export const LEGACY_FLOW: IntentFlow = {
  flowVersion: 'intent-flow-v1',
  nodes: [
    { nodeId: 'policy', kind: 'policy', title: '策略与权限', description: '读取生效作用域策略并检查权限、观察模式与频率闸门', stageIndex: 0, version: 1 },
    { nodeId: 'context', kind: 'context', title: '上下文', description: '按授权读取历史上下文，并记录记忆读写授权状态', stageIndex: 1, version: 1 },
    { nodeId: 'rules', kind: 'rules', title: '规则', description: '执行内置规则和版本化规则', stageIndex: 2, version: 1 },
    { nodeId: 'semantic', kind: 'semantic', title: '语义判定', description: '按需调用当前 Prompt/模型，记录跳过、失败或降级', stageIndex: 3, version: 1 },
    { nodeId: 'decision', kind: 'decision', title: '最终决策', description: '按规则与语义结果计算回复/沉默/延后', stageIndex: 4, version: 1 },
  ],
  edges: [
    { edgeId: 'e_policy_context', fromNodeId: 'policy', toNodeId: 'context', label: '继续', condition: '策略已解析' },
    { edgeId: 'e_context_rules', fromNodeId: 'context', toNodeId: 'rules', label: '继续', condition: '上下文处理完成' },
    { edgeId: 'e_rules_semantic', fromNodeId: 'rules', toNodeId: 'semantic', label: '需要语义', condition: 'SemanticCalled' },
    { edgeId: 'e_rules_decision', fromNodeId: 'rules', toNodeId: 'decision', label: '规则直接结束', condition: '!SemanticCalled' },
    { edgeId: 'e_semantic_decision', fromNodeId: 'semantic', toNodeId: 'decision', label: '语义完成', condition: 'SemanticCalled' },
  ],
}

export const SCENE_FLOW: IntentFlow = {
  flowVersion: 'intent-flow-v2',
  nodes: [
    { nodeId: 'preprocess', kind: 'preprocess', title: '预处理', description: '事件去重、自身与机器人消息过滤、未决等待请求合并', stageIndex: 0, version: 1 },
    { nodeId: 'context', kind: 'context', title: '上下文', description: '按授权读取历史与发言元数据，装配等待请求与群上下文', stageIndex: 1, version: 1 },
    { nodeId: 'classify', kind: 'classify', title: '场景分类', description: '结构化语义调用输出场景、目标、消息状态与控制意图', stageIndex: 2, version: 1 },
    { nodeId: 'rules', kind: 'rules', title: '强制规则', description: '执行强制规则，规则命中时直接结束', stageIndex: 3, version: 1 },
    { nodeId: 'score', kind: 'score', title: '评分', description: '计算回复必要性分数', stageIndex: 4, version: 1 },
    { nodeId: 'decision', kind: 'decision', title: '最终决策', description: '得出回复、等待、观察或忽略', stageIndex: 5, version: 1 },
  ],
  edges: [
    { edgeId: 'e_preprocess_context', fromNodeId: 'preprocess', toNodeId: 'context', label: '继续', condition: '事件有效' },
    { edgeId: 'e_context_classify', fromNodeId: 'context', toNodeId: 'classify', label: '需要分类', condition: '需要语义分类' },
    { edgeId: 'e_context_decision', fromNodeId: 'context', toNodeId: 'decision', label: '跳过分类', condition: '确定性路径' },
    { edgeId: 'e_classify_rules', fromNodeId: 'classify', toNodeId: 'rules', label: '继续', condition: '分类完成或降级' },
    { edgeId: 'e_rules_score', fromNodeId: 'rules', toNodeId: 'score', label: '兜底评分', condition: '无强制规则命中' },
    { edgeId: 'e_rules_decision', fromNodeId: 'rules', toNodeId: 'decision', label: '规则直接结束', condition: '强制规则命中' },
    { edgeId: 'e_score_decision', fromNodeId: 'score', toNodeId: 'decision', label: '评分完成', condition: '评分已计算' },
  ],
}

/** Node ids that only exist in the retired v1 flow.
 * 只存在于 v1 流程的节点标识。 */
const LEGACY_ONLY_NODE_IDS = new Set(['policy', 'semantic'])

/** Structural view of the displayed run; recordings omit flowVersion.
 * 展示运行的结构化视图；实时录制没有 flowVersion 字段。 */
type DisplayedRun = {
  flowVersion?: string
  nodes?: ReadonlyArray<{ nodeId: string }>
}

/**
 * Picks the definition for the recorded flow version.
 * 选择与记录版本匹配的流程定义。
 */
export function selectFlow(fetched: IntentFlow | undefined, displayed?: DisplayedRun): IntentFlow | undefined {
  if (displayed?.flowVersion === 'intent-flow-v1') return LEGACY_FLOW
  if (displayed?.nodes?.some((node) => LEGACY_ONLY_NODE_IDS.has(node.nodeId))) return LEGACY_FLOW
  if (isSceneEngineRun(displayed)) return SCENE_FLOW
  return fetched
}

/**
 * True when the displayed nodes belong to the scene engine instead of the
 * retired v1 flow; drives which node detail panels render.
 * 展示节点属于场景引擎（而非 v1 流程）时为 true；决定渲染哪套节点明细面板。
 */
export function isSceneEngineRun(displayed?: DisplayedRun): boolean {
  if (!displayed) return false
  if (displayed.nodes?.some((node) => LEGACY_ONLY_NODE_IDS.has(node.nodeId))) return false
  if (displayed.flowVersion === 'intent-flow-v1' || displayed.flowVersion === 'intent-flow-v3') return false
  return displayed.flowVersion === 'intent-flow-v2'
    || Boolean(displayed.nodes?.some((node) => ['preprocess', 'classify', 'score'].includes(node.nodeId)))
}
