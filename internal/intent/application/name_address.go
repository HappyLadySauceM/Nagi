package application

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

var speakerPreference = regexp.MustCompile(`^(?:你|您)?(?:还)?(?:知道|记得|猜猜)?我(?:最|平时|一般|通常)?(?:喜欢|爱)(吃|喝|玩)(?:什么|啥)[啊呀吗嘛么呢?？!！。~～]*$`)

var closingOnly = regexp.MustCompile(`(?i)^[\s\x1f，,。！!]*(?:谢谢(?:你|啦|了)?|多谢|辛苦了|不用(?:再)?(?:回|答|回复|回答)(?:了)?|算了|再见|拜拜|thanks)[。！!~～\s]*$`)

var (
	groupNameQuestion = regexp.MustCompile(`^(?:大家|各位|群友|群里|有人|有谁|谁).*(?:知道|清楚|了解|听说|认识|见过|看到|说说|问问)`)
	nameReferenceLead = regexp.MustCompile(`(?:关于|听说|据说|转述|记得|知道|认识|见过|看到|找过|问过|问了|提到|讨论|说|认为|让|觉得|评价|告诉|喜欢|测试|叫|喊|给|和|跟|比|发了|输入|是|试试|用过)(?:了|一下)?$`)
	nameReferenceTail = regexp.MustCompile(`^(?:的|(?:昨天|今天|刚才|刚刚|之前|上次|这次|曾经?)?\s*(?:已(?:经)?|早就)?\s*(?:说过|说了|说的|说什么|说[：:停别不“「]|(?:回答|回复|表现)[了得]|(?:用|使用|接入|搭载)的|提到|给我发了|问我|告诉过我|帮我解决了)|(?:是|是不是)(?:谁|哪|做什么|什么|啥|机器人))`)
	nameCallLead      = regexp.MustCompile(`(?:请问|想问|问一下|问下|问问|请教|有个问题想问|麻烦|拜托|找)[：:，,\s]*$`)
	secondPerson      = regexp.MustCompile(`^(?:你|您|(?i:you)\b)`)
	nameDiscussion    = regexp.MustCompile(`^(?:是|跟|和|被|由|[这那]个机器人|好用|真|太|很|还活|怎么(?:样|了|用|又|还|不|一直|总是)|(?:今[天晚]|最近|现在|刚才|昨天|刚刚|之前|这几天)?(?:又|已经|好像|似乎|正常|还[能会在是]|(?:能|可)用|怎么这么|怎么那么|挂了|坏了|不回|没回|不在|在线|离线|掉线))`)
	audienceQuestion  = regexp.MustCompile(`^(?:大家|你们|各位|群友|有人|谁)(?:觉得|认为|知道|了解|看|用过|认识)`)
	requestForm       = regexp.MustCompile(`^(?:[\p{Han}]{1,4}(?:一下|一[个份张段首]|个)|[\p{Han}]{1,2}我[^们的]|请|能否|能不能|可不可以)`)
	taskOrControl     = regexp.MustCompile(`(?:停(?:止|下|一|了|掉|吧|[，。！!？?]|$)|暂停|取消|撤[回销]|算了|不用|不必|不要|别再|别回|别说|静默|闭嘴|禁言|别理|别答|别查|别做|不回了|免打扰|解除|恢复|继续|上[个一]|刚才|刚刚|之前那个|改成|换成|记住|记一下|忘掉|删掉|不需要|不查了|到此为止|已(?:经)?解决|前面那|补充|更正|说错|(?i:\b(?:stop|cancel|mute|unmute|resume)\b))`)
	nameRedirect      = regexp.MustCompile(`^(那|这个|这题|这件事)?(我|我们)?\s*(改|转|还是|再|换(?:成)?)?(?:问(?:问|一下|下)?|请|找|让|交给)\s*(.+)$`)
	secondNameCall    = regexp.MustCompile(`^([小老阿][\p{Han}]{1,3}|[\p{Han}]{1,4}(?:哥|姐|老师|同学))\s*(?:你|您)(?:[\p{Han}\s，,、：:？！?!]|$)`)
	otherRecipient    = regexp.MustCompile(`^(?:[\p{Han}]{2,6}(?:$|\s|你|您|怎么|如何|能不能|能否|来答)|[a-z][a-z0-9_-]+\b)`)
	closedRecipient   = regexp.MustCompile(`^(?:[\p{Han}]{2,5}|[a-z][a-z0-9_-]+)吧$`)
	questionClause    = regexp.MustCompile(`(?:怎么|如何|为什么|什么|多少|哪[个里天]|[吗嘛么呢没]$|不[\p{Han}]$)`)
	protocolSwitch    = regexp.MustCompile(`[，,。？！?!；;\n]\s*\x1e\s*[，,]\s*(?:你|您)`)
	quotedAddressText = regexp.MustCompile(`“[^”]*(?:”|$)|「[^」]*(?:」|$)|『[^』]*(?:』|$)|‘[^’]*(?:’|$)|"[^"]*(?:"|$)|\x60[^\x60]*(?:\x60|$)`)
	projectionMarkers = strings.NewReplacer("\x1e", " ", "\x1f", " ")
)

// Scan the original segments independently of the model's text budget.
// 按原段扫描寻址证据，模型窗口单独裁剪。
func participationNameText(message domain.Message, botID int64) string {
	if len(message.Segments) == 0 {
		return projectionMarkers.Replace(message.Text)
	}
	var text strings.Builder
	for _, segment := range message.Segments {
		switch segment.Type {
		case ob.SegText:
			text.WriteString(projectionMarkers.Replace(segment.Data["text"]))
		case ob.SegAt:
			id, err := strconv.ParseInt(segment.Data["qq"], 10, 64)
			if err == nil && id > 0 && id != botID {
				text.WriteByte('\x1e')
			} else {
				text.WriteByte('\x1f')
			}
		default:
			text.WriteByte('\x1f')
		}
	}
	return text.String()
}

// collectAddressSignals scans the complete original trigger before any semantic projection.
// collectAddressSignals 在语义窗口裁剪前检查完整的原始触发消息。
func collectAddressSignals(in domain.Input, meta *domain.MetadataSignals) {
	trigger := in.Task.Message
	if len(in.Task.Segments) > 0 {
		trigger.Segments = in.Task.Segments
	}
	body := participationNameText(trigger, in.Task.BotID)
	names := in.CallNames()
	address := inspectParticipationName(body, names, true)
	meta.NameCalled = address.Reason == domain.AddressDirectName
	meta.NameReferenceOnly = address.Reason == domain.AddressReference
	rest := strings.TrimSpace(strings.ToLower(body))
	if meta.NameCalled {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, strings.ToLower(address.Name)))
	}
	meta.UnsafeAddressFallback = address.Reason == domain.AddressRedirect || closingOnly.MatchString(rest)
	meta.Address = address
	if address.Name != "" {
		for _, source := range []string{"call_name", "group_nickname", "qq_nickname"} {
			if strings.EqualFold(strings.TrimSpace(names[source]), address.Name) {
				meta.AddressSource = source
				break
			}
		}
	}
	// Foreign mentions and quotes require resolution against authorized evidence.
	// 涉及其他提及或引用时保留有授权证据的收话人核验。
	for _, seg := range trigger.Segments {
		if seg.Type == ob.SegReply || seg.Type == ob.SegAt && seg.Data["qq"] != strconv.FormatInt(in.Task.BotID, 10) {
			meta.NameCalled = false
			return
		}
	}
	if address.Name == "" {
		// Keep task and continuation analysis for mentions beyond a short check-in.
		// 仅将开头真实提及后的简短问候分流，其他提及保留任务与接续分析。
		if address.Reason == "" && in.MentionsBot() && len(trigger.Segments) > 1 && trigger.Segments[0].Type == ob.SegAt {
			after := strings.TrimPrefix(rest, "\x1f")
			question := strings.Trim(strings.TrimSpace(after), "？?!！")
			if utf8.RuneCountInString(question) <= 3 && questionClause.MatchString(question) && !strings.ContainsRune(after, '\x1f') &&
				!meta.UnsafeAddressFallback && !taskOrControl.MatchString(after) && !nameDiscussion.MatchString(question) {
				meta.AddressSource = "mention"
				meta.Address = domain.GroupNameAddress{Position: "start", Reason: domain.ReasonExplicitMention}
				meta.LocalReason = domain.ReasonExplicitMention
			}
		}
		return
	}
	// Control, continuation and memory updates need evidence from the existing task pipeline.
	// 控制、接续和记忆更正仍需原有任务流程核验证据。
	if address.Reason == domain.AddressDirectName && taskOrControl.MatchString(quotedAddressText.ReplaceAllString(rest, " ")) {
		meta.UnsafeAddressFallback = true
		return
	}
	switch address.Reason {
	case domain.AddressReference:
		if !meta.Explicit {
			meta.LocalReason = domain.ReasonNameReference
		}
	case domain.AddressRedirect:
		meta.LocalReason = domain.ReasonFocusOther
	case domain.AddressDirectName:
		if meta.UnsafeAddressFallback {
			meta.LocalReason = domain.ReasonNoResponseNeeded
		} else if meta.AddressSource == "call_name" {
			meta.LocalReason = domain.ReasonDirectNameCall
		}
	}
}

func inspectParticipationName(text string, names map[string]string, recognizeGroupRedirect bool) domain.GroupNameAddress {
	text = strings.ToLower(strings.TrimSpace(text))
	aliases := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			aliases = append(aliases, name)
		}
	}
	slices.SortFunc(aliases, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b))
	})
	quotes := quotedAddressText.FindAllStringIndex(text, -1)
	var best domain.GroupNameAddress
	for offset := 0; offset < len(text); {
		span := 0
		for _, name := range aliases {
			alias := strings.ToLower(name)
			if !strings.HasPrefix(text[offset:], alias) || !nameBoundaries(text, offset, offset+len(alias)) {
				continue
			}
			span = len(alias)
			before, after := text[:offset], text[offset+span:]
			quoted := slices.ContainsFunc(quotes, func(span []int) bool { return span[0] <= offset && offset < span[1] })
			evidence := classifyNameAddress(before, after, quoted, aliases)
			evidence.Name = name
			if evidence.Reason == domain.AddressRedirect {
				return evidence
			}
			if evidence.Reason == domain.AddressDirectName || best.Reason == "" && evidence.Reason != "" {
				best = evidence
			}
			break
		}
		if span == 0 {
			_, span = utf8.DecodeRuneInString(text[offset:])
		}
		offset += span
	}
	called, reference := domain.NameCall(text, names)
	best.Weak = !reference && (called || trailingNameCall(text, names))
	if recognizeGroupRedirect && best.Reason == "" && addressShifts(text, aliases) {
		best.Reason = domain.AddressRedirect
	}
	return best
}

func nameBoundaries(text string, from, to int) bool {
	word := func(r rune) bool { return r == '_' || r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
	left, _ := utf8.DecodeLastRuneInString(text[:from])
	right, _ := utf8.DecodeRuneInString(text[to:])
	if word(left) || word(right) {
		return false
	}
	separator := func(r rune) bool { return unicode.IsSpace(r) || isProjectionMarker(r) || r > 127 && unicode.IsPunct(r) }
	token := text[afterLastSeparator(text[:from], separator):]
	if end := strings.IndexFunc(token, separator); end >= 0 {
		token = token[:end]
	}
	return !strings.Contains(token, "://") && !strings.Contains(token, "www.") &&
		!strings.Contains(token, "@")
}

func isProjectionMarker(r rune) bool { return r == '\x1e' || r == '\x1f' }

func nameClause(r rune) bool { return strings.ContainsRune("，,；;：:。？！?!、\n", r) }

func classifyNameAddress(before, after string, quoted bool, aliases []string) domain.GroupNameAddress {
	clause := func(r rune) bool { return nameClause(r) || isProjectionMarker(r) }
	content := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }
	left := strings.TrimSpace(before[afterLastSeparator(before, clause):])
	right := strings.TrimSpace(after)
	position := "middle"
	if strings.IndexFunc(before, content) < 0 {
		position = "start"
	} else if strings.IndexFunc(after, content) < 0 {
		position = "end"
	}
	evidence := domain.GroupNameAddress{Position: position}
	evidence.GroupQuestion = groupNameQuestion.MatchString(left)
	if quoted || strings.HasPrefix(strings.TrimSpace(before), ">") || evidence.GroupQuestion || nameReferenceLead.MatchString(left) && !nameCallLead.MatchString(left) ||
		nameReferenceTail.MatchString(right) {
		evidence.Reason = domain.AddressReference
		return evidence
	}
	// A vocative stands apart from the clause. A name used as its subject
	// needs additional evidence, even when followed by a question mark.
	// 独立呼语与分句分离。可能作主语的名称即使后接问号也需要额外证据。
	next, _ := utf8.DecodeRuneInString(right)
	first, _ := utf8.DecodeRuneInString(after)
	detached := clause(next) || strings.ContainsRune("~～", next)
	request := strings.TrimLeftFunc(right, func(r rune) bool { return clause(r) || unicode.IsSpace(r) })
	if audienceQuestion.MatchString(request) {
		evidence.Reason = domain.AddressReference
		return evidence
	}
	if !detached && nameDiscussion.MatchString(right) {
		return domain.GroupNameAddress{}
	}
	phrase := right
	if end := strings.IndexFunc(phrase, clause); end >= 0 {
		phrase = strings.TrimSpace(phrase[:end])
	}
	separated := unicode.IsSpace(first) || next == '这' || next == '那'
	question := questionClause.MatchString(phrase) && (separated || utf8.RuneCountInString(phrase) <= 4)
	leading := left == "" && (right == "" || detached || closingOnly.MatchString(right) ||
		requestForm.MatchString(phrase) || question || taskOrControl.MatchString(phrase) ||
		separated && strings.ContainsAny(right, "！!") && utf8.RuneCountInString(phrase) <= 3)
	trailing := position == "end" && (left == "" || questionClause.MatchString(left))
	if !(leading || trailing || secondPerson.MatchString(right) || nameCallLead.MatchString(left)) {
		return domain.GroupNameAddress{}
	}
	evidence.Reason = domain.AddressDirectName
	if addressShifts(after, aliases) {
		evidence.Reason = domain.AddressRedirect
	}
	return evidence
}

func afterLastSeparator(text string, separator func(rune) bool) int {
	if index := strings.LastIndexFunc(text, separator); index >= 0 {
		_, width := utf8.DecodeRuneInString(text[index:])
		return index + width
	}
	return 0
}

func addressShifts(after string, aliases []string) bool {
	after = quotedAddressText.ReplaceAllString(after, " ")
	if protocolSwitch.MatchString(after) {
		return true
	}
	toSelf := func(text string) bool {
		return slices.ContainsFunc(aliases, func(name string) bool {
			name = strings.ToLower(name)
			return strings.HasPrefix(text, name) && nameBoundaries(text, 0, len(name))
		})
	}
	parts := strings.FieldsFunc(after, nameClause)
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if shift := nameRedirect.FindStringSubmatch(part); len(shift) > 0 {
			topic, speaker, modifier, target := shift[1], shift[2], shift[3], shift[4]
			first, _ := utf8.DecodeRuneInString(target)
			transfer := modifier == "改" || modifier == "转" || strings.HasPrefix(modifier, "换") ||
				strings.HasPrefix(topic, "这") && modifier == "还是" && closedRecipient.MatchString(target)
			clearlyTargeted := transfer || (speaker != "" || modifier != "") && secondNameCall.MatchString(target+"你")
			if first == '\x1e' || clearlyTargeted && otherRecipient.MatchString(target) &&
				!strings.ContainsRune("你您我他她它这那哪什怎问有", first) && !toSelf(target) {
				return true
			}
		}
		if match := secondNameCall.FindStringSubmatch(part); len(match) > 0 && !toSelf(match[1]) {
			return true
		}
		if i+1 < len(parts) && secondPerson.MatchString(strings.TrimSpace(parts[i+1])) &&
			secondNameCall.MatchString(part+"你") && !toSelf(part) {
			return true
		}
	}
	return false
}

// LocalAddressClassification supplies a normal reply plan without claiming model evidence.
// LocalAddressClassification 为确定的直接呼叫构造普通回复计划，不生成模型证据。
func LocalAddressClassification(in domain.Input, meta domain.MetadataSignals) domain.Classification {
	if meta.LocalReason != domain.ReasonDirectNameCall && meta.LocalReason != domain.ReasonExplicitMention {
		return domain.Classification{Available: meta.LocalReason != ""}
	}
	p := &domain.GroupParticipationResult{
		Status: "complete", DialogueVersion: domain.DialogueVersion, Relation: domain.GroupRelationDirected,
		Action: "new_to_bot", Participation: domain.ParticipationRequired, Addressee: "bot", ResponseNeed: "needed",
		MessageState: domain.MessageStateComplete, TaskScope: "new_request", VerifiedDirectAddress: true,
		NamePosition: meta.Address.Position, AddressReason: meta.Address.Reason, MatchedName: meta.Address.Name,
		SubjectResolution: domain.SubjectNone, PreviousTaskEffect: domain.PreviousTaskEffect{Effect: "keep"},
	}
	for _, s := range in.Task.Segments {
		if s.Type == ob.SegImage || s.Type == ob.SegVideo || s.Type == ob.SegRecord || s.Type == "file" {
			p.CapabilityNeeds = []string{"media"}
			break
		}
	}
	if len(p.CapabilityNeeds) == 0 && meta.Address.Position == "start" && meta.Address.Name != "" {
		text := strings.TrimSpace(strings.ToLower(in.Task.Message.Text))
		if rest, ok := strings.CutPrefix(text, strings.ToLower(meta.Address.Name)); ok {
			request := strings.TrimLeftFunc(rest, func(r rune) bool { return unicode.IsSpace(r) || nameClause(r) })
			planDirectRequest(p, in, request)
		}
	}
	p.ReplyPath = domain.PlanReply(domain.DecisionReply, p).Path()
	return domain.Classification{Available: true, Control: domain.ControlNone, GroupParticipation: p, MessageState: p.MessageState}
}

// planDirectRequest records material needs without granting access or selecting another user.
// planDirectRequest 只记录取材需求，不授予权限，不推断其他群友的身份。
func planDirectRequest(p *domain.GroupParticipationResult, in domain.Input, request string) {
	m := in.Task.Message
	if !in.Policy.AllowMemoryRead || m.SenderID <= 0 {
		return
	}
	match := speakerPreference.FindStringSubmatch(request)
	if match == nil {
		return
	}
	category := map[string]string{"吃": "food", "喝": "drink", "玩": "leisure"}[match[1]]
	p.SubjectResolution = domain.SubjectResolved
	p.MemoryAction = "recall"
	p.InformationNeeds = []string{"personal_memory"}
	p.MemorySubjects = []domain.MemorySubject{{
		UserID: m.SenderID, Alias: "speaker", Category: category,
		EvidenceKind: domain.SubjectSelf, OriginalEvidenceKind: domain.SubjectSelf, Role: domain.MentionReferent,
		EvidenceRowID: m.RowID, EvidenceMessageID: m.MessageID,
		EvidenceTriggerRowID: m.RowID, EvidenceTriggerMessageID: m.MessageID,
	}}
}
