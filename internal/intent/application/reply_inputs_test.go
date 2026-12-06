package application

import (
	"bytes"
	"testing"

	ct "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	d "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func TestReplyInputReviewConfirmsMissingTargetWithoutLaterMessage(t *testing.T) {
	task := d.Task{Message: d.Message{Text: "想找一篇文章"}}
	update := d.Message{Text: "找城市规划入门的"}
	combined := []byte(`{"reply_input":"amends","update_scope":"same_need","original_result":"find_resource","update_result":"find_resource","independent_question":"asks","reply_path":"tool_or_media","refs":["original","update"]}`)
	for _, tc := range []struct {
		specific string
		accept   bool
	}{
		{"unfilled_target", true},
		{"specified_target", false},
	} {
		t.Run(tc.specific, func(t *testing.T) {
			var calls int
			accepted, route, err := ReviewReplyInput(task, nil, update, func(req ct.GroupParticipationRequest) ([]byte, error) {
				calls++
				if calls == 1 {
					return combined, nil
				}
				if calls != 2 || bytes.Contains(req.State, []byte(update.Text)) || !bytes.Contains(req.State, []byte(task.Message.Text)) {
					t.Fatalf("source-only review received %s", req.State)
				}
				return []byte(`{"original_specific":"` + tc.specific + `","refs":["original"]}`), nil
			})
			if err != nil || accepted != tc.accept || calls != 2 || accepted && route != d.ReplyPathToolMedia {
				t.Fatalf("accepted=%t path=%s calls=%d err=%v", accepted, route, calls, err)
			}
		})
	}
}
