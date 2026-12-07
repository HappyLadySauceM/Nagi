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
)

type participationModel interface {
	GroupParticipation(context.Context, contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error)
}

func classifySyntheticParticipation(ctx context.Context, model participationModel, sample experimentCase) (domain.Classification, app.RelationShadowInput, error) {
	in := domain.Input{
		Task: sample.Input.Task, BotName: sample.Input.BotName, CallIdentity: sample.Input.CallIdentity,
		Recent: sample.Input.Recent, Request: sample.Input.Request, Policy: sample.Input.Policy, Now: sample.Input.Now,
		GroupParticipation: true, HistoryWindowSkipped: sample.historyGap,
	}
	active := participationTurns(in, sample.semantic)
	window, err := app.BuildRelationShadowInput(in, active)
	if err != nil {
		return domain.Unavailable("participation_input_unavailable", 0, 0), window, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var usage domain.SemanticUsage
	answer, err := app.RunGroupParticipation(window, func(review bool) ([]byte, error) {
		callCtx := ctx
		if review {
			var cancel context.CancelFunc
			callCtx, cancel = context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
		}
		raw, observed, err := model.GroupParticipation(callCtx, app.GroupParticipationRequest(window, review))
		usage.InputTokens += observed.InputTokens
		usage.OutputTokens += observed.OutputTokens
		usage.Responses += observed.Responses
		usage.InputResponses += observed.InputResponses
		usage.OutputResponses += observed.OutputResponses
		return raw, err
	})
	answer.Usage = usage
	if err != nil {
		answer.ModelEvidence.CallFailed = true
	}
	// The policy still evaluates protocol routing and fallback when the model is unavailable.
	// 模型不可用时，策略仍会评估协议寻址与回退分支。
	return answer, window, nil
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
		if deadline := source.CreatedAt.Add(10 * time.Minute); deadline.Before(expires) {
			expires = deadline
		}
		// Synthetic candidates assert that their previous turns were delivered.
		// 合成候选显式提供已送达的前序回合。
		turns = append(turns, contracts.InteractionSnapshot{
			ID: c.ID, ConversationID: in.Task.ConversationID, BotID: in.Task.BotID, GroupID: in.Task.TargetID,
			OwnerSenderID: source.SenderID, CurrentSourceMessageRowID: source.RowID, Version: 1,
			OpenedAt: source.CreatedAt, LastActivityAt: reply.CreatedAt,
			ExpiresAt: expires, PendingObligations: c.ExpectedSlots,
			CompletedTurns: []contracts.InteractionTurn{{SourceMessageRowID: source.RowID, ReplyMessageRowID: reply.RowID,
				SourceAt: source.CreatedAt, RepliedAt: reply.CreatedAt, OutboundID: c.ID}},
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
	row["decisionLatencyMs"] = row["latencyMs"]
	row["windowTruncated"] = window.HistoryGap
	raw, _ := json.Marshal(app.GroupParticipationRequest(window, false))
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
	row["initialRelation"], row["correction"], row["expiredCandidateId"] = p.InitialRelation, p.Correction, p.ExpiredCandidateID
	row["reviewReason"], row["reviewOutcome"] = p.ReviewReason, p.ReviewOutcome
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
				AllowProactive *bool  `json:"allow_proactive"`
				Truncated      *bool  `json:"truncated"`
				ReplyMode      string `json:"reply_mode"`
			}
		}
		if err := dec.Decode(&envelope); err == io.EOF {
			break
		} else if err != nil {
			return nil, "", fmt.Errorf("row %d: invalid turn input", len(batch)+1)
		}
		s := envelope.State
		if envelope.Source != "synthetic" || envelope.ID == "" || seen[envelope.ID] ||
			s.SelfSender == "" || s.AllowProactive == nil || s.Truncated == nil || s.ReplyMode != "intent_based" || s.Reevaluation {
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
		batch = append(batch, sample)
		seen[envelope.ID] = true
	}
	if len(batch) == 0 {
		return nil, "", errors.New("empty turn inputs")
	}
	return batch, digest, nil
}
