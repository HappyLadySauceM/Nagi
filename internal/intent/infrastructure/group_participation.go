package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func (c *LocalClient) GroupParticipation(ctx context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	usage := &semanticUsageCounter{}
	images, shape, ok := v3ImagePayload(domain.SemanticV3Input{CurrentImages: req.CurrentImages})
	if !ok {
		return nil, domain.SemanticUsage{}, errors.New("intent: invalid current image")
	}
	var content any = string(req.State)
	if len(images) != 0 {
		parts := []map[string]any{{"type": "text", "text": string(req.State)}}
		for _, image := range images {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": image})
		}
		content = parts
	}
	out, err := c.chat(audit.WithModelMedia(ctx, "intent.media_request", shape), req.SystemPrompt(), content, usage)
	return []byte(out), usage.value(), err
}

func (c *JevClient) GroupParticipation(ctx context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	labels := map[string]string{
		"delivered":                    "同一发言者已经实际贴出原请求要等的材料或内容",
		"awaiting":                     "原请求所需材料仍未贴出或还没有发完",
		"unrelated":                    "后续是在说另一件事、改向其他人或取消原请求",
		"same_speaker_continuation":    "同一个说话者明确承接与机器人的已确认交谈",
		"directed_to_nagi":             "直接向机器人发问或提出请求，未承接已确认回合",
		"directed_to_other":            "在向其他人说话，有明确引用或可核验的语义依据",
		"open_group":                   "给群里的人提出开放问题或邀请有帮助的参与",
		"no_response":                  "只分享、确认、致谢、收尾，或现在无需回复",
		"unknown":                      "可见证据不足",
		"referent":                     "第三人称提及加上机器人需要回应的问句、请求或承接。例：正与机器人交谈时说 member_2 最喜欢玩三角洲，你知道嘛",
		"addressee":                    "直接向被提及者本人发问或下请求，例：member_2 你最喜欢玩什么",
		"other_listener":               "谈论了被提及者，并明确点名向另一位群友发问，例：member_2 最喜欢玩三角洲，老王你知道嘛",
		"complete":                     "当前可直接作答；所承诺发送的关键材料已经附齐，或作答无需额外材料",
		"incomplete":                   "当前只是预告或前半条；明确承诺下一条发送关键材料，但在可见消息中尚未发送",
		"unresolved":                   "当前需求仍未解决",
		"partial":                      "只解决了一部分",
		"resolved":                     "需求已经解决或撤回",
		"useful":                       "此刻回复会提供有用的新信息或行动",
		"redundant":                    "其他人已回答或此刻重复已有内容",
		"ordinary":                     "仅凭当前交互与通用知识可直接回答的低风险普通问答",
		"history_or_memory":            "依赖获准的聊天历史、个人偏好或过往事件",
		"tool_or_media":                "需要工具、实时查询、附件媒体、核实或全文检查",
		"same_speaker_confirmed_reply": "轻度歧义，以同一发言者的已确认回复作证据",
	}
	questions := make(map[string]jevQuestion)
	for key, options := range req.Choices {
		criteria := make(map[string]string, len(options))
		for _, value := range options {
			label := labels[value]
			if label == "" {
				label = value
			}
			criteria[value] = label
		}
		instructions := req.Instructions + "\n选择 " + key
		if key == "foreign_mention_role" {
			instructions = "先看 trigger_id 有没有一句仍需 agent 回应的问话、请求或承接，再看正文中的 @ 成员别名。选 referent 要同时满足两个条件：@ 的人是正在谈论的第三人称，并且话说给 agent、需要 agent 回应。发言者正在与 agent 交谈时，member_2 最喜欢玩三角洲，你知道嘛 选 referent。member_2 你最喜欢玩什么 直接向被提及者发问，选 addressee。若在问句中用另一位群友的名字（member_2 最喜欢玩三角洲，老王你知道嘛？），收话者是老王，选 other_listener。只有陈述（member_2 最喜欢玩三角洲。）、明确结束交谈或不能确定还有机器人要回应的需求时，选 unknown。"
		}
		if key == "relation" && len(req.Choices["foreign_mention_role"]) != 0 {
			instructions = "先看 trigger_id 是在谈论被 @ 的人，还是向该人发问。member_2 最喜欢玩三角洲，你知道嘛 先谈论 member_2 再问听者知不知道；若发言者和 agent 有相连的已确认回合、没有转向他人的证据，就选 same_speaker_continuation。member_2 你最喜欢玩什么 则直接问 member_2，选 directed_to_other，即使发言者先前在和机器人说话。若没有承接、明确对话方向或可验证的群体邀请，选 unknown。"
		}
		if key == "message_state" {
			instructions = "只判断触发消息是否已经提供作答所需的材料，不判断收话人或是否应该回复。若发言者明确表示下一条会发送实际问题、日志、截图或其他关键材料，且可见的同人分条补充仍没有这些材料，选择 incomplete，即使预告句语法完整、有明确动词或已点名。重评时合并 trigger_id 和 followup_ids 中的同人消息；材料已补齐则选择 complete。完整问句仅有口语省略、未承诺随后补发，不因此等待。"
		}
		if key == "material" {
			instructions = req.Instructions + "\n逐一比较 trigger_id 要等待的具体内容和 followup_ids 实际提供的内容。只选择原请求的材料状态。"
		}
		questions[key] = jevQuestion{Type: "choice", Instructions: instructions, Criteria: criteria}
	}
	turns := map[string]string{"none": "没有可核验的承接回合"}
	for reply, source := range req.Turns {
		turns[reply] = "机器人送达回复 " + reply + "，配对来源 " + source
	}
	if req.WaitingForMaterial {
		material := map[string]string{"none": "尚未交付可用材料"}
		for _, id := range req.FollowupIDs {
			material[id] = "同一说话者的后续消息 " + id
		}
		questions["material_ref"] = jevQuestion{Type: "choice", Instructions: "选一条实际交付原请求所需内容的同人补充，否则选 none。", Criteria: material}
	} else {
		questions["turn_ref"] = jevQuestion{Type: "choice", Instructions: "如果触发确实承接同一说话者的交互，选择对应机器人回复。独立可答的新问题或没有可核验承接时选择 none。", Criteria: turns}
	}
	other := map[string]string{"none": "无额外证据"}
	for _, id := range req.Refs {
		if id != req.TriggerID {
			other[id] = id
		}
	}
	questions["other_ref"] = jevQuestion{Type: "choice", Instructions: "选一条证明前文依赖、转向其他人、别人已回答或已解决，或开放群话题真正需要的历史证据。独立可答的新问题选 none。", Criteria: other}
	images, shape, ok := v3ImagePayload(domain.SemanticV3Input{CurrentImages: req.CurrentImages})
	if !ok || len(images) > 0 && strings.HasSuffix(c.cfg.Model, "decision-model-preview") {
		return nil, domain.SemanticUsage{}, errors.New("intent: current image unsupported")
	}
	answers, attempt, err := c.ask(ctx, req.State, questions, shape, true, images...)
	if err != nil {
		return nil, attempt.Usage, err
	}
	read := func(key string) string {
		var answer struct{ Choice, Label, Category string }
		if json.Unmarshal(answers[key], &answer) == nil {
			for _, value := range []string{answer.Choice, answer.Label, answer.Category} {
				if _, ok := questions[key].Criteria[value]; ok {
					return value
				}
			}
		}
		return ""
	}
	fields := make(map[string]any, len(req.Choices)+1)
	for key := range req.Choices {
		fields[key] = read(key)
	}
	refs := []string{req.TriggerID}
	if reply := read("turn_ref"); req.Turns[reply] != "" {
		refs = append(refs, req.Turns[reply], reply)
	}
	for _, key := range []string{"material_ref", "other_ref"} {
		if ref := read(key); ref != "" && ref != "none" && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	fields["refs"] = refs
	raw, err := json.Marshal(fields)
	return raw, attempt.Usage, err
}
