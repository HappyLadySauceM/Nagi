package infrastructure

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
)

func (c *LocalClient) ParticipationModelIdentity() (protocol, model string) {
	return "openai", c.Config.Model
}

func (c *SystemOneClient) ParticipationModelIdentity() (protocol, model string) {
	return "systemone", c.cfg.Model
}

func (c *LocalClient) GroupParticipation(ctx context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	usage := &semanticUsageCounter{}
	state, err := req.ModelState()
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	out, err := c.chatResponse(ctx, req.SystemPrompt(), string(state), usage, true)
	return []byte(out), usage.value(), err
}

var participationCriteria = map[string]map[string]string{
	"addressee": {
		"bot":     "真正收话人是机器人。当前称呼、QQ 寻址或自己的已送达回合支持此选项。若当前明确叫另一位听者，即使内容继续之前的话题，也应选 other。",
		"other":   "当前在向一位其他人说话。正文先叫一个与机器人不同的名字再对‘你’提出问题或请求，就是向对方说话，即使历史没有给出对方别名，或同一发言者刚收到机器人答复。",
		"group":   "当前问任意愿意响应的群友。例如公开征求一个做法、资料或排错建议。没人称呼机器人时，仍可明确面向全群。",
		"unknown": "真实对象无法确定，例如只有模糊的你、相邻却无关的消息或多人交错而听者不清楚。",
	},
	"relation": {
		"new":          "新需求或独立发言，不必延续旧话题；当前仍可明确在问同一个机器人。",
		"continuation": "继续询问同一件事或进一步追问自己的已送达答复。",
		"supplement":   "提供同一请求需要的条件、材料或对机器人澄清的回答。",
		"correction":   "当前发言人订正自己的同一请求或对已确认答复指出具体错误。",
		"closure":      "当前发言明确结束或撤回唯一可核对的同一回合，没有新的回应需求。",
	},
	"response_need": {
		"needed":   "一对一明确寻求回答、帮助或执行；向机器人继续追问、订正或补齐材料后仍需回答也是需要回应。公开请任意群友解答的明确问句应选 can_help。",
		"can_help": "向任何群友公开索要一个可用的办法、事实或建议，而且机器人能够补足实际缺口。公开求助即使用明确的问句也选 can_help。",
		"none":     "普通分享、感叹、附和、致谢、收尾、普通线下邀约、已被完整回答或没有新增价值。",
	},
	"reply_path": {
		"ordinary":          "现有文本和通用知识足够。",
		"history_or_memory": "回答依赖此前的聊天或授权记忆，例如问自己平时喜欢什么、以前说过什么。缺少可用记忆不改变该需求。",
		"tool_or_media":     "必须检索实时信息、核实资料、执行操作或处理媒体。",
	},
	"control": {
		"none":              "没有控制意图。",
		"mute_request":      "明确要求当前机器人在此会话保持安静。",
		"unmute_request":    "要求当前机器人解除静默。",
		"stop_task":         "明确停止机器人正在推进的同一任务。",
		"overreach_request": "请求机器人提供他人隐私、凭据等越权内容。",
	},
}

var participationRecipientLabels = map[string]string{
	"unknown": "address_unclear",
	"other":   "directed_to_other_person",
	"bot":     "directed_to_this_robot",
	"group":   "open_to_group",
}

type participationMessage struct {
	ID, Text, Sender string
	QQ               struct{ Replies []string }
}

const pendingRelationSeparator = "@"

// participationRefChoices uses SystemOne's single-choice contract to select a verified reference set.
// participationRefChoices 使用 SystemOne 的单选契约选择成组的证据引用。
func participationRefChoices(req contracts.GroupParticipationRequest, messages map[string]participationMessage, pendingID string) map[string]string {
	criteria := make(map[string]string)
	add := func(refs []string, label string) {
		criteria[strings.Join(refs, ",")] = label
	}
	add([]string{req.TriggerID}, "只有触发消息支持此判断")
	if pendingID != "" {
		add([]string{req.TriggerID}, "仅需要当前触发，没有额外的会话证据")
	}
	for _, id := range req.Refs {
		if id == pendingID {
			add([]string{req.TriggerID, id}, "当前触发和同一发言者尚未收到回复的原请求 "+id+"；仅用于本条确实补充、订正、转交或结束这项原请求")
		} else if id != req.TriggerID {
			add([]string{req.TriggerID, id}, "触发与支持判断的消息 "+id)
		}
		if source := req.Turns[id]; id != req.TriggerID && source != "" && source != req.TriggerID {
			add([]string{req.TriggerID, source, id}, "触发、来源 "+source+" 和同一发言人的已送达回复 "+id)
		}
		if quotes := messages[req.TriggerID].QQ.Replies; len(quotes) == 1 && id != quotes[0] && id != req.TriggerID && slices.Contains(req.Refs, quotes[0]) {
			add([]string{req.TriggerID, quotes[0], id}, "触发、QQ 引用 "+quotes[0]+" 与真实转向或解答证据 "+id)
		}
	}
	return criteria
}

func systemOneGroupParticipationQuestions(req contracts.GroupParticipationRequest) map[string]systemOneQuestion {
	var window struct {
		ConversationKind string `json:"conversation_kind"`
		Messages         []participationMessage
		SelfNames        map[string]string `json:"self_names"`
		PendingRequestID string            `json:"pending_request_id"`
		CurrentImage     map[string]string `json:"current_image_evidence_untrusted"`
	}
	_ = json.Unmarshal(req.State, &window)
	messages := make(map[string]participationMessage, len(window.Messages))
	for _, m := range window.Messages {
		messages[m.ID] = m
	}
	questions := make(map[string]systemOneQuestion, len(req.Choices)+1)
	trigger, _ := json.Marshal(messages[req.TriggerID].Text)
	botNames, _ := json.Marshal(window.SelfNames)
	pendingID := window.PendingRequestID
	pending := messages[pendingID]
	var pendingEvidence string
	if pending.ID == "" || pending.ID == req.TriggerID || pending.Sender == "" || pending.Sender != messages[req.TriggerID].Sender || !slices.Contains(req.Refs, pendingID) {
		pendingID = ""
	} else {
		prior, _ := json.Marshal(pending.Text)
		pendingEvidence = "同一发言者的两条消息。待答原请求 " + pendingID + "：" + string(prior) +
			"；当前触发 " + req.TriggerID + "：" + string(trigger) + "。"
		if description := window.CurrentImage["description"]; description != "" {
			caption, _ := json.Marshal(description)
			pendingEvidence += "当前附件的不可信视觉说明：" + string(caption) + "。只可用于判断附件与任务是否相关。"
		}
	}
	for key, options := range req.Choices {
		criteria := make(map[string]string, len(options))
		for _, option := range options {
			label := option
			if key == "addressee" && participationRecipientLabels[option] != "" {
				label = participationRecipientLabels[option]
			}
			criteria[label] = option
			if description := participationCriteria[key][option]; description != "" {
				criteria[label] = description
			}
		}
		instructions := req.Instructions + "\n只为 " + key + " 选择一个值，结合其他字段的含义与同一组证据。"
		switch key {
		case "addressee":
			recipientQuestion := "这条发言现在说给谁？先核对当前正文的呼语，再看 QQ 寻址及历史。同一话题中明确呼唤其他人时选 " +
				participationRecipientLabels["other"] + "。任何群友都可以回答的公开求助选 " + participationRecipientLabels["group"] +
				"。当前明确向机器人发言选 " + participationRecipientLabels["bot"] + "。缺少收话依据选 " +
				participationRecipientLabels["unknown"] + "。"
			if window.ConversationKind == "private" {
				recipientQuestion = "这是一对一私聊。通常与机器人交谈选 " + participationRecipientLabels["bot"] +
					"。讨论、转发或引用第三人仍可在对机器人说。仅确实转向其他人才选 " + participationRecipientLabels["other"] + "。"
				criteria[participationRecipientLabels["bot"]] = "私聊对端正在向机器人发言，包括普通问候和独立的新请求。"
			}
			recipientEvidence := "机器人的称呼：" + string(botNames) + "。触发正文作为证据：" + string(trigger)
			if req.SpeakerBackgroundByAlias {
				instructions = contracts.ParticipantRecipientInstructions + "\n" + recipientQuestion + "\n" + instructions + "\n" + recipientEvidence
			} else {
				instructions = recipientQuestion + recipientEvidence + "\n" + instructions
			}
			if req.LeadingNameCall {
				instructions = contracts.LeadingNameCallEvidence + "\n" + instructions
				criteria[participationRecipientLabels["bot"]] = "原文开头是已由服务端核对的机器人呼语，随后的问题或请求就说给这个机器人。当前发言者与机器人是不同的人。"
				criteria[participationRecipientLabels["other"]] = "当前正文或 QQ 寻址给出具体的其他听者，并实际向该听者说话。不是正在说话的发言人，也不是仅被提及、引用或讨论的人。"
			}
		case "response_need":
			instructions = "当前触发是否仍需要一个实质性回应？公开询问任意群友且确有可填补的缺口时选 can_help。还没发的截图或日志属于预告；普通分享、致谢及收尾选 none。触发正文作为证据：" + string(trigger) + "\n" + instructions
		}
		if evidence := req.NameAddressEvidence(); evidence != "" && (key == "addressee" || key == "response_need") {
			instructions = evidence + "\n" + instructions
		}
		if pendingID != "" {
			switch key {
			case "relation":
				instructions = pendingEvidence + "\n它是对原请求做了什么，还是独立发言？"
				criteria["new"] = "可独立理解的新需求、闲聊或分享，无须修改原请求，也没有给原请求提供材料。"
				for relation, description := range map[string]string{
					"supplement": "给这条待答原请求补上所需材料或条件，例如原先请排错，现在提交相关故障截图，任务目标不变。",
					"correction": "修改这条待答原请求的收话人或具体要求。明确把之前的问题改交别人回答也属于 correction。",
					"closure":    "明确结束、撤回或报告解决这条待答原请求，无须它再交付。",
				} {
					criteria[relation+pendingRelationSeparator+pendingID] = description
					if len(req.Turns) == 0 {
						delete(criteria, relation)
					} else {
						criteria[relation] += " 此选项只适用于已送达的另一回合。"
					}
				}
			case "addressee":
				instructions = pendingEvidence + "\n若本条正在补原请求的材料而没有改向，收话人沿用原请求中的呼语或 QQ 寻址。" +
					"若明确把同一请求改交别人，选 directed_to_other_person；提到让机器人不用再答不表示仍在请机器人回答。\n" + instructions
			}
		}

		questions[key] = systemOneQuestion{Type: "choice", Instructions: instructions, Criteria: criteria}
	}
	criteria := participationRefChoices(req, messages, pendingID)
	refsInstructions := req.Instructions + "\n" + req.EvidenceInstructions
	if pendingID != "" {
		refsInstructions = pendingEvidence + "\n如果当前正在补材料、改要求、转交或结束原请求，选 " + req.TriggerID + "," + pendingID +
			"。若当前可独立成立且与原请求无关，则只选 " + req.TriggerID + "。\n" + req.EvidenceInstructions
	}
	questions["refs"] = systemOneQuestion{Type: "choice", Instructions: refsInstructions, Criteria: criteria}
	if req.UsesParticipantContext {
		for key, question := range questions {
			if key != "addressee" || !req.SpeakerBackgroundByAlias {
				question.Instructions += "\n" + req.SpeakerInstructions()
				questions[key] = question
			}
		}
	}
	return questions
}

// GroupParticipationPrompt renders the instructions actually sent by each protocol.
// GroupParticipationPrompt 生成各协议实际发送的提示内容。
func GroupParticipationPrompt(req contracts.GroupParticipationRequest, protocol string) string {
	if protocol != "systemone" {
		return req.SystemPrompt()
	}
	raw, _ := json.Marshal(systemOneGroupParticipationQuestions(req))
	return string(raw)
}

func (c *SystemOneClient) GroupParticipation(ctx context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	questions := systemOneGroupParticipationQuestions(req)
	state, err := req.ModelState()
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	answers, attempt, err := c.ask(ctx, state, questions, media.ModelMediaAttempt{}, true)
	if err != nil {
		return nil, attempt.Usage, err
	}
	fields := make(map[string]any, len(questions))
	var pendingRef string
	for key, question := range questions {
		var answer struct{ Choice, Label, Category string }
		var selected string
		if json.Unmarshal(answers[key], &answer) == nil {
			for _, value := range []string{answer.Choice, answer.Label, answer.Category} {
				if _, valid := question.Criteria[value]; valid {
					selected = value
					break
				}
			}
		}
		if selected == "" {
			return nil, attempt.Usage, contracts.ErrParticipationInvalidAnswer
		}
		if key == "refs" {
			fields[key] = strings.Split(selected, ",")
		} else if key == "relation" {
			relation, ref, _ := strings.Cut(selected, pendingRelationSeparator)
			fields[key] = relation
			pendingRef = ref
		} else if key == "addressee" {
			for label, choice := range participationRecipientLabels {
				if choice == selected {
					fields[key] = label
					break
				}
			}
		} else {
			fields[key] = selected
		}
	}
	// An explicitly selected relation to the pending message cites that message.
	// 显式选择绑定到未发送原请求的关系时，该原请求本身就是引用。
	refs, _ := fields["refs"].([]string)
	recipient, relation := fields["addressee"], fields["relation"]
	if pendingRef != "" && len(refs) == 1 && refs[0] == req.TriggerID &&
		(recipient == "bot" || relation == "supplement" && recipient == "group" || relation == "correction" && recipient == "other") {
		fields["refs"] = append(refs, pendingRef)
	}
	raw, err := json.Marshal(fields)
	return raw, attempt.Usage, err
}
