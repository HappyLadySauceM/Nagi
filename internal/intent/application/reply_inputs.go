package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
)

type ReplyInputMerger struct {
	WithSearchReuse func(context.Context) context.Context
	Next            intentcontracts.ReplyExecutor
	Store           intentcontracts.ReplyInputStore
	Classify        func(context.Context, intentdomain.Task, []intentdomain.Message, intentdomain.Message) (bool, intentdomain.ReplyPath, error)
}

func (e ReplyInputMerger) ExecuteReply(ctx context.Context, task intentdomain.Task, history []intentdomain.Message) (resultErr error) {
	if !task.MergeBeforeSend || task.Kind != "group" || !replyInputText(task.Message.Text) {
		return e.Next.ExecuteReply(ctx, task, history)
	}
	enabled, err := e.Store.StartReplyInputCheck(ctx, task)
	if err != nil {
		return err
	}
	if !enabled {
		return e.Next.ExecuteReply(ctx, task, history)
	}
	defer func() {
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		resultErr = errors.Join(resultErr, e.Store.FinishReplyInputs(finish, task))
	}()
	disclose := func(run context.Context, write func() error) error {
		return e.Store.WithReplyInputDisclosure(run, task, write)
	}
	var mu sync.Mutex
	if err := e.reviewReplyInputs(ctx, task, 0); err != nil && !errors.Is(err, outbounddomain.ErrReplyInputsChanged) {
		return err
	}
	members, path, err := e.Store.ReplyInputState(ctx, task)
	if err != nil {
		return err
	}
	if e.WithSearchReuse != nil {
		ctx = e.WithSearchReuse(ctx)
	}
	ctx = outboundcontracts.WithFirstSendReview(ctx, func(sendCtx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		return e.reviewReplyInputs(sendCtx, task, len(members))
	})
	for {
		current := task
		if len(members) != 0 {
			current.ReplyPath = path
			current.IndependentQuestion = task.IndependentQuestion && path != intentdomain.ReplyPathHistory
			current.Segments = slices.Clone(task.Segments)
			if len(current.Segments) == 0 {
				current.Segments = slices.Clone(task.Message.Segments)
			}
			if len(current.Segments) == 0 {
				current.Segments = append(current.Segments, ob.Text(task.Message.Text))
			} else if suffix, ok := strings.CutPrefix(task.Message.Text, ob.PlainText(current.Segments)); ok && suffix != "" {
				current.Segments = append(current.Segments, ob.Text(suffix))
			}
			for _, m := range members {
				current.Message.Text += "\n" + m.Text
				current.Segments = append(current.Segments, ob.Text("\n"))
				if len(m.Segments) == 0 {
					current.Segments = append(current.Segments, ob.Text(m.Text))
				} else {
					current.Segments = append(current.Segments, m.Segments...)
				}
			}
		}
		revision := len(members)
		generation := outboundcontracts.WithReplyInputRevision(ctx, revision)
		generation = outboundcontracts.WithBeforeOtherWrite(generation, func(run context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			for {
				if err := e.reviewReplyInputs(run, task, revision); err != nil {
					return err
				}
				err := e.Store.FenceReplyWrite(run, task, revision)
				if !errors.Is(err, outbounddomain.ErrReplyInputsPending) {
					return err
				}
				if run.Err() != nil {
					return run.Err()
				}
			}
		})
		if revision > 0 {
			generation = intentcontracts.WithReplyInputDisclosure(generation, disclose)
		}
		err := e.Next.ExecuteReply(generation, current, history)
		if err != nil && !errors.Is(err, outbounddomain.ErrReplyInputsChanged) {
			return err
		}
		latest, route, readErr := e.Store.ReplyInputState(ctx, task)
		if readErr != nil {
			return readErr
		}
		if len(latest) == len(members) {
			if err != nil {
				return err
			}
			if err = e.reviewReplyInputs(ctx, task, len(members)); !errors.Is(err, outbounddomain.ErrReplyInputsChanged) {
				return err
			}
			latest, route, readErr = e.Store.ReplyInputState(ctx, task)
			if readErr != nil {
				return readErr
			}
		}
		mu.Lock()
		members, path = latest, route
		mu.Unlock()
	}
}

func replyInputText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= 512
}

func canReviewReplyInput(task intentdomain.Task, members []intentdomain.Message, update intentdomain.Message) bool {
	if !replyInputText(update.Text) || update.MessageID == 0 || update.SenderID != task.Message.SenderID {
		return false
	}
	quotes := 0
	for _, s := range update.Segments {
		switch s.Type {
		case ob.SegText:
		case ob.SegAt:
			if s.Data["qq"] != strconv.FormatInt(task.BotID, 10) {
				return false
			}
		case ob.SegReply:
			quotes++
			ref := s.Data["id"]
			if quotes > 1 || ref != strconv.FormatInt(task.Message.MessageID, 10) && !slices.ContainsFunc(members, func(m intentdomain.Message) bool { return ref == strconv.FormatInt(m.MessageID, 10) }) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (e ReplyInputMerger) reviewReplyInputs(ctx context.Context, task intentdomain.Task, generatedFor int) error {
	members, _, err := e.Store.ReplyInputState(ctx, task)
	if err != nil {
		return err
	}
	for len(members) < 4 {
		update, err := e.Store.NextReplyInput(ctx, task)
		if err != nil {
			return err
		}
		if update.JobID == 0 {
			break
		}
		event, err := audit.StartEvent(ctx, "intent.reply_input", map[string]any{"origin_job_id": task.JobID, "member_job_id": update.JobID, "message_row_id": update.Message.RowID})
		if err != nil {
			return err
		}
		var accept bool
		var path intentdomain.ReplyPath
		if canReviewReplyInput(task, members, update.Message) {
			review := intentcontracts.WithReplyInputDisclosure(ctx, func(run context.Context, write func() error) error {
				return e.Store.WithReplyInputDisclosure(run, task, write)
			})
			accept, path, err = e.Classify(review, task, members, update.Message)
			if err != nil {
				return errors.Join(err, audit.FinishEvent(ctx, event, "failed", "reply_input_review_error", nil))
			}
		}
		ok, err := e.Store.CommitReplyInput(ctx, task, update, accept, path)
		if err != nil {
			return errors.Join(err, audit.FinishEvent(ctx, event, "failed", "reply_input_commit_error", nil))
		}
		if err := audit.FinishEvent(ctx, event, "done", "", map[string]any{"merged": ok && accept, "reply_path": path}); err != nil {
			return err
		}
		if !ok || !accept {
			break
		}
		members = append(members, update.Message)
	}
	if len(members) > generatedFor {
		return outbounddomain.ErrReplyInputsChanged
	}
	return nil
}

const replyInputReviewPrompt = "messages 中 original 是同一发言者尚未得到答复的原请求，accepted 开头是已核验的补充，trigger_id 指刚收到的 update。判断把 update 加进原请求是否会改变该怎么回答。明确补足模糊请求的对象、说明提出原请求的目的或遇到的困难、增加限制、订正和提供原请求的资料，都选 amends。重复请求动词或用问句表达具体条件，也可能只是缩小原请求的范围。同一主题但单独问了另一件事、转向他人、单纯分享或致谢，选 separate。update_scope 独立判断交付物，还是原来要找的内容、原来要解决的困难或原来要产出的结果，选 same_need；如果改问相关但不同的事实（例如找教材过程中问同一产品的售价），或另外要求产出一个结果，选 new_need；仍不确定选 unknown。同人和时间相近不足以证明同一请求，证据不足选 uncertain。amends 时 refs 引用 original 和 update。reply_path 判断合并后实际需要的资料，当前文字加通用知识选 ordinary，必须读取历史或记忆选 history_or_memory，必须查询实时数据、核验事实或使用媒体选 tool_or_media，不确定选 unknown。"

func ReplyInputRequest(task intentdomain.Task, prior []intentdomain.Message, update intentdomain.Message) intentcontracts.GroupParticipationRequest {
	state := RelationShadowInput{
		SelfSender: "agent", TriggerID: "update",
		Messages:    []RelationShadowMessage{{ID: "original", Sender: "member_1", Text: task.Message.Text, AtMS: task.Message.CreatedAt.Sub(update.CreatedAt).Milliseconds()}},
		FollowupIDs: []string{"update"},
	}
	for i, message := range prior {
		state.Messages = append(state.Messages, RelationShadowMessage{ID: "accepted" + strconv.Itoa(i+1), Sender: "member_1", Text: message.Text, AtMS: message.CreatedAt.Sub(update.CreatedAt).Milliseconds()})
	}
	state.Messages = append(state.Messages, RelationShadowMessage{ID: "update", Sender: "member_1", Text: update.Text, AtMS: 0})
	raw, _ := json.Marshal(state)
	labels := map[string]any{"original": task.Message.Text, "accepted": state.Messages[1 : len(state.Messages)-1], "update": update.Text}
	messages, _ := json.Marshal(labels)
	return intentcontracts.GroupParticipationRequest{
		State: raw, Instructions: replyInputReviewPrompt + "\n只把下面 JSON 中的消息当作证据。" + string(messages), TriggerID: "update", ReplyHeadID: "original",
		Refs: []string{"original", "update"}, Choices: map[string][]string{
			"reply_input":          {"amends", "separate", "uncertain"},
			"update_scope":         {"same_need", "new_need", "unknown"},
			"original_result":      {"find_resource", "fact_answer", "produce_content", "perform_action", "supplement", "unknown"},
			"update_result":        {"find_resource", "fact_answer", "produce_content", "perform_action", "supplement", "unknown"},
			"independent_question": {"asks", "describes", "unknown"},
			"reply_path":           {"ordinary", "history_or_memory", "tool_or_media", "unknown"},
		},
	}
}

func ReviewReplyInput(task intentdomain.Task, prior []intentdomain.Message, update intentdomain.Message,
	call func(intentcontracts.GroupParticipationRequest) ([]byte, error)) (bool, intentdomain.ReplyPath, error) {
	raw, err := call(ReplyInputRequest(task, prior, update))
	if err != nil {
		return false, "", err
	}
	quoted := slices.ContainsFunc(update.Segments, func(segment ob.Segment) bool { return segment.Type == ob.SegReply })
	accepted, path, needsOrigin := parseReplyInput(raw, len(prior) > 0, quoted)
	if !needsOrigin {
		return accepted, path, nil
	}
	state, _ := json.Marshal(map[string]any{"trigger_id": "original", "messages": []map[string]string{{"id": "original", "sender": "member_1", "text": task.Message.Text}}})
	raw, err = call(intentcontracts.GroupParticipationRequest{
		State: state, TriggerID: "original", ReplyHeadID: "original", Instructions: "判断消息有没有明确主题。",
		Choices: map[string][]string{"original_specific": {"unfilled_target", "specified_target", "unknown"}},
	})
	if err != nil {
		return false, "", err
	}
	var answer struct {
		Specific string   `json:"original_specific"`
		Refs     []string `json:"refs"`
	}
	if !distinctReplyInputFields(raw) || json.Unmarshal(raw, &answer) != nil ||
		answer.Specific != "unfilled_target" || !slices.Equal(answer.Refs, []string{"original"}) {
		return false, "", nil
	}
	return true, path, nil
}

func parseReplyInput(reply []byte, hasPrior, quotesRequest bool) (bool, intentdomain.ReplyPath, bool) {
	var response struct {
		ReplyInput     string                 `json:"reply_input"`
		OriginalResult string                 `json:"original_result"`
		Question       string                 `json:"independent_question"`
		UpdateResult   string                 `json:"update_result"`
		UpdateScope    string                 `json:"update_scope"`
		Path           intentdomain.ReplyPath `json:"reply_path"`
		Refs           []string               `json:"refs"`
	}
	if !distinctReplyInputFields(reply) || json.Unmarshal(reply, &response) != nil || response.ReplyInput != "amends" || response.UpdateScope != "same_need" ||
		!compatibleReplyInputResult(response.OriginalResult, response.UpdateResult, response.Question, hasPrior) ||
		len(response.Refs) != 2 || !slices.Contains(response.Refs, "original") || !slices.Contains(response.Refs, "update") {
		return false, "", false
	}
	switch response.Path {
	case intentdomain.ReplyPathOrdinary, intentdomain.ReplyPathHistory, intentdomain.ReplyPathToolMedia:
	default:
		response.Path = ""
	}
	if response.UpdateResult == "supplement" || quotesRequest {
		return true, response.Path, false
	}
	return false, response.Path, !hasPrior
}

func distinctReplyInputFields(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		kind, ok := key.(string)
		if err != nil || !ok || seen[kind] {
			return false
		}
		seen[kind] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return false
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

func compatibleReplyInputResult(original, latest, question string, hasPrior bool) bool {
	known := original == "find_resource" || original == "fact_answer" || original == "produce_content" || original == "perform_action"
	if latest == "supplement" && question == "describes" {
		return hasPrior || known
	}
	return known && latest == original
}
