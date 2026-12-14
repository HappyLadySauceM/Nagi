package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	infra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
)

type participationModel interface {
	GroupParticipation(context.Context, contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error)
}

const (
	experimentFirstTimeout  = 8 * time.Second
	experimentReviewTimeout = 2 * time.Second
)

func classifySyntheticParticipation(ctx context.Context, model participationModel, sample experimentCase, engine domain.EngineConfig, transport *pilotTransport, row map[string]any) (domain.Classification, domain.HardRule, error) {
	start := time.Now()
	in := domain.Input{
		Task: sample.Input.Task, BotName: sample.Input.BotName, CallIdentity: sample.Input.CallIdentity,
		Recent: sample.Input.Recent, Policy: sample.Input.Policy, Now: sample.Input.Now, Engine: engine,
		Activity: sample.Input.Activity, GroupParticipation: true, HistoryWindowSkipped: sample.historyGap,
	}
	window, err := app.BuildRelationShadowInput(in, participationTurns(in, sample.semantic))
	if err != nil {
		return domain.Unavailable("participation_input_unavailable", 0, 0), domain.HardRule{}, nil
	}
	meta := app.ParticipationMetadata(in)
	before := transport.calls
	firstRequest, reviewRequest := map[string]any{"status": "not_called", "requests": 0}, map[string]any{"status": "not_called", "requests": 0}
	var usage domain.SemanticUsage
	send := func(req contracts.GroupParticipationRequest, timeout time.Duration, call map[string]any) ([]byte, error) {
		if sample.participant != nil {
			for _, message := range window.Messages {
				if message.ID == window.TriggerID {
					participant := *sample.participant
					participant.Alias = message.Sender
					req.SpeakerBackgroundByAlias, req.UsesParticipantContext = true, true
					req.Participant = &participant
					break
				}
			}
		}
		call["promptHash"] = fmt.Sprintf("%x", sha256.Sum256([]byte(infra.GroupParticipationPrompt(req, "systemone"))))
		if transport.calls >= transport.limit {
			call["status"] = "budget_skipped"
			return nil, errPilotBudget
		}
		count := transport.calls
		transport.status, transport.payloadHash = 0, ""
		stage, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		raw, observed, err := model.GroupParticipation(stage, req)
		call["requests"] = transport.calls - count
		call["status"] = "not_dispatched"
		if transport.calls > count {
			call["payloadSHA256"] = transport.payloadHash
			call["status"] = "unknown"
			if transport.status != 0 {
				call["httpStatus"], call["status"] = transport.status, "responded"
			}
		}
		call["inputTokens"], call["outputTokens"] = observed.InputValue(), observed.OutputValue()
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(stage.Err(), context.DeadlineExceeded):
			call["failure"] = "timeout"
		case errors.Is(err, context.Canceled):
			call["failure"] = "cancelled"
		case err != nil:
			call["failure"] = "model_error"
		}
		usage.InputTokens += observed.InputTokens
		usage.OutputTokens += observed.OutputTokens
		usage.InputResponses += observed.InputResponses
		usage.OutputResponses += observed.OutputResponses
		usage.Responses += observed.Responses
		return raw, err
	}
	answer, audit, err := app.RunDialogueParticipation(window, func() ([]byte, error) {
		return send(app.GroupParticipationRequest(window), experimentFirstTimeout, firstRequest)
	}, func(plan app.ParticipationReview) ([]byte, error) {
		return send(plan.Request(), experimentReviewTimeout, reviewRequest)
	})
	answer.Usage = usage
	if err != nil {
		answer.ModelEvidence.CallFailed = true
	}
	if reviewRequest["status"] == "budget_skipped" {
		audit.ReviewStatus = "budget_skipped"
	}
	audit.SemanticRequests = transport.calls - before
	for _, call := range []map[string]any{firstRequest, reviewRequest} {
		if call["status"] == "unknown" {
			audit.SemanticUnknown++
		}
	}
	row["firstRequest"], row["reviewRequest"], row["dialogue"] = firstRequest, reviewRequest, audit
	row["promptHash"] = firstRequest["promptHash"]
	if firstRequest["requests"] != 0 {
		row["firstDecisionLatencyMs"] = audit.FirstLatencyMS
	}
	final := domain.EvaluateParticipationRules(in, answer, meta)
	row["decisionLatencyMs"] = time.Since(start).Milliseconds()
	if reviewRequest["requests"] != 0 {
		row["reviewDecisionLatencyMs"] = audit.ReviewLatencyMS
	}
	if audit.First != nil {
		first := app.FirstDialogueParticipation(window, *audit.First)
		if first.Available {
			row["firstAction"] = domain.EvaluateParticipationRules(in, first, meta).Action
		}
		if first.GroupParticipation != nil {
			row["firstReplyPath"] = first.GroupParticipation.ReplyPath
			row["firstAddressee"] = first.GroupParticipation.Addressee
		}
	}
	writeParticipationObservation(row, sample, window, answer)
	return answer, final, err
}

func participationTurns(in domain.Input, semantic domain.SemanticV3Input) []contracts.InteractionSnapshot {
	byID := make(map[string]domain.Message, len(in.Recent))
	for i, msg := range in.Recent {
		byID[semantic.Messages[i].ID] = msg
	}
	var turns []contracts.InteractionSnapshot
	for _, c := range semantic.Candidates {
		source, reply := byID[c.SourceID], byID[c.ReplyID]
		expires := reply.CreatedAt.Add(domain.GroupParticipationFreshness)
		if c.InteractionKind != "" && c.InteractionKind != "general" {
			expires = reply.CreatedAt.Add(5 * time.Minute)
		}
		deadline := reply.CreatedAt.Add(10 * time.Minute)
		// Synthetic candidates assert that their previous turns were delivered.
		// 合成候选显式提供已送达的前序回合。
		turns = append(turns, contracts.InteractionSnapshot{
			ID: c.ID, ConversationID: in.Task.ConversationID, BotID: in.Task.BotID, Kind: in.Task.Kind, TargetID: in.Task.TargetID,
			OwnerSenderID: source.SenderID, CurrentSourceMessageRowID: source.RowID, Version: 1,
			OpenedAt: source.CreatedAt, LastActivityAt: reply.CreatedAt,
			ExpiresAt: expires, PendingObligations: c.ExpectedSlots, ConversationValidUntil: deadline,
			CompletedTurns: []contracts.InteractionTurn{{SourceMessageRowID: source.RowID, ReplyMessageRowID: reply.RowID,
				SourceAt: source.CreatedAt, RepliedAt: reply.CreatedAt, OutboundID: c.ID, Kind: c.InteractionKind, ExpectedSlots: c.ExpectedSlots}},
		})
	}
	for i := range turns {
		turns[i].Expired = !in.Task.Message.CreatedAt.Before(turns[i].ExpiresAt)
	}
	slices.SortStableFunc(turns, func(a, b contracts.InteractionSnapshot) int {
		return b.LastActivityAt.Compare(a.LastActivityAt)
	})
	return turns
}

func writeParticipationObservation(row map[string]any, sample experimentCase, window app.RelationShadowInput, answer domain.Classification) {
	row["deliveredReply"] = nil
	row["qqReceipt"] = nil
	row["windowTruncated"] = window.HistoryGap
	raw, _ := json.Marshal(app.GroupParticipationRequest(window))
	row["windowSHA256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
	alias := func(id int64) string {
		if id > 0 && id <= int64(len(sample.semantic.Messages)) {
			return sample.semantic.Messages[id-1].ID
		}
		return ""
	}
	byAlias := make(map[string]string, len(window.Messages))
	for _, message := range window.Messages {
		byAlias[message.ID] = alias(message.PlatformMessageID)
	}
	for _, message := range window.Messages {
		if message.ID != window.TriggerID || message.QQ.Incomplete {
			continue
		}
		quoted := make([]string, 0, len(message.QQ.Replies))
		for _, ref := range message.QQ.Replies {
			quoted = append(quoted, byAlias[ref])
		}
		row["quotedMessageIds"] = quoted
	}
	p := answer.GroupParticipation
	if p == nil {
		return
	}
	row["semanticRelation"], row["addressee"], row["responseNeed"] = p.SemanticRelation, p.Addressee, p.ResponseNeed
	row["control"], row["expiredCandidateId"] = p.SemanticControl, p.ExpiredCandidateID
	if p.Status != "complete" {
		return
	}
	evidence := make([]string, 0, len(p.EvidenceMessageIDs))
	for _, id := range p.EvidenceMessageIDs {
		evidence = append(evidence, alias(id))
	}
	row["relation"], row["evidenceMessageIds"] = p.Relation, evidence
	if p.ReplyPath != "" {
		row["replyPath"] = p.ReplyPath
	}
	source, reply := alias(p.BoundSourceMessageID), alias(p.BoundReplyMessageID)
	if !p.CandidateBound || source != "" && reply != "" {
		row["boundSourceId"], row["boundReplyId"] = source, reply
		row["focusCandidateId"] = ""
	}
	if p.CandidateBound && source != "" && reply != "" {
		for _, candidate := range sample.semantic.Candidates {
			if candidate.SourceID == source && candidate.ReplyID == reply {
				row["focusCandidateId"] = candidate.ID
				break
			}
		}
	}
	// The legacy evaluator accepts the target category independently from the recipient identity.
	// 旧评分器允许独立评分目标类别与收话人身份。
	switch p.Relation {
	case domain.GroupRelationDirected, domain.GroupRelationContinuation:
		row["target"] = "self_agent"
	case domain.GroupRelationOther:
		row["target"] = "human"
	case domain.GroupRelationOpen:
		row["target"] = "group"
	case domain.GroupRelationNoResponse:
		row["target"] = "none"
	}
}

func participationTurnBatch(path, approved string) ([]experimentCase, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	const maxBytes = 64 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxBytes {
		return nil, "", errors.New("turn input exceeds 64 MiB")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if digest != approved {
		return nil, "", errors.New("turn input differs from approved SHA-256")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var batch []experimentCase
	seen := map[string]bool{}
	for {
		var envelope struct {
			ID, Source string
			State      struct {
				domain.SemanticV3Input
				AllowProactive   *bool  `json:"allow_proactive"`
				Truncated        *bool  `json:"truncated"`
				ReplyMode        string `json:"reply_mode"`
				ConversationKind string `json:"conversation_kind"`
				AllowHistoryRead *bool  `json:"allow_history_read"`
				Participant      *struct {
					DisplayName string                     `json:"display_name"`
					Memories    []domain.ParticipantMemory `json:"memories"`
				} `json:"synthetic_participant"`
			}
		}
		if err := dec.Decode(&envelope); err == io.EOF {
			break
		} else if err != nil {
			return nil, "", fmt.Errorf("row %d: invalid turn input", len(batch)+1)
		}
		s := envelope.State
		if envelope.Source != "synthetic" || envelope.ID == "" || seen[envelope.ID] ||
			(s.ConversationKind != "" && s.ConversationKind != "group" && s.ConversationKind != "private") ||
			s.SelfSender == "" || s.AllowProactive == nil || s.Truncated == nil || s.ReplyMode != "intent_based" {
			return nil, "", fmt.Errorf("row %d: unsupported turn input", len(batch)+1)
		}
		msgs := make([]map[string]any, 0, len(s.Messages))
		for _, m := range s.Messages {
			sender := m.Sender
			if sender == s.SelfSender {
				sender = "Nagi"
			} else if sender == "Nagi" {
				return nil, "", fmt.Errorf("row %d: conflicting speaker alias", len(batch)+1)
			}
			mentions := slices.Clone(m.Mentions)
			for i, mention := range mentions {
				if mention == s.SelfSender {
					mentions[i] = "Nagi"
				}
			}
			msgs = append(msgs, map[string]any{"id": m.ID, "sender": sender, "text": m.Text, "atMs": m.AtMS, "replyTo": m.ReplyTo, "mentions": mentions})
		}
		input, err := json.Marshal(map[string]any{"id": envelope.ID, "triggerId": s.TriggerID, "decisionAtMs": s.DecisionAtMS, "messages": msgs, "candidates": s.Candidates})
		if err != nil {
			return nil, "", err
		}
		cases, err := pilotSnapshots(input)
		if err != nil {
			return nil, "", fmt.Errorf("row %d: %w", len(batch)+1, err)
		}
		sample := cases[0]
		sample.proactive, sample.historyGap = s.AllowProactive, *s.Truncated
		if s.Participant != nil {
			sample.participant = &domain.ParticipantContext{
				QQID: "1000000000", DisplayName: s.Participant.DisplayName, Memories: s.Participant.Memories,
			}
		}
		if s.ConversationKind == "private" {
			sample.Input.Task.Kind = s.ConversationKind
			sample.Input.Task.TargetID = sample.Input.Task.Message.SenderID
		}
		if s.AllowHistoryRead != nil {
			sample.Input.Policy.AllowHistoryRead = *s.AllowHistoryRead
		}
		batch = append(batch, sample)
		seen[envelope.ID] = true
	}
	if len(batch) == 0 {
		return nil, "", errors.New("empty turn inputs")
	}
	return batch, digest, nil
}
