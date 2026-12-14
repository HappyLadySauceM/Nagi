package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

//go:embed testdata/joint-v1/*.jsonl
var jointFixtures embed.FS

const jointFixture = "testdata/joint-v1/"

type jointCase struct {
	ID           string `json:"id"`
	Conversation string `json:"conversationId"`
	Source       string `json:"source"`
	Provenance   string `json:"provenance"`
	Order        int    `json:"timeOrder"`
	State        struct {
		Self       string            `json:"self_sender"`
		Names      map[string]string `json:"self_names"`
		Mode       string            `json:"reply_mode"`
		Proactive  *bool             `json:"allow_proactive"`
		Trigger    string            `json:"trigger_id"`
		DecisionMS *int64            `json:"decision_at_ms"`
		Messages   []struct {
			ID          string `json:"id"`
			Sender      string `json:"sender"`
			Text        string `json:"text"`
			AtMS        *int64 `json:"at_ms"`
			Bot         *bool  `json:"bot"`
			Reply       string `json:"reply_to"`
			ReplySender string `json:"reply_to_sender"`
		} `json:"messages"`
		LegacyCandidates []json.RawMessage `json:"candidates"`
		Truncated        *bool             `json:"truncated"`
	} `json:"state"`
}

type jointTurns struct {
	ID    string `json:"id"`
	Turns []struct {
		Source           string `json:"source"`
		Reply            string `json:"reply"`
		SyntheticReceipt string `json:"synthetic_receipt"`
	} `json:"turns"`
}

type jointGold struct {
	ID               string `json:"id"`
	Pair             string `json:"pair"`
	Arm              string `json:"arm"`
	Relation         string `json:"relation"`
	Anchor           string `json:"anchor"`
	Recipient        string `json:"recipient"`
	Topic            string `json:"topic"`
	Action           string `json:"action"`
	CompatibilitySHA string `json:"compatibility_gold_sha256,omitempty"`
	InvitationType   string `json:"invitationType,omitempty"`
}

func jointSHA(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func jointDecode(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("extra JSON values")
	}
	return nil
}

func jointProject(row jointCase, facts jointTurns) (application.RelationShadowInput, error) {
	bad := fmt.Errorf("invalid synthetic window %q", row.ID)
	s := row.State
	if row.ID == "" || row.Source != "synthetic" || row.Provenance == "" || row.Order != 1 || !strings.HasPrefix(row.Conversation, "synthetic-") || facts.ID != row.ID || facts.Turns == nil || s.Self != "agent" || s.Names["nick"] == "" || len(s.Names) != 1 || s.Mode != "intent_based" || s.Proactive == nil || *s.Proactive || s.LegacyCandidates == nil || s.Truncated == nil || s.DecisionMS == nil || len(s.Messages) < 2 || len(s.Messages) > application.RelationShadowHistoryLimit+1 {
		return application.RelationShadowInput{}, bad
	}
	var messages []domain.Message
	byID := map[string]domain.Message{}
	senderAliases := map[string]int64{s.Self: 1}
	for i, m := range s.Messages {
		if m.ID != "m"+strconv.Itoa(i+1) || m.Sender == "" || m.Text == "" || m.AtMS == nil || m.Bot == nil || (*m.Bot != (m.Sender == s.Self)) || *m.AtMS < 0 || *m.AtMS > 600000 || i > 0 && *m.AtMS < *s.Messages[i-1].AtMS {
			return application.RelationShadowInput{}, bad
		}
		if senderAliases[m.Sender] == 0 {
			if m.Sender != "member_"+strconv.Itoa(len(senderAliases)) {
				return application.RelationShadowInput{}, bad
			}
			senderAliases[m.Sender] = int64(len(senderAliases) + 1)
		}
		msg := domain.Message{RowID: int64(i + 1), MessageID: int64(i + 1), SenderID: senderAliases[m.Sender], IsBot: *m.Bot, Text: m.Text, CreatedAt: time.UnixMilli(*m.AtMS).UTC()}
		if m.Reply != "" || m.ReplySender != "" {
			ref, ok := byID[m.Reply]
			if !ok || m.ReplySender == "" || senderAliases[m.ReplySender] != ref.SenderID {
				return application.RelationShadowInput{}, bad
			}
			msg.Segments = []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": m.Reply[1:]}}, {Type: ob.SegText, Data: map[string]string{"text": m.Text}}}
		}
		byID[m.ID] = msg
		messages = append(messages, msg)
	}
	trigger := messages[len(messages)-1]
	if s.Trigger != s.Messages[len(messages)-1].ID || trigger.IsBot || trigger.CreatedAt.UnixMilli() != *s.DecisionMS {
		return application.RelationShadowInput{}, bad
	}
	task := domain.Task{Kind: "group", BotID: 1, TargetID: 2, ConversationID: row.Conversation, Message: trigger}
	interaction := contracts.InteractionSnapshot{ID: "synthetic-open", BotID: task.BotID, Kind: "group", TargetID: task.TargetID, ConversationID: task.ConversationID, OwnerSenderID: trigger.SenderID, ExpiresAt: trigger.CreatedAt.Add(time.Minute)}
	seen := map[int64]bool{}
	for _, t := range facts.Turns {
		source, reply := byID[t.Source], byID[t.Reply]
		if source.RowID == 0 || reply.RowID <= source.RowID || reply.RowID >= trigger.RowID || source.SenderID != trigger.SenderID || !reply.IsBot || seen[reply.RowID] || t.SyntheticReceipt != "synthetic-receipt-"+row.ID+"-"+t.Reply || reply.CreatedAt.Before(interaction.LastActivityAt) {
			return application.RelationShadowInput{}, bad
		}
		if ptr := s.Messages[reply.RowID-1].Reply; ptr != "" && ptr != t.Source {
			return application.RelationShadowInput{}, bad
		}
		seen[reply.RowID] = true
		if interaction.OpenedAt.IsZero() {
			interaction.OpenedAt = source.CreatedAt
		}
		interaction.LastActivityAt = reply.CreatedAt
		interaction.CompletedTurns = append(interaction.CompletedTurns, contracts.InteractionTurn{SourceMessageRowID: source.RowID, ReplyMessageRowID: reply.RowID, OutboundID: t.SyntheticReceipt, SourceAt: source.CreatedAt, RepliedAt: reply.CreatedAt})
	}
	for _, msg := range messages {
		if msg.IsBot && !seen[msg.RowID] {
			return application.RelationShadowInput{}, bad
		}
	}
	var active []contracts.InteractionSnapshot
	if len(interaction.CompletedTurns) > 0 {
		active = append(active, interaction)
	}
	return application.BuildRelationShadowInput(domain.Input{Task: task, Recent: messages[:len(messages)-1], BotName: s.Names["nick"], HistoryWindowSkipped: *s.Truncated, Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true}}, active)
}
