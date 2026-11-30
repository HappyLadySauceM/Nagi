import type { IntentFlow } from '../../../lib/api/contracts'

/**
 * Front-end copy of the retired intent-flow-v1 definition. The flow endpoint
 * only serves intent-flow-v2 now, but historical decisions were recorded with
 * the v1 node set and must keep rendering faithfully.
 * 已退役的 intent-flow-v1 流程定义的前端副本。流程接口只返回 v2，
 * 但历史决策按 v1 节点集记录，必须继续如实渲染。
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
 * Picks the definition that matches the displayed run nodes: the stored v1
 * copy for legacy records, the fetched (v2) definition otherwise.
 * 依据展示的运行节点选择流程定义：v1 历史记录使用本地 v1 副本，其余使用接口返回的 v2 定义。
 */
export function selectFlow(fetched: IntentFlow | undefined, displayed?: DisplayedRun): IntentFlow | undefined {
  if (displayed?.flowVersion === 'intent-flow-v1') return LEGACY_FLOW
  if (displayed?.nodes?.some((node) => LEGACY_ONLY_NODE_IDS.has(node.nodeId))) return LEGACY_FLOW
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
  if (displayed.flowVersion === 'intent-flow-v1') return false
  return displayed.flowVersion === 'intent-flow-v2'
    || Boolean(displayed.nodes?.some((node) => ['preprocess', 'classify', 'score'].includes(node.nodeId)))
}
