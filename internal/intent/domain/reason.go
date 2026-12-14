// Human-readable explanations for stable intent reason codes.
// 稳定意图原因码的人类可读说明。
package domain

var reasonText = map[string]string{
	RetiredIntentPolicy: "旧版意图策略的记录仅供查看，无法比较回放",
	// Scene engine codes.
	// 场景引擎原因码。
	"explicit_mention":       "明确 @ 或引用机器人",
	"scene_directed":         "当前发言指向本机器人",
	ReasonFocusConfirmation:  "回答了机器人上一轮的确认请求",
	ReasonFocusChoice:        "回答了机器人上一轮提供的选项",
	ReasonFocusMaterial:      "补充了机器人索取的材料",
	ReasonFocusQuestion:      "应机器人邀请提出问题",
	ReasonFocusFollowup:      "同一位群友继续向机器人提问",
	ReasonTurnClosed:         "发言者明确结束所选回合",
	ReasonFocusClosed:        "发送者已确认或结束本轮对话",
	ReasonTargetOther:        "当前消息面向其他接收者",
	ReasonFocusOther:         "判断这句话在问其他群友",
	"thread_continuation":    "隐式延续与机器人的对话",
	"score_reply":            "回复必要性评分达到回复阈值",
	"wait_low_confidence":    "对主动发言场景把握不足，先等待",
	"name_reference_only":    "仅提及机器人、致谢或告别",
	"wait_score":             "评分处于等待区间",
	"wait_merge":             "消息未完整，等待合并",
	"wait_no_new_evidence":   "等待期间没有新证据，结束等待",
	"wait_timeout":           "等待超时，取消本次回复",
	"merged_into_request":    "并入同一会话的未决等待请求",
	"superseded_by_explicit": "新的明确召唤取代未决等待",
	"low_score":              "回复必要性评分不足",
	"no_response_needed":     "无需回复",
	"proactive_disabled":     "作用域未授权主动参与",
	"proactive_rate_limited": "主动发言频控已到上限",
	"silenced":               "发送者被静默，定向互动被抑制",
	"mute_requested":         "已记录静默指令",
	"unmute_requested":       "已解除静默",
	"no_owned_request":       "没有属于当前发送者的可取消请求",
	"control_not_addressed":  "控制指令未明确指向本机器人",
	"stop_requested":         "收到停止指令",
	"invalid_event":          "重复或无效事件",
	"bot_sender":             "机器人消息不触发回复",
	"not_addressed":          "仅明确指向模式且未被指向",
	"private_normal":         "私聊正常消息按一对一策略回复",
	"private_closing":        "私聊确认或告别，保持安静",
	"unknown_scene":          "场景无法识别，保守沉默",
	"reply":                  "等待请求以回复结束",
	"observed":               "等待请求以观察结束",
	"source_recalled":        "来源消息被撤回",
	"stale_origin_job":       "来源任务已终止，清理未决等待",
	"resolved_by_others":     "问题已被其他成员解决",

	"observe_human_answer":       "先观察群友是否回答开放问题",
	"wait_unanswered":            "观察结束，群内仍有可补充的问题",
	"wait_observation_elapsed":   "观察期内没有新证据，沿用原判断",
	"wait_observation_stale":     "发送前观察证据已变化或失效，取消回复",
	ReasonOpenGroupReply:         "群内有尚待回应的开放需求，机器人可以提供有效补充",
	ReasonParticipationUncertain: "对话归属未确定",

	// Degradation codes.
	// 降级原因码。
	"systemone_unavailable":        "场景分类不可用，群聊保持安静",
	"private_semantic_unavailable": "私聊分类不可用，按一对一策略回复",

	// Policy gates.
	// 策略闸门。
	"policy_disabled":  "作用域未启用",
	"storage_disabled": "作用域未启用消息存储",
	"observe_only":     "作用域处于仅观察模式",

	// Legacy codes kept so historical decisions stay readable.
	// 保留旧原因码，保证历史决策仍可读。
	"semantic_direct_call":           "语义确认呼叫本机器人",
	"call_addressing_uncertain":      "无法确认呼叫本机器人",
	"awaiting_content":               "等待同一位发送人补充内容",
	"awaited_content_received":       "已收到同一位发送人补充的内容",
	"direct_name_call":               "直接呼叫机器人名称",
	"unanswered_call_followup":       "同一人追问尚未回应的呼叫",
	"active_thread_continuation":     "延续机器人最近的话题",
	"topic_ambiguous":                "无法可靠关联活跃话题",
	"topic_personal_exit":            "发言者退出，话题仍活跃",
	"topic_close":                    "话题已结束",
	"interjection":                   "适合自然插话",
	"directed_to_bot":                "识别为对机器人发言",
	"addressed_to_other":             "正在与另一位真人对话，优先抑制",
	"closing":                        "告别结束，保持安静",
	"ambiguous":                      "语义结果不明确",
	"no_decision_question":           "没有决策问题，群聊保持安静",
	"private_normal_legacy":          "私聊正常问候/提问/闲聊，按一对一策略回复",
	"always_reply":                   "回复模式要求始终回复",
	"cooldown":                       "未达到最小回复间隔",
	"rate_limited":                   "达到每小时回复上限",
	"rules_sufficient":               "规则已给出结论，无需语义判定",
	"semantic_unavailable":           "语义服务不可用",
	"rule_blocked":                   "规则明确拦截",
	"force_reply":                    "版本化规则要求回复",
	"model_media_audit_start_failed": "模型请求因审计启动失败被拦截",
}

// ReasonText returns a concise Chinese explanation, falling back to the raw
// stable reason code when no translation is registered.
// ReasonText 返回简短中文说明；未登记时回退到稳定原因码本身。
func ReasonText(code string) string {
	if text, ok := reasonText[code]; ok {
		return text
	}
	return code
}
