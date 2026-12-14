package application

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const (
	DialogueConflictObligation  = "response_obligation"
	DialogueConflictHistoryPath = "history_reply_path"
	DialogueConflictInvitation  = "unanswered_invitation"
)

var (
	dialogueQuestionWord    = regexp.MustCompile(`(?:什么|啥|哪(?:个|些|里|儿|位|一|种|类|天|年)|多少|几(?:个|点|天|年|次)|怎样|怎么|如何|为什[么麼]|谁|何时|何处|是否)`)
	dialogueQuestionForm    = regexp.MustCompile(`(?:[吗么嘛呢]$|(?:在不在|有没有|是不是|行不行|对不对|能不能|可不可以)|^(?:你|您).+还是.+|^(?:那(?:么|就)?)?(?:你|您)?(?:方便|可以|能否))`)
	dialogueEnglishQuestion = regexp.MustCompile(`(?i)^(?:(?:and|so) +)?(?:what|where|when|who|which|why|how|do (?:you|i|we)|did (?:you|i|we)|can you|could you|would you|is (?:it|there)|are (?:you|we)|have (?:you|i|we)|will you)\b`)
	dialogueSentence        = regexp.MustCompile(`[^。！？?!；;\n]+[。！？?!；;\n]?`)
	dialogueInversion       = regexp.MustCompile(`^(?:(?:今天|昨天|明天|今晚|昨晚|今早|下午|明早|周[一二三四五六日天]|本周|下周|现在|待会儿?|以后|下次|你们?|您|他们?|她们?|它|这(?:个|次)?|那(?:个|次)?)(?:都|还|也|又|仍|还要|照常|照旧|已经|会|能|要|打算|准备).+)`)
	dialogueRequest         = regexp.MustCompile(`(?i)^(?:那(?:就)?|现在|再|也|顺便)?\s*(?:(?:你|您)\s*)?(?:请(?:问|帮|给|说|查|看|解释|回答|告诉|提供|介绍|列出|比较|分析|写)|帮我|能帮|麻烦(?:你|您)|给我|替我|陪我|请把|请你|请您|说说|说下|讲讲|解释(?:一下|这个|这件|这段)|告诉我|再举|(?:(?:please|tell me|show me|help me|give me|explain)\b))`)
	dialogueRhetorical      = regexp.MustCompile(`(?i)^(?:这不是|那不就是|这不就是|这难道|难道|你不会真|谁不(?:知道|懂|会)|这还用(?:问|说)|还用我说|(?:isn.t it obvious|who doesn.t know|who cares|as if)\b)`)
	dialogueReported        = regexp.MustCompile(`(?i)^(?:(?:他|她|他们|她们|对方|别人|有人|原文|转述|引用|复述|消息里)[^，,。！？?!；;：:\n]{0,12}(?:问(?:过|了|我|道)?|说(?:过|了|道)?|写道|提到|原话)(?:是|：|:|$)|(?:he|she|they|someone)\s+(?:said|asked|wrote)\b)`)
	dialogueClosing         = regexp.MustCompile(`(?i)^(?:(?:请)?(?:不用|不需要|无需|无须|不必|别|不要|不想再|停止)(?:再)?(?:回答|回复|回我|回了|解释|查了|继续|处理|做了)|(?:已经|早就)?(?:解决了|搞定了|弄清楚了|知道答案了|问题已解决)|(?:就这样吧|到此为止|算了吧|先这样吧|没事了|不问了|收工了)|(?:no (?:need to (?:reply|answer)|reply needed)|don.t (?:reply|answer)|never mind|already solved)\b)(?:\s|[，,。？！?!；;：:]|$)`)
	dialogueSecondPerson    = regexp.MustCompile(`(?i)(?:你|您|\byou(?:r)?\b)`)
	dialogueOpenAudience    = regexp.MustCompile(`^(?:各位|群友们?|大家)(?:$|[^的])|^(?:谁|有人|有谁|有没有人)(?:能|会|愿意|可以|知道|了解|清楚|听说)`)
	dialogueRhetoricalLead  = regexp.MustCompile(`^(?:谁(?:还|会|要|能|愿|敢)|哪(?:有|会|值得)|还(?:要|能|会))`)
	dialogueDismissal       = regexp.MustCompile(`(?:[，,。？！?!；;]|^)(?:反正|我才不|这还用|有这个必要|没(?:这个)?必要|有什么(?:必要|意义))`)
	dialogueImperative      = regexp.MustCompile(`^(?:再|先|就|也|顺便|现在|不如)?\s*(?:(?:你|您)\s*)?(?:(?:麻烦|请)(?:把|将|为|帮|给)|(?:把|将)[^，,。！？?!；;：:\n]{1,40}(?:一下|一点|一遍|一次|出来|完|好|清楚|简洁|完整|重新|成[^，,。!?？！]+)$|(?:看|讲|说|写|找|查|列|读|给|选|挑|画|做|举|算|改|猜|试|问|翻译|解释|列出|整理|分析|比较|推荐|介绍|计算|总结|检查|重写|修改|提取|概括|续写|展示|回答)(?:一下|一点|一遍|一次|下|个|点|些|[一二两三四五六七八九十\d]+(?:个|条|句|份|种|遍|项|首|篇|张|行)|看|说|讲|写|找|查|挑|问|读|算|做|改|猜|试|吧))`)
	dialogueStatement       = regexp.MustCompile(`(?i)^(?:(?:我|我们)(?:也|还|刚|正在|一直|现在|真|真的|有点|暂时|确实)*(?:想(?:着|起)|在想|知道|才知道|不知道|不清楚|没想明白|搞不懂|忘了|好奇|犹豫|在考虑|在研究)|(?:i|we) (?:am |are )?(?:wondering|thinking|know|don.t know|am not sure|aren.t sure|have no idea|forgot)\b)`)
	dialoguePersonalFact    = regexp.MustCompile(`(?i)(?:我(?:自己|本人|以前|之前|曾经|平时|通常|总是|最|更)*(?:喜欢|爱好|爱|偏好|习惯|讨厌|不喜欢|叫(?:什么|啥)|住(?:在|哪)|来自|多大|几岁|说过|提过|告诉过|发过|选过|用过|做过|做了|去过|有过)|我的(?:名字|姓名|姓氏|称呼|年龄|生日|职业|工作|学校|地址|家乡|住址|偏好|喜好|习惯|最喜欢|账号|联系方式|手机号|个人资料|档案|经历)|\bmy (?:name|age|birthday|address|hometown|job|occupation|school|usual|favou?rite|preferences?|habits?|profile|number|past experience)\b|\bwhere (?:do i live|am i from)\b|\bwhat (?:do i (?:like|prefer|usually)|did i (?:say|tell|choose|use|do))\b)`)
	dialogueRecallCue       = regexp.MustCompile(`(?i)(?:记不记得|还记得|记得不|想得起来|\b(?:remember (?:what|when|which)|last time (?:we|i|you)|(?:i|you|we) (?:said|asked|discussed) (?:earlier|before|last time))\b)`)
	dialoguePastTime        = regexp.MustCompile(`刚才|刚刚|上[次回]|之前|以前|昨天|前天|那天|曾经`)
	dialogueGenericTask     = regexp.MustCompile(`(?i)(?:^(?:(?:请(?:你|您)?)?\s*)?(?:帮我|给我|替我|麻烦(?:你|您)|请|(?:can|could|would) you|please)\s*(?:写|编|翻译|计算|画|找|查|推荐|生成|总结|比较|分析|解释|打开|创建|做|write|draw|find|recommend|translate|calculate|summari[sz]e|generate)|(?:我的|my\s+)(?:这个|这段|这份|这篇|这张|写法|代码|文章|图片|文件|草稿|问题|code\b|document\b|draft\b|essay\b|question\b))`)
)

type ParticipationReview struct {
	Window  RelationShadowInput
	Reasons []string

	turn          *RelationShadowTurnBinding
	quote         string
	obligation    string
	groupAudience bool
	redirect      bool
	refs          []string
	block         string
	historyPath   bool
	independent   bool
}

func (review ParticipationReview) Request() contracts.GroupParticipationRequest {
	req := GroupParticipationRequest(review.Window)
	req.ReviewReasons = review.Reasons
	req.Instructions += "\n独立核对当前发言。找出原文里真正尚未解决、需要回答的问题或需要执行的请求。如果选 other、none 或 closure，核对原文究竟有哪一处改向、转述、反问、已解决或明确结束的依据。普通插话本身不算改向。只引用支持判断的消息。"
	if review.turn != nil {
		req.Instructions += "\n区分延续交谈对象和延续任务。若当前独立开启新需求，选择 new，旧回合仅用于确认收话人。"
	}
	if slices.Contains(review.Reasons, DialogueConflictInvitation) {
		req.Instructions += "\n核对已送达回复的邀请或待补内容，判断当前是否接受邀请、继续询问或提交所需材料。"
	}
	if review.historyPath {
		req.Instructions += "\n回答是否依赖发言者本人的既有事实、偏好，或此前的交流？若依赖，选 history_or_memory，即使目前没有可提供的历史或记忆。"
	}
	return req
}

// PlanParticipationReview identifies disagreements between the first judgment and verified evidence.
// PlanParticipationReview 比较首判与可核验证据，只为冲突构造独立复核窗口。
func PlanParticipationReview(in RelationShadowInput, first GroupParticipationWire) ParticipationReview {
	plan := ParticipationReview{}
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 || first.Control != string(domain.ControlNone) {
		return plan
	}
	trigger := in.Messages[index]
	name := participationNameAddress(in, trigger)
	protocol := observeProtocolAddressee(in)
	text, block := dialogueRequestText(trigger.Text, name)
	directName := name.Reason == domain.AddressDirectName
	plan.redirect = in.ConversationKind != "private" && dialogueForeignVocative(trigger.Text, in.SelfNames)
	plan.groupAudience = in.ConversationKind != "private" && !directName &&
		(groupNameQuestion.MatchString(text) || dialogueOpenAudience.MatchString(strings.TrimSpace(trigger.Text)))
	switch {
	case trigger.QQ.Incomplete || trigger.TextTruncated || slices.Contains(trigger.QQ.Mentions, "all"):
		plan.block = "ambiguous_protocol"
	case block != "":
		plan.block = block
		plan.groupAudience = false
	case name.Reason == domain.AddressRedirect || plan.redirect || plan.groupAudience:
		plan.block = "recipient_redirect"
	case in.ConversationKind == "private" && text == "" && domain.EndsPrivateConversation(domain.Task{Message: domain.Message{Text: trigger.Text}}):
		plan.block = "closed_or_rhetorical"
	case in.ConversationKind != "private" && !directName && (len(trigger.QQ.Mentions)+len(trigger.QQ.Replies) > 0) &&
		(protocol == nil || protocol.Recipient != in.SelfSender):
		plan.block = "recipient_redirect"
	}
	if plan.block != "" {
		return plan
	}
	plan.turn = dialogueCurrentTurn(in, index)
	if protocol != nil && protocol.Source == "reply" && protocol.Recipient == in.SelfSender &&
		slices.ContainsFunc(in.Messages[:index], func(m RelationShadowMessage) bool {
			return m.ID == protocol.Refs[1] && m.PlatformMessageID != 0
		}) {
		plan.quote = protocol.Refs[1]
	}
	request := text != ""
	if request {
		switch {
		case directName:
			plan.obligation = "direct_name"
			plan.refs = []string{in.TriggerID}
		case protocol != nil && protocol.Recipient == in.SelfSender && (protocol.Source == "at" || plan.quote != ""):
			plan.obligation = "protocol"
			plan.refs = slices.Clone(protocol.Refs)
		case in.ConversationKind == "private":
			plan.obligation = "private"
			plan.refs = []string{in.TriggerID}
		case plan.turn != nil && isUnaddressedDialogueMessage(trigger, name):
			if competingDialogueExchange(in, index, *plan.turn, text) {
				plan.block = "competing_exchange"
			} else {
				plan.obligation = "delivered_turn"
				plan.refs = []string{in.TriggerID, plan.turn.SourceID, plan.turn.ReplyID}
			}
		}
	}
	plan.historyPath = plan.obligation != "" && (dialoguePastReference(text) ||
		dialogueQuestion(text) && dialoguePersonalFact.MatchString(text) && !dialogueGenericTask.MatchString(text))
	// Questions that already identify the current speaker's own fact are independently answerable.
	// 当前正文已经给出本人事实的查询对象时，不继承旧任务材料。
	plan.independent = plan.historyPath && dialoguePersonalFact.MatchString(text) &&
		!dialoguePastReference(text) && plan.quote == "" && first.Relation == "new"
	if plan.obligation != "" && (first.Addressee != "bot" || first.ResponseNeed != "needed" || first.Relation == "closure") {
		plan.Reasons = append(plan.Reasons, DialogueConflictObligation)
	}
	if plan.historyPath && first.ReplyPath != domain.ReplyPathHistory {
		plan.Reasons = append(plan.Reasons, DialogueConflictHistoryPath)
	}
	invitedMaterial := plan.turn != nil && len(plan.turn.ExpectedSlots) > 0 && in.CurrentImage["status"] == domain.IntentImageDescribed
	if plan.obligation == "" && invitedMaterial && first.Relation != "closure" &&
		isUnaddressedDialogueMessage(trigger, name) && (first.Addressee != "bot" || first.ResponseNeed == "none") {
		plan.Reasons = append(plan.Reasons, DialogueConflictInvitation)
	}
	if len(plan.Reasons) == 0 {
		return plan
	}
	focused := in
	focused.PendingRequestID = ""
	focused.RecentExpired = nil
	focused.Interactions = nil
	focused.Messages = nil
	keep := map[string]bool{in.TriggerID: true}
	if plan.quote != "" {
		keep[plan.quote] = true
	}
	if in.PendingRequestID != "" && !plan.independent {
		focused.PendingRequestID = in.PendingRequestID
		keep[in.PendingRequestID] = true
	}
	if plan.turn != nil {
		keep[plan.turn.SourceID], keep[plan.turn.ReplyID] = true, true
		if plan.turn.Interrupted {
			reply := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == plan.turn.ReplyID })
			for _, message := range in.Messages[reply+1 : index] {
				keep[message.ID] = true
			}
		}
		for _, candidate := range in.Interactions {
			if candidate.ID == plan.turn.InteractionID {
				candidate.Turns = []RelationShadowTurn{plan.turn.RelationShadowTurn}
				focused.Interactions = append(focused.Interactions, candidate)
			}
		}
	}
	for _, message := range in.Messages {
		if keep[message.ID] {
			focused.Messages = append(focused.Messages, message)
		}
	}
	plan.Window = focused
	return plan
}

func dialogueForeignVocative(text string, selfNames map[string]string) bool {
	clauses := strings.FieldsFunc(quotedAddressText.ReplaceAllString(text, " "), nameClause)
	for i, clause := range clauses {
		name := strings.TrimSpace(clause)
		match := secondNameCall.FindStringSubmatch(name + "你")
		if len(match) == 0 || match[1] != name || i+1 >= len(clauses) ||
			!dialogueSecondPerson.MatchString(clauses[i+1]) {
			continue
		}
		if !slices.ContainsFunc(slices.Collect(maps.Values(selfNames)), func(self string) bool {
			return strings.EqualFold(name, strings.TrimSpace(self))
		}) {
			return true
		}
	}
	return false
}

func dialogueRequestText(text string, name domain.GroupNameAddress) (string, string) {
	text = strings.ToLower(strings.TrimSpace(text))
	if name.Reason == domain.AddressDirectName && name.Name != "" {
		alias := strings.ToLower(name.Name)
		trimSeparator := func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }
		if after, found := strings.CutPrefix(text, alias); found && nameBoundaries(text, 0, len(alias)) {
			text = strings.TrimLeftFunc(after, trimSeparator)
		} else if before, found := strings.CutSuffix(strings.TrimRightFunc(text, trimSeparator), alias); found {
			text = strings.TrimRightFunc(before, trimSeparator)
		}
	}
	quoted := quotedAddressText.MatchString(text)
	text = quotedAddressText.ReplaceAllString(text, " ")
	var request, block string
	for _, sentence := range dialogueSentence.FindAllString(text, -1) {
		questionMark := strings.HasSuffix(strings.TrimSpace(sentence), "?") || strings.HasSuffix(strings.TrimSpace(sentence), "？")
		clauses := strings.FieldsFunc(sentence, func(r rune) bool { return strings.ContainsRune("，,。！？?!；;：:\n", r) })
		for i, clause := range clauses {
			clause = strings.TrimSpace(clause)
			if dialogueReported.MatchString(clause) {
				block = "reported_speech"
				break
			}
			switch {
			case dialogueClosing.MatchString(clause) || clause == "不用了" || clause == "算了":
				request, block = "", "closed_or_rhetorical"
			case dialogueRhetorical.MatchString(clause) || dialogueRhetoricalLead.MatchString(clause) && dialogueDismissal.MatchString(strings.ReplaceAll(text, " ", "")):
				block = "rhetorical"
			case dialogueActionRequest(clause) || !dialogueStatement.MatchString(clause) &&
				(dialogueQuestion(clause) || questionMark && i == len(clauses)-1 && dialogueInversion.MatchString(clause)):
				request = clause
			}
		}
	}
	if request != "" {
		return request, ""
	}
	if quoted && strings.IndexFunc(text, unicode.IsLetter) < 0 {
		block = "reported_speech"
	}
	return "", block
}

func competingDialogueExchange(in RelationShadowInput, index int, turn RelationShadowTurnBinding, text string) bool {
	reply := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
	owner := in.Messages[index].Sender
	requestKey := dialogueQuestionKey(text)
	for _, m := range in.Messages[reply+1 : index] {
		switch m.Sender {
		case owner:
			message := in
			message.NameAddress = nil
			if participationNameAddress(message, m).Reason == domain.AddressRedirect ||
				dialogueForeignVocative(m.Text, in.SelfNames) ||
				dialogueOpenAudience.MatchString(strings.TrimSpace(m.Text)) ||
				slices.ContainsFunc(m.QQ.Mentions, func(alias string) bool { return alias != in.SelfSender }) ||
				slices.ContainsFunc(in.Messages[:index], func(previous RelationShadowMessage) bool {
					return previous.Sender != in.SelfSender && slices.Contains(m.QQ.Replies, previous.ID)
				}) {
				return true
			}
			continue
		case in.SelfSender:
			continue
		}
		if slices.Contains(m.QQ.Mentions, owner) {
			return true
		}
		if utf8.RuneCountInString(requestKey) >= 4 {
			for _, clause := range strings.FieldsFunc(m.Text, func(r rune) bool { return strings.ContainsRune("，,。！？?!；;\n", r) }) {
				aside, _ := dialogueRequestText(clause, domain.GroupNameAddress{})
				if dialogueQuestionKey(aside) == requestKey {
					return true
				}
			}
		}
		for _, ref := range m.QQ.Replies {
			if slices.ContainsFunc(in.Messages[:index], func(previous RelationShadowMessage) bool {
				return previous.ID == ref && previous.Sender == owner
			}) {
				return true
			}
		}
	}
	return turn.Interrupted && strings.HasSuffix(text, "呢") && !dialogueSecondPerson.MatchString(text) &&
		!dialogueActionRequest(text) && !dialoguePastReference(text) && !dialoguePersonalFact.MatchString(text)
}

func dialogueQuestion(text string) bool {
	return dialogueQuestionWord.MatchString(text) || dialogueQuestionForm.MatchString(text) ||
		dialogueEnglishQuestion.MatchString(text)
}

func dialogueActionRequest(text string) bool {
	if dialogueRequest.MatchString(text) || dialogueImperative.MatchString(text) {
		return true
	}
	text = strings.TrimRightFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("吧呗呀啊啦哦喔哈", r)
	})
	if dialogueImperative.MatchString(text) {
		return true
	}
	for _, courtesy := range []string{"拜托", "劳驾", "有劳"} {
		if request, found := strings.CutPrefix(text, courtesy); found {
			request = strings.TrimLeft(request, "你您 ")
			return utf8.RuneCountInString(request) >= 2
		}
	}
	return false
}

func dialoguePastReference(text string) bool {
	if dialogueRecallCue.MatchString(text) {
		return true
	}
	for _, span := range dialoguePastTime.FindAllStringIndex(text, -1) {
		tail := strings.TrimSpace(text[span[1]:])
		speaker := strings.HasPrefix(tail, "我")
		if speaker && dialogueQuestion(text) {
			return true
		}
		tail = strings.TrimLeft(tail, "你您我他她们俩也还都 ")
		for _, cue := range []string{"说", "提", "发", "问", "聊", "答", "讲", "写", "选", "做", "告诉", "让", "嘱", "约", "交代", "叮嘱", "提醒",
			"承诺", "商量", "讨论", "念叨", "的事", "的话", "的对话", "的消息", "的回复", "的回答"} {
			if strings.HasPrefix(tail, cue) {
				return true
			}
		}
	}
	return false
}

func dialogueQuestionKey(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return r
	}, dialogueSecondPerson.ReplaceAllString(text, ""))
}

func isUnaddressedDialogueMessage(trigger RelationShadowMessage, name domain.GroupNameAddress) bool {
	return len(trigger.QQ.Replies) == 0 && len(trigger.QQ.Mentions) == 0 && name.Reason == ""
}

func dialogueCurrentTurn(in RelationShadowInput, index int) *RelationShadowTurnBinding {
	if !in.HistoryAllowed {
		return nil
	}
	trigger := in.Messages[index]
	heads := slices.DeleteFunc(slices.Clone(in.Interactions), func(value RelationShadowInteraction) bool {
		return value.ConversationSuperseded || value.ConversationExpired
	})
	if len(heads) != 1 || heads[0].EvidenceIncomplete {
		return nil
	}
	var binding *RelationShadowTurnBinding
	latestReply := -1
	for _, turn := range heads[0].Turns {
		if !turn.Current || turn.EvidenceIncomplete || turn.InterruptionOmitted {
			continue
		}
		source := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.SourceID })
		reply := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
		if source < 0 || reply <= source || in.Messages[source].Sender != trigger.Sender ||
			in.Messages[reply].Sender != in.SelfSender || in.Messages[source].PlatformMessageID == 0 || in.Messages[reply].PlatformMessageID == 0 {
			continue
		}
		if binding != nil {
			if binding.SourceID != turn.SourceID {
				return nil
			}
			if binding.Kind != "general" && turn.Kind != "general" &&
				(binding.Kind != turn.Kind || !slices.Equal(binding.ExpectedSlots, turn.ExpectedSlots) || binding.TopicSwitchAllowed != turn.TopicSwitchAllowed) {
				return nil
			}
			if binding.Kind != "general" && turn.Kind == "general" || binding.Kind == turn.Kind && reply < latestReply {
				continue
			}
		}
		binding = &RelationShadowTurnBinding{InteractionID: heads[0].ID, RelationShadowTurn: turn}
		latestReply = reply
	}
	return binding
}

func (plan ParticipationReview) veto(wire GroupParticipationWire) string {
	if plan.obligation == "" {
		return ""
	}
	switch {
	case wire.Addressee != "bot":
		return "unverified_recipient"
	case wire.ResponseNeed != "needed" || wire.Relation == "closure":
		return "unverified_no_response"
	case plan.independent && wire.Relation != "new":
		return "task_relation_conflict"
	case plan.historyPath && wire.ReplyPath != domain.ReplyPathHistory:
		return "history_path_conflict"
	default:
		return ""
	}
}

func (plan ParticipationReview) resolve(in RelationShadowInput, wire GroupParticipationWire) GroupParticipationWire {
	if wire.Addressee != "bot" || wire.ResponseNeed != "needed" || wire.Relation == "closure" || plan.independent {
		wire.Relation = "new"
		wire.Refs = slices.Clone(plan.refs)
	} else if !slices.Contains(wire.Refs, in.TriggerID) {
		wire.Refs = slices.Clone(plan.refs)
	}
	wire.Addressee, wire.ResponseNeed = "bot", "needed"
	switch {
	case plan.historyPath:
		wire.ReplyPath = domain.ReplyPathHistory
	}
	return wire
}
