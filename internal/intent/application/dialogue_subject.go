package application

import (
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const subjectInstructions = `先找当前话真正接续的问答，再分别判断收话人、讨论对象和个人记忆主体。刚问机器人且它已回话时，下一句话开头“你”通常承接机器人；中间出现真人名或 @ 不足以证明改向。读正文里别名的句法位置：举例，“你听过 member_2 的演出吗”“你知道 member_2 选了哪条线路吗”里的 member_2 是被讨论者；“member_2，你昨天去哪儿了”才是向 member_2 本人发问。只有真实改向或真人原话承接证据才覆盖同一发言者的已送达对话。继续问机器人也可另起新题，不继承旧题。
mention_roles 标注当前提及或引用是呼语 addressee、讨论对象 referent、两者 both、或无法判断 uncertain。memory_subjects 只选择被明确查询人物的别名，可来自明确指向本人的人称、真实提及、核验引用，或动作所选同一已送达任务的 continuation_subjects，最多三个，包含本人。第三人主体可以与机器人收话人同时成立。只有文本昵称、无法核验、候选无法区分或超过三人时选择 ambiguous 并留空。memory_category 选择原问题所问类别。personal_memory 涵盖这些经核验人物的事实和偏好，不能因为主体是第三人就漏标。`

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
	required := slices.Contains(wire.InformationNeeds, "personal_memory")
	if !required {
		if wire.SubjectResolution == domain.SubjectAmbiguous && wire.MemoryAction == "recall" {
			return domain.SubjectAmbiguous, nil
		}
		return domain.SubjectNone, nil
	}
	trigger := in.Messages[index]
	if wire.SubjectResolution != domain.SubjectResolved || len(wire.MemorySubjects) == 0 || len(wire.MemorySubjects) > 3 ||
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
		}
		subjects = append(subjects, subject)
	}
	return domain.SubjectResolved, subjects
}

func roleTargetsHuman(roles map[string]domain.MentionRole) bool {
	for _, role := range roles {
		if role == domain.MentionAddressee || role == domain.MentionBoth {
			return true
		}
	}
	return false
}

func dialogueSubjectsConflict(in RelationShadowInput, index int, first GroupParticipationWire, bound *participationCandidate) bool {
	if first.SubjectResolution == "" {
		return false
	}
	needsPersonal := slices.Contains(first.InformationNeeds, "personal_memory")
	status, _ := resolvedDialogueSubjects(in, index, first, bound)
	if needsPersonal {
		return first.SubjectResolution == domain.SubjectNone || first.SubjectResolution == domain.SubjectResolved && status != domain.SubjectResolved
	}
	return first.SubjectResolution != domain.SubjectNone || len(first.MemorySubjects) != 0
}
