// Fixed execution flow definitions for scene-engine decisions.
// 场景引擎决策的固定执行流程定义。
package domain

// Fixed execution flow version and stable node identifiers. These strings are
// part of the administrative API contract; changing one requires a new flow
// version and a deliberate front-end update.
// 固定执行流程版本与稳定节点标识。这些字符串属于管理 API 契约；
// 修改任何一个都必须发布新的流程版本并明确更新前端。
const (
	FlowVersion      = "intent-flow-v3"
	SceneFlowVersion = "intent-flow-v2"

	NodePreprocess = "preprocess"
	NodeContext    = "context"
	NodeClassify   = "classify"
	NodeReview     = "review"
	NodeRules      = "rules"
	NodeScore      = "score"
	NodeDecision   = "decision"
)

// Fixed node and edge statuses exposed to the console.
// 暴露给控制台的固定节点与边状态。
const (
	NodeStatusExecuted = "executed"
	NodeStatusSkipped  = "skipped"
	NodeStatusFailed   = "failed"
	NodeStatusDegraded = "degraded"
	NodeStatusUnknown  = "unknown"

	EdgeStatusTaken    = "taken"
	EdgeStatusNotTaken = "not_taken"
	EdgeStatusUnknown  = "unknown"
)

// FlowNodeDefinition is one read-only node in the fixed flow.
// FlowNodeDefinition 是固定流程中的一个只读节点。
type FlowNodeDefinition struct {
	NodeID      string
	Kind        string
	Title       string
	Description string
	StageIndex  int
	Version     int
}

// FlowEdgeDefinition is one fixed edge in the flow.
// FlowEdgeDefinition 是流程中的一个固定边。
type FlowEdgeDefinition struct {
	EdgeID     string
	FromNodeID string
	ToNodeID   string
	Label      string
	Condition  string
}

// FlowDefinition is the complete fixed flow returned by the API.
// FlowDefinition 是 API 返回的完整固定流程。
type FlowDefinition struct {
	FlowVersion string
	Nodes       []FlowNodeDefinition
	Edges       []FlowEdgeDefinition
}

// FixedFlow returns the dialogue decision flow.
// FixedFlow 返回交谈决策流程。
func FixedFlow() FlowDefinition {
	return FlowDefinition{
		FlowVersion: FlowVersion,
		Nodes: []FlowNodeDefinition{
			{NodeID: NodePreprocess, Kind: NodePreprocess, Title: "预处理", Description: "检查事件、权限与固定约束", StageIndex: 0, Version: 1},
			{NodeID: NodeContext, Kind: NodeContext, Title: "交谈状态", Description: "按授权读取上下文与当前发言者的已送达回合", StageIndex: 1, Version: 2},
			{NodeID: NodeClassify, Kind: NodeClassify, Title: "语义首判", Description: "判定收话人、回合关系、回复需求及路径", StageIndex: 2, Version: 2},
			{NodeID: NodeReview, Kind: NodeReview, Title: "条件复核", Description: "仅在证据与首判冲突时，请同一模型核实局部证据", StageIndex: 3, Version: 1},
			{NodeID: NodeRules, Kind: NodeRules, Title: "规则核实", Description: "以协议事实、授权、冷却等规则核实语义判断", StageIndex: 4, Version: 2},
			{NodeID: NodeDecision, Kind: NodeDecision, Title: "最终决策", Description: "记录核实后的判断与是否回复", StageIndex: 5, Version: 2},
		},
		Edges: []FlowEdgeDefinition{
			{EdgeID: "e_preprocess_context", FromNodeID: NodePreprocess, ToNodeID: NodeContext, Label: "继续", Condition: "事件有效"},
			{EdgeID: "e_preprocess_decision", FromNodeID: NodePreprocess, ToNodeID: NodeDecision, Label: "提前结束", Condition: "预处理已作出决策"},
			{EdgeID: "e_context_classify", FromNodeID: NodeContext, ToNodeID: NodeClassify, Label: "需要语义", Condition: "允许语义判定"},
			{EdgeID: "e_context_rules", FromNodeID: NodeContext, ToNodeID: NodeRules, Label: "跳过首判", Condition: "确定性路径"},
			{EdgeID: "e_classify_review", FromNodeID: NodeClassify, ToNodeID: NodeReview, Label: "需要复核", Condition: "首判与局部证据冲突"},
			{EdgeID: "e_classify_rules", FromNodeID: NodeClassify, ToNodeID: NodeRules, Label: "不经复核", Condition: "未启动复核"},
			{EdgeID: "e_review_rules", FromNodeID: NodeReview, ToNodeID: NodeRules, Label: "继续", Condition: "复核返回或降级"},
			{EdgeID: "e_rules_decision", FromNodeID: NodeRules, ToNodeID: NodeDecision, Label: "确定动作", Condition: "规则核实完成"},
		},
	}
}

// SceneFlow returns the immutable execution flow of the scene engine:
// preprocess → context → classify → rules → score → decision.
// SceneFlow 返回场景引擎的不可变执行流程：
// 预处理 → 上下文 → 分类 → 规则 → 评分 → 决策。
func SceneFlow() FlowDefinition {
	return FlowDefinition{
		FlowVersion: SceneFlowVersion,
		Nodes: []FlowNodeDefinition{
			{NodeID: NodePreprocess, Kind: "preprocess", Title: "预处理", Description: "事件去重、自身与机器人消息过滤、未决等待请求合并", StageIndex: 0, Version: 1},
			{NodeID: NodeContext, Kind: "context", Title: "上下文", Description: "按授权读取历史与发言元数据，装配等待请求与群上下文", StageIndex: 1, Version: 1},
			{NodeID: NodeClassify, Kind: "classify", Title: "场景分类", Description: "一次结构化语义调用输出场景、目标、消息状态与控制意图", StageIndex: 2, Version: 1},
			{NodeID: NodeRules, Kind: "rules", Title: "强制规则", Description: "执行 R01-R13 强制规则，规则命中时直接结束", StageIndex: 3, Version: 1},
			{NodeID: NodeScore, Kind: "score", Title: "评分", Description: "场景向量加确定性惩罚得到回复必要性分数", StageIndex: 4, Version: 1},
			{NodeID: NodeDecision, Kind: "decision", Title: "最终决策", Description: "阈值映射为回复/等待/观察/忽略并调度等待", StageIndex: 5, Version: 1},
		},
		Edges: []FlowEdgeDefinition{
			{EdgeID: "e_preprocess_context", FromNodeID: NodePreprocess, ToNodeID: NodeContext, Label: "继续", Condition: "事件有效"},
			{EdgeID: "e_context_classify", FromNodeID: NodeContext, ToNodeID: NodeClassify, Label: "需要分类", Condition: "需要语义分类"},
			{EdgeID: "e_context_decision", FromNodeID: NodeContext, ToNodeID: NodeDecision, Label: "跳过分类", Condition: "mention_only 等确定性路径"},
			{EdgeID: "e_classify_rules", FromNodeID: NodeClassify, ToNodeID: NodeRules, Label: "继续", Condition: "分类完成或降级"},
			{EdgeID: "e_rules_score", FromNodeID: NodeRules, ToNodeID: NodeScore, Label: "兜底评分", Condition: "无强制规则命中"},
			{EdgeID: "e_rules_decision", FromNodeID: NodeRules, ToNodeID: NodeDecision, Label: "规则直接结束", Condition: "强制规则命中"},
			{EdgeID: "e_score_decision", FromNodeID: NodeScore, ToNodeID: NodeDecision, Label: "评分完成", Condition: "评分已计算"},
		},
	}
}
