package application

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
}

func (d *Decider) applyCommittedReplyInput(ctx context.Context, task intentdomain.Task, decision intentdomain.FinalDecision) error {
	store, ok := d.recorder.(interface {
		ApplyReplyInputDecision(context.Context, intentdomain.Task, intentcontracts.ReplyInputDecision) (bool, error)
	})
	if !ok || decision.Snapshot == nil {
		return nil
	}
	snapshot := decision.Snapshot
	freeze := snapshot.Input.GroupParticipationFreeze
	if freeze == nil || freeze.PendingReplyInputJobID <= 0 {
		return nil
	}
	window, ok := RestoreParticipationWindow(freeze)
	if !ok || window.PendingRequestID == "" {
		return nil
	}
	result := intentcontracts.ReplyInputDecision{RunID: decision.RunID, OriginJobID: freeze.PendingReplyInputJobID, Action: intentcontracts.ReplyInputSeparate}
	var origin intentdomain.Task
	for _, item := range freeze.Messages {
		if item.Alias == window.PendingRequestID && item.SenderID == task.Message.SenderID && item.RowID < task.Message.RowID {
			result.OriginRowID = item.RowID
			origin.BotID, origin.Message.MessageID, origin.Message.SenderID = task.BotID, item.PlatformMessageID, item.SenderID
		}
	}
	if result.OriginRowID == 0 {
		return nil
	}
	wire, valid := frozenParticipationAnswer(freeze, window)
	answer := snapshot.Classification
	if answer.Available && valid && answer.GroupParticipation != nil && answer.GroupParticipation.PendingRequestBound &&
		slices.Contains(wire.Refs, window.PendingRequestID) && slices.Contains(wire.Refs, window.TriggerID) {
		addressee := wire.Addressee
		confirmedRedirect := wire.Addressee == "other"
		if p := answer.GroupParticipation; p != nil && p.Addressee != "" {
			addressee = p.Addressee
			confirmedRedirect = confirmedRedirect || p.AddressReason == intentdomain.AddressRedirect
		}
		update := task.Message
		update.Segments = task.Segments
		switch {
		case addressee == "bot" && wire.Control == string(intentdomain.ControlStopTask) && decision.ReasonCode == intentdomain.ReasonStopRequested &&
			answer.GroupParticipation != nil && answer.GroupParticipation.PendingRequestBound:
			result.Action = intentcontracts.ReplyInputCancel
		case wire.Control == string(intentdomain.ControlNone) && wire.Relation == "closure" && wire.ResponseNeed == "none" &&
			(addressee == "bot" || addressee == "other" && confirmedRedirect && len(wire.Refs) == 2):
			result.Action = intentcontracts.ReplyInputCancel
		case wire.Control == string(intentdomain.ControlNone) &&
			addressee == "other" && (wire.Relation == "correction" && confirmedRedirect || protocolReplyInputRedirect(origin, update)):
			result.Action = intentcontracts.ReplyInputCancel
		case (addressee == "bot" || addressee == "group" && wire.Relation == "supplement") && wire.Control == "none" &&
			(wire.Relation == "supplement" || wire.Relation == "correction") && supportedReplyInput(origin, update):
			result.Action = intentcontracts.ReplyInputAdd
			switch wire.ReplyPath {
			case intentdomain.ReplyPathOrdinary, intentdomain.ReplyPathHistory, intentdomain.ReplyPathToolMedia:
				result.Path = wire.ReplyPath
			}
			if slices.ContainsFunc(update.Segments, func(seg ob.Segment) bool { return seg.Type == ob.SegImage }) {
				result.Path = intentdomain.ReplyPathToolMedia
			}
		}
	}
	apply := func() error {
		deferred, err := store.ApplyReplyInputDecision(ctx, task, result)
		if err == nil && deferred {
			return intentcontracts.ErrReplyInputDeferred
		}
		return err
	}
	if result.Action != intentcontracts.ReplyInputSeparate && answer.BackgroundEvidence != nil && answer.BackgroundEvidence.Participant != nil {
		guard, ok := d.semantic.(semanticResultGuard)
		if !ok {
			return nil
		}
		answer.BindDisclosureRevision(answer.BackgroundEvidence.Participant.GrantRevision)
		answer.ParticipationFreeze = freeze
		reason, err := guard.WithSemanticResult(ctx, intentdomain.Input{Task: task, GroupParticipation: true, Policy: snapshot.Input.Policy, Now: snapshot.Input.Now}, answer, apply)
		if reason == "" || err != nil {
			return err
		}
		result.Action = intentcontracts.ReplyInputSeparate
	}
	return apply()
}

func (e ReplyInputMerger) ExecuteReply(ctx context.Context, task intentdomain.Task, history []intentdomain.Message) (resultErr error) {
	task.MergeBeforeSend = task.MergeBeforeSend && replyInputText(task.Message.Text)
	if task.Kind != "group" || (!task.MergeBeforeSend && !task.ProvisionalReplyRecipient) {
		return e.Next.ExecuteReply(ctx, task, history)
	}
	enabled, err := e.Store.StartReplyInputCheck(ctx, task)
	if err != nil {
		return err
	}
	if !enabled || !task.MergeBeforeSend {
		return e.Next.ExecuteReply(ctx, task, history)
	}
	defer func() {
		if errors.Is(resultErr, intentcontracts.ErrReplyInputDeferred) {
			return
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		resultErr = errors.Join(resultErr, e.Store.FinishReplyInputs(finish, task))
	}()
	if e.WithSearchReuse != nil {
		ctx = e.WithSearchReuse(ctx)
	}
	for {
		members, path, err := e.Store.ReplyInputState(ctx, task)
		if err != nil {
			return err
		}
		revision := len(members)
		err = e.checkReplyInputs(ctx, task, revision)
		if err == nil {
			err = e.generate(ctx, task, history, members, path)
		}
		if errors.Is(err, outbounddomain.ErrReplyInputsPending) {
			deferred, err := e.Store.DeferReplyInputs(ctx, task)
			if err != nil {
				return err
			}
			if deferred {
				return intentcontracts.ErrReplyInputDeferred
			}
		} else if !errors.Is(err, outbounddomain.ErrReplyInputsChanged) {
			return err
		} else {
			latest, _, readErr := e.Store.ReplyInputState(ctx, task)
			if readErr != nil {
				return readErr
			}
			if len(latest) == revision {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func (e ReplyInputMerger) generate(ctx context.Context, task intentdomain.Task, history, members []intentdomain.Message, path intentdomain.ReplyPath) error {
	revision := len(members)
	generation := outboundcontracts.WithReplyInputRevision(ctx, revision)
	generation = outboundcontracts.WithFirstSendReview(generation, func(run context.Context) error {
		return e.checkReplyInputs(run, task, revision)
	})
	generation = outboundcontracts.WithBeforeOtherWrite(generation, func(run context.Context) error {
		return e.Store.FenceReplyWrite(run, task, revision)
	})
	current := task
	if revision > 0 {
		generation = intentcontracts.WithReplyInputDisclosure(generation, func(run context.Context, write func() error) error {
			return e.Store.WithReplyInputDisclosure(run, task, write)
		})
		if path != "" {
			current.ReplyPath = path
		}
		current.IndependentQuestion = task.IndependentQuestion && current.ReplyPath != intentdomain.ReplyPathHistory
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
	return e.Next.ExecuteReply(generation, current, history)
}

func (e ReplyInputMerger) checkReplyInputs(ctx context.Context, task intentdomain.Task, revision int) error {
	members, _, err := e.Store.ReplyInputState(ctx, task)
	if err != nil {
		return err
	}
	if len(members) != revision {
		return outbounddomain.ErrReplyInputsChanged
	}
	next, err := e.Store.NextReplyInput(ctx, task)
	if err != nil {
		return err
	}
	if next.JobID != 0 {
		return outbounddomain.ErrReplyInputsPending
	}
	return nil
}

func replyInputText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= 512
}

// protocolReplyInputRedirect recognizes a direct quote of the original request addressed only to another recipient.
// protocolReplyInputRedirect 识别仅引用原请求并明确改投另一名收话人的协议消息。
func protocolReplyInputRedirect(origin intentdomain.Task, update intentdomain.Message) bool {
	if origin.Message.MessageID == 0 || strings.TrimSpace(update.Text) != "" {
		return false
	}
	quoted, addressed := false, false
	for _, segment := range update.Segments {
		switch segment.Type {
		case ob.SegReply:
			if quoted || segment.Data["id"] != strconv.FormatInt(origin.Message.MessageID, 10) {
				return false
			}
			quoted = true
		case ob.SegAt:
			recipient, err := strconv.ParseInt(segment.Data["qq"], 10, 64)
			if addressed || err != nil || recipient <= 0 || recipient == origin.BotID || recipient == origin.Message.SenderID ||
				segment.Data["qq"] != strconv.FormatInt(recipient, 10) {
				return false
			}
			addressed = true
		case ob.SegText:
			if strings.TrimSpace(segment.Data["text"]) != "" {
				return false
			}
		default:
			return false
		}
	}
	return quoted && addressed
}

func supportedReplyInput(task intentdomain.Task, update intentdomain.Message) bool {
	hasImage := slices.ContainsFunc(update.Segments, func(seg ob.Segment) bool { return seg.Type == ob.SegImage })
	if update.MessageID == 0 || update.SenderID != task.Message.SenderID ||
		(!replyInputText(update.Text) && !(hasImage && strings.TrimSpace(update.Text) == "")) {
		return false
	}
	quotes := 0
	for _, s := range update.Segments {
		switch s.Type {
		case ob.SegText, ob.SegImage:
		case ob.SegAt:
			if s.Data["qq"] != strconv.FormatInt(task.BotID, 10) {
				return false
			}
		case ob.SegReply:
			quotes++
			ref := s.Data["id"]
			if quotes > 1 || ref != strconv.FormatInt(task.Message.MessageID, 10) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
