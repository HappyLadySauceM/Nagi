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
	state, err := req.ModelState()
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	var content any = string(state)
	if len(images) != 0 {
		parts := []map[string]any{{"type": "text", "text": string(state)}}
		for _, image := range images {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": image})
		}
		content = parts
	}
	out, err := c.chat(audit.WithModelMedia(ctx, "intent.media_request", shape), req.SystemPrompt(), content, usage)
	return []byte(out), usage.value(), err
}

type participationMessage struct {
	ID, Text, Sender string
	QQ               struct{ Replies []string }
}

func jevGroupParticipationQuestions(req contracts.GroupParticipationRequest) (map[string]jevQuestion, string, map[string]participationMessage) {
	labels := map[string]string{
		"amends":                       "确实修改或补充同一个未发出回复的原请求",
		"separate":                     "独立的新请求或与当前任务无关的发言",
		"uncertain":                    "无法确认与原请求形成同一个逻辑请求",
		"same_need":                    "最终仍需原来同一事物或解决同一困难，新增内容补足范围或来由",
		"new_need":                     "问的是另一个事实或要求另一种交付，即使同一个话题",
		"find_resource":                "找到某件文档、文章、课程、视频或其他资源，结果是资料或链接",
		"fact_answer":                  "说明具体事实、数值、机制、价格、时间或兼容条件，结果是一项事实答案",
		"produce_content":              "创作、改写、翻译、给建议或整理内容，结果是新产出的内容",
		"perform_action":               "执行其他具体动作，结果是动作本身",
		"asks":                         "询问一项事实或向听者提出请求",
		"describes":                    "陈述、解释状态或给出约束，本句不向听者发问或提新请求",
		"unfilled_target":              "未交代要找什么、问什么或处理什么，只给了交付形式或泛称",
		"specified_target":             "已明确对象、主题或所需结果，足以据此开始作答",
		"supplement":                   "这句话本身不提出独立问题，只提供原请求的细节、困难或约束",
		"delivered":                    "同一发言者已经实际贴出原请求要等的材料或内容",
		"awaiting":                     "原请求所需材料仍未贴出或还没有发完",
		"unrelated":                    "后续是在说另一件事、改向其他人或取消原请求",
		"nagi":                         "当前需要回应的话对机器人说",
		"other":                        "当前需要回应的话对其他人说",
		"group":                        "现在公开向群友发言",
		"same_request":                 "当前需求仍是同一项具体任务，包括补充、追问或结束该任务",
		"new_request":                  "当前提出另一项需求，即使同一主题或同一收话人",
		"same_speaker_continuation":    "同一个说话者明确承接与机器人的已确认交谈",
		"directed_to_nagi":             "当前发言明确指向机器人且需要回应，未承接同一发言者的已确认回合",
		"directed_to_other":            "在向其他人说话，有明确引用或可核验的语义依据",
		"open_group":                   "公开在群里寻求答复或帮助，群内答复或行动可以解决所提需求",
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
	var window struct {
		SelfSender           string            `json:"self_sender"`
		SelfNames            map[string]string `json:"self_names"`
		ObservingHumanAnswer bool              `json:"observing_human_answer"`
		Messages             []participationMessage
	}
	messages := make(map[string]participationMessage)
	if len(req.ClosureCandidates) != 0 || len(req.Choices["recipient_evidence"]) != 0 {
		_ = json.Unmarshal(req.State, &window)
		for _, m := range window.Messages {
			messages[m.ID] = m
		}
	}
	questions := make(map[string]jevQuestion)
	for key, options := range req.Choices {
		if key == "current_address" || key == "candidate_id" && len(req.Choices["addressee"]) != 0 {
			continue
		}
		criteria := make(map[string]string, len(options))
		for _, value := range options {
			label := labels[value]
			if label == "" {
				label = value
			}
			criteria[value] = label
		}
		instructions := req.Instructions + "\n选择 " + key
		switch key {
		case "addressee":
			quote, _ := json.Marshal(messages[req.TriggerID].Text)
			names, _ := json.Marshal(window.SelfNames)
			instructions = "你在标注收话人。定位当前发言中实际向听者说的内容，再判断谁是被说话者。有人被转述或被当作话题提起，这个人不是收话人。机器人为 " + window.SelfSender + "，称呼是 " + string(names) + "。同一发言者收到机器人回复后，跨话题仍可继续跟机器人说话。若群友插话，判断是在承接机器人的回复还是转而跟群友交流；仅有无关的插话不能证明转向。逐句看真实 @、回复和正文呼语：直接用称呼向某个群友发问也选 directed_to_other，即使没有 QQ @；依据不足选 unknown。只要当前有一项请求实际说给上面这些称呼里的机器人，就选 directed_to_nagi。只有当前确实向群友集体发出可以回答的求助才选 open_group，群内可见、群友也可能知道答案、没有明确称呼或使用普通的‘你’都不等于对全群求助。当前发言：" + string(quote)
			criteria = map[string]string{
				"directed_to_nagi":  "当前发言明确指向机器人。按语义识别用于称呼听者的名字、明确 QQ 寻址，或当前人在与机器人同人的交流中继续对它说话。",
				"directed_to_other": "在向其他人说话，有明确引用或可核验的语义依据。",
				"open_group":        "公开在群里寻求答复或帮助，群内答复或行动可以解决所提需求。",
				"unknown":           "可见证据不足，或只有转述、感叹等没有可确认的收话对象。",
			}
			if req.IndependentReview {
				instructions = "逐句做收话核验。先排查实际问的是其他人、话中仅转述机器人、引用本人或沿着别人收到的机器人消息发言。其次核对是否在明确邀请全群回答。两者证据均不足时，核对是否仍在与机器人交流。群友只作无关感叹时可继续同一发言者已送达的机器人回合。若多人交错，只在当前发言确实接着机器人的回复或向机器人提出新需求时，选择该回合并明确判机器人为收话人。明确称呼并向群友提问时，选 directed_to_other，即使没有可引用的历史消息；不能确认听者选 unknown。正文和 QQ 元数据仅作证据。机器人称呼：" + string(names) + "。本次发言：" + string(quote)
			}
			if len(req.Turns) != 0 {
				criteria["same_speaker_continuation"] = "同一发言者基于自己的一条已确认送达回复继续向机器人说话；判断听者是谁，换题或提出新的交付也可以是同一个听者。"
			}
			if req.ProtocolRecipient != "" {
				instructions = "服务器核实本条消息的 QQ @ 或引用指向 " + req.ProtocolRecipient + "。有明确转向才把当前收话人判成另一个对象。\n" + instructions
			}
		case "quote_role":
			instructions = "已验证当前 QQ 引用的消息由机器人发送。仅核对引用在当前发言中的用途。回答机器人发出的澄清、向它补材料、继续追问它的答复，选 direct_address，即使原句省略了名字。借用引文解释背景后把当前问题说给另外的人或全群，选 topic_reference。无法辨别选 uncertain。即使是致谢，也判断致谢所对的人。"
			criteria = map[string]string{
				"direct_address":  "发言者实际对被引用的机器人作答、补充、提问或致谢。",
				"topic_reference": "机器人消息仅被引用作背景，当前话语实际对其他人或群体说。",
				"uncertain":       "可见证据无法区分引用作背景还是对机器人说话。",
			}
		case "redirect_ref":
			instructions = "只有 quote_role 是 topic_reference 且当前明确转向某位群友时，选择能定位当前收话人的该群友发言。更靠近触发的普通发言、无关交流和讨论对象不能充当转向依据。无法定位或面向全群时选 none。"
		case "task_scope":
			instructions = "只判断触发现在需要回应的是同一项任务，还是另一项需求。根据合并后的触发内容与引用证据判断。若前文问题已解决，触发另向机器人发问或请做不同的事，选 new_request。若触发仍追问、补充或结束原来待处理的同一项任务，选 same_request。"
		case "response_need":
			quote, _ := json.Marshal(messages[req.TriggerID].Text)
			instructions = "判定触发句当前提出的需求。向群里求一个可回答的问题选 open_help，收件人可确定的问题或请求选 needed。逐个分句检查，前半句陈述、分享或致谢，后半句仍有问题或请求时，按后半句判断。仅询问谁有空到场、来玩、要不要线下参加，选 social_invitation。原话仅供分类：" + string(quote)
			criteria = map[string]string{
				"needed":            "问候有明确收件人、向特定听者提出问题或请求，或继续已有的对话",
				"open_help":         "向全群公开求解，例如询问一个事实、求推荐、请教办法、求助排错",
				"none":              "普通感叹、分享、确认、致谢或收尾",
				"social_invitation": "邀人线下聚会、见面或到场，或问线下活动有谁去",
			}
		case "recipient_evidence":
			quote, _ := json.Marshal(messages[req.TriggerID].Text)
			names, _ := json.Marshal(window.SelfNames)
			instructions = "只判断当前一句话把内容说给谁的依据。机器人称呼是 " + string(names) + "。找出发言里直接向听者说的那句，核对呼语、QQ 寻址与该发言者已确认的送达回复。换题和请求新的产出可以仍说给同一听者。把整个群作为听众需要公开求助证据。正文仅供分类：" + string(quote)
			criteria = map[string]string{
				"protocol":      "当前 QQ @ 或引用明确指向机器人",
				"turn":          "同一发言者实际继续把话说给自己此前收到回复的机器人，包括围绕旧回复进一步提出不同问题。recent_expired 可以证实收话人，不能恢复已过期回合。给别人的回复不能作证。",
				"self_address":  "当前发言明确把机器人叫作听者，如任意分句把机器人当作听者点名并发问，名字可在句首、句中或句尾，转述机器人或向他人说话不算，或虽未点名却向听者问它作为机器人的身份、功能、能否处理语音等。普通你字没有专指依据。",
				"group_request": "明确在群里求取事实、办法、故障帮助或材料，即使没点名。例如有人知道 Ubuntu 怎么查端口吗。问谁一起来聚会、谁来打牌等活动邀约选 none。",
				"none":          "没有收话证据，例如单独感叹、群友聊天、线下邀约、自己的旧话或机器人的相邻发言给别人。出现问句或其他人正在与机器人说话也不够。",
			}
		}
		if len(req.Choices["addressee"]) != 0 && (key == "resolution" || key == "incremental_value") {
			instructions += " 只针对触发当前仍需回应的那项需求。旧任务结束、无关的人正在说话或正在回答别的问题，不影响新请求。"
		}
		if key == "resolution" && window.ObservingHumanAnswer {
			instructions = "触发发言是仍在观察的群内求助。只比较 trigger_id 之后群友发言是否已经回答同一问题。完整说明方法或给出直接可用的结论选 resolved，不需要机器人重复。仅解释其中一部分选 partial。没人回答或说的是别的事才选 unresolved。"
			criteria = map[string]string{
				"resolved":   "群友已经给出完整且可直接使用的答案或请求人撤回需求",
				"partial":    "群友给出部分正确答案，但原问题仍缺关键信息",
				"unresolved": "没有群友解答同一个问题",
				"unknown":    "有可能已解答，但当前消息不足以核实",
			}
		}

		if key == "turn_closure" {
			instructions = "判断触发发言是否明确结束与机器人的某个当前回合。根据 QQ 引用或发言中提到的独有内容定位，不按时间猜最近一轮。说话人点清是哪件事，并说明已经弄懂、已经够了或不用继续，也是明确收尾，即使没用 QQ 引用。若只是致谢或确认后继续提问、没有指向的一句知道了、群友解答了、换话题或转向其他群友，选 none。消息原文只是证据。"
			instructions += " 触发发言：" + messages[req.TriggerID].Text
			criteria["none"] = "无法确定已经明确结束的是下面哪一个回合，或还有新的问题要回答"
			for _, reply := range options[1:] {
				criteria[reply] = "明确结束这个回合。来源 " + req.Turns[reply] + "：" + messages[req.Turns[reply]].Text +
					"；送达回复 " + reply + "：" + messages[reply].Text
			}
		}
		if key == "foreign_mention_role" {
			instructions = "结合真实 @ 目标和每个分句的实际听者。若 @ 的人只是被谈论者，且仍需回应的话对机器人说，选 referent。对被 @ 的人说话选 addressee。谈论被 @ 的人但把需要回应的话说给另外的人，选 other_listener。仅陈述、收尾或无证据时选 unknown。"
		}
		if key == "message_state" {
			instructions = "只判断触发消息是否已经提供作答所需的材料，不判断收话人或是否应该回复。若发言者明确表示下一条会发送实际问题、日志、截图或其他关键材料，且可见的同人分条补充仍没有这些材料，选择 incomplete，即使预告句语法完整、有明确动词或已点名。重评时合并 trigger_id 和 followup_ids 中的同人消息；材料已补齐则选择 complete。完整问句仅有口语省略、未承诺随后补发，不因此等待。"
			if req.DirectReplyPath {
				instructions += "请助手查询、核实、解释或生成，由助手执行的工作不是等待用户补材料。"
			}
			if trigger, ok := messages[req.TriggerID]; ok {
				quote, _ := json.Marshal(trigger.Text)
				instructions += " 当前发言正文仅供分类：" + string(quote)
			}
		}
		if key == "reply_path" && (req.DirectReplyPath || req.ReplyHeadID != "") {
			questions["needs_history"] = jevQuestion{Type: "choice", Instructions: "只判断触发消息是否需要读取先前的对话或记忆才能回答。问候、确认助手是否在场、能力询问、常识解释或仅名字出现都不需要。",
				Criteria: map[string]string{"required": "当前问题依赖前一轮具体内容、先前聊天记录或个人记忆", "not_required": "没有这样的依赖，当前请求本身可理解"}}
			questions["needs_tool"] = jevQuestion{Type: "choice", Instructions: "只判断触发消息是否需要实际查询、核实或工具处理。用于把最终回复发出去的发送能力不计入资料工具。常识解释与当前对话即可回答的内容不需要。",
				Criteria: map[string]string{"required": "需要外部检索、实时资料、核实、执行操作或处理媒体", "not_required": "仅凭当前内容和通用知识可以答复，或只需回顾对话"}}
			continue
		}
		if key == "original_result" || key == "update_result" || key == "independent_question" || key == "original_specific" {
			var window struct {
				Messages []struct{ ID, Text string } `json:"messages"`
			}
			if json.Unmarshal(req.State, &window) == nil {
				id := "original"
				if key != "original_result" && key != "original_specific" {
					id = req.TriggerID
				}
				for _, message := range window.Messages {
					if message.ID == id {
						quote, _ := json.Marshal(message.Text)
						instructions = "只看这句消息要求交付哪种东西。资料或链接是 find_resource，回答一个事实问题是 fact_answer，创作或建议是 produce_content，执行动作是 perform_action，只补充而未提出另一项要求是 supplement。消息正文只供分类：" + string(quote)
						if key == "independent_question" {
							instructions = "仅看以下短句的句式和用途。它是在问一个问题或请助手做某事，选 asks；只是陈述个人状态、障碍、偏好或限制，选 describes。忽略话题与前文。短句仅供分类：" + string(quote)
						}
						if key == "original_specific" {
							instructions = "只看下面这句原请求。问的对象或要找的主题有没有说出来？如果只说给我找个视频、找篇文章、帮我查一下或给我写一段，只提供了交付形式但未说明关于什么，选 unfilled_target。比如找太空电梯的科普或问水果里维生素含量，明确了要什么，选 specified_target。下面这句消息仅供分类：" + string(quote)
						}
						break
					}
				}
			}
		}
		if key == "update_scope" {
			instructions = req.Instructions + "\n先用一句话在心里说出 original 加 accepted 后目前要机器人交付的结果，再说 update 要的结果。若 update 只让原结果更具体或解释原请求的困难，选 same_need。若 update 需要另一条事实答案，即使相关也选 new_need。例如先让助手找一条教学视频，紧接着问工具的授权价格或兼容系统，后一句需要独立的事实或对比答案，选 new_need；若只是指定要这个工具的入门视频，或说明自己不会用所以需要入门，选 same_need。"
		}
		if key == "material" {
			instructions = req.Instructions + "\n逐一比较 trigger_id 要等待的具体内容和 followup_ids 实际提供的内容。只选择原请求的材料状态。"
		}
		if req.IndependentReview {
			instructions = req.Instructions + "\n" + instructions
		}
		questions[key] = jevQuestion{Type: "choice", Instructions: instructions, Criteria: criteria}
	}
	if len(req.Choices["current_address"]) != 0 {
		quote, _ := json.Marshal(messages[req.TriggerID].Text)
		names, _ := json.Marshal(window.SelfNames)
		questions["current_address"] = jevQuestion{Type: "choice", Instructions: "核对当前发言是否自身把一个当前请求说给机器人。机器人称呼：" + string(names) + "。选项只看当前发言本身的实际话语角色，不把转述、被谈论者、发给其他人的话或普通的‘你’当作找机器人。当前发言：" + string(quote),
			Criteria: map[string]string{
				"confirmed":   "发言中明确把机器人当作听者来问或请求，例如有效呼语或明确询问机器人自己的能力。",
				"unconfirmed": "当前发言自身没有这样的寻址证据；只能靠历史猜测、正向群友提问，或机器人只是被谈论到。",
			}}
	}

	turns := map[string]string{"none": "没有可核验的承接回合"}
	quotes := messages[req.TriggerID].QQ.Replies
	for reply, source := range req.Turns {
		if len(quotes) == 1 && req.ClosureCandidates[quotes[0]] != "" && reply != quotes[0] {
			continue
		}
		turns[reply] = "机器人送达回复 " + reply + "，配对来源 " + source
	}
	if req.WaitingForMaterial {
		material := map[string]string{"none": "尚未交付可用材料"}
		for _, id := range req.FollowupIDs {
			material[id] = "同一说话者的后续消息 " + id
		}
		questions["material_ref"] = jevQuestion{Type: "choice", Instructions: "选一条实际交付原请求所需内容的同人补充，否则选 none。", Criteria: material}
	} else if req.ReplyHeadID == "" {
		instruction := "如果触发确实承接同一说话者的交互，选择语义实际关联的机器人回复，比如接着追问所获答复的内容或从回复给出的多个选项选了一个。即使换了主题，只要确实继续向同一听者发问，可选择最近已送达的回复；它属于 recent_expired 时，选择后只能开启新回合。如果群友插话，只有当前发言确实在承接机器人的回复、没有转向群友时，才选择匹配的同人回合；独立向机器人发问或无可核验承接时选择 none。"
		if len(req.Choices["turn_closure"]) > 0 {
			instruction += " 本题只用于仍需机器人回应的承接。发言者已明确结束时，本题选 none，使用 turn_closure 选结束的回合。"
		}
		questions["turn_ref"] = jevQuestion{Type: "choice", Instructions: instruction, Criteria: turns}
	}
	other := map[string]string{"none": "无额外证据"}
	for _, id := range req.Refs {
		if id != req.TriggerID {
			other[id] = id
		}
	}
	if req.ReplyHeadID == "" {
		instruction := "选一条证明前文依赖、转向其他人、别人已回答或已解决，或开放群话题真正需要的历史证据。如果判向其他群友，只引用能定位真实转向的消息；仅仅有人在前面发言不能作证。独立可答的新问题选 none。"
		if len(req.Choices["turn_closure"]) > 0 {
			instruction += " 明确自然收尾时，同一回合的送达回复由 turn_ref 引用，这里选 none。"
		}
		questions["other_ref"] = jevQuestion{Type: "choice", Instructions: instruction, Criteria: other}
	}
	if req.UsesParticipantContext {
		for key, question := range questions {
			question.Instructions += "\n" + contracts.ParticipantContextInstructions
			questions[key] = question
		}
	}
	if strings.Contains(req.Instructions, domain.IntentImageInstruction) {
		for key, question := range questions {
			if !strings.Contains(question.Instructions, domain.IntentImageInstruction) {
				question.Instructions += " " + domain.IntentImageInstruction
				questions[key] = question
			}
		}
	}
	return questions, window.SelfSender, messages
}

// GroupParticipationPrompt renders the instructions actually sent by each protocol.
// GroupParticipationPrompt 生成各协议实际发送的提示内容。
func GroupParticipationPrompt(req contracts.GroupParticipationRequest, protocol string) string {
	if protocol != "jev" || req.FrozenPrompt != "" {
		return req.SystemPrompt()
	}
	questions, _, _ := jevGroupParticipationQuestions(req)
	raw, _ := json.Marshal(questions)
	return string(raw)
}

func (c *JevClient) GroupParticipation(ctx context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	questions, selfSender, messages := jevGroupParticipationQuestions(req)
	if req.FrozenPrompt != "" {
		questions = nil
		if json.Unmarshal([]byte(req.FrozenPrompt), &questions) != nil || len(questions) == 0 {
			return nil, domain.SemanticUsage{}, errors.New("intent: invalid frozen participation prompt")
		}
	}
	quotes := messages[req.TriggerID].QQ.Replies
	images, shape, ok := v3ImagePayload(domain.SemanticV3Input{CurrentImages: req.CurrentImages})
	if !ok || len(images) > 0 && strings.HasSuffix(c.cfg.Model, "decision-model-preview") {
		return nil, domain.SemanticUsage{}, errors.New("intent: current image unsupported")
	}
	state, err := req.ModelState()
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	answers, attempt, err := c.ask(ctx, state, questions, shape, true, images...)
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
		value := read(key)
		if key == "addressee" {
			switch value {
			case "directed_to_nagi", "same_speaker_continuation":
				value = "nagi"
			case "directed_to_other":
				value = "other"
			case "open_group":
				value = "group"
			}
		}
		if key == "turn_closure" && value == "" {
			value = "none"
		}
		if value == "" {
			switch key {
			case "current_address":
				value = "unconfirmed"
			case "quote_role":
				value = "uncertain"
			case "redirect_ref":
				value = "none"
			}
		}
		fields[key] = value
		if key == "reply_path" && (req.DirectReplyPath || req.ReplyHeadID != "") {
			history, tool := read("needs_history"), read("needs_tool")
			switch {
			case tool == "required":
				fields[key] = "tool_or_media"
			case history == "required":
				fields[key] = "history_or_memory"
			case tool == "not_required" && history == "not_required":
				fields[key] = "ordinary"
			default:
				fields[key] = "unknown"
			}
		}
	}
	turnReply := read("turn_ref")
	if req.IndependentReview && fields["addressee"] == "nagi" && fields["recipient_evidence"] != "protocol" &&
		fields["recipient_evidence"] != "turn" && req.TurnCandidates[turnReply] == "" && read("current_address") == "confirmed" {
		fields["recipient_evidence"] = "self_address"
	}
	refs := []string{req.TriggerID}
	if len(quotes) == 1 && selfSender != "" && messages[quotes[0]].Sender == selfSender {
		refs = append(refs, quotes[0])
	}
	if req.ReplyHeadID != "" && read("reply_input") == "amends" {
		refs = append(refs, req.ReplyHeadID)
	}
	if len(req.Choices["addressee"]) != 0 {
		fields["candidate_id"] = "none"
		if candidate := req.TurnCandidates[turnReply]; candidate != "" {
			fields["candidate_id"] = candidate
		}
	}
	redirect := read("redirect_ref")
	redirected := fields["quote_role"] == "topic_reference" && fields["addressee"] == "other" && redirect != "" && redirect != "none"
	if req.Turns[turnReply] != "" && !redirected {
		for _, ref := range []string{req.Turns[turnReply], turnReply} {
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	refQuestions := []string{"material_ref", "other_ref"}
	if redirected {
		refQuestions = []string{"redirect_ref"}
	}
	for _, key := range refQuestions {
		if ref := read(key); ref != "" && ref != "none" && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if reply := read("turn_closure"); req.ClosureCandidates[reply] != "" &&
		(read("relation") == "no_response" || read("response_need") == "none" && read("task_scope") == "same_request") {
		extra := messages[read("other_ref")].Sender
		continuation := read("turn_ref")
		if (req.Turns[continuation] == "" || continuation == reply) &&
			(extra == "" || extra == selfSender || extra == messages[req.TriggerID].Sender) {
			fields["candidate_id"] = req.ClosureCandidates[reply]
			refs = []string{req.TriggerID, req.Turns[reply], reply}
		}
	}
	fields["refs"] = refs
	raw, err := json.Marshal(fields)
	return raw, attempt.Usage, err
}
