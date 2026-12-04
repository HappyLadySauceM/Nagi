// Fixed scene catalog for group-chat response decisions, transcribed from
// docs/group-chat-agent-response-design.md §3 at 521d1ac. Vectors are initial
// engineering suggestions pending calibration against real data.
// 群聊发言决策的固定场景目录，转写自 521d1ac 的 docs/group-chat-agent-response-design.md 第 3 节。
// 各维量为初始工程建议，尚待真实群聊数据校准。
package domain

import "sort"

// SceneClass groups scenes by interaction relation.
// SceneClass 按交互关系对场景分组。
type SceneClass string

// Scene class letters A..L from the design document.
// 设计文档中的场景大类字母 A..L。
const (
	SceneClassA SceneClass = "A" // 明确与 Agent 对话
	SceneClassB SceneClass = "B" // 隐式延续 Agent 对话
	SceneClassC SceneClass = "C" // 面向群体的开放式对话
	SceneClassD SceneClass = "D" // 人类成员之间的定向对话
	SceneClassE SceneClass = "E" // 非任务型聊天
	SceneClassF SceneClass = "F" // 有主动介入价值
	SceneClassG SceneClass = "G" // 任务型协作
	SceneClassH SceneClass = "H" // 反馈与结束
	SceneClassI SceneClass = "I" // 非标准消息与分享
	SceneClassJ SceneClass = "J" // 多 Agent 协作
	SceneClassK SceneClass = "K" // 边界、权限与安全
	SceneClassL SceneClass = "L" // 系统事件与时序
)

// UnknownSceneID is returned when the classifier cannot recognize a scene.
// UnknownSceneID 表示分类器无法识别场景时的保守取值。
const UnknownSceneID = "U00"

// Scene is one fixed scene with its score vector (A, I, C, V, P).
// P is stored as a positive deduction.
// Scene 是一个固定场景及其评分向量 (A, I, C, V, P)；P 以正数扣分形式存储。
type Scene struct {
	ID    string
	Class SceneClass
	Title string
	A     int  // addressing 0-40 指向性
	I     int  // response intent 0-25 回复需求
	C     int  // context relevance 0-15 上下文关联
	V     int  // incremental value 0-20 增量价值
	P     int  // penalty 0-100 打扰成本
	Rules bool // false when no vector exists and mandatory rules decide 无向量，由强制规则决定
}

// sceneCatalog is the immutable scene table. K01/K05/L01/L02 have no vector:
// mandatory rules or external events decide them.
// sceneCatalog 是不可变场景表。K01/K05/L01/L02 无向量：由强制规则或外部事件决定。
var sceneCatalog = []Scene{
	{ID: "A01", Class: SceneClassA, Title: "@Agent 提问", A: 40, I: 25, C: 0, V: 15},
	{ID: "A02", Class: SceneClassA, Title: "直接称呼", A: 40, I: 25, C: 5, V: 15},
	{ID: "A03", Class: SceneClassA, Title: "引用 Agent 提问", A: 40, I: 25, C: 10, V: 15},
	{ID: "A04", Class: SceneClassA, Title: "明确下达任务", A: 40, I: 25, C: 5, V: 20},
	{ID: "A05", Class: SceneClassA, Title: "明确邀请参与", A: 40, I: 15, C: 5, V: 15},
	{ID: "B01", Class: SceneClassB, Title: "继续追问", A: 30, I: 25, C: 10, V: 15},
	{ID: "B02", Class: SceneClassB, Title: "回答 Agent 的问题", A: 30, I: 20, C: 15, V: 15},
	{ID: "B03", Class: SceneClassB, Title: "补充任务信息", A: 30, I: 20, C: 15, V: 15},
	{ID: "B04", Class: SceneClassB, Title: "纠正 Agent", A: 30, I: 20, C: 10, V: 15},
	{ID: "B05", Class: SceneClassB, Title: "修改上一轮结果", A: 30, I: 25, C: 10, V: 15},
	{ID: "C01", Class: SceneClassC, Title: "开放式提问", A: 20, I: 25, C: 0, V: 15},
	{ID: "C02", Class: SceneClassC, Title: "群体求助", A: 20, I: 25, C: 5, V: 15},
	{ID: "C03", Class: SceneClassC, Title: "征询成员意见", A: 20, I: 15, C: 5, V: 15},
	{ID: "C04", Class: SceneClassC, Title: "开放话题", A: 20, I: 15, C: 5, V: 10},
	{ID: "C05", Class: SceneClassC, Title: "头脑风暴", A: 20, I: 15, C: 5, V: 20},
	{ID: "D01", Class: SceneClassD, Title: "@其他用户", A: 0, I: 25, P: 20},
	{ID: "D02", Class: SceneClassD, Title: "称呼其他用户", A: 0, I: 25, P: 20},
	{ID: "D03", Class: SceneClassD, Title: "引用其他用户", A: 0, I: 5, C: 5, P: 20},
	{ID: "D04", Class: SceneClassD, Title: "向其他用户提问", A: 0, I: 25, C: 5, P: 20},
	{ID: "D05", Class: SceneClassD, Title: "人类连续交流", A: 0, I: 5, P: 40},
	{ID: "E01", Class: SceneClassE, Title: "日常闲聊", A: 10, I: 5, V: 5},
	{ID: "E02", Class: SceneClassE, Title: "玩笑、调侃", A: 0, I: 5, V: 5, P: 15},
	{ID: "E03", Class: SceneClassE, Title: "自言自语", P: 25},
	{ID: "E04", Class: SceneClassE, Title: "反问、感叹", A: 10},
	{ID: "E05", Class: SceneClassE, Title: "情绪表达", A: 10, I: 5, V: 5},
	{ID: "F01", Class: SceneClassF, Title: "纠正重大事实错误", A: 20, I: 20, C: 10, V: 20},
	{ID: "F02", Class: SceneClassF, Title: "群体问题长期未解决", A: 20, I: 25, C: 15, V: 20},
	{ID: "F03", Class: SceneClassF, Title: "已委派的风险提示", A: 30, I: 20, C: 15, V: 20},
	{ID: "F04", Class: SceneClassF, Title: "阶段性总结", A: 20, I: 10, C: 10, V: 15},
	{ID: "F05", Class: SceneClassF, Title: "已授权的主动提醒", A: 40, I: 20, C: 15, V: 20},
	{ID: "G01", Class: SceneClassG, Title: "分配任务", A: 40, I: 25, C: 15, V: 20},
	{ID: "G02", Class: SceneClassG, Title: "确认方案", A: 30, I: 25, C: 15, V: 20},
	{ID: "G03", Class: SceneClassG, Title: "查询进度", A: 30, I: 25, C: 15, V: 15},
	{ID: "G04", Class: SceneClassG, Title: "任务完成", A: 40, I: 25, C: 15, V: 20},
	{ID: "G05", Class: SceneClassG, Title: "任务失败或阻塞", A: 40, I: 20, C: 15, V: 20},
	{ID: "H01", Class: SceneClassH, Title: "感谢", A: 40, C: 5, P: 25},
	{ID: "H02", Class: SceneClassH, Title: "表情反馈", A: 10, P: 15},
	{ID: "H03", Class: SceneClassH, Title: "简单确认", A: 30, C: 5, P: 25},
	{ID: "H04", Class: SceneClassH, Title: "对话结束", A: 30, C: 5, P: 25},
	{ID: "H05", Class: SceneClassH, Title: "负面反馈与修正", A: 30, I: 25, C: 10, V: 15},
	{ID: "I01", Class: SceneClassI, Title: "单独发送链接", A: 10, I: 5, V: 5},
	{ID: "I02", Class: SceneClassI, Title: "单独发送文件", A: 10, I: 5, C: 5, V: 5},
	{ID: "I03", Class: SceneClassI, Title: "单独发送图片/视频/语音", A: 10, I: 5, V: 5},
	{ID: "I04", Class: SceneClassI, Title: "转发或引用", A: 0, I: 5, C: 5, V: 5},
	{ID: "I05", Class: SceneClassI, Title: "消息尚未完整", A: 40, I: 10, C: 5, V: 10, P: 15},
	{ID: "J01", Class: SceneClassJ, Title: "指定其他 Agent", A: 0, I: 25, P: 40},
	{ID: "J02", Class: SceneClassJ, Title: "指定多个 Agent", A: 40, I: 25, C: 5, V: 20},
	{ID: "J03", Class: SceneClassJ, Title: "多 Agent 均可回答", A: 20, I: 25, C: 5, V: 15},
	{ID: "J04", Class: SceneClassJ, Title: "Agent 任务交接", A: 40, I: 25, C: 15, V: 15},
	{ID: "J05", Class: SceneClassJ, Title: "无意义互相回应", P: 40},
	{ID: "K02", Class: SceneClassK, Title: "停止任务", A: 40, I: 25, C: 15, V: 20},
	{ID: "K03", Class: SceneClassK, Title: "人类隐私讨论", P: 20},
	{ID: "K04", Class: SceneClassK, Title: "直接越权请求", A: 40, I: 25},
	{ID: "L03", Class: SceneClassL, Title: "成员进出", C: 5},
	{ID: "L04", Class: SceneClassL, Title: "已授权定时事件", A: 40, I: 25, C: 15, V: 15},
	{ID: "L05", Class: SceneClassL, Title: "连续发送多条消息", A: 40, I: 10, C: 5, V: 10, P: 15},
	{ID: UnknownSceneID, Class: "U", Title: "未识别", A: 0, I: 10, V: 5, P: 10},
}

// scenesByID indexes the catalog for constant-time lookup.
// scenesByID 为目录提供常数时间查找。
var scenesByID = func() map[string]Scene {
	out := make(map[string]Scene, len(sceneCatalog))
	for _, scene := range sceneCatalog {
		out[scene.ID] = scene
	}
	return out
}()

// SceneByID returns the fixed scene entry for one scene id.
// SceneByID 返回一个场景 ID 对应的固定场景条目。
func SceneByID(id string) (Scene, bool) {
	scene, ok := scenesByID[id]
	return scene, ok
}

// SceneCatalog returns the model-selectable scenes. Retired J entries are only for historical lookup.
// SceneCatalog 返回模型可选场景；退役的 J 类仅供历史查询。
func SceneCatalog() []Scene {
	out := make([]Scene, 0, len(sceneCatalog))
	for _, scene := range sceneCatalog {
		if scene.Class != SceneClassJ {
			out = append(out, scene)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SelectableScene reports whether a live model may choose this scene.
// SelectableScene 报告实时模型是否可以选择此场景。
func SelectableScene(id string) bool {
	scene, ok := SceneByID(id)
	return ok && scene.Class != SceneClassJ
}

// SceneHasVector reports whether the scene carries a score vector; rule-only
// scenes (K01/K05/L01/L02) must be decided by mandatory rules or events.
// SceneHasVector 报告场景是否带评分向量；纯规则场景（K01/K05/L01/L02）
// 必须由强制规则或事件决定。
func SceneHasVector(id string) bool {
	scene, ok := scenesByID[id]
	return ok && (scene.A > 0 || scene.I > 0 || scene.C > 0 || scene.V > 0 || scene.P > 0)
}

// SceneDirected reports whether the scene class represents conversation
// directed at this agent (A/B).
// SceneDirected 报告场景大类是否代表指向本 Agent 的对话（A/B）。
func SceneDirected(id string) bool {
	scene, ok := scenesByID[id]
	return ok && (scene.Class == SceneClassA || scene.Class == SceneClassB)
}

// SceneProactive reports whether the scene class describes proactive
// participation without a direct address (C/F).
// SceneProactive 报告场景大类是否属于无明确指向的主动参与（C/F）。
func SceneProactive(id string) bool {
	scene, ok := scenesByID[id]
	return ok && (scene.Class == SceneClassC || scene.Class == SceneClassF)
}

// ScenePrivateSilent lists scenes that stay silent in private chats
// even though private messages are addressed by construction: ack, farewell,
// SceneClosingAck 列出私聊中保持沉默的确认/告别场景；
// jokes and rhetorical remarks need no response. 私聊中确认、告别、玩笑与反问无需回应。
var ScenePrivateSilent = map[string]struct{}{
	"H01": {}, "H02": {}, "H03": {}, "H04": {}, "E02": {}, "E03": {}, "E04": {},
}
