// Deterministic reply-necessity scoring: S = clamp(A+I+C+V-P, 0, 100).
// The classifier never scores; it only classifies. Vectors come from the
// fixed scene table and penalties from deterministic facts.
// 确定性回复必要性评分：S = clamp(A+I+C+V-P, 0, 100)。
// 分类器只分类不打分；向量来自固定场景表，惩罚来自确定性事实。
package domain

import (
	"fmt"
	"strings"
)

// EngineConfig carries the proactive policy of one decision.
// EngineConfig 携带单次决策的主动参与策略。
type EngineConfig struct {
	AllowProactive bool
	// ProactiveMinIntervalMS is the hard minimum gap between non-directed
	// replies. Zero disables it.
	// ProactiveMinIntervalMS 是非定向回复之间的硬性最小间隔。为零表示关闭。
	ProactiveMinIntervalMS int
}

// ScorePenalty reasons recorded with a breakdown.
// 随评分细目记录的惩罚原因。
const (
	ScenePenaltyResolved = "already_resolved_penalty"
	ScenePenaltyRate     = "recent_activity_penalty"
	ScenePenaltyConflict = "scene_target_conflict"
)

// ScoreDecision reasons emitted by the score mapping.
// 评分映射产生的稳定原因码。
const (
	ReasonScoreReply       = "score_reply"
	ReasonLowScore         = "low_score"
	ReasonNoResponseNeeded = "no_response_needed"
	ReasonPrivateNormal    = "private_normal"
	ReasonPrivateClosing   = "private_closing"
	ReasonRateLimited      = "proactive_rate_limited"
	ReasonUnknownScene     = "unknown_scene"
	ReasonClassifierDown   = "systemone_unavailable"
	ReasonPrivateNoAnswer  = "private_semantic_unavailable"
)

// ScoreBreakdown is the explainable five-dimension result of one decision.
// ScoreBreakdown 是单次决策可解释的五维结果。
type ScoreBreakdown struct {
	PolicyVersion string   `json:"policy_version,omitempty"`
	Addressing    int      `json:"addressing"`
	Intent        int      `json:"intent"`
	Context       int      `json:"context"`
	Value         int      `json:"value"`
	Penalty       int      `json:"penalty"`
	Total         int      `json:"total"`
	Reasons       []string `json:"reasons,omitempty"`
}

// ScoreDecision computes the breakdown and maps the total to a decision.
// When the mandatory pass already returned a final action, callers skip this
// function; scoring only runs on the fall-through path.
// ScoreDecision 计算细目并把总分映射为决策。强制闸门已给出结论时调用方
// 跳过本函数；评分只在兜底路径运行。
func ScoreDecision(in Input, cls Classification, meta MetadataSignals) (ScoreBreakdown, Decision, string) {
	if in.Task.Kind == "group" && in.GroupParticipation {
		hard := EvaluateHardRules(in, cls, meta)
		return ScoreBreakdown{PolicyVersion: GroupParticipationVersion}, hard.Action, hard.ReasonCode
	}
	if usesV3Participation(in, cls) {
		hard := EvaluateHardRules(in, cls, meta)
		return ScoreBreakdown{PolicyVersion: v3ParticipationVersion}, hard.Action, hard.ReasonCode
	}
	scene, ok := SceneByID(cls.PrimaryScene)
	breakdown := ScoreBreakdown{}
	if !ok || !SceneHasVector(cls.PrimaryScene) {
		// Rule-only or unknown scenes never reach scoring; treat as ignore.
		// 纯规则场景或未知场景不会进入评分；按忽略处理。
		return breakdown, DecisionSilent, ReasonUnknownScene
	}
	breakdown.Addressing, breakdown.Intent, breakdown.Context, breakdown.Value, breakdown.Penalty =
		scene.A, scene.I, scene.C, scene.V, scene.P
	// A/B scenes classify as addressed only together with the target. A
	// conflict clamps addressing to the group level so a wrong scene cannot
	// reach the reply threshold by itself.
	// A/B 场景只有连同目标一致才算指向。冲突时把指向性压到群体档，
	// 避免错误场景仅凭向量到达回复阈值。
	directed := SceneDirected(cls.PrimaryScene)
	conflict := directed && cls.Target != TargetSelfAgent && cls.Target != TargetUnknown
	if conflict {
		breakdown.Addressing = 20
		breakdown.Reasons = append(breakdown.Reasons, ScenePenaltyConflict)
	}
	open := in.Task.Kind == "group" && cls.Proactive() && cls.Target != TargetHuman && cls.Target != TargetNone
	if open && cls.Available {
		if meta.Explicit {
			breakdown.Addressing = 40
			breakdown.Reasons = append(breakdown.Reasons, "explicit_address")
		}
		if strings.ContainsAny(in.Task.Message.Text, "?？") && breakdown.Intent < 25 {
			breakdown.Intent = min(25, breakdown.Intent+5)
			breakdown.Reasons = append(breakdown.Reasons, "question_evidence")
		}
		if in.Policy.AllowHistoryRead && in.RepliesToBot() {
			breakdown.Context = 15
			breakdown.Reasons = append(breakdown.Reasons, "quoted_bot_turn")
		}
	}
	if cls.Available && cls.AlreadyResolved >= 0.8 {
		breakdown.Penalty += 30
		breakdown.Reasons = append(breakdown.Reasons, ScenePenaltyResolved)
	} else if open && cls.Available && cls.AlreadyResolved >= 0.5 {
		breakdown.Value = max(0, breakdown.Value-5)
		breakdown.Reasons = append(breakdown.Reasons, "partially_resolved")
	}
	if !directed && !meta.Explicit && recentProactivePenalty(in) {
		breakdown.Penalty += 15
		breakdown.Reasons = append(breakdown.Reasons, ScenePenaltyRate)
	}
	breakdown.Total = clampScore(breakdown.Addressing + breakdown.Intent + breakdown.Context + breakdown.Value - breakdown.Penalty)
	decision, reason := mapSceneToDecision(in, cls, meta)
	return breakdown, decision, reason
}

// recentProactivePenalty reports whether the agent's recent proactive output
// is frequent enough to warrant the soft interruption penalty.
// recentProactivePenalty 报告机器人近期的主动输出是否频繁到值得施加软打扰惩罚。
func recentProactivePenalty(in Input) bool {
	intervalMS := in.Policy.MinReplyIntervalMS
	if in.Engine.ProactiveMinIntervalMS > intervalMS {
		intervalMS = in.Engine.ProactiveMinIntervalMS
	}
	if intervalMS > 0 {
		if since := in.BotLastSpoke(); since >= 0 && since*1000 < int64(intervalMS) {
			return true
		}
	}
	if in.Policy.MaxRepliesPerHour > 0 && in.BotRepliesLastHour() >= in.Policy.MaxRepliesPerHour {
		return true
	}
	return false
}

// proactiveRateExceeded reports the hard proactive rate limit for
// non-directed replies.
// proactiveRateExceeded 报告非定向回复的硬性主动频控。
func proactiveRateExceeded(in Input) bool {
	if in.Task.Kind != "group" {
		return false
	}
	if in.Policy.MaxRepliesPerHour > 0 && in.BotRepliesLastHour() >= in.Policy.MaxRepliesPerHour {
		return true
	}
	if interval := max(in.Policy.MinReplyIntervalMS, in.Engine.ProactiveMinIntervalMS); interval > 0 {
		if since := in.BotLastSpoke(); since >= 0 && since*1000 < int64(interval) {
			return true
		}
	}
	return false
}

func mapSceneToDecision(in Input, cls Classification, meta MetadataSignals) (Decision, string) {
	if in.Task.Kind == "private" {
		if _, closing := ScenePrivateSilent[cls.PrimaryScene]; closing && !meta.PrivateQuestion {
			return DecisionSilent, ReasonPrivateClosing
		}
		if cls.Incomplete() && !(cls.Direct() && cls.Target == TargetSelfAgent || meta.PrivateQuestion) {
			return DecisionSilent, ReasonNoResponseNeeded
		}
		return DecisionReply, ReasonPrivateNormal
	}
	// Group participation uses the six-field policy above. The scene engine
	// still interprets explicitly addressed task follow-ups and control-adjacent
	// scenes for its remaining callers.
	if meta.Explicit && cls.Target == TargetSelfAgent &&
		(cls.Class() == SceneClassG || cls.PrimaryScene == "H05" || cls.PrimaryScene == "K04") {
		return DecisionReply, ReasonExplicitMention
	}
	if !cls.Proactive() || cls.Target != TargetGroup || cls.Incomplete() || cls.AlreadyResolved >= 0.8 {
		return DecisionSilent, ReasonNoResponseNeeded
	}
	if !in.Engine.AllowProactive {
		return DecisionSilent, ReasonProactiveDisabled
	}
	if !in.Policy.PermissionGranted("qq.reply.current") {
		return DecisionSilent, ReasonNoResponseNeeded
	}
	if proactiveRateExceeded(in) {
		return DecisionSilent, ReasonRateLimited
	}
	return DecisionReply, ReasonOpenGroupReply
}

// clampScore bounds the total score to [0, 100].
// clampScore 把总分限制在 [0, 100]。
func clampScore(total int) int {
	switch {
	case total < 0:
		return 0
	case total > 100:
		return 100
	default:
		return total
	}
}

// String renders a breakdown for audit lines.
// String 把评分细目渲染为审计文本。
func (b ScoreBreakdown) String() string {
	return fmt.Sprintf("A=%d I=%d C=%d V=%d P=%d S=%d", b.Addressing, b.Intent, b.Context, b.Value, b.Penalty, b.Total)
}
