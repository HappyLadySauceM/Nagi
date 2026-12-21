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

var closingOnly = regexp.MustCompile(`(?i)^[\s\x1f，,。！!]*(?:谢谢(?:你|啦|了)?|多谢|辛苦了|不用(?:再)?(?:回|答|回复|回答)(?:了)?|算了|再见|拜拜|thanks)[。！!~～\s]*$`)

var (
	groupNameQuestion = regexp.MustCompile(`^(?:大家|各位|群友|群里|有人|有谁|谁).*(?:知道|清楚|了解|听说|认识|见过|看到|说说|问问)`)
	nameReferenceLead = regexp.MustCompile(`(?:关于|听说|据说|转述|记得|知道|认识|见过|看到|找过|问过|问了|提到|讨论|说|认为|让)(?:了|一下)?$`)
	nameReferenceTail = regexp.MustCompile(`^(?:的|(?:昨天|今天|刚才|刚刚|之前|上次|曾经?)?\s*(?:已(?:经)?|早就)?\s*(?:说过|说了|说的|说什么|回答了|回复了|提到)|(?:是|是不是)(?:谁|哪|做什么|什么|机器人))`)
	nameCallLead      = regexp.MustCompile(`(?:请问|想问|问一下|问下|问问|请教|有个问题想问|麻烦|拜托|找)[：:，,\s]*$`)
	nameCallTail      = regexp.MustCompile(`^(?:你|您|怎么|如何|为什么|在不在|在吗|在么|能不能|可以|能否|可不可以|能帮|有没有|方便|不用|无须|不必|别|帮|请|给我|替我|说说|说下|说一下|看下|看看|讲讲|解释|分析|谢谢|多谢|辛苦|拜拜|你好|哈喽|are you\b|can you\b|could you\b|please\b|thanks\b)`)
	nameCallEnd       = regexp.MustCompile(`(?:吗|么|呢|吧|谢谢|多谢|辛苦了|再见|拜拜|[？?])\s*$`)
	nameRedirect      = regexp.MustCompile(`^(那|这个|这题|这件事)?(我|我们)?\s*(改|转|还是|再|换(?:成)?)?(?:问(?:问|一下|下)?|请|找|让|交给)\s*(.+)$`)
	secondNameCall    = regexp.MustCompile(`^([小老阿][\p{Han}]{1,3}|[\p{Han}]{1,4}(?:哥|姐|老师|同学))\s*(?:你|您)(?:[\p{Han}\s，,、：:？！?!]|$)`)
	otherRecipient    = regexp.MustCompile(`^(?:[\p{Han}]{2,6}(?:$|\s|你|您|怎么|如何|能不能|能否|来答)|[a-z][a-z0-9_-]+\b)`)
	closedRecipient   = regexp.MustCompile(`^(?:[\p{Han}]{2,5}|[a-z][a-z0-9_-]+)吧$`)
	nameQuestion      = regexp.MustCompile(`(?:怎么|如何|为什么|能不能|能否|[吗么呢]$)`)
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

func participationAddressSignals(in domain.Input) (called, reference, unsafeFallback bool) {
	trigger := in.Task.Message
	if len(in.Task.Segments) > 0 {
		trigger.Segments = in.Task.Segments
	}
	body := participationNameText(trigger, in.Task.BotID)
	address := inspectParticipationName(body, in.CallNames(), true)
	if address.Reason == domain.AddressDirectName {
		body = strings.TrimSpace(strings.ToLower(body))
		body = strings.TrimPrefix(body, strings.ToLower(address.Name))
	}
	return address.Reason == domain.AddressDirectName, address.Reason == domain.AddressReference,
		address.Reason == domain.AddressRedirect || closingOnly.MatchString(body)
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
	if quoted || evidence.GroupQuestion || nameReferenceLead.MatchString(left) ||
		nameReferenceTail.MatchString(right) || strings.HasPrefix(right, "说") && !nameCallTail.MatchString(right) {
		evidence.Reason = domain.AddressReference
		return evidence
	}
	runeAfter, _ := utf8.DecodeRuneInString(right)
	firstAfter, _ := utf8.DecodeRuneInString(after)
	firstClause := right
	if end := strings.IndexFunc(firstClause, clause); end >= 0 {
		firstClause = strings.TrimSpace(firstClause[:end])
	}
	topicQuestion := (unicode.IsSpace(firstAfter) || runeAfter == '这' || runeAfter == '那') && nameQuestion.MatchString(firstClause)
	if !(nameCallLead.MatchString(left) || strings.HasPrefix(right, "你") || strings.HasPrefix(right, "您") ||
		left == "" && (right == "" || clause(runeAfter) || nameCallTail.MatchString(right) || topicQuestion) ||
		position == "end" && (left == "" || nameCallEnd.MatchString(left))) {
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
		if i+1 < len(parts) && nameCallTail.MatchString(strings.TrimSpace(parts[i+1])) &&
			secondNameCall.MatchString(part+"你") && !toSelf(part) {
			return true
		}
	}
	return false
}
