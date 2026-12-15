package application

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const subjectInstructions = `先找当前话真正接续的问答，再分别判断收话人、讨论对象和个人记忆主体。刚问机器人且它已回话时，下一句话开头“你”通常承接机器人；中间出现真人名或 @ 不足以证明改向。读正文里别名的句法位置：举例，“你听过 member_2 的演出吗”“你知道 member_2 选了哪条线路吗”里的 member_2 是被讨论者；“member_2，你昨天去哪儿了”才是向 member_2 本人发问。只有真实改向或真人原话承接证据才覆盖同一发言者的已送达对话。继续问机器人也可另起新题，不继承旧题。
询问本群词语、梗或简称的含义时使用 group_memory。形似人名不足以认定为成员，缺少人物指向时不要生成个人记忆主体。
mention_role_hints 只标记提及在子句中的语法位置。核对最后可行动分句与竞争证据后，再用 mention_roles 标注当前提及或引用（包括真实 @ 机器人）是呼语 addressee、讨论对象 referent、两者 both、或无法判断 uncertain。memory_subjects 只选择被明确查询人物的别名，可来自明确指向本人的人称、真实提及、核验引用，或动作所选同一已送达任务的 continuation_subjects，最多三个，包含本人。第三人主体可以与机器人收话人同时成立。只有文本昵称、无法核验、候选无法区分或超过三人时选择 personal_memory 并把 memory_subjects 留空。服务端根据已选别名和核验结果决定是否需要澄清。memory_category 按原问题的范围选择。只有问题或其绑定的原请求限定游戏时选 game。只问非游戏爱好时选 hobby。泛问一个人平时喜欢玩什么、怎么消遣或有什么兴趣，可回答游戏或其他爱好，选 leisure。general 只用于不限资料种类的查询。personal_memory 涵盖经核验人物的事实和偏好，包括当前发言人询问自己的资料。group_memory 仅用于群体本身的资料。历史能帮助找线索，但即使也需要 history，明确查询个人时仍选择 personal_memory 和相应别名。问以前说过什么属于 history，不能仅因句中出现第一人称就添个人记忆主体。`

type subjectIdentity struct {
	Alias    string                     `json:"alias"`
	Evidence string                     `json:"evidence"`
	Kind     domain.SubjectEvidenceKind `json:"kind"`
	subject  domain.MemorySubject
}

func dialogueSubjectCandidates(in RelationShadowInput, index int) []subjectIdentity {
	if index < 0 {
		return nil
	}
	trigger := in.Messages[index]
	var out []subjectIdentity
	add := func(alias string, evidence RelationShadowMessage, kind domain.SubjectEvidenceKind) {
		if alias == "" || alias == "all" || alias == in.SelfSender || slices.ContainsFunc(out, func(item subjectIdentity) bool { return item.Alias == alias }) {
			return
		}
		user := in.subjectUsers[alias]
		if user == 0 && alias == evidence.Sender {
			user = evidence.senderID
		}
		subject := domain.MemorySubject{Alias: alias, UserID: user, EvidenceRowID: evidence.rowID, EvidenceMessageID: evidence.PlatformMessageID,
			EvidenceTriggerRowID: trigger.rowID, EvidenceTriggerMessageID: trigger.PlatformMessageID, EvidenceKind: kind, OriginalEvidenceKind: kind}
		out = append(out, subjectIdentity{Alias: alias, Evidence: evidence.ID, Kind: kind, subject: subject})
	}
	if !trigger.QQ.Incomplete {
		for _, alias := range trigger.QQ.Mentions {
			add(alias, trigger, domain.SubjectMention)
		}
		for _, ref := range trigger.QQ.Replies {
			quote := participationMessageByID(in.Messages[:index], ref)
			if quote.PlatformMessageID != 0 && quote.AtMS <= trigger.AtMS {
				add(quote.Sender, quote, domain.SubjectQuote)
			}
		}
	}
	add(trigger.Sender, trigger, domain.SubjectSelf)
	return out
}

func resolvedDialogueSubjects(in RelationShadowInput, index int, wire GroupParticipationWire, bound *participationCandidate) (domain.SubjectResolution, []domain.MemorySubject) {
	if !requiresPersonalSubject(wire) {
		return domain.SubjectNone, nil
	}
	trigger := in.Messages[index]
	if len(wire.MemorySubjects) == 0 || len(wire.MemorySubjects) > 3 ||
		trigger.QQ.Incomplete || trigger.TextTruncated {
		return domain.SubjectAmbiguous, nil
	}
	candidates := dialogueSubjectCandidates(in, index)

	var subjects []domain.MemorySubject
	for _, alias := range wire.MemorySubjects {
		var subject domain.MemorySubject
		for _, item := range candidates {
			if item.Alias == alias {
				subject = item.subject
				subject.Role = wire.MentionRoles[alias]
				if item.Kind == domain.SubjectSelf {
					subject.Role = domain.MentionReferent
				}
				break
			}
		}
		if subject.EvidenceKind == domain.SubjectSelf && bound != nil && bound.binding != nil &&
			len(bound.memorySubjects) == 1 && bound.memorySubjects[0].UserID > 0 &&
			bound.memorySubjects[0].UserID != subject.UserID && !speakerSubjectCue(trigger) {
			return domain.SubjectAmbiguous, nil
		}
		if bound != nil && bound.binding != nil && (subject.UserID == 0 || subject.EvidenceKind == domain.SubjectSelf) {
			for _, prior := range bound.memorySubjects {
				if prior.Alias == alias {
					subject = prior
					subject.EvidenceKind = domain.SubjectContinuation
					break
				}
			}
		}
		if subject.UserID <= 0 || subject.EvidenceRowID <= 0 || subject.EvidenceMessageID == 0 ||
			subject.EvidenceTriggerRowID <= 0 || subject.EvidenceTriggerMessageID == 0 ||
			subject.Role != domain.MentionReferent && subject.Role != domain.MentionBoth ||
			slices.ContainsFunc(subjects, func(previous domain.MemorySubject) bool { return previous.UserID == subject.UserID }) {
			return domain.SubjectAmbiguous, nil
		}
		if subject.EvidenceKind != domain.SubjectContinuation || wire.MemoryCategory != "general" {
			subject.Category = wire.MemoryCategory
			if subject.Category == "" {
				subject.Category = "general"
			}
		}
		subjects = append(subjects, subject)
	}
	return domain.SubjectResolved, subjects
}

func addressedSecondPerson(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "你") || strings.HasPrefix(text, "您")
}

// mentionRoleHints describes the grammatical position of actual mentions without assigning authority.
// mentionRoleHints 按真实提及的语法位置提供线索，不授予收话或记忆权限。
func mentionRoleHints(trigger RelationShadowMessage) map[string]domain.MentionRole {
	if trigger.TextTruncated || trigger.QQ.Incomplete {
		return nil
	}
	var hints map[string]domain.MentionRole
	for _, alias := range trigger.QQ.Mentions {
		before, after, found := strings.Cut(trigger.Text, alias)
		if !found || strings.Contains(after, alias) {
			continue
		}
		right, _ := utf8.DecodeRuneInString(after)
		left, _ := utf8.DecodeLastRuneInString(before)
		asciiWord := func(r rune) bool { return r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') }
		if asciiWord(left) || asciiWord(right) {
			continue
		}
		clause := before[afterLastSeparator(before, nameClause):]
		nextPhrase := strings.TrimLeftFunc(after, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
		var role domain.MentionRole
		switch {
		case strings.TrimSpace(clause) == "" && addressedSecondPerson(nextPhrase):
			role = domain.MentionAddressee
		case strings.HasPrefix(strings.TrimSpace(after), "的") || addressedSecondPerson(clause):
			role = domain.MentionReferent
		}
		if role != "" {
			if hints == nil {
				hints = make(map[string]domain.MentionRole)
			}
			hints[alias] = role
		}
	}
	return hints
}

func mentionRoleConflicts(hints, roles map[string]domain.MentionRole) bool {
	for alias, hint := range hints {
		if role := roles[alias]; role != "" && role != hint && role != domain.MentionBoth {
			return true
		}
	}
	return false
}

// explicitMentionVocative checks whether a structured mention stands alone as a form of address.
// explicitMentionVocative 检查消息段中的提及是否独立充当呼语。
func explicitMentionVocative(before, after string) bool {
	if strings.TrimSpace(before[afterLastSeparator(before, nameClause):]) != "" {
		return false
	}
	following := strings.TrimSpace(after)
	if following == "" || addressedSecondPerson(following) {
		return true
	}
	first, _ := utf8.DecodeRuneInString(following)
	return strings.ContainsRune("，,：:", first)
}

func roleTargetsHuman(roles map[string]domain.MentionRole, self string) bool {
	for alias, role := range roles {
		if alias != self && (role == domain.MentionAddressee || role == domain.MentionBoth) {
			return true
		}
	}
	return false
}

func requiresPersonalSubject(wire GroupParticipationWire) bool {
	return slices.Contains(wire.InformationNeeds, "personal_memory") ||
		wire.MemoryAction == "recall" && (len(wire.MemorySubjects) > 0 || wire.SubjectResolution == domain.SubjectAmbiguous)
}

var englishFirstPerson = regexp.MustCompile(`(?i)\b(i|me|my|mine)\b`)

func dialogueSubjectsConflict(in RelationShadowInput, index int, first GroupParticipationWire, bound *participationCandidate, address participationAddress) bool {
	if len(first.MemorySubjects) != 0 {
		status, _ := resolvedDialogueSubjects(in, index, first, bound)
		if status != domain.SubjectResolved {
			return true
		}
	}
	trigger := in.Messages[index]
	if first.Addressee != "bot" && !address.recentListener || address.other || address.group ||
		trigger.QQ.Incomplete || trigger.TextTruncated {
		return false
	}

	candidates := dialogueSubjectCandidates(in, index)
	// Discussion can mention people without asking for their records.
	// 聊天可谈及多人。只有资料请求与未核对的讨论对象同时出现时才复核。
	needsRecallCheck := first.MemoryAction == "recall" || slices.ContainsFunc(first.InformationNeeds, func(need string) bool {
		return need == "personal_memory" || need == "history" || need == "group_memory" || need == "task_context"
	})
	if needsRecallCheck && slices.ContainsFunc(candidates, func(candidate subjectIdentity) bool {
		role := first.MentionRoles[candidate.Alias]
		return candidate.Kind != domain.SubjectSelf && candidate.subject.UserID > 0 && candidate.subject.EvidenceRowID > 0 &&
			candidate.subject.EvidenceMessageID != 0 && (role == domain.MentionReferent || role == domain.MentionBoth) &&
			!slices.Contains(first.MemorySubjects, candidate.Alias)
	}) {
		return len(first.MemorySubjects) == 0 || requiresPersonalSubject(first)
	}
	if len(first.MemorySubjects) != 0 || len(trigger.QQ.Mentions) > 0 {
		return false
	}
	if strings.HasPrefix(first.Action, "follow_up@") && bound != nil && bound.binding != nil && len(bound.memorySubjects) == 1 {
		return len(trigger.QQ.Replies) == 0 || len(trigger.QQ.Replies) == 1 &&
			(trigger.QQ.Replies[0] == bound.SourceID || trigger.QQ.Replies[0] == bound.ReplyID)
	}
	if first.MemoryAction != "recall" || len(trigger.QQ.Replies) > 0 || len(candidates) != 1 {
		return false
	}
	return speakerSubjectCue(trigger)
}

func speakerSubjectCue(trigger RelationShadowMessage) bool {
	if slices.Contains(trigger.QQ.Mentions, trigger.Sender) {
		return true
	}
	text := quotedAddressText.ReplaceAllString(trigger.Text, " ")
	return strings.ContainsRune(text, '我') || englishFirstPerson.MatchString(text)
}
