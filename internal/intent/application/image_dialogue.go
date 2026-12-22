package application

import (
	"slices"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// DeferGroupImage routes by message structure. Only a pending draft with no
// textual supplement needs a description before deciding whether to merge.
// DeferGroupImage 只按消息结构路由。仅当待合并草稿缺少文字补充时，才需先看图判断是否合并。
func DeferGroupImage(in domain.Input) bool {
	if in.Task.Kind != "group" || !slices.ContainsFunc(in.Task.Segments, func(s ob.Segment) bool { return s.Type == ob.SegImage }) {
		return false
	}
	pending := in.PendingReplyInputRowID != 0 || in.PendingReplyInputJobID != 0
	return !pending || strings.TrimSpace(ob.PlainText(in.Task.Segments)) != ""
}

// KeepImageReaction supplies one adjacent delivered comment for tone only.
// KeepImageReaction 仅用紧邻的已送达图片评论衔接语气，不重新绑定已结束的任务。
func KeepImageReaction(in domain.Input, window RelationShadowInput, active []contracts.InteractionSnapshot, p *domain.GroupParticipationResult) {
	if p == nil || p.Status != "complete" || p.Action != "direct_social" || p.Participation != domain.ParticipationRequired || p.CandidateBound || len(p.TaskMaterials) != 0 ||
		in.Task.Kind != "group" || !in.Task.ImagesOnly() || !in.Policy.AllowHistoryRead || len(window.Messages) < 3 {
		return
	}
	i := participationTrigger(window)
	if i < 2 || window.Messages[i].QQ.Incomplete || window.Messages[i].PlatformMessageID != in.Task.Message.MessageID {
		return
	}
	source, reply := window.Messages[i-2], window.Messages[i-1]
	// Receipt metadata can establish adjacency even when the previous text is withheld.
	// 送达记录可用来确认相邻交谈，复用原文则必须另行核对。
	if !slices.ContainsFunc(active, func(a contracts.InteractionSnapshot) bool {
		if !interactionMatchesTask(a, in.Task) || a.Expired || a.Paused || a.ConversationSuperseded || a.CurrentSourceMessageRowID != source.rowID {
			return false
		}
		return slices.ContainsFunc(a.CompletedTurns, func(t contracts.InteractionTurn) bool {
			return t.SourceMessageRowID == source.rowID && t.ReplyMessageRowID == reply.rowID && t.OutboundID != "" && !t.WithheldSharedReply && !t.InvalidSubjectEvidence && !t.Interrupted
		})
	}) {
		return
	}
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
