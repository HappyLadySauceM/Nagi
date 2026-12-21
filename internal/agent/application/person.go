package application

import (
	"context"
	"regexp"
	"strings"
	"time"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

var personReference = regexp.MustCompile("我|你们|群友|他|她|谁|哪位|@|喜欢|爱好|偏好|经历|玩到|进度|还记得")

var personQuestion = regexp.MustCompile("游戏|玩到|阶段|时期|进度|基地|供电|项目|喜欢|爱好|偏好|经历|后来|上次|解决|怎么弄|还记得|他呢|她呢")

// Resolve the subject against the original message before exposing any facts.
// 在披露事实前按原始消息核对查询对象。
func (r *Replier) personMaterials(ctx context.Context, t intent.Task, p scope.Policy, history []intent.Message) (agent.ReplyMaterials, bool) {
	var out agent.ReplyMaterials
	reader, ok := r.memory.(memory.PersonReader)
	plan := t.ReplyPlan
	if !ok || !p.AllowMemoryRead || t.Message.RowID <= 0 || plan.SocialTurn() || plan.NeedsCapability("tool") || plan.NeedsCapability("media") || plan.Participation != intent.ParticipationRequired || len(plan.MemorySubjects) > 1 {
		return out, false
	}
	// A general follow-up can ask for tools later. Topic words alone do not identify a person.
	// 普通续问可稍后按需取材，话题词本身不能指定资料主体。
	if t.Kind == "group" && t.ReplyParticipation && plan.MayRequestResources() && !plan.ReadOnlyFallback && !personReference.MatchString(t.Message.Text) {
		return out, false
	}
	if !plan.NeedsInformation("personal_memory") && (plan.NeedsInformation("group_memory") || !personQuestion.MatchString(t.Message.Text) && plan.SubjectResolution != intent.SubjectAmbiguous) {
		return out, false
	}
	q := memory.PersonQuery{ProfileRequest: memory.ProfileRequest{BotID: t.BotID, Kind: t.Kind, TargetID: t.TargetID, ConversationID: t.ConversationID, TriggerID: t.Message.RowID}}
	alias := "所问对象"
	if len(plan.MemorySubjects) == 1 && plan.SubjectResolution == intent.SubjectResolved {
		s := plan.MemorySubjects[0]
		q.UserID, q.Category, alias = s.UserID, s.Category, s.Alias
	} else if p.AllowHistoryRead {
		for _, m := range history {
			if m.MessageID != 0 && t.QuotesMessage(m.MessageID) && m.SenderID != t.BotID {
				q.UserID = m.SenderID
				break
			}
		}
	}
	lookup, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	result, err := reader.RecallPerson(lookup, q)
	if err != nil {
		r.logger.Warn("person recall failed", "job_id", t.JobID, "error", err)
		return out, false
	}
	if result.Ambiguous {
		out.Subjects = []agent.ReplySubjectMaterials{{Source: "unresolved", Outcome: agent.MaterialUnverified}}
		return out, true
	}
	if len(result.Values) == 0 && (result.UserID == 0 || result.UserID == t.Message.SenderID) {
		return out, false
	}
	if result.UserID != q.UserID {
		alias = "所问对象"
	}
	subject := agent.ReplySubjectMaterials{UserID: result.UserID, Alias: alias, Source: agent.MaterialSameGroup, Category: q.Category, EvidenceKind: result.Resolution, Queried: true, Outcome: agent.MaterialMatched}
	if result.UserID == t.Message.SenderID {
		subject.Source = agent.MaterialSpeaker
	}
	for _, v := range result.Values {
		kind := "self_report"
		switch {
		case strings.HasPrefix(v.Category, "游戏："), strings.HasPrefix(v.Category, "项目："):
			kind = "progress"
		case strings.HasPrefix(v.Category, "情景："):
			kind = "episode"
		}
		subject.Values = append(subject.Values, agent.ReplyMaterialValue{Category: v.Category, Value: v.Value, EvidenceKind: kind})
	}
	if len(result.Values) == 0 {
		subject.Outcome = agent.MaterialNoMatch
	}
	memory.TrackPerson(ctx, reader, q, result)
	out.Subjects = []agent.ReplySubjectMaterials{subject}
	return out, true
}
