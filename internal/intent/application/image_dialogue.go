package application

import (
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// DeferGroupImage leaves visual interpretation to the reply model when addressing
// can be judged from the exchange. A pending draft may need a textual supplement.
// DeferGroupImage 在交谈关系足以判断收话人时交由回复模型看图。待合并草稿仍可能需要文字说明。
func DeferGroupImage(in domain.Input, active []contracts.InteractionSnapshot) bool {
	if in.Task.Kind != "group" || in.PendingReplyInputRowID != 0 || in.PendingReplyInputJobID != 0 ||
		!slices.ContainsFunc(in.Task.Segments, func(s ob.Segment) bool { return s.Type == ob.SegImage }) {
		return false
	}
	recent := false
	if in.Policy.AllowHistoryRead {
		for _, a := range active {
			if !interactionMatchesTask(a, in.Task) || a.Expired || a.Paused || a.ConversationSuperseded || len(a.CompletedTurns) == 0 {
				continue
			}
			if a.TaskState == contracts.InteractionAwaitingInput {
				return false
			}
			turn := a.CompletedTurns[len(a.CompletedTurns)-1]
			age := in.Task.Message.CreatedAt.Sub(turn.RepliedAt)
			if a.TaskState == contracts.InteractionDelivered && turn.OutboundID != "" && !turn.WithheldSharedReply && !turn.Interrupted && age >= 0 && age < contracts.InteractionActiveWindow {
				recent = true
			}
		}
	}
	return recent || in.Task.ImagesOnly() || in.MentionsBot() || in.Policy.AllowHistoryRead && in.RepliesToBot()
}

// KeepImageReaction supplies one adjacent delivered comment for tone only.
// KeepImageReaction 仅用紧邻的已送达图片评论衔接语气，不重新绑定已结束的任务。
func KeepImageReaction(in domain.Input, window RelationShadowInput, p *domain.GroupParticipationResult) {
	if p == nil || p.Status != "complete" || p.Action != "direct_social" || p.Participation != domain.ParticipationRequired || p.CandidateBound || len(p.TaskMaterials) != 0 ||
		in.Task.Kind != "group" || !in.Task.ImagesOnly() || !in.Policy.AllowHistoryRead || len(window.Messages) < 3 {
		return
	}
	i := participationTrigger(window)
	if i < 2 || window.Messages[i].QQ.Incomplete || window.Messages[i].PlatformMessageID != in.Task.Message.MessageID {
		return
	}
	source, reply := window.Messages[i-2], window.Messages[i-1]
	for _, c := range participationCandidates(window) {
		if !c.current || !c.recent || c.State != contracts.InteractionDelivered || c.SourceID != source.ID || c.ReplyID != reply.ID || len(c.memorySubjects) > 0 {
			continue
		}
		if !slices.ContainsFunc(in.Recent, func(m domain.Message) bool {
			return m.RowID == source.rowID && m.MessageID == source.PlatformMessageID && m.SenderID == in.Task.Message.SenderID &&
				slices.ContainsFunc(m.Segments, func(s ob.Segment) bool { return s.Type == ob.SegImage })
		}) {
			return
		}
		p.TaskMaterials = []domain.ReplyMaterial{{RowID: reply.rowID, MessageID: reply.PlatformMessageID, SenderID: in.Task.BotID, Role: "image_reaction"}}
		if !slices.Contains(p.EvidenceMessageIDs, reply.PlatformMessageID) {
			p.EvidenceMessageIDs = append(p.EvidenceMessageIDs, reply.PlatformMessageID)
		}
		return
	}
}
