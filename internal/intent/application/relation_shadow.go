package application

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

const (
	GroupBackgroundAge         = participationAddressAge
	GroupBackgroundLimit       = 12
	groupBackgroundDefault     = 6
	groupInputTarget           = 4096
	groupExtendedTarget        = 8192
	RelationShadowHistoryLimit = 24
	RelationShadowHistoryAge   = 10 * time.Minute
	shadowTextLimit            = 256
	shadowFactLimit            = 8
)

// RelationShadowInput is the evidence-only model input, with request-local aliases.
// RelationShadowInput 是仅包含证据的模型输入，别名仅在本次请求内有效。
type RelationShadowInput struct {
	ConversationKind  string                      `json:"conversation_kind,omitempty"`
	SelfSender        string                      `json:"self_sender"`
	SelfNames         map[string]string           `json:"self_names,omitempty"`
	TriggerID         string                      `json:"trigger_id"`
	CurrentImage      map[string]string           `json:"current_image_evidence_untrusted,omitempty"`
	Messages          []RelationShadowMessage     `json:"messages"`
	Interactions      []RelationShadowInteraction `json:"interactions"`
	RecentExpired     []RelationShadowInteraction `json:"recent_expired,omitempty"`
	PendingRequestID  string                      `json:"pending_request_id,omitempty"`
	HistoryGap        bool                        `json:"history_gap"`
	HistoryAllowed    bool                        `json:"history_allowed"`
	NameAddress       *domain.GroupNameAddress    `json:"-"`
	legacyNameAddress bool
	subjectUsers      map[string]int64
}

type RelationShadowMessage struct {
	ID                string                `json:"id"`
	Sender            string                `json:"sender"`
	Text              string                `json:"text"`
	AtMS              int64                 `json:"at_ms"`
	QQ                RelationShadowQQFacts `json:"qq"`
	TextTruncated     bool                  `json:"text_truncated,omitempty"`
	PlatformMessageID int64                 `json:"-"`
	rowID, senderID   int64
	mentionSpans      []domain.ParticipationMentionSpan
}

type RelationShadowQQFacts struct {
	Replies    []string `json:"replies,omitempty"`
	Mentions   []string `json:"mentions,omitempty"`
	Vocatives  []string `json:"vocatives,omitempty"`
	Incomplete bool     `json:"incomplete,omitempty"`
}

type RelationShadowInteraction struct {
	ID                       string               `json:"id"`
	Turns                    []RelationShadowTurn `json:"turns"`
	ExpectedSlots            []string             `json:"expected_slots,omitempty"`
	ValidUntilMS             int64                `json:"valid_until_ms,omitempty"`
	EvidenceIncomplete       bool                 `json:"evidence_incomplete,omitempty"`
	Paused                   bool                 `json:"paused,omitempty"`
	TaskState                string               `json:"task_state,omitempty"`
	ConversationSuperseded   bool                 `json:"conversation_superseded,omitempty"`
	ConversationExpired      bool                 `json:"conversation_expired,omitempty"`
	ConversationValidUntilMS int64                `json:"conversation_valid_until_ms,omitempty"`
	interactionID            string
	version                  int64
}

type RelationShadowTurn struct {
	SourceID                string   `json:"source_id"`
	ReplyID                 string   `json:"reply_id"`
	Current                 bool     `json:"current,omitempty"`
	Kind                    string   `json:"kind,omitempty"`
	ExpectedSlots           []string `json:"expected_slots,omitempty"`
	TopicSwitchAllowed      bool     `json:"topic_switch_allowed,omitempty"`
	Interrupted             bool     `json:"interrupted,omitempty"`
	InterruptionOmitted     bool     `json:"interruption_omitted,omitempty"`
	EvidenceIncomplete      bool     `json:"evidence_incomplete,omitempty"`
	sourceRowID, replyRowID int64
	memorySubjects          []domain.MemorySubject
	Supplements             []string `json:"supplements,omitempty"`
	Root                    bool     `json:"root,omitempty"`
}

// BuildRelationShadowInput projects the caller's authorized, chronological conversation
// window (Input.Recent) and ActiveInteractions for the same persisted trigger.
// Recent has no scope fields; the caller must bind its read to Task's account and conversation.
// BuildRelationShadowInput 投影调用方已授权、按时间正序读取的会话窗口及同一触发消息的 ActiveInteractions。
// Recent 没有作用域字段，调用方须按 Task 的账号和会话读取。
func BuildRelationShadowInput(in domain.Input, active []contracts.InteractionSnapshot) (RelationShadowInput, error) {
	return buildRelationShadowInput(in, active, 0)
}

func buildRelationShadowInput(in domain.Input, active []contracts.InteractionSnapshot, unplacedTriggerMentions int) (RelationShadowInput, error) {
	task := in.Task
	trigger := task.Message
	if (task.Kind != "group" && task.Kind != "private") || task.Kind == "private" && task.TargetID != trigger.SenderID ||
		task.BotID <= 0 || task.TargetID <= 0 || task.ConversationID == "" ||
		trigger.RowID <= 0 || trigger.SenderID <= 0 || trigger.IsSelf(task.BotID) || trigger.CreatedAt.IsZero() ||
		!in.Policy.Enabled || !in.Policy.StoreMessages {
		return RelationShadowInput{}, errors.New("relation shadow: unavailable conversation trigger")
	}
	if len(task.Segments) > 0 {
		trigger.Segments = task.Segments
	}
	out := RelationShadowInput{ConversationKind: task.Kind, SelfSender: "agent", SelfNames: in.CallNames(), Interactions: []RelationShadowInteraction{},
		HistoryAllowed: in.Policy.AllowHistoryRead, HistoryGap: !in.Policy.AllowHistoryRead || in.HistoryWindowSkipped}
	for k, name := range out.SelfNames {
		out.SelfNames[k] = shadowClip(name, shadowTextLimit)
	}
	historyLimit := RelationShadowHistoryLimit
	textLimit := shadowTextLimit
	if in.ConversationTokens > 0 {
		historyLimit = len(in.Recent) + 1
		textLimit = max(in.ConversationTokens*4, len(trigger.Text))
	}
	var history []domain.Message
	protectedRows := participationProtectedRows(in, active, trigger, historyLimit)
	idCounts := map[int64]int{trigger.MessageID: 1}
	if in.Policy.AllowHistoryRead {
		rows := map[int64]bool{}
		for _, msg := range in.Recent {
			if msg.RowID >= trigger.RowID || msg.CreatedAt.After(trigger.CreatedAt) {
				continue
			}
			if task.Kind == "private" && msg.SenderID != task.BotID && msg.SenderID != task.TargetID {
				out.HistoryGap = true
				continue
			}
			if msg.RowID <= 0 || msg.SenderID <= 0 || msg.CreatedAt.IsZero() || rows[msg.RowID] {
				out.HistoryGap = true
				continue
			}
			rows[msg.RowID] = true
			idCounts[msg.MessageID]++
			if in.ConversationTokens > 0 || protectedRows[msg.RowID] || !msg.CreatedAt.Before(trigger.CreatedAt.Add(-RelationShadowHistoryAge)) {
				history = append(history, msg)
			}
		}
		if in.GroupParticipation && task.Kind == "group" {
			before := len(history)
			history = groupBackground(history, trigger, task.BotID, protectedRows)
			out.HistoryGap = out.HistoryGap || len(history) < before
		}
		if len(history) > historyLimit {
			out.HistoryGap = true
			remaining := historyLimit
			for _, msg := range history {
				if protectedRows[msg.RowID] {
					remaining--
				}
			}
			for idx := len(history) - 1; idx >= 0; idx-- {
				if protectedRows[history[idx].RowID] {
					continue
				}
				if remaining == 0 {
					history = slices.Delete(history, idx, idx+1)
					continue
				}
				remaining--
			}
		}
	} else {
		active = nil
	}
	// An incoming @ may name someone absent from the window. Give it a speaker alias without adding a message.
	// 入站 @ 可能指向窗口外的成员，此时为该成员分配说话者别名，但不添加消息。
	senders := map[int64]string{task.BotID: out.SelfSender}
	sender := func(id int64) string {
		if senders[id] == "" {
			senders[id] = "member_" + strconv.Itoa(len(senders))
		}
		return senders[id]
	}
	messages := append(slices.Clone(history), trigger)
	out.Messages = make([]RelationShadowMessage, len(messages))
	byPlatform := map[int64]int{}
	byRow := map[int64]int{}
	for i, msg := range messages {
		out.Messages[i] = RelationShadowMessage{ID: "m" + strconv.Itoa(i+1), Sender: sender(msg.SenderID), rowID: msg.RowID, senderID: msg.SenderID, AtMS: msg.CreatedAt.Sub(trigger.CreatedAt).Milliseconds()}
		if msg.MessageID != 0 && idCounts[msg.MessageID] == 1 {
			byPlatform[msg.MessageID] = i
			out.Messages[i].PlatformMessageID = msg.MessageID
		}
		byRow[msg.RowID] = i
	}
	out.TriggerID = out.Messages[len(history)].ID
	if index, ok := byRow[in.PendingReplyInputRowID]; ok && index < len(history) &&
		messages[index].SenderID == trigger.SenderID && shadowBefore(messages[index], trigger) {
		out.PendingRequestID = out.Messages[index].ID
	}
	for i, msg := range messages {
		item := &out.Messages[i]
		text := projectMessage(msg, nil, textLimit)
		facts := &item.QQ
		for _, seg := range msg.Segments {
			switch seg.Type {
			case ob.SegReply:
				id, err := strconv.ParseInt(seg.Data["id"], 10, 64)
				index, ok := byPlatform[id]
				if err != nil || !ok || index >= i || !shadowBefore(messages[index], msg) || len(facts.Replies) == shadowFactLimit {
					facts.Incomplete = true
					continue
				}
				facts.Replies = append(facts.Replies, out.Messages[index].ID)
			case ob.SegAt:
				mention := seg.Data["qq"]
				id, err := strconv.ParseInt(mention, 10, 64)
				if (mention != "all" && (err != nil || id <= 0)) || len(facts.Mentions) == shadowFactLimit {
					facts.Incomplete = true
					continue
				}
				if mention != "all" {
					mention = sender(id)
				}
				facts.Mentions = append(facts.Mentions, mention)
			}
		}
		if in.GroupParticipation && i == len(history) && len(facts.Mentions) > 0 {
			type mentionPosition struct {
				alias string
				from  int
			}
			var positions []mentionPosition
			projected := projectMessage(msg, func(target string, offset int) string {
				if unplacedTriggerMentions > 0 {
					unplacedTriggerMentions--
					return ""
				}
				if id, err := strconv.ParseInt(target, 10, 64); err == nil && id > 0 {
					alias := sender(id)
					positions = append(positions, mentionPosition{alias, offset})
					return alias
				}
				return ""
			}, textLimit)
			truncatedProjection := len(shadowClip(projected, textLimit)) < len(projected)
			if !facts.Incomplete && !truncatedProjection {
				for _, position := range positions {
					before, after := projected[:position.from], projected[position.from+len(position.alias):]
					if explicitMentionVocative(before, after) && !slices.Contains(facts.Vocatives, position.alias) {
						facts.Vocatives = append(facts.Vocatives, position.alias)
					}
				}
			}
			if slices.ContainsFunc(facts.Mentions, func(alias string) bool { return alias != out.SelfSender && alias != "all" }) {
				facts.Incomplete = facts.Incomplete || truncatedProjection
				text = projected
				if !facts.Incomplete {
					for _, position := range positions {
						item.mentionSpans = append(item.mentionSpans, domain.ParticipationMentionSpan{Alias: position.alias, Offset: position.from})
					}
				}
			}
		}
		item.Text = shadowClip(text, textLimit)
		item.TextTruncated = len(item.Text) < len(text)
		out.HistoryGap = out.HistoryGap || item.TextTruncated
		if in.GroupParticipation && task.Kind == "group" && i == len(history) {
			body := participationNameText(msg, task.BotID)
			nameAddress := domain.GroupNameAddress{}
			if len(item.Text) == len(text) && len(shadowClip(body, textLimit)) == len(body) {
				nameAddress = inspectParticipationName(body, out.SelfNames, true)
				if facts.Incomplete {
					nameAddress = domain.GroupNameAddress{Weak: nameAddress.Weak}
				}
			}
			out.NameAddress = &nameAddress
		}
	}

	platformSenders := map[string]int64{}
	for _, msg := range in.Recent {
		if msg.MessageID != 0 && idCounts[msg.MessageID] == 1 && shadowBefore(msg, trigger) {
			platformSenders[strconv.FormatInt(msg.MessageID, 10)] = msg.SenderID
		}
	}

	seen := map[string]bool{}
	candidateCounts := map[string]int{}
	for _, interaction := range active {
		if !interactionMatchesTask(interaction, task) {
			continue
		}
		if interaction.ID == "" || seen[interaction.ID] || interaction.OpenedAt.IsZero() || interaction.LastActivityAt.Before(interaction.OpenedAt) ||
			interaction.LastActivityAt.After(trigger.CreatedAt) ||
			(!trigger.CreatedAt.Before(interaction.ExpiresAt) && (!in.GroupParticipation || !interaction.Expired ||
				interaction.LastActivityAt.Before(trigger.CreatedAt.Add(-RelationShadowHistoryAge)))) {
			out.HistoryGap = true
			continue
		}
		seen[interaction.ID] = true
		bucket, capacity := "task", 3
		if in.GroupParticipation {
			capacity = 1
			if interaction.Paused {
				bucket, capacity = "paused_task", 2
			}
			for _, turn := range interaction.CompletedTurns {
				if turn.SourceMessageRowID == interaction.CurrentSourceMessageRowID && (turn.Kind == "invitation" || turn.Kind == "social") {
					bucket, capacity = turn.Kind, 1
					break
				}
			}
		}
		if !interaction.Expired && candidateCounts[bucket] >= capacity || interaction.Expired && len(out.RecentExpired) == 3 {
			out.HistoryGap = true
			continue
		}
		candidate := RelationShadowInteraction{ID: "i" + strconv.Itoa(len(out.Interactions)+1)}
		if interaction.Expired {
			candidate.ID = "h" + strconv.Itoa(len(out.RecentExpired)+1)
		}
		if in.GroupParticipation {
			candidate.interactionID, candidate.version = interaction.ID, interaction.Version
			candidate.Paused, candidate.TaskState = interaction.Paused, interaction.TaskState
			if candidate.TaskState == "" {
				candidate.TaskState = contracts.InteractionDelivered
			}
			candidate.ValidUntilMS = interaction.ExpiresAt.Sub(trigger.CreatedAt).Milliseconds()
			candidate.ConversationSuperseded = interaction.ConversationSuperseded
			if !interaction.ConversationValidUntil.IsZero() {
				candidate.ConversationValidUntilMS = interaction.ConversationValidUntil.Sub(trigger.CreatedAt).Milliseconds()
				candidate.ConversationExpired = !trigger.CreatedAt.Before(interaction.ConversationValidUntil)
			}
		}
		for _, turn := range interaction.CompletedTurns {
			src, hasSource := byRow[turn.SourceMessageRowID]
			reply, hasReply := byRow[turn.ReplyMessageRowID]
			if !hasSource || !hasReply || src >= reply || reply >= len(history) || turn.OutboundID == "" ||
				messages[src].SenderID != trigger.SenderID || !messages[reply].IsSelf(task.BotID) ||
				!shadowBefore(messages[src], messages[reply]) || !turn.SourceAt.Equal(messages[src].CreatedAt) || !turn.RepliedAt.Equal(messages[reply].CreatedAt) ||
				turn.RepliedAt.Before(interaction.OpenedAt) || turn.RepliedAt.After(interaction.LastActivityAt) {
				out.HistoryGap = true
				if interaction.CurrentSourceMessageRowID == turn.SourceMessageRowID {
					candidate.EvidenceIncomplete = true
				}
				continue
			}
			projection := RelationShadowTurn{SourceID: out.Messages[src].ID, ReplyID: out.Messages[reply].ID}
			if in.GroupParticipation {
				projection.Kind = turn.Kind
				if projection.Kind == "" {
					projection.Kind = "general"
				}
				if interaction.TaskState == "" && interaction.CurrentSourceMessageRowID == turn.SourceMessageRowID {
					switch projection.Kind {
					case "clarification", "confirmation", "material":
						candidate.TaskState = contracts.InteractionAwaitingInput
					}
				}
				projection.ExpectedSlots = slices.Clone(turn.ExpectedSlots)
				projection.TopicSwitchAllowed = turn.TopicSwitchAllowed
				projection.Root = turn.RootMessageRowID == turn.SourceMessageRowID
				for _, row := range turn.SupplementMessageRowIDs {
					i, ok := byRow[row]
					if !ok || i <= src || i >= reply || messages[i].SenderID != trigger.SenderID ||
						out.Messages[i].PlatformMessageID == 0 || out.Messages[i].TextTruncated {
						out.HistoryGap = true
						continue
					}
					projection.Supplements = append(projection.Supplements, out.Messages[i].ID)
				}
				projection.Current = interaction.CurrentSourceMessageRowID == turn.SourceMessageRowID && !interaction.Expired
				aside := func(msg domain.Message) bool {
					if msg.SenderID <= 0 || msg.SenderID == task.BotID || !shadowBefore(messages[reply], msg) || !shadowBefore(msg, trigger) {
						return false
					}
					return msg.SenderID != trigger.SenderID || slices.ContainsFunc(msg.Segments, func(seg ob.Segment) bool {
						switch seg.Type {
						case ob.SegAt:
							return seg.Data["qq"] != strconv.FormatInt(task.BotID, 10)
						case ob.SegReply:
							sender := platformSenders[seg.Data["id"]]
							return sender > 0 && sender != task.BotID && sender != trigger.SenderID
						}
						return false
					})
				}
				if task.Kind == "group" {
					total, visible := turn.InterruptionCount, 0
					if total == 0 {
						for _, msg := range in.Recent {
							if aside(msg) {
								total++
							}
						}
					}
					for _, msg := range history {
						if aside(msg) {
							visible++
						}
					}
					projection.Interrupted = turn.Interrupted || total > 0
					projection.InterruptionOmitted = total > visible || projection.Interrupted && visible == 0
					out.HistoryGap = out.HistoryGap || projection.InterruptionOmitted
				}
				projection.EvidenceIncomplete = out.Messages[src].TextTruncated || out.Messages[reply].TextTruncated ||
					out.Messages[src].PlatformMessageID == 0 || out.Messages[reply].PlatformMessageID == 0
				if projection.Current && !projection.EvidenceIncomplete && len(projection.ExpectedSlots) > 0 {
					candidate.ExpectedSlots = slices.Clone(projection.ExpectedSlots)
				}
				projection.sourceRowID, projection.replyRowID = turn.SourceMessageRowID, turn.ReplyMessageRowID
				for _, subject := range turn.MemorySubjects {
					if subject.UserID > 0 && subject.UserID != task.BotID && subject.EvidenceRowID > 0 &&
						subject.EvidenceMessageID != 0 && subject.EvidenceTriggerRowID > 0 && subject.EvidenceTriggerRowID < messages[reply].RowID &&
						subject.EvidenceTriggerMessageID != 0 && len(projection.memorySubjects) < 3 {
						subject.Alias = sender(subject.UserID)
						projection.memorySubjects = append(projection.memorySubjects, subject)
					}
				}
			}
			candidate.Turns = append(candidate.Turns, projection)
		}
		if len(candidate.Turns) > 0 || in.GroupParticipation && candidate.EvidenceIncomplete {
			if interaction.Expired {
				out.RecentExpired = append(out.RecentExpired, candidate)
			} else {
				out.Interactions = append(out.Interactions, candidate)
				candidateCounts[bucket]++
			}
		} else {
			out.HistoryGap = true
		}
	}
	out.subjectUsers = make(map[string]int64, len(senders))
	for id, alias := range senders {
		out.subjectUsers[alias] = id
	}
	return out, nil
}

// groupBackground keeps receipt and quote evidence outside the ordinary suffix.
// groupBackground 独立保留回执和引用，邻近真人竞争或改向时才扩展普通背景。
func groupBackground(history []domain.Message, trigger domain.Message, botID int64, protected map[int64]bool) []domain.Message {
	cutoff := trigger.CreatedAt.Add(-GroupBackgroundAge)
	limit := groupBackgroundDefault
	start := len(history)
	for i, m := range slices.Backward(history) {
		if m.CreatedAt.Before(cutoff) || len(history)-i > GroupBackgroundLimit {
			break
		}
		if competingAddress(m, trigger, botID) {
			limit = GroupBackgroundLimit
		}
		if len(history)-i <= limit {
			start = i
		}
	}
	if start == 0 {
		return history
	}
	kept := history[:0]
	for i, m := range history {
		if i >= start || protected[m.RowID] {
			kept = append(kept, m)
		}
	}
	return kept
}

func competingAddress(m, trigger domain.Message, botID int64) bool {
	return m.SenderID != trigger.SenderID && m.SenderID != botID || slices.ContainsFunc(m.Segments, func(seg ob.Segment) bool {
		return seg.Type == ob.SegAt || seg.Type == ob.SegReply && m.SenderID != botID
	})
}

func interactionMatchesTask(interaction contracts.InteractionSnapshot, task domain.Task) bool {
	return interaction.BotID == task.BotID && interaction.Kind == task.Kind && interaction.TargetID == task.TargetID &&
		interaction.ConversationID == task.ConversationID && interaction.OwnerSenderID == task.Message.SenderID
}

func participationProtectedRows(in domain.Input, active []contracts.InteractionSnapshot, trigger domain.Message, limit int) map[int64]bool {
	rows := make(map[int64]bool)
	if !in.GroupParticipation {
		return rows
	}
	if in.PendingReplyInputRowID > 0 && limit > 0 {
		rows[in.PendingReplyInputRowID] = true
	}
	quoted := map[int64]bool{}
	for _, segment := range trigger.Segments {
		if segment.Type != ob.SegReply || len(quoted) >= shadowFactLimit || len(rows) >= limit {
			continue
		}
		index := slices.IndexFunc(in.Recent, func(msg domain.Message) bool {
			return strconv.FormatInt(msg.MessageID, 10) == segment.Data["id"]
		})
		if index >= 0 {
			row := in.Recent[index].RowID
			rows[row], quoted[row] = true, true
		}
	}
	visible := make(map[int64]bool, len(in.Recent))
	for _, m := range in.Recent {
		if m.RowID > 0 && m.SenderID > 0 && !m.CreatedAt.IsZero() && shadowBefore(m, trigger) {
			visible[m.RowID] = true
		}
	}
	protect := func(turn contracts.InteractionTurn) {
		if !visible[turn.SourceMessageRowID] || !visible[turn.ReplyMessageRowID] {
			return
		}
		needed := 0
		for _, row := range []int64{turn.SourceMessageRowID, turn.ReplyMessageRowID} {
			if !rows[row] {
				needed++
			}
		}
		if len(rows)+needed <= limit {
			rows[turn.SourceMessageRowID], rows[turn.ReplyMessageRowID] = true, true
		}
	}
	valid := func(interaction contracts.InteractionSnapshot) bool {
		return interactionMatchesTask(interaction, in.Task) && (trigger.CreatedAt.Before(interaction.ExpiresAt) ||
			interaction.Expired && !interaction.LastActivityAt.Before(trigger.CreatedAt.Add(-RelationShadowHistoryAge)))
	}
	for _, interaction := range active {
		if valid(interaction) {
			for _, turn := range interaction.CompletedTurns {
				if quoted[turn.ReplyMessageRowID] {
					protect(turn)
				}
			}
		}
	}
	// Take the newest receipt from each candidate before spending space on earlier rounds.
	// 先为每个候选保留最新回执，再用剩余空间保留更早的轮次。
	for _, interaction := range active {
		if valid(interaction) {
			for _, turn := range interaction.CompletedTurns {
				if turn.SourceMessageRowID == interaction.CurrentSourceMessageRowID {
					protect(turn)
				}
			}
		}
	}
	for _, interaction := range active {
		if valid(interaction) {
			for _, turn := range interaction.CompletedTurns {
				if turn.SourceMessageRowID == turn.RootMessageRowID {
					protect(turn)
				}
			}
		}
	}

	for _, interaction := range active {
		if !valid(interaction) {
			continue
		}
		for _, turn := range slices.Backward(interaction.CompletedTurns) {
			for _, row := range turn.SupplementMessageRowIDs {
				if len(rows) < limit && visible[row] {
					rows[row] = true
				}
			}
		}
	}

	for offset := 1; ; offset++ {
		more := false
		for _, interaction := range active {
			if n := len(interaction.CompletedTurns); n >= offset && valid(interaction) {
				protect(interaction.CompletedTurns[n-offset])
				more = true
			}
		}
		if !more || len(rows) == limit {
			break
		}
	}
	return rows
}

func shadowBefore(prior, next domain.Message) bool {
	return prior.RowID < next.RowID && !prior.CreatedAt.After(next.CreatedAt)
}

func shadowClip(text string, limit int) string {
	count := 0
	for i := range text {
		if count == limit {
			return text[:i]
		}
		count++
	}
	return text
}

// Keep a prefix beyond the visible limit so the caller can detect truncation.
func shadowMessageText(msg domain.Message) string {
	return projectMessage(msg, nil, shadowTextLimit)
}

func projectMessage(msg domain.Message, renderMention func(string, int) string, limit int) string {
	if len(msg.Segments) == 0 {
		return msg.Text
	}
	var text strings.Builder
	var transcribed bool
	for _, part := range msg.Segments {
		switch part.Type {
		case ob.SegText:
			text.WriteString(shadowClip(part.Data["text"], limit+1))
		case ob.SegAt:
			if renderMention != nil {
				text.WriteString(renderMention(part.Data["qq"], text.Len()))
			}
		case ob.SegReply:
			continue
		case ob.SegImage:
			text.WriteString("[图片]")
		case ob.SegRecord:
			text.WriteString("[语音]")
			transcribed = transcribed || part.Data[media.TranscriptMarker] == "true"
		default:
			text.WriteString("[附件]")
		}
		// Stop only when the byte count proves the rune limit was exceeded.
		if text.Len() > 4*limit {
			break
		}
	}
	if transcribed {
		if _, transcript, found := strings.Cut(msg.Text, "\n[语音转写] "); found {
			text.WriteString("\n[语音转写] ")
			text.WriteString(shadowClip(ob.PlainText(ob.ParseCQ(transcript)), limit+1))
		}
	}
	return text.String()
}

// RelationShadowSelection is one model decision with evidence aliases. A history
// anchor is a message ID. An interaction selection requires a cited reply in that interaction.
// RelationShadowSelection 是带证据别名的一次模型判定。历史锚点为消息 ID，选择交互须引用其中的回复。
type RelationShadowSelection struct {
	Relation      string   `json:"relation"`
	InteractionID string   `json:"interaction_id,omitempty"`
	AnchorID      string   `json:"anchor_id,omitempty"`
	Refs          []string `json:"refs"`
}

type RelationShadowResolution struct {
	Recipient string `json:"recipient,omitempty"`
	Status    string `json:"status"`
}

// ProtocolAddressee records explicit QQ evidence without inferring a relationship or permission to reply.
// ProtocolAddressee 记录明确的 QQ 证据，不推断对话关系或回复权限。
type ProtocolAddressee struct {
	Recipient string   `json:"recipient"`
	Source    string   `json:"source"`
	Refs      []string `json:"refs"`
}

// withoutParticipationReferentMentions 只调整本次寻址校验，原始 QQ 提及事实仍留在证据里。
func withoutParticipationReferentMentions(in RelationShadowInput, trigger int) RelationShadowInput {
	in.Messages = slices.Clone(in.Messages)
	facts := &in.Messages[trigger].QQ
	facts.Mentions = slices.DeleteFunc(slices.Clone(facts.Mentions), func(alias string) bool { return alias != in.SelfSender })
	return in
}

func observeProtocolAddressee(in RelationShadowInput) *ProtocolAddressee {
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 || in.TriggerID == "" {
		return nil
	}
	trigger := in.Messages[index]
	if trigger.Sender == "" || trigger.QQ.Incomplete {
		return nil
	}
	observed := ProtocolAddressee{Source: "at", Refs: []string{trigger.ID}}
	if replies := trigger.QQ.Replies; len(replies) > 0 {
		ref := replies[0]
		if ref == "" || slices.ContainsFunc(replies, func(id string) bool { return id != ref }) {
			return nil
		}
		quoted := -1
		for i, m := range in.Messages {
			if m.ID == ref {
				if quoted >= 0 || i >= index || m.AtMS > trigger.AtMS || m.Sender == "" {
					return nil
				}
				quoted = i
			}
		}
		if quoted < 0 {
			return nil
		}
		observed = ProtocolAddressee{Recipient: in.Messages[quoted].Sender, Source: "reply", Refs: []string{trigger.ID, ref}}
	}
	for _, alias := range trigger.QQ.Mentions {
		if alias == "" || observed.Recipient != "" && alias != observed.Recipient {
			return nil
		}
		observed.Recipient = alias
	}
	if observed.Recipient == "" || observed.Recipient == "all" || observed.Recipient == trigger.Sender {
		return nil
	}
	return &observed
}

// RelationShadowTurnBinding identifies one completed turn using request-local aliases.
// RelationShadowTurnBinding 以本次请求内的别名标识一个已完成回合。
type RelationShadowTurnBinding struct {
	InteractionID string `json:"interaction_id"`
	RelationShadowTurn
}

// ResolveRelationShadow derives a recipient alias only from a supported relation
// and verified references in the exact input shown to the model.
// ResolveRelationShadow 仅从已支持的关系及模型实际可见输入中通过核验的引用导出收话人别名。
func ResolveRelationShadow(in RelationShadowInput, selection RelationShadowSelection) RelationShadowResolution {
	resolution, _ := resolveRelationShadow(in, selection)
	return resolution
}

func resolveRelationShadow(in RelationShadowInput, selection RelationShadowSelection) (RelationShadowResolution, *RelationShadowTurnBinding) {
	status := func(value string) (RelationShadowResolution, *RelationShadowTurnBinding) {
		return RelationShadowResolution{Status: value}, nil
	}
	switch selection.Relation {
	case "continue", "new_topic", "answer", "supplement", "correct", "complete", "switch_recipient", "broadcast", "unrelated", "uncertain":
	default:
		return status("invalid_selection")
	}
	if (selection.InteractionID != "" && selection.AnchorID != "") || len(selection.Refs) > len(in.Messages) {
		return status("invalid_selection")
	}
	msgs := map[string]RelationShadowMessage{}
	for _, message := range in.Messages {
		msgs[message.ID] = message
	}
	trigger, ok := msgs[in.TriggerID]
	if !ok || !slices.Contains(selection.Refs, in.TriggerID) {
		return status("insufficient_evidence")
	}
	for _, ref := range selection.Refs {
		if _, ok := msgs[ref]; !ok {
			return status("invalid_selection")
		}
	}
	if selection.Relation == "uncertain" || selection.Relation == "unrelated" {
		return status("no_recipient")
	}
	if trigger.QQ.Incomplete {
		return status("insufficient_evidence")
	}
	address := ""
	collect := func(alias string) bool {
		if address != "" && address != alias {
			return false
		}
		address = alias
		return true
	}
	for _, alias := range trigger.QQ.Mentions {
		if !collect(alias) {
			return status("conflicting_evidence")
		}
	}
	for _, ref := range trigger.QQ.Replies {
		if !collect(msgs[ref].Sender) {
			return status("conflicting_evidence")
		}
	}

	var recipient string
	var binding *RelationShadowTurnBinding
	switch {
	case selection.Relation == "broadcast":
		if selection.InteractionID != "" || selection.AnchorID != "" || (address != "" && address != "all") {
			return status("conflicting_evidence")
		}
		recipient = "all"
	case selection.InteractionID != "":
		var matched RelationShadowTurn
		for _, interaction := range in.Interactions {
			for _, turn := range interaction.Turns {
				if !slices.Contains(selection.Refs, turn.ReplyID) {
					continue
				}
				if interaction.ID != selection.InteractionID || matched.ReplyID != "" {
					return status("conflicting_evidence")
				}
				matched = turn
			}
		}
		if matched.ReplyID == "" || len(trigger.QQ.Replies) > 0 && !slices.Contains(trigger.QQ.Replies, matched.ReplyID) {
			return status("insufficient_evidence")
		}
		recipient = in.SelfSender
		// Only a paired source proves a turn. Other sources can be context.
		// 只有配对的来源能证实回合。其他来源可能只是上下文。
		if matched.SourceID != in.TriggerID && slices.Contains(selection.Refs, matched.SourceID) &&
			msgs[matched.SourceID].Sender == trigger.Sender && msgs[matched.ReplyID].Sender == in.SelfSender &&
			!slices.ContainsFunc(trigger.QQ.Replies, func(ref string) bool { return ref != matched.ReplyID }) {
			binding = &RelationShadowTurnBinding{InteractionID: selection.InteractionID, RelationShadowTurn: matched}
		}
	case selection.AnchorID != "":
		anchor := msgs[selection.AnchorID]
		if anchor.Sender == "" || anchor.Sender == trigger.Sender || !slices.Contains(selection.Refs, anchor.ID) {
			return status("insufficient_evidence")
		}
		quoted := slices.Contains(trigger.QQ.Replies, anchor.ID)
		if len(trigger.QQ.Replies) > 0 && !quoted {
			return status("conflicting_evidence")
		}
		if !quoted && anchor.Sender == in.SelfSender && address != in.SelfSender {
			return status("insufficient_evidence")
		}
		recipient = anchor.Sender
	case len(trigger.QQ.Replies) == 0 && address != "all":
		recipient = address
	}
	if recipient == "" || recipient == trigger.Sender {
		return status("insufficient_evidence")
	}
	if address != "" && address != recipient {
		return status("conflicting_evidence")
	}
	if selection.Relation == "continue" && recipient != in.SelfSender ||
		selection.Relation == "switch_recipient" && (recipient == in.SelfSender || recipient == "all") {
		return status("conflicting_evidence")
	}
	if address == "" && recipient != "all" {
		for _, ref := range selection.Refs {
			other := msgs[ref].Sender
			if other != trigger.Sender && other != recipient {
				return status("conflicting_evidence")
			}
		}
	}
	return RelationShadowResolution{Recipient: recipient, Status: "bound"}, binding
}

// BudgetedWindow sizes the serialized questions as well as the messages.
// BudgetedWindow 计入序列化问题和消息的开销，保留任务和引用依据。
func BudgetedWindow(in domain.Input, active []contracts.InteractionSnapshot, allowed int, cost func(RelationShadowInput) int) (RelationShadowInput, error) {
	trigger := in.Task.Message
	if len(in.Task.Segments) > 0 {
		trigger.Segments = in.Task.Segments
	}
	protected := participationProtectedRows(in, active, trigger, len(in.Recent)+1)
	original := in.Recent
	start := 0
	for {
		in.Recent = make([]domain.Message, 0, len(protected)+len(original)-start)
		for i, m := range original {
			if i >= start || protected[m.RowID] {
				in.Recent = append(in.Recent, m)
			}
		}
		in.HistoryWindowSkipped = in.HistoryWindowSkipped || len(in.Recent) < len(original)
		window, err := BuildRelationShadowInput(in, active)
		if err != nil {
			return window, err
		}
		used := cost(window)
		if start == 0 && in.GroupParticipation && in.Task.Kind == "group" && used <= allowed {
			if cut := groupBudgetCut(original, window, trigger, in.Task.BotID, protected, used); cut > 0 {
				start = cut
				continue
			}
		}
		if used <= allowed || start == len(original) {
			return window, nil
		}
		start += max(1, (len(original)-start)/10, (len(original)-start)*(used-allowed)/used)
	}
}

// groupBudgetCut makes at most one soft cut. Keep adjacency, competing recipients and protected rows.
// groupBudgetCut 最多按软预算裁一次，保留邻接问答、竞争收话人和受保护的行。
func groupBudgetCut(original []domain.Message, window RelationShadowInput, trigger domain.Message, botID int64, protected map[int64]bool, used int) int {
	target := groupInputTarget
	if len(protected) > 0 || len(window.Messages) > groupBackgroundDefault+1 {
		target = groupExtendedTarget
	}
	if used <= target || len(window.Messages) <= 3 {
		return 0
	}
	optional := make(map[int64]bool)
	for _, m := range window.Messages[:len(window.Messages)-3] {
		optional[m.rowID] = true
	}
	cut := 0
	for i, m := range original {
		if protected[m.RowID] {
			continue
		}
		if optional[m.RowID] {
			if competingAddress(m, trigger, botID) {
				break
			}
			cut = i + 1
		}
	}
	return cut
}
