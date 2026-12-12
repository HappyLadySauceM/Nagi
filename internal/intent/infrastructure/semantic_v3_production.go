package infrastructure

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

var numericMention = regexp.MustCompile(`@[0-9]+`)

// productionV3 projects the bounded group evidence selected under the caller's disclosure fence.
// productionV3 投影调用方在披露守卫内为本次分类选择的有界群聊证据。
func productionV3(in domain.Input) (domain.SemanticV3Input, error) {
	group := in.GroupContext
	result := domain.SemanticV3Input{SelfSender: "agent", SelfNames: in.CallNames(), ReplyMode: string(in.Policy.ReplyMode), AllowProactive: in.Engine.AllowProactive}
	trigger := in.Task.Message
	if in.Task.Kind != "group" || !in.Policy.Enabled || !in.Policy.StoreMessages || in.Policy.ReplyMode != scope.ModeIntentBased || group == nil || trigger.CreatedAt.IsZero() || in.Now.Before(trigger.CreatedAt) || group.Current.MessageID != trigger.MessageID || group.Current.SenderID != trigger.SenderID {
		return result, errors.New("semantic v3: unavailable group window")
	}
	ids := map[int64]string{}
	senders := map[int64]string{}
	sender := func(id int64) string {
		if id == in.Task.BotID {
			return "agent"
		}
		if senders[id] == "" {
			senders[id] = "member_" + strconv.Itoa(len(senders)+1)
		}
		return senders[id]
	}
	type timedMessage struct {
		e   domain.GroupEvidence
		at  time.Time
		new bool
	}
	var window []timedMessage
	if in.Policy.AllowHistoryRead {
		result.Truncated = group.Truncated
		for _, m := range group.Messages {
			if m.MillisecondsAgo < 0 || m.MillisecondsAgo > domain.GroupWindow.Milliseconds() {
				return result, errors.New("semantic v3: invalid history time")
			}
			window = append(window, timedMessage{e: m, at: trigger.CreatedAt.Add(-time.Duration(m.MillisecondsAgo) * time.Millisecond)})
		}
	}
	// A live invitation may outlast recent history. Reserve space for its two retained messages as a pair.
	// 实时邀请可比普通历史窗口更长，将其两条留存消息成对计入历史预算。
	if in.Policy.AllowHistoryRead && !in.FixedBackground && len(in.FocusCandidates) <= 3 && in.Request == nil {
		units := group.HistoryUnits
		for _, f := range in.FocusCandidates {
			check := in
			check.Focus = &f
			if f.InvitationSourceAt.IsZero() || !check.ActiveFocus() || f.InteractionKind != "invitation" || f.OutboundID == "" || f.OwnerSenderID != trigger.SenderID || f.SourceMessageID == 0 || f.MessageID == 0 || f.SourceMessageID == f.MessageID || f.InvitationSourceAt.After(f.SentAt) || !f.SentAt.Before(trigger.CreatedAt) {
				continue
			}
			var extra []timedMessage
			cost := 0
			for _, part := range []timedMessage{{e: domain.GroupEvidence{MessageID: f.SourceMessageID, SenderID: f.OwnerSenderID, Text: f.SourceText}, at: f.InvitationSourceAt}, {e: domain.GroupEvidence{MessageID: f.MessageID, SenderID: in.Task.BotID, Text: f.Text, Bot: true}, at: f.SentAt}} {
				if slices.ContainsFunc(window, func(x timedMessage) bool { return x.e.MessageID == part.e.MessageID }) {
					continue
				}
				text := []rune(semanticText(part.e.Text))
				part.e.Text = string(text[:min(len(text), 192)])
				part.e.Truncated = len(text) > 192
				part.e.MillisecondsAgo = trigger.CreatedAt.Sub(part.at).Milliseconds()
				part.e.Sources = []string{"confirmed_invitation"}
				encoded, _ := json.Marshal(part.e)
				cost += len(encoded) + 1
				extra = append(extra, part)
			}
			if len(window)+len(extra) > domain.GroupRecentLimit || units+cost+2 > domain.GroupContextBudget {
				result.Truncated = true
				continue
			}
			window = append(window, extra...)
			units += cost
		}
		slices.SortStableFunc(window, func(a, b timedMessage) int { return a.at.Compare(b.at) })
	}
	triggerIndex := len(window)
	window = append(window, timedMessage{e: group.Current, at: trigger.CreatedAt})
	if req := in.Request; req != nil && req.OriginJobID == in.Task.JobID {
		result.Reevaluation = true
		if in.Policy.AllowHistoryRead {
			result.Truncated = result.Truncated || req.EvidenceTruncated
			for i, history := range [][]domain.Message{req.Accumulated, req.Delta} {
				for _, m := range history {
					window = append(window, timedMessage{e: domain.GroupEvidence{MessageID: m.MessageID, SenderID: m.SenderID, Text: semanticText(m.Text)}, at: m.CreatedAt, new: i == 1})
				}
			}
		}
	}
	start := window[0].at
	result.DecisionAtMS = in.Now.Sub(start).Milliseconds()
	for i, item := range window {
		if item.at.After(in.Now) || item.at.IsZero() {
			return result, errors.New("semantic v3: invalid evidence time")
		}
		m := item.e
		id := "m" + strconv.Itoa(i+1)
		out := domain.SemanticV3Message{ID: id, Sender: sender(m.SenderID), Bot: m.SenderID == in.Task.BotID, Text: m.Text, AtMS: item.at.Sub(start).Milliseconds()}
		if len(m.Replies) > 0 {
			reply, _ := strconv.ParseInt(m.Replies[0], 10, 64)
			out.ReplyTo = ids[reply]
		}
		mentionAliases := map[string]string{}
		for _, mention := range m.Mentions {
			alias := "all"
			if mention != "all" {
				user, err := strconv.ParseInt(mention, 10, 64)
				if err != nil || user <= 0 {
					continue
				}
				alias = sender(user)
			}
			out.Mentions = append(out.Mentions, alias)
			mentionAliases["@"+mention] = "@" + alias
		}
		if len(mentionAliases) > 0 {
			out.Text = numericMention.ReplaceAllStringFunc(out.Text, func(token string) string {
				if alias, ok := mentionAliases[token]; ok {
					return alias
				}
				return token
			})
		}
		result.Messages = append(result.Messages, out)
		if m.MessageID != 0 {
			if ids[m.MessageID] != "" {
				return result, errors.New("semantic v3: duplicate platform reference")
			}
			ids[m.MessageID] = id
		}
		if i == triggerIndex {
			result.TriggerID = id
		}
		if item.new {
			result.NewEvidenceIDs = append(result.NewEvidenceIDs, id)
		}
	}
	turns := in.FocusCandidates
	if turns == nil && in.Focus != nil {
		turns = []domain.FocusTurn{*in.Focus}
	}
	if len(turns) <= 3 {
		for i := range turns {
			f := &turns[i]
			in.Focus = f
			if !in.ActiveFocus() || f.OutboundID == "" || f.SourceMessageID == 0 || f.MessageID == 0 || f.OwnerSenderID <= 0 || f.OwnerSenderID != trigger.SenderID {
				continue
			}
			source, reply := ids[f.SourceMessageID], ids[f.MessageID]
			if source == "" || reply == "" {
				continue
			}
			if slices.ContainsFunc(turns[:i], func(other domain.FocusTurn) bool {
				return other.MessageID == f.MessageID || other.OutboundID == f.OutboundID
			}) {
				return result, errors.New("semantic v3: ambiguous focus receipts")
			}
			if slices.ContainsFunc(window[:triggerIndex], func(m timedMessage) bool {
				return m.e.MessageID == f.SourceMessageID && m.e.SenderID == trigger.SenderID
			}) {
				result.Candidates = append(result.Candidates, domain.SemanticV3Candidate{ID: domain.FocusCandidateID(i), SourceID: source, ReplyID: reply, InteractionKind: f.InteractionKind, ExpectedSlots: f.ExpectedSlots})
			}
		}
	}
	if !validV3Input(result) {
		return result, errors.New("semantic v3: invalid production evidence")
	}
	return result, nil
}

type v3Classify func(context.Context, domain.SemanticV3Input) (domain.SemanticV3Result, error)

type v3WindowGuard struct {
	RequestGuard
	dispatched bool
}

func (g *v3WindowGuard) Complete(written, partial, uncertain bool, reason string) {
	g.RequestGuard.Complete(written, partial, uncertain, reason)
	g.dispatched = g.dispatched || written || uncertain
}

// CurrentIntentImages prepares bounded images from the current trigger only.
func CurrentIntentImages(ctx context.Context, in domain.Input, reader media.MessageReader) ([]domain.SemanticV3Image, error) {
	imageCount := 0
	for _, seg := range in.Task.Segments {
		if seg.Type == ob.SegImage {
			imageCount++
		}
	}
	if imageCount == 0 {
		return nil, nil
	}
	if reader == nil || in.FixedBackground || imageCount > 4 {
		return nil, errCurrentIntentImage
	}
	parts, err := reader.Parts(ctx, in.Task.BotID, in.Task.ConversationID, in.Task.Segments, in.Task.Message.Text)
	if err != nil {
		return nil, err
	}
	var images []domain.SemanticV3Image
	total := 0
	for _, part := range parts {
		if part.PictureSegment == nil {
			continue
		}
		index := *part.PictureSegment
		if index < 0 || index >= len(in.Task.Segments) || in.Task.Segments[index].Type != ob.SegImage || len(part.Base64) > base64.StdEncoding.EncodedLen(10<<20) || part.Base64 == "" {
			return nil, errCurrentIntentImage
		}
		data, err := base64.StdEncoding.DecodeString(part.Base64)
		total += len(data)
		if err != nil || total > 10<<20 || len(images) == 4 {
			return nil, errCurrentIntentImage
		}
		images = append(images, domain.SemanticV3Image{MIME: part.MIME, Data: data, Segment: index})
	}
	if len(images) == 0 {
		return nil, errCurrentIntentImage
	}
	return images, nil
}

func classifyV3(ctx context.Context, in domain.Input, reader media.MessageReader, call v3Classify) (domain.Classification, error) {
	window, err := productionV3(in)
	if err != nil {
		return domain.Classification{SemanticV3: &domain.SemanticV3Result{Status: "skipped", Issues: []string{"invalid_input"}}}, err
	}
	if in.IntentImage != nil {
		window.CurrentImage = in.IntentImage.ModelEvidence()
	} else {
		window.CurrentImages, err = CurrentIntentImages(ctx, in, reader)
		if errors.Is(err, errCurrentIntentImage) {
			return unavailableV3Image()
		}
		if err != nil {
			return domain.Classification{}, err
		}
	}

	var observe v3WindowGuard
	if guard, ok := ctx.Value(requestGuardKey{}).(RequestGuard); ok && !in.FixedBackground {
		observe.RequestGuard = guard
		ctx = WithRequestGuard(ctx, &observe)
	}
	r, err := call(ctx, window)
	out := domain.Unavailable("classification_invalid", 0, 0)
	out.SemanticV3 = &r
	if !in.FixedBackground {
		outcome := ""
		switch {
		case err == nil && (r.Status == "complete" || r.Status == "partial"):
			outcome = "answered"
		case observe.dispatched:
			outcome = "dispatch_unknown"
		}
		if outcome != "" {
			evidence := &domain.SemanticV3WindowEvidence{
				SchemaVersion: domain.SemanticV3Schema,
				Outcome:       outcome,
				TriggerID:     window.TriggerID,
				Truncated:     window.Truncated,
				Candidates:    make([]domain.SemanticV3CandidateAlias, 0, len(window.Candidates)),
			}
			for _, c := range window.Candidates {
				evidence.Candidates = append(evidence.Candidates, domain.SemanticV3CandidateAlias{ID: c.ID, SourceID: c.SourceID, ReplyID: c.ReplyID})
			}
			out.SemanticV3Window = evidence
		}
	}
	out.Usage = r.Usage
	if r.Status != "skipped" {
		out.ExternalRequests = 1
	}
	if err != nil {
		out.FailureCode = "classification_call_failed"
		out.ModelEvidence.CallFailed = true
		return out, err
	}
	if r.Status != "complete" && r.Status != "partial" {
		return out, errors.New("semantic v3: unusable answer")
	}
	p := r.Prediction
	r.WaitEvidenceBound = window.Reevaluation && len(window.NewEvidenceIDs) > 0 && slices.Contains(p.EvidenceMessageIDs, window.TriggerID) &&
		!slices.ContainsFunc(window.NewEvidenceIDs, func(id string) bool { return !slices.Contains(p.EvidenceMessageIDs, id) })
	r.FocusEvidenceBound = slices.Contains(p.EvidenceMessageIDs, window.TriggerID) && slices.ContainsFunc(window.Candidates, func(c domain.SemanticV3Candidate) bool {
		return c.ID == p.FocusCandidateID && slices.Contains(p.EvidenceMessageIDs, c.ReplyID) && !slices.ContainsFunc(window.Candidates, func(other domain.SemanticV3Candidate) bool {
			return other.ID != c.ID && slices.Contains(p.EvidenceMessageIDs, other.ReplyID)
		})
	})
	out.ModelEvidence = domain.ClassificationEvidence{Target: p.Target, FocusRelation: p.FocusRelation, Partial: r.Status == "partial"}
	if !domain.SelectableScene(p.PrimaryScene) || !p.Target.Valid() || p.MessageState == "" || p.Control == "" || p.Confidence == nil {
		return out, nil
	}
	out.Available = true
	out.FailureCode = ""
	out.PrimaryScene = p.PrimaryScene
	out.Scenes = []string{p.PrimaryScene}
	out.Target = p.Target
	out.MessageState = p.MessageState
	out.Confidence = *p.Confidence
	out.Control = p.Control
	if p.Resolution == "resolved" && len(p.EvidenceMessageIDs) > 0 {
		out.AlreadyResolved = 1
	}
	if r.FocusEvidenceBound && p.Target == domain.TargetSelfAgent && len(p.EvidenceMessageIDs) > 0 && !(p.FocusRelation == domain.FocusRelationClosure && (p.SpeechAct == "question" || p.SpeechAct == "request")) {
		out.FocusRelation = p.FocusRelation
	}
	return out, nil
}

var errCurrentIntentImage = errors.New("intent: current image unavailable")

func unavailableV3Image() (domain.Classification, error) {
	return domain.Classification{SemanticV3: &domain.SemanticV3Result{Status: "skipped", Issues: []string{"image_unavailable"}}}, errCurrentIntentImage
}
