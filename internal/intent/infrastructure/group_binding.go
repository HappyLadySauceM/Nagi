package infrastructure

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// Rebuild eligibility under the interaction lock. A stored model choice alone cannot resume a paused task.
// 持有交互锁时重新核对资格，不能仅凭已保存的模型选择恢复暂停任务。
func verifyGroupBinding(ctx context.Context, tx liveWriter, task domain.Task, raw []byte) (bool, error) {
	var b domain.GroupTurnBinding
	if json.Unmarshal(raw, &b) != nil {
		return false, nil
	}
	q := contracts.InteractionQuery{ConversationID: task.ConversationID, BotID: task.BotID, TargetID: task.TargetID, Kind: task.Kind, OwnerSenderID: task.Message.SenderID, CurrentMessageRowID: task.Message.RowID}
	active, err := readActiveInteractions(ctx, tx, q, nil, true)
	if err != nil {
		return false, err
	}
	for _, a := range active {
		if a.ID != b.InteractionID || a.Version != b.Version || a.CurrentSourceMessageRowID != b.SourceRowID || a.Expired {
			continue
		}
		if !a.Paused {
			return true, nil
		}
		return verifyPausedTurn(ctx, tx, task, active, b)
	}
	return false, nil
}

func verifyPausedTurn(ctx context.Context, tx liveWriter, task domain.Task, active []contracts.InteractionSnapshot, b domain.GroupTurnBinding) (bool, error) {
	var raw []byte
	if err := scanLive(ctx, tx, `SELECT m.segments FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id WHERE j.id=$1 AND m.id=$2`, []any{task.JobID, task.Message.RowID}, &raw); err != nil {
		return false, err
	}
	segments, err := ob.SegmentsFromWire(raw)
	if err != nil {
		return false, err
	}
	var quote int64
	image := false
	for _, s := range segments {
		switch s.Type {
		case ob.SegReply:
			if quote != 0 {
				return false, nil
			}
			quote, err = strconv.ParseInt(s.Data["id"], 10, 64)
			if err != nil || quote == 0 {
				return false, nil
			}
		case ob.SegImage:
			image = true
		}
	}
	text := ob.PlainText(segments)
	matched := false
	for _, a := range active {
		if a.Expired {
			continue
		}
		for _, t := range a.CompletedTurns {
			if t.SourceMessageRowID != a.CurrentSourceMessageRowID || t.Kind == "social" || t.Kind == "invitation" {
				continue
			}
			var src, reply string
			var sourceID, replyID int64
			if err := scanLive(ctx, tx, `SELECT s.platform_message_id,h.platform_message_id,s.text_content,CASE WHEN $3 THEN '' ELSE h.text_content END FROM messages s JOIN messages h ON h.id=$2 WHERE s.id=$1`, []any{t.SourceMessageRowID, t.ReplyMessageRowID, t.WithheldSharedReply || t.InvalidSubjectEvidence}, &sourceID, &replyID, &src, &reply); err != nil {
				return false, err
			}
			if quote != 0 {
				if quote != sourceID && quote != replyID {
					continue
				}
			} else if domain.ResumeMatch(text, src, reply, t.ExpectedSlots, a.TaskState == contracts.InteractionAwaitingInput || t.Kind == "material", image) == "" {
				continue
			}
			if a.ID != b.InteractionID || t.ReplyMessageRowID != b.ReplyRowID {
				return false, nil
			}
			matched = true
		}
	}
	return matched, nil
}
