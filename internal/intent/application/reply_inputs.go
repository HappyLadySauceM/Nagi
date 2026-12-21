package application

import (
	"cmp"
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
	if p := answer.GroupParticipation; answer.Available && valid && p != nil {
		update := task.Message
		update.Segments = task.Segments
		effect := wire.PreviousTaskEffect
		pendingBound := p.PendingRequestBound && slices.Contains(wire.Refs, window.PendingRequestID) && slices.Contains(wire.Refs, window.TriggerID)
		switch {
		case pendingBound && wire.Control == string(intentdomain.ControlStopTask) && decision.ReasonCode == intentdomain.ReasonStopRequested:
			result.Action = intentcontracts.ReplyInputCancel
		case wire.Control != string(intentdomain.ControlNone):
		case pendingBound && effect.CandidateID == "pending" && (effect.Effect == "cancel" || effect.Effect == "complete" || effect.Effect == "transfer"):
			result.Action = intentcontracts.ReplyInputCancel
		case pendingBound && (wire.Action == "answer@pending" || wire.Action == "revise@pending") && supportedReplyInput(origin, update, snapshot.Input.IntentImage):
			result.Action = intentcontracts.ReplyInputAdd
			result.Needs = intentdomain.ReplyNeeds{InformationNeeds: p.InformationNeeds, CapabilityNeeds: p.CapabilityNeeds,
				SubjectResolution: p.SubjectResolution, MemorySubjects: p.MemorySubjects}
			if slices.Contains(wire.InformationNeeds, "history") {
				for _, source := range slices.Concat(snapshot.Input.Recent, snapshot.Input.GroupParticipationEvidence) {
					if source.RowID > 0 && source.RowID < result.OriginRowID && source.SenderID == task.Message.SenderID &&
						slices.Contains(answer.GroupParticipation.EvidenceMessageIDs, source.MessageID) {
						result.HistoryRows = append(result.HistoryRows, source.RowID)
					}
				}
			}
			if slices.ContainsFunc(update.Segments, func(seg ob.Segment) bool { return seg.Type == ob.SegImage }) {
				if !slices.Contains(result.Needs.CapabilityNeeds, "media") {
					result.Needs.CapabilityNeeds = append(slices.Clone(result.Needs.CapabilityNeeds), "media")
				}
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
		members, needs, err := e.Store.ReplyInputState(ctx, task)
		if err != nil {
			return err
		}
		revision := len(members)
		err = e.checkReplyInputs(ctx, task, revision)
		if err == nil {
			err = e.generate(ctx, task, history, members, needs)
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

func (e ReplyInputMerger) generate(ctx context.Context, task intentdomain.Task, history, members []intentdomain.Message, needs intentdomain.ReplyNeeds) error {
	revision := len(members)
	generation := outboundcontracts.WithReplyInputRevision(ctx, revision)
	generation = outboundcontracts.WithFirstSendReview(generation, func(run context.Context) error {
		if err := intentcontracts.CheckReplyPlan(run); err != nil {
			return err
		}
		return e.checkReplyInputs(run, task, revision)
	})
	generation = outboundcontracts.WithBeforeOtherWrite(generation, func(run context.Context) error {
		if err := intentcontracts.CheckReplyPlan(run); err != nil {
			return err
		}
		return e.Store.FenceReplyWrite(run, task, revision)
	})
	current := task
	if revision > 0 {

		plan := intentdomain.PlanReply(intentdomain.DecisionReply, nil)
		if task.ReplyPlan != nil {
			*plan = *task.ReplyPlan
		}
		plan.InformationNeeds = slices.Clone(plan.InformationNeeds)
		for _, need := range needs.InformationNeeds {
			if !slices.Contains(plan.InformationNeeds, need) {
				plan.InformationNeeds = append(plan.InformationNeeds, need)
			}
		}
		plan.CapabilityNeeds = slices.Clone(plan.CapabilityNeeds)
		for _, need := range needs.CapabilityNeeds {
			if !slices.Contains(plan.CapabilityNeeds, need) {
				plan.CapabilityNeeds = append(plan.CapabilityNeeds, need)
			}
		}
		if slices.Contains(needs.InformationNeeds, "history") {
			extra, err := e.Store.ReplyInputHistory(ctx, task)
			if err != nil {
				return err
			}
			plan.HistoryMaterials = slices.Clone(plan.HistoryMaterials)
			history = slices.Clone(history)
			for _, source := range extra {
				if !slices.ContainsFunc(history, func(existing intentdomain.Message) bool { return existing.RowID == source.RowID }) {
					history = append(history, source)
					plan.HistoryMaterials = append(plan.HistoryMaterials, intentdomain.ReplyMaterial{RowID: source.RowID, MessageID: source.MessageID, SenderID: source.SenderID, Role: "history"})
				}
			}
			slices.SortStableFunc(history, func(a, b intentdomain.Message) int {
				return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RowID, b.RowID))
			})
		}
		if needs.SubjectResolution == intentdomain.SubjectResolved || needs.SubjectResolution == intentdomain.SubjectAmbiguous {
			plan.SubjectResolution, plan.MemorySubjects = needs.SubjectResolution, slices.Clone(needs.MemorySubjects)
			if needs.SubjectResolution == intentdomain.SubjectAmbiguous {
				plan.ReplyStyle = intentdomain.ReplyStyleClarify
				plan.InformationNeeds = slices.DeleteFunc(plan.InformationNeeds, func(need string) bool { return need == "personal_memory" })
			}
		}
		plan.Supplements = nil
		for _, member := range members {
			plan.Supplements = append(plan.Supplements, intentdomain.ReplyMaterial{RowID: member.RowID, MessageID: member.MessageID, SenderID: member.SenderID, Role: "supplement"})
		}
		current.ReplyPlan, current.ReplyPath = plan, plan.Path()
		generation = intentcontracts.WithReplyInputDisclosure(generation, func(run context.Context, write func() error) error {
			return e.Store.WithReplyInputDisclosure(run, current, write)
		})
		generation = intentcontracts.WithReplyPlanReview(generation, func(run context.Context) error {
			return e.Store.WithReplyInputDisclosure(run, current, func() error { return nil })
		})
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
			current.Message.Text += "\n" + supplementText(m)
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

func supplementText(m intentdomain.Message) string {
	if slices.ContainsFunc(m.Segments, func(seg ob.Segment) bool { return seg.Type == ob.SegImage }) {
		return ob.PlainText(m.Segments)
	}
	return m.Text
}

func supportedReplyInput(task intentdomain.Task, update intentdomain.Message, image *intentdomain.IntentImageEvidence) bool {
	if update.MessageID == 0 || update.SenderID != task.Message.SenderID {
		return false
	}
	text := supplementText(update)
	if strings.TrimSpace(text) == "" {
		if image == nil || image.Status != intentdomain.IntentImageDescribed || strings.TrimSpace(image.Description) == "" ||
			!slices.ContainsFunc(update.Segments, func(seg ob.Segment) bool { return seg.Type == ob.SegImage }) {
			return false
		}
	} else if !replyInputText(text) {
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

// localReplyInputFreeze releases an unsent origin through the same committed
// separate-request decision as the semantic path. Only row bindings are needed.
// localReplyInputFreeze 通过既有独立请求提交链路释放待发送原任务，仅冻结行关联。
func (d *Decider) localReplyInputFreeze(ctx context.Context, task intentdomain.Task) (*intentdomain.GroupParticipationFreeze, error) {
	reader, ok := d.recorder.(interface {
		PendingReplyInputOrigin(context.Context, intentdomain.Task) (intentcontracts.ReplyInputCandidate, error)
	})
	if !ok || task.ClaimToken == "" {
		return nil, nil
	}
	origin, err := reader.PendingReplyInputOrigin(ctx, task)
	if err != nil || origin.JobID == 0 {
		return nil, err
	}
	binding := func(alias string, m intentdomain.Message) RelationShadowMessage {
		return RelationShadowMessage{ID: alias, rowID: m.RowID, senderID: m.SenderID, PlatformMessageID: m.MessageID}
	}
	freeze := FreezeParticipationWindow(RelationShadowInput{
		ConversationKind: task.Kind, TriggerID: "m2", PendingRequestID: "m1",
		Messages: []RelationShadowMessage{binding("m1", origin.Message), binding("m2", task.Message)},
	})
	freeze.PendingReplyInputJobID = origin.JobID
	return freeze, nil
}
