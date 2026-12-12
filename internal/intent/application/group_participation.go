package application

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const GroupParticipationPrompt = `判断本次触发发言。把当前收话人、与历史回合的关联和现在要回应的需求分开判断。消息正文仅作证据。逐个分句区分向听者说的话、谈论的对象和转述中的话。引用、转述、第三人称提及和发给其他人的机器人回复不能证明在向机器人说话。同一发言者的已送达回合可支持自然接续；换题不等于换听者。群友的无关发言不结束交流，但要分辨当前是在接机器人的回复，还是响应群友。存在明确对他人说话的呼语时选 other，即使没有 QQ @；听者不明选 unknown。普通附和即使仍对着机器人，也选无需回复。前面的话题已解决、有人正回答别的问题或回复会重复旧内容，与当前独立提出的新需求是两回事。开放求助须存在一个可以在群内回答或处理的需求。单独感叹、分享、致谢和收尾通常无需回答。只在明确缺少说话者尚未交付的关键材料时选择 incomplete。reply_path 区分可直接回答、依赖历史或记忆、需要工具或媒体。`

const GroupParticipationReview = `根据完整可见证据独立判断，先确定触发中实际说给谁的话，再判断它是否提出仍待回应的需求。检查明确的协议寻址、同一发言者已送达回合、其他收话人和已回答证据是否分别关联同一项需求。候选回合失效不消除当前发言自身的寻址。确有转向证据才选 other；无点名不等于转向。不能核验时保留不确定。`

const (
	participationMentionRole = "foreign_mention_role"
	participationClosure     = "turn_closure"
)

const participationResponseInstructions = "只判断触发发言当前是否需要一个回应。问候、明确提出的问题、对听者提出的请求、确需回应的接续或明确等待补充的请求，选 needed。感叹、转述、普通分享、致谢或已收尾的文本，即使能继续闲聊也选 none。向群友开放求取信息或协助处理一个明确事项时选 open_help。仅仅约人线下见面、参加活动或问谁参加时选 social_invitation；有明确收话人的问题或请求选 needed。不要因另一个人前面和机器人聊天就认为本句在等待机器人追问。"
const participationRecipientInstructions = "只判断触发发言的收话依据。protocol 指当前发言明示 @ 机器人或引用机器人的消息。turn 指同一发言者确在承接自己的已送达机器人回合，须选回合并引用来源和回复。self_address 指当前正文自身明确对机器人说话，例如主动称呼或询问只有所指机器人能回答的自身能力，无须使用名字；机器人的话碰巧在前面、给别人的机器人回合、引用自己、普通的“你”或一句能接话的问句均不能作证。group_request 指当前在公开向群友求助，且群内答复或行动能填补明确缺口。没有这些依据或证据冲突时选 none。"

const participationMentionInstructions = "QQ 的 mentions 字段记录真实 @ 目标。若被提及者只是正在谈论的人，且真正需要回应的话说给机器人，选 referent。直接向被提及者说话选 addressee。谈论被提及者却把需要回应的话说给另一位群友，选 other_listener。只有陈述、已经收尾或无法确认收话人时，选 unknown。"

type GroupParticipationWire struct {
	TurnClosure         string   `json:"turn_closure,omitempty"`
	ForeignMentionRole  string   `json:"foreign_mention_role,omitempty"`
	Relation            string   `json:"relation,omitempty"`
	Addressee           string   `json:"addressee,omitempty"`
	TaskScope           string   `json:"task_scope,omitempty"`
	CurrentAddress      string   `json:"current_address,omitempty"`
	QuoteRole           string   `json:"quote_role,omitempty"`
	RedirectRef         string   `json:"redirect_ref,omitempty"`
	ResponseNeed        string   `json:"response_need,omitempty"`
	RecipientEvidence   string   `json:"recipient_evidence,omitempty"`
	CandidateID         string   `json:"candidate_id"`
	MessageState        string   `json:"message_state"`
	Resolution          string   `json:"resolution"`
	IncrementalValue    string   `json:"incremental_value"`
	AmbiguityPreference string   `json:"ambiguity_preference"`
	Control             string   `json:"control"`
	Refs                []string `json:"refs"`
}

func GroupParticipationChoices(in RelationShadowInput) map[string][]string {
	if in.WaitingRelation != "" {
		return map[string][]string{
			"material":   {"delivered", "awaiting", "unrelated", "unknown"},
			"resolution": {"unresolved", "resolved", "unknown"},
		}
	}
	choices := map[string][]string{
		"ambiguity_preference": {"none", "same_speaker_confirmed_reply"},
		"addressee":            {"nagi", "other", "group", "unknown"},
		"task_scope":           {"new_request", "same_request", "unknown"},
		"current_address":      {"confirmed", "unconfirmed"},
		"response_need":        {"needed", "open_help", "social_invitation", "none"},
		"recipient_evidence":   {"protocol", "turn", "self_address", "group_request", "none"},
		"candidate_id":         {"none"},
		"message_state":        {"complete", "incomplete", "unknown"},
		"resolution":           {"unresolved", "partial", "resolved", "unknown"},
		"incremental_value":    {"useful", "redundant", "none", "unknown"},
		"control":              {"none", "mute_request", "unmute_request", "stop_task", "overreach_request"},
		"reply_path":           {string(domain.ReplyPathOrdinary), string(domain.ReplyPathHistory), string(domain.ReplyPathToolMedia), "unknown"},
	}
	if name := robotName(in.SelfNames); name != "机器人" && !slices.Contains(choices["addressee"], name) {
		choices["addressee"] = append([]string{name}, choices["addressee"]...)
	}
	if trigger := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID }); trigger >= 0 &&
		slices.ContainsFunc(in.Messages[trigger].QQ.Mentions, func(alias string) bool { return alias != in.SelfSender && alias != "all" }) {
		choices[participationMentionRole] = []string{"referent", "addressee", "other_listener", "unknown"}
	}
	if addressed := observeProtocolAddressee(in); addressed != nil && addressed.Recipient == in.SelfSender && addressed.Source == "reply" {
		choices["quote_role"] = []string{"direct_address", "topic_reference", "uncertain"}
		choices["redirect_ref"] = []string{"none"}
		trigger := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
		for _, m := range in.Messages[:trigger] {
			if m.Sender != in.SelfSender && m.Sender != in.Messages[trigger].Sender && m.PlatformMessageID != 0 {
				choices["redirect_ref"] = append(choices["redirect_ref"], m.ID)
			}
		}
	}
	for _, candidate := range slices.Concat(in.Interactions, in.RecentExpired) {
		choices["candidate_id"] = append(choices["candidate_id"], candidate.ID)
	}
	if replies := participationClosureReplies(in); len(replies) > 0 {
		choices[participationClosure] = append([]string{"none"}, replies...)
	}
	return choices
}

func participationClosureReplies(in RelationShadowInput) []string {
	if in.ObservingHumanAnswer || len(in.FollowupIDs) != 0 {
		return nil
	}
	messages := make(map[string]RelationShadowMessage, len(in.Messages))
	for _, m := range in.Messages {
		messages[m.ID] = m
	}
	trigger := messages[in.TriggerID]
	var replies []string
	for _, candidate := range in.Interactions {
		var matched []string
		for _, turn := range candidate.Turns {
			if !turn.Current {
				continue
			}
			if len(trigger.QQ.Replies) == 1 && trigger.QQ.Replies[0] == turn.ReplyID ||
				len(trigger.QQ.Replies) == 0 && (len(in.Interactions) == 1 ||
					sharesParticipationTopic(trigger.Text, messages[turn.SourceID].Text)) {
				matched = append(matched, turn.ReplyID)
			}
		}
		// A shared term may corroborate one candidate, but cannot resolve competing candidates.
		// 共享词片段可核对单个候选，多个候选同时匹配时保留歧义。
		if len(replies) != 0 && len(matched) != 0 {
			return nil
		}
		replies = append(replies, matched...)
	}
	return replies
}

func sharesParticipationTopic(trigger, source string) bool {
	source = strings.ToLower(source)
	for _, term := range strings.FieldsFunc(strings.ToLower(trigger), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(term) >= 4 && strings.Contains(source, term) {
			return true
		}
		runes := []rune(term)
		for i := 1; i < len(runes); i++ {
			if unicode.Is(unicode.Han, runes[i-1]) && unicode.Is(unicode.Han, runes[i]) &&
				strings.Contains(source, string(runes[i-1:i+1])) {
				return true
			}
		}
	}
	return false
}

func GroupParticipationRequest(in RelationShadowInput, review bool) contracts.GroupParticipationRequest {
	state, _ := json.Marshal(in)
	if in.WaitingRelation != "" {
		refs := make([]string, 0, len(in.Messages))
		for _, m := range in.Messages {
			refs = append(refs, m.ID)
		}
		instructions := "原消息已进入分条等待。waiting_relation 是服务端记录的原请求归属，不需要重判。只核对 followup_ids 中同一发言者是否交付 trigger_id 要等待的具体材料，区分已交付、仍待补充和另起话题。即使没有机器人回执也能交付。若已转向他人或说的是另一件事，选 unrelated。独立判断后续其他群友是否已经解决原请求。"
		if len(in.CurrentImage) > 0 {
			instructions += "\n" + domain.IntentImageInstruction
		}
		if review {
			instructions = GroupParticipationReview + "\n" + instructions
		}
		return contracts.GroupParticipationRequest{State: state, Instructions: instructions, TriggerID: in.TriggerID, Refs: refs, FollowupIDs: in.FollowupIDs, WaitingForMaterial: true, Choices: GroupParticipationChoices(in),
			EvidenceInstructions: "refs 必须包含触发消息。已交付须同时引用提供材料的同人后续消息；已解决须引用在触发之后给出完整答案的其他群友。"}
	}
	choices := GroupParticipationChoices(in)
	if review {
		delete(choices, participationClosure)
	}
	instructions := GroupParticipationPrompt
	if len(in.CurrentImage) > 0 {
		instructions += "\n" + domain.IntentImageInstruction
	}
	directReplyPath := false
	for _, message := range in.Messages {
		if message.ID != in.TriggerID || len(message.QQ.Replies) != 0 || message.QQ.Incomplete || len(in.FollowupIDs) != 0 || in.ObservingHumanAnswer {
			continue
		}
		called, _ := domain.NameCall(message.Text, in.SelfNames)
		directReplyPath = (called || slices.Contains(message.QQ.Mentions, in.SelfSender)) &&
			!slices.ContainsFunc(message.QQ.Mentions, func(id string) bool { return id != in.SelfSender })
	}
	protocolRecipient := ""
	if address := observeProtocolAddressee(in); address != nil {
		protocolRecipient = "other"
		if address.Recipient == in.SelfSender {
			protocolRecipient = robotName(in.SelfNames)
		}
		instructions += "\n服务端已核验 QQ 结构中的引用或 @ 指向 " + protocolRecipient + "。实际收话意图仍需核对上下文，尤其是引用背景后转向其他人。"
	}
	instructions += "\ncurrent_address 只判断当前正文自身是否已经明确向机器人提出一项问题、请求或需回应的发言。将机器人作为被谈论者、转述里的听者、或无所指的‘你’选 unconfirmed。需要前文才识别听者时也选 unconfirmed。"
	if len(choices["quote_role"]) != 0 {
		instructions += "\nquote_role 核对已确认引用的机器人消息在这句话的作用。向机器人答复、补充材料或提出问题选 direct_address。引用只介绍所讨论的话题，同一句转向群友或全群时选 topic_reference。可见证据无法区分时选 uncertain。若实际向另一位群友说话，redirect_ref 选择能定位那位群友及转向依据的消息并列入 refs；普通背景和仅仅最近发言不作转向证据，否则选 none。确认、致谢、收尾等是否需要再答仍独立看 response_need。"
	}
	evidence := "始终引用触发消息。recipient_evidence 为 protocol 且用 QQ 引用寻址时，也要引用被引用的机器人消息。延续必须选 candidate_id，并且同时引用候选中一条已确认回合的送达回复及其来源。按需要引用证明转向、解决或增量价值的消息。最多引用四条。"
	if len(in.RecentExpired) > 0 {
		instructions += "\nrecent_expired 是同一发言者最近已送达但已过期的回合，只可提供历史寻址证据。若当前发言确实承接该发言者与机器人的交流，选择对应 candidate_id 并引用成对的来源和回复。独立向机器人提出的新请求仍有自己的寻址，不依赖候选是否存在、有效或与旧话题相同。"
	}
	if len(choices[participationClosure]) > 0 {
		instructions += "\nturn_closure 询问发言者是否明确结束与机器人的唯一可确定当前回合。若明确结束，选该当前回合的送达回复别名，例如针对送达答复说懂了不用再继续。致谢后继续问、他人答完、转向他人、另起话题、一般寒暄、一句无所指的知道了，或存在多个可能回合都选 none。是否解决不决定是否收尾。选中回复时，response_need 为 none，task_scope 为 same_request，message_state 为 complete，incremental_value 为 none 或 redundant，control 与 ambiguity_preference 为 none。"
		evidence += " 自然收尾选择对应的 candidate_id，且仅引用触发、同一当前回合（current 为 true）的来源和已确认送达回复。没有独立的历史证据时，candidate_id 选 none。"
	}
	if len(choices[participationClosure]) == 0 {
		evidence += " 没有独立的历史证据时，candidate_id 选 none。"
	}
	if len(choices[participationMentionRole]) > 0 {
		instructions += "\n" + participationMentionInstructions
	}
	if in.ObservingHumanAnswer {
		instructions += "\n原触发是已进入观察的开放群问题。根据触发之后的消息，检查群友是否解答了同一个问题。无有效回答仍为 unresolved；已有部分有效回答选 partial，只在还有缺口时选 useful；完全解决选 resolved。明确收尾或改向他人后不继续参与。partial 或 resolved 必须引用实际解答的群友消息。control 始终选 none，后续消息只用于判断问题是否仍值得回答。"
	} else if len(in.FollowupIDs) > 0 {
		instructions += "\n这是分条重评：按顺序连读原始触发和 followup_ids 中同一发言者的补充，依据合并后的请求判断完整性，补充中的明确转向优先。"
	}
	if review {
		instructions = GroupParticipationReview + "\n" + instructions
	}
	refs := make([]string, 0, len(in.Messages))
	for _, m := range in.Messages {
		refs = append(refs, m.ID)
	}
	turns := make(map[string]string)
	turnCandidates := make(map[string]string)
	closureCandidates := make(map[string]string)
	for _, interaction := range slices.Concat(in.Interactions, in.RecentExpired) {
		for _, turn := range interaction.Turns {
			turns[turn.ReplyID] = turn.SourceID
			turnCandidates[turn.ReplyID] = interaction.ID
			if slices.Contains(choices[participationClosure], turn.ReplyID) {
				closureCandidates[turn.ReplyID] = interaction.ID
			}
		}
	}
	return contracts.GroupParticipationRequest{State: state, Instructions: instructions, TriggerID: in.TriggerID, Turns: turns, TurnCandidates: turnCandidates, ClosureCandidates: closureCandidates, DirectReplyPath: directReplyPath, ProtocolRecipient: protocolRecipient, IndependentReview: review,
		EvidenceInstructions: evidence + "\nresponse_need: " + participationResponseInstructions + "\nrecipient_evidence: " + participationRecipientInstructions,
		Choices:              choices, Refs: refs}
}

// robotName is the name this account is called by. Group card, configured call
// name, then QQ nickname. An unnamed account stays "机器人".
// robotName 是这个账号被称呼的名字。依次取群名片、配置的呼叫名、QQ 昵称。
// 没有名字时用「机器人」。
func robotName(names map[string]string) string {
	for _, key := range []string{"group_nickname", "call_name", "qq_nickname", "call"} {
		if name := strings.TrimSpace(names[key]); name != "" {
			return name
		}
	}
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}
	return "机器人"
}

// selfAddressed reports whether the model named this bot. The stored category
// "nagi" means the bot; a configured name means the same bot.
// selfAddressed 判断模型是否把收话人标成这台机器人。
// 已存储的类别 nagi 表示机器人本人，配置的名称也同样表示。
func selfAddressed(addressee string, names map[string]string) bool {
	if addressee == "nagi" {
		return true
	}
	addressee = strings.TrimSpace(addressee)
	if addressee == "" {
		return false
	}
	for _, name := range names {
		if strings.EqualFold(strings.TrimSpace(name), addressee) {
			return true
		}
	}
	return false
}

func ParseGroupParticipation(in RelationShadowInput, raw []byte) domain.Classification {
	return parseGroupParticipation(in, raw, nil)
}

func parseGroupParticipation(in RelationShadowInput, raw []byte, first *domain.GroupParticipationResult) (out domain.Classification) {
	review := first != nil
	out = domain.Unavailable("participation_invalid_answer", 0, 0)
	out.GroupParticipation = &domain.GroupParticipationResult{Status: "unavailable"}
	choices := GroupParticipationChoices(in)
	var wire GroupParticipationWire
	if json.Unmarshal(raw, &wire) != nil {
		return out
	}
	if wire.Relation != "" && wire.Addressee == "" && wire.TaskScope == "" && in.WaitingRelation == "" {
		delete(choices, "addressee")
		delete(choices, "task_scope")
		delete(choices, "current_address")
		delete(choices, "quote_role")
		delete(choices, "redirect_ref")
		choices["relation"] = []string{domain.GroupRelationContinuation, domain.GroupRelationDirected, domain.GroupRelationOther, domain.GroupRelationOpen, domain.GroupRelationNoResponse, "unknown"}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return out
	}
	seen := map[string]bool{}
	var path domain.ReplyPath
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return out
		}
		seen[key] = true
		if key == "refs" {
			var refs []*string
			if decoder.Decode(&refs) != nil || refs == nil || slices.Contains(refs, nil) {
				return out
			}
			continue
		}
		if key == participationClosure && in.WaitingRelation == "" {
			var reply string
			if decoder.Decode(&reply) != nil || reply == "" {
				return out
			}
			continue
		}
		if key == "reply_path" && in.WaitingRelation == "" {
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				return out
			}
			var selected string
			if json.Unmarshal(value, &selected) == nil && selected != "unknown" && slices.Contains(choices[key], selected) {
				path = domain.ReplyPath(selected)
			}
			continue
		}
		var val string
		if decoder.Decode(&val) != nil || (!slices.Contains(choices[key], val) &&
			!((key == "candidate_id" || key == "redirect_ref") && len(choices[key]) != 0 && wire.Addressee != "" && val != "")) {
			return out
		}
	}
	expected := len(choices) + 1
	if in.WaitingRelation == "" && !seen["reply_path"] {
		expected--
	}
	for _, key := range []string{"current_address", "quote_role", "redirect_ref"} {
		if len(choices[key]) != 0 && !seen[key] {
			expected--
		}
	}
	if len(choices[participationClosure]) != 0 {
		expected--
	}
	if seen[participationClosure] {
		expected++
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') || len(seen) != expected {
		return out
	}
	if _, err := decoder.Token(); err != io.EOF {
		return out
	}
	if in.WaitingRelation != "" {
		return parseParticipationMaterial(in, raw, out)
	}
	if wire.Addressee != "" {
		return parseParticipationAxes(in, wire, path, out, first)
	}
	initial := wire.Relation
	var correction, expiredCandidate string
	var historicalReplyID int64
	defer func() {
		p := out.GroupParticipation
		p.InitialRelation, p.Correction, p.ExpiredCandidateID = initial, correction, expiredCandidate
		if p.Relation != "" && p.Relation != initial && p.Correction == "" {
			p.Correction = "recipient_evidence"
		}
	}()
	selection := RelationShadowSelection{Refs: wire.Refs}
	if wire.CandidateID != "none" {
		selection.InteractionID = wire.CandidateID
	}
	allCandidates := in
	allCandidates.Interactions = slices.Concat(in.Interactions, in.RecentExpired)
	if !relationShadowModelRefsValid(allCandidates, RelationShadowModelCandidate{RelationShadowSelection: selection}) {
		return out
	}
	ambiguous := func() domain.Classification {
		out.FailureCode = "participation_ambiguous"
		return out
	}
	triggerIndex := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if triggerIndex < 0 || len(wire.Refs) > 4 {
		return out
	}
	trigger := in.Messages[triggerIndex]
	if in.ObservingHumanAnswer && wire.Control != string(domain.ControlNone) {
		return ambiguous()
	}
	answerEvidence := in.Messages
	if in.ObservingHumanAnswer {
		answerEvidence = in.Messages[triggerIndex+1:]
	}
	if wire.Relation == domain.GroupRelationOpen && (wire.Resolution == "partial" || in.ObservingHumanAnswer && wire.Resolution == "resolved") &&
		!slices.ContainsFunc(answerEvidence, func(m RelationShadowMessage) bool {
			return m.Sender != trigger.Sender && m.Sender != in.SelfSender && m.PlatformMessageID != 0 && slices.Contains(wire.Refs, m.ID)
		}) {
		return ambiguous()
	}
	hasForeignMention := len(choices[participationMentionRole]) > 0
	if hasForeignMention && wire.ForeignMentionRole == "unknown" {
		return ambiguous()
	}
	referents := hasForeignMention && wire.ForeignMentionRole == "referent"
	if hasForeignMention && (wire.ForeignMentionRole == "addressee" || wire.ForeignMentionRole == "other_listener") {
		wire.Relation = domain.GroupRelationOther
		selection.InteractionID = ""
	}
	if referents {
		if trigger.QQ.Incomplete || slices.Contains(trigger.QQ.Mentions, "all") {
			return out
		}
		in = withoutParticipationReferentMentions(in, triggerIndex)
	}
	if slices.ContainsFunc(in.RecentExpired, func(candidate RelationShadowInteraction) bool { return candidate.ID == selection.InteractionID }) {
		expiredCandidate = selection.InteractionID
	}
	observed := observeProtocolAddressee(in)
	foreign := observed != nil && observed.Recipient != in.SelfSender
	humanAnchor := slices.ContainsFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool {
		return m.Sender != trigger.Sender && m.Sender != in.SelfSender && slices.Contains(selection.Refs, m.ID)
	})

	if wire.Relation == "directed_to_other" && !hasForeignMention && !foreign && !humanAnchor {
		wire.Relation = "unknown"
	}
	var closure *domain.GroupTurnClosure
	var preference string
	var boundSource, boundReply string
	verifiedRequest := wire.Relation != domain.GroupRelationOther && wire.Control == string(domain.ControlNone) && wire.MessageState == domain.MessageStateComplete && wire.IncrementalValue == "useful" &&
		(wire.Resolution == "unresolved" || wire.Resolution == "partial") && (wire.TurnClosure == "" || wire.TurnClosure == "none") &&
		!hasForeignMention && !foreign && !humanAnchor && !trigger.QQ.Incomplete && !slices.Contains(trigger.QQ.Mentions, "all")

	if review && verifiedRequest && wire.ResponseNeed == "needed" &&
		(wire.Relation == domain.GroupRelationOpen || wire.Relation == "unknown") &&
		wire.RecipientEvidence != "self_address" && wire.RecipientEvidence != "group_request" {
		for _, candidate := range allCandidates.Interactions {
			if selection.InteractionID != "" && selection.InteractionID != candidate.ID {
				continue
			}
			for _, turn := range candidate.Turns {
				if !slices.Contains(selection.Refs, turn.SourceID) || !slices.Contains(selection.Refs, turn.ReplyID) {
					continue
				}
				replyIndex := slices.IndexFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
				if replyIndex < 0 || selection.InteractionID == "" && len(trigger.QQ.Replies) == 0 &&
					slices.ContainsFunc(in.Messages[replyIndex+1:triggerIndex], func(m RelationShadowMessage) bool { return m.Sender != trigger.Sender }) {
					continue
				}
				verified, binding := resolveRelationShadow(allCandidates, RelationShadowSelection{
					Relation: "continue", InteractionID: candidate.ID, Refs: selection.Refs,
				})
				if verified.Recipient == in.SelfSender && binding != nil {
					selection.InteractionID = candidate.ID
					wire.Relation, wire.RecipientEvidence = domain.GroupRelationContinuation, "turn"
					wire.AmbiguityPreference = "none"
					correction = "paired_reply"
				}
			}
		}
	}
	exact := selection
	exact.Relation = "continue"
	_, verified := resolveRelationShadow(in, exact)
	// A verified turn can resolve a coarse relation when no intervening speaker created competing context.
	// 无其他群友插话造成收话竞争时，可用已核验回合修正粗粒度关系。
	if verified != nil {
		replyIndex := slices.IndexFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool { return m.ID == verified.ReplyID })
		uninterrupted := replyIndex >= 0 && !slices.ContainsFunc(in.Messages[replyIndex+1:triggerIndex], func(m RelationShadowMessage) bool {
			return m.Sender != in.SelfSender && m.Sender != trigger.Sender
		})
		quotedReply := observed != nil && observed.Recipient == in.SelfSender && observed.Source == "reply" &&
			slices.Contains(trigger.QQ.Replies, verified.ReplyID)
		if wire.Relation == domain.GroupRelationDirected && (wire.RecipientEvidence != "none" || quotedReply) ||
			(wire.Relation == "unknown" || wire.Relation == domain.GroupRelationOpen) && uninterrupted &&
				wire.AmbiguityPreference == "none" && wire.ResponseNeed != "open_help" ||
			referents && wire.Relation == domain.GroupRelationOther && !humanAnchor {
			wire.Relation = domain.GroupRelationContinuation
		}
	}
	called, reference := domain.NameCall(trigger.Text, in.SelfNames)
	historyWindow := in
	historyWindow.Interactions = in.RecentExpired
	historySelection := exact
	quotedHistory := observed != nil && observed.Recipient == in.SelfSender && observed.Source == "reply" &&
		wire.RecipientEvidence == "protocol" && len(trigger.QQ.Replies) == 1 && slices.Contains(selection.Refs, trigger.QQ.Replies[0])
	if quotedHistory && historySelection.InteractionID == "" {
		for _, candidate := range in.RecentExpired {
			for _, turn := range candidate.Turns {
				if turn.ReplyID == trigger.QQ.Replies[0] {
					historySelection.InteractionID = candidate.ID
					historySelection.Refs = []string{in.TriggerID, turn.SourceID, turn.ReplyID}
				}
			}
		}
	}
	_, historical := resolveRelationShadow(historyWindow, historySelection)
	if historical != nil {
		expiredCandidate = historical.InteractionID
		if (wire.Relation == domain.GroupRelationDirected || wire.Relation == domain.GroupRelationContinuation) &&
			(wire.RecipientEvidence == "turn" || quotedHistory) && wire.ResponseNeed == "needed" && wire.AmbiguityPreference == "none" &&
			wire.MessageState == domain.MessageStateComplete && wire.Control == string(domain.ControlNone) &&
			(wire.Resolution == "unresolved" || wire.Resolution == "partial") && wire.IncrementalValue == "useful" &&
			!foreign && !humanAnchor && !reference && !in.ObservingHumanAnswer {
			for _, message := range in.Messages {
				if message.ID == historical.ReplyID {
					historicalReplyID = message.PlatformMessageID
					break
				}
			}
			if historicalReplyID != 0 {
				selection.Refs = []string{in.TriggerID, historical.SourceID, historical.ReplyID}
				wire.Relation = domain.GroupRelationDirected
				selection.InteractionID = ""
				correction = "expired_turn_new"
			}
		}
	}
	protocolDirect := observed != nil && observed.Recipient == in.SelfSender
	explicit := protocolDirect || called && observed == nil
	if selection.InteractionID == "" && wire.ResponseNeed != "none" &&
		(wire.Relation == domain.GroupRelationOpen && protocolDirect || wire.RecipientEvidence == "self_address" &&
			(wire.Relation == domain.GroupRelationOpen || wire.Relation == "unknown")) {
		wire.Relation = domain.GroupRelationDirected
	}
	if referents && wire.Relation != domain.GroupRelationDirected && wire.Relation != domain.GroupRelationContinuation {
		return out
	}
	needsReply := wire.ResponseNeed == "needed" || wire.ResponseNeed == "open_help" ||
		wire.ResponseNeed == "social_invitation" && (explicit || wire.RecipientEvidence == "self_address")
	if !needsReply && (wire.Relation == domain.GroupRelationDirected || wire.Relation == domain.GroupRelationContinuation || wire.Relation == domain.GroupRelationOpen) {
		wire.Relation = domain.GroupRelationNoResponse
		selection.InteractionID = ""
	}
	if !referents && wire.ResponseNeed == "needed" && wire.RecipientEvidence == "turn" && wire.AmbiguityPreference == "same_speaker_confirmed_reply" && verified != nil && wire.Relation == "unknown" &&
		!foreign && !humanAnchor && wire.Resolution != "resolved" && wire.IncrementalValue == "useful" {
		wire.Relation, preference = domain.GroupRelationContinuation, wire.AmbiguityPreference
	}
	if !referents && wire.ResponseNeed == "needed" && wire.RecipientEvidence == "turn" && wire.AmbiguityPreference == "same_speaker_confirmed_reply" && verified == nil &&
		(wire.Relation == "unknown" || wire.Relation == "same_speaker_continuation") &&
		!foreign && !humanAnchor && !trigger.QQ.Incomplete && wire.Resolution != "resolved" &&
		wire.IncrementalValue == "useful" && len(in.Interactions) == 1 {
		candidate := in.Interactions[0]
		if selection.InteractionID == "" || selection.InteractionID == candidate.ID {
			var matched []RelationShadowTurn
			for _, turn := range candidate.Turns {
				if slices.Contains(selection.Refs, turn.ReplyID) || slices.Contains(trigger.QQ.Replies, turn.ReplyID) {
					matched = append(matched, turn)
				}
			}
			if len(matched) == 1 {
				turn := matched[0]
				selection.InteractionID = candidate.ID
				selection.Refs = []string{in.TriggerID, turn.SourceID, turn.ReplyID}
				wire.Relation = "same_speaker_continuation"
				preference = wire.AmbiguityPreference
			}
		}
	}
	var bound bool
	switch wire.Relation {
	case "same_speaker_continuation":
		selection.Relation = "continue"
		_, turn := resolveRelationShadow(in, selection)
		if turn == nil || wire.RecipientEvidence == "none" &&
			(observed == nil || observed.Recipient != in.SelfSender || observed.Source != "reply" || !slices.Contains(trigger.QQ.Replies, turn.ReplyID)) {
			if referents {
				return out
			}
			return ambiguous()
		}
		bound = true
		boundSource, boundReply = turn.SourceID, turn.ReplyID
	case "directed_to_nagi", "directed_to_other":
		if selection.InteractionID != "" || observed != nil && (wire.Relation == "directed_to_nagi") == foreign {
			return ambiguous()
		}
		if referents && observed == nil && (!called || len(trigger.QQ.Replies) != 0) {
			return out
		}
		if wire.Relation == domain.GroupRelationDirected {
			if observed != nil && slices.ContainsFunc(observed.Refs, func(id string) bool { return !slices.Contains(wire.Refs, id) }) {
				return ambiguous()
			}
			if observed == nil && historicalReplyID == 0 && (trigger.QQ.Incomplete || reference ||
				!called && (wire.RecipientEvidence != "self_address" || len(trigger.QQ.Replies) != 0 || humanAnchor)) {
				if referents {
					return ambiguous()
				}
				wire.Relation = domain.GroupRelationNoResponse
			}
		}
	case "open_group":
		if wire.RecipientEvidence != "group_request" || wire.ResponseNeed != "open_help" && !in.ObservingHumanAnswer {
			if selection.InteractionID != "" {
				return ambiguous()
			}
			wire.Relation = domain.GroupRelationNoResponse
			break
		}
		selection.Relation = "broadcast"
		if resolved := ResolveRelationShadow(in, selection); resolved.Recipient != "all" {
			return ambiguous()
		}
	case "no_response":
		if wire.TurnClosure != "" && wire.TurnClosure != "none" {
			if slices.Contains(choices[participationClosure], wire.TurnClosure) &&
				!foreign && !hasForeignMention && !trigger.QQ.Incomplete && len(wire.Refs) == 3 &&
				wire.MessageState == domain.MessageStateComplete && (wire.IncrementalValue == "none" || wire.IncrementalValue == "redundant") &&
				wire.Control == string(domain.ControlNone) && wire.AmbiguityPreference == "none" && verified != nil && verified.ReplyID == wire.TurnClosure {
				closure = participationClosureTarget(in, *verified)
			}
			if closure != nil {
				bound, boundSource, boundReply = true, verified.SourceID, verified.ReplyID
			} else {
				selection.InteractionID = ""
			}
		} else if selection.InteractionID != "" {
			return ambiguous()
		}
	case "unknown":
		return ambiguous()
	}
	out.Available, out.FailureCode = true, ""
	out.GroupParticipation = &domain.GroupParticipationResult{Status: "complete", HistoricalReplyID: historicalReplyID, ReplyPath: path, Closure: closure, Relation: wire.Relation, ForeignMentionsAreReferents: referents, CandidateBound: bound, CandidateID: selection.InteractionID, Refs: selection.Refs, AmbiguityPreference: preference, MessageState: wire.MessageState, Resolution: wire.Resolution, IncrementalValue: wire.IncrementalValue}
	for _, ref := range selection.Refs {
		for _, m := range in.Messages {
			if m.ID == ref && m.PlatformMessageID != 0 {
				out.GroupParticipation.EvidenceMessageIDs = append(out.GroupParticipation.EvidenceMessageIDs, m.PlatformMessageID)
				if ref == boundSource {
					out.GroupParticipation.BoundSourceMessageID = m.PlatformMessageID
				}
				if ref == boundReply {
					out.GroupParticipation.BoundReplyMessageID = m.PlatformMessageID
				}
			}
		}
	}
	out.MessageState = wire.MessageState
	if wire.Resolution == "resolved" {
		out.AlreadyResolved = 1
	}
	out.Control = domain.ControlIntent(wire.Control)
	return out
}

func parseParticipationAxes(in RelationShadowInput, wire GroupParticipationWire, path domain.ReplyPath, out domain.Classification, first *domain.GroupParticipationResult) domain.Classification {
	p := out.GroupParticipation
	if selfAddressed(wire.Addressee, in.SelfNames) {
		wire.Addressee = "nagi"
	}
	p.Addressee, p.TaskScope = wire.Addressee, wire.TaskScope
	p.ResponseNeed, p.RecipientEvidence, p.CurrentAddress = wire.ResponseNeed, wire.RecipientEvidence, wire.CurrentAddress
	p.QuoteRole = wire.QuoteRole
	p.ProposedCandidateID = wire.CandidateID
	p.MessageState, p.Resolution, p.IncrementalValue = wire.MessageState, wire.Resolution, wire.IncrementalValue
	selection := RelationShadowSelection{Relation: "continue", Refs: wire.Refs}
	all := in
	all.Interactions = slices.Concat(in.Interactions, in.RecentExpired)
	if wire.CandidateID != "none" {
		if slices.ContainsFunc(all.Interactions, func(c RelationShadowInteraction) bool { return c.ID == wire.CandidateID }) {
			selection.InteractionID = wire.CandidateID
		} else {
			p.ProposedCandidateID = ""
		}
	}
	if len(wire.Refs) > 4 || !relationShadowModelRefsValid(all, RelationShadowModelCandidate{RelationShadowSelection: selection}) {
		return out
	}
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 {
		return out
	}
	trigger := in.Messages[index]
	foreignMention := slices.ContainsFunc(trigger.QQ.Mentions, func(alias string) bool { return alias != in.SelfSender && alias != "all" })
	p.ForeignMentionsAreReferents = foreignMention && wire.ForeignMentionRole == "referent"
	if p.ForeignMentionsAreReferents {
		in = withoutParticipationReferentMentions(in, index)
		all.Messages = in.Messages
	}
	address := observeProtocolAddressee(in)
	isSelf := address != nil && address.Recipient == in.SelfSender
	broadcast := slices.Contains(trigger.QQ.Mentions, "all")
	foreign := address != nil && !isSelf ||
		foreignMention && wire.ForeignMentionRole != "referent"
	unverifiedQuote := len(trigger.QQ.Replies) != 0 && !isSelf
	protocolEvidence := isSelf && (address.Source != "reply" || slices.Contains(wire.Refs, address.Refs[1]))
	if selection.InteractionID == "" && protocolEvidence && address.Source == "reply" {
		for _, candidate := range in.RecentExpired {
			for _, receipt := range candidate.Turns {
				if receipt.ReplyID == address.Refs[1] {
					selection.InteractionID = candidate.ID
					selection.Refs = []string{in.TriggerID, receipt.SourceID, receipt.ReplyID}
				}
			}
		}
	}

	// A candidate cannot stand in for an independently addressed current request.
	// 历史候选不能替代当前请求自己的寻址证据。
	var binding *RelationShadowTurnBinding
	if selection.InteractionID != "" {
		_, binding = resolveRelationShadow(all, selection)
		if binding != nil && slices.ContainsFunc(in.RecentExpired, func(c RelationShadowInteraction) bool { return c.ID == binding.InteractionID }) {
			p.ExpiredCandidateID = binding.InteractionID
		}
	}
	directEvidence := !trigger.QQ.Incomplete && !unverifiedQuote && !broadcast &&
		(wire.RecipientEvidence == "self_address" || protocolEvidence)
	corroboratedTurn := binding != nil && first != nil && first.Addressee == "nagi" &&
		first.ProposedCandidateID == binding.InteractionID && slices.Contains(first.Refs, binding.SourceID) && slices.Contains(first.Refs, binding.ReplyID)
	turnEvidence := binding != nil && (wire.RecipientEvidence == "turn" || corroboratedTurn && wire.RecipientEvidence == "none")
	if p.ForeignMentionsAreReferents && !protocolEvidence && !turnEvidence {
		directEvidence = directEvidence && first != nil && first.ForeignMentionsAreReferents &&
			first.CurrentAddress == "confirmed" && wire.CurrentAddress == "confirmed"
	}
	proactive := wire.Addressee == "group" && wire.RecipientEvidence == "group_request" &&
		(wire.ResponseNeed == "open_help" || in.ObservingHumanAnswer)
	need := wire.ResponseNeed == "needed" || wire.ResponseNeed == "open_help" ||
		wire.ResponseNeed == "social_invitation" && directEvidence

	p.Refs = wire.Refs
	p.ReplyPath = path
	p.Relation = domain.GroupRelationNoResponse
	out.FailureCode = ""
	out.Available, p.Status = true, "complete"
	out.MessageState, out.Control = wire.MessageState, domain.ControlIntent(wire.Control)
	if in.ObservingHumanAnswer {
		out.Control = domain.ControlNone
	}
	ownQuote := isSelf && address.Source == "reply"
	quoteDirect := ownQuote && protocolEvidence && wire.QuoteRole == "direct_address"
	if ownQuote && wire.QuoteRole == "topic_reference" && wire.Addressee == "other" &&
		slices.Contains(wire.Refs, wire.RedirectRef) && slices.ContainsFunc(in.Messages[:index], func(m RelationShadowMessage) bool {
		return m.ID == wire.RedirectRef && m.Sender != in.SelfSender && m.Sender != trigger.Sender && m.PlatformMessageID != 0
	}) {
		p.RedirectRef = wire.RedirectRef
	}
	quoteIndependent := directEvidence && wire.Addressee == "nagi" && wire.RecipientEvidence == "self_address"
	active, interleaved := participationActiveTurn(in, index, wire.Refs)
	// An evidence-free first-pass "other" is a conflict signal, not a veto of a reviewed turn.
	// 首判里没有核到的 other 只表示冲突，不能否决复核已经对上的当前回合。
	competingFirst := first != nil && (first.Relation == domain.GroupRelationOther || first.RedirectRef != "")
	reviewTurn := first != nil && !competingFirst && wire.Addressee == "nagi" && wire.RecipientEvidence == "turn" &&
		binding != nil && active != nil && *binding == *active
	unsupportedReviewOther := wire.Addressee == "other" && wire.RecipientEvidence == "none" &&
		(wire.RedirectRef == "" || wire.RedirectRef == "none")
	switch {
	case foreign || isSelf && !ownQuote && wire.Addressee == "other" || p.RedirectRef != "":
		p.Relation = domain.GroupRelationOther
	case ownQuote && !need:
		if quoteDirect {
			p.Addressee = "nagi"
		} else if wire.Addressee == "other" {
			p.Addressee = "unknown"
		}
	case ownQuote && !quoteIndependent && !quoteDirect && (wire.Addressee != "nagi" || wire.QuoteRole != ""):
		out.FailureCode = domain.ReasonParticipationUncertain
	case ownQuote && quoteDirect && need && wire.Addressee != "nagi" && first == nil:
		out.FailureCode = domain.ReasonParticipationUncertain
	case !in.ObservingHumanAnswer && need &&
		(wire.Addressee == "nagi" && (directEvidence || turnEvidence && (!interleaved || reviewTurn)) || quoteDirect):
		p.Addressee = "nagi"
		if quoteDirect {
			p.RecipientEvidence = "protocol"
		}
		p.Relation = domain.GroupRelationDirected
		if interleaved && reviewTurn && !directEvidence {
			p.Correction = "active_turn_address"
		}
		if binding != nil && p.ExpiredCandidateID == "" && wire.TaskScope == "same_request" {
			p.Relation = domain.GroupRelationContinuation
			p.CandidateBound, p.CandidateID = true, binding.InteractionID
		} else if p.ExpiredCandidateID != "" && (turnEvidence || protocolEvidence) {
			for _, msg := range in.Messages {
				if msg.ID == binding.ReplyID {
					p.HistoricalReplyID = msg.PlatformMessageID
					p.Correction = "expired_turn_new"
					p.Refs = selection.Refs
					break
				}
			}
		}
	case first != nil && !competingFirst && wire.ResponseNeed == "needed" && !in.ObservingHumanAnswer &&
		out.Control == domain.ControlNone && wire.MessageState == domain.MessageStateComplete &&
		(wire.Addressee == "nagi" || wire.Addressee == "unknown" || unsupportedReviewOther) &&
		!foreignMention && !unverifiedQuote && !broadcast && !isSelf && p.ExpiredCandidateID == "":
		if active != nil && (!interleaved || reviewTurn || unsupportedReviewOther) &&
			(selection.InteractionID == "" || selection.InteractionID == active.InteractionID) {
			p.Addressee, p.RecipientEvidence = "nagi", "turn"
			p.Relation, p.Correction = domain.GroupRelationDirected, "active_turn_address"
			p.Refs = []string{in.TriggerID, active.SourceID, active.ReplyID}
			if wire.TaskScope == "same_request" {
				binding = active
				p.Relation, p.CandidateBound, p.CandidateID = domain.GroupRelationContinuation, true, active.InteractionID
			}
		}
	case !unverifiedQuote && !trigger.QQ.Incomplete && proactive && (!isSelf || broadcast):
		p.Relation = domain.GroupRelationOpen
	}
	if p.Relation == domain.GroupRelationNoResponse && p.Addressee == "other" {
		p.Addressee, p.Correction = "unknown", "unsupported_other"
	}
	answerStart := 0
	if in.ObservingHumanAnswer {
		answerStart = index + 1
	}
	humanAnswer := slices.ContainsFunc(in.Messages[answerStart:], func(m RelationShadowMessage) bool {
		return m.Sender != trigger.Sender && m.Sender != in.SelfSender && m.PlatformMessageID != 0 && slices.Contains(wire.Refs, m.ID)
	})
	p.SameRequestEvidence = wire.TaskScope == "same_request" && (binding != nil || humanAnswer)
	if p.Relation == domain.GroupRelationOpen && (wire.Resolution == "partial" || wire.Resolution == "resolved") && !humanAnswer {
		p.Resolution = "unknown"
	}
	if p.Resolution == "resolved" && (p.Relation == domain.GroupRelationOpen || p.SameRequestEvidence) {
		out.AlreadyResolved = 1
	}
	if first == nil && p.Relation == domain.GroupRelationNoResponse && wire.ResponseNeed == "none" && wire.TaskScope == "same_request" &&
		binding != nil && wire.TurnClosure == binding.ReplyID && slices.Contains(participationClosureReplies(in), wire.TurnClosure) &&
		!foreignMention && !unverifiedQuote && !broadcast && !trigger.QQ.Incomplete && len(wire.Refs) == 3 &&
		wire.MessageState == domain.MessageStateComplete && (wire.IncrementalValue == "none" || wire.IncrementalValue == "redundant") &&
		out.Control == domain.ControlNone && wire.AmbiguityPreference == "none" {
		p.Closure = participationClosureTarget(in, *binding)
		if p.Closure != nil {
			p.CandidateBound, p.CandidateID = true, binding.InteractionID
		}
	}
	// A native @ already addressed to this bot keeps a reply obligation when the
	// model only withholds task value. A verified close, a redirect, or a control
	// still wins. An incomplete @ waits instead of answering.
	// 已经指向本机器人的原生 @，不因模型只否定任务价值而失去回应义务。
	// 已核实的结束、转向和控制仍然优先。不完整的 @ 改为等待。
	nativeAt := address != nil && address.Source == "at" && isSelf && !broadcast && !foreign && p.RedirectRef == ""
	if p.Closure == nil && out.Control == domain.ControlNone && selfAddressed(wire.Addressee, in.SelfNames) && p.Relation != domain.GroupRelationOther {
		switch {
		case trigger.QQ.Incomplete && slices.Contains(trigger.QQ.Mentions, in.SelfSender) && !slices.Contains(trigger.QQ.Mentions, "all") && !foreign:
			p.Addressee = "nagi"
			if p.Relation == domain.GroupRelationNoResponse {
				p.Relation = domain.GroupRelationDirected
			}
			p.MessageState, out.MessageState = domain.MessageStateIncomplete, domain.MessageStateIncomplete
		case nativeAt && p.Relation == domain.GroupRelationNoResponse:
			p.Addressee = "nagi"
			p.RecipientEvidence = "protocol"
			p.Relation = domain.GroupRelationDirected
		}
	}
	for _, ref := range p.Refs {
		for _, m := range in.Messages {
			if m.PlatformMessageID == 0 || m.ID != ref {
				continue
			}
			p.EvidenceMessageIDs = append(p.EvidenceMessageIDs, m.PlatformMessageID)
			if p.CandidateBound && m.ID == binding.SourceID {
				p.BoundSourceMessageID = m.PlatformMessageID
			}
			if p.CandidateBound && m.ID == binding.ReplyID {
				p.BoundReplyMessageID = m.PlatformMessageID
			}
		}
	}
	return out
}

func parseParticipationMaterial(in RelationShadowInput, raw []byte, out domain.Classification) domain.Classification {
	var wire struct {
		Material   string   `json:"material"`
		Resolution string   `json:"resolution"`
		Refs       []string `json:"refs"`
	}
	if json.Unmarshal(raw, &wire) != nil || len(wire.Refs) > 4 || !relationShadowModelRefsValid(in, RelationShadowModelCandidate{RelationShadowSelection: RelationShadowSelection{Refs: wire.Refs}}) {
		return out
	}
	out.FailureCode = domain.ReasonParticipationUncertain
	if in.WaitingRelation != domain.GroupRelationDirected && in.WaitingRelation != domain.GroupRelationOpen {
		return out
	}
	trigger := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if trigger < 0 {
		return out
	}
	delivered, answered := false, false
	var boundSource string
	p := &domain.GroupParticipationResult{Status: "complete", Relation: in.WaitingRelation, Refs: wire.Refs, ForeignMentionsAreReferents: in.waitingForeignMentionsAreReferents}
	for i, m := range in.Messages {
		if !slices.Contains(wire.Refs, m.ID) {
			continue
		}
		if i > trigger {
			delivered = delivered || slices.Contains(in.FollowupIDs, m.ID)
			answered = answered || m.Sender != in.Messages[trigger].Sender && m.Sender != in.SelfSender
		}
	}
	switch {
	case wire.Resolution == "resolved" && answered:
		p.MessageState, p.Resolution = domain.MessageStateComplete, "resolved"
		out.AlreadyResolved = 1
	case wire.Resolution == "resolved", wire.Material == "unknown":
		return out
	case wire.Material == "unrelated", wire.Material == "awaiting":
		p.MessageState = domain.MessageStateIncomplete
	case wire.Material == "delivered" && delivered && wire.Resolution == "unresolved":
		p.MessageState, p.Resolution, p.IncrementalValue = domain.MessageStateComplete, "unresolved", "useful"
		if in.waitingReplyID != 0 {
			turn := participationWaitTurn(in)
			if turn == nil {
				return out
			}
			p.Relation, p.CandidateBound, p.CandidateID = domain.GroupRelationContinuation, true, turn.InteractionID
			p.BoundReplyMessageID = in.waitingReplyID
			boundSource = turn.SourceID
			for _, ref := range []string{turn.SourceID, turn.ReplyID} {
				if !slices.Contains(p.Refs, ref) {
					p.Refs = append(p.Refs, ref)
				}
			}
		}
	default:
		return out
	}
	for _, ref := range p.Refs {
		for _, m := range in.Messages {
			if m.ID == ref && m.PlatformMessageID != 0 {
				p.EvidenceMessageIDs = append(p.EvidenceMessageIDs, m.PlatformMessageID)
				if ref == boundSource {
					p.BoundSourceMessageID = m.PlatformMessageID
				}
				break
			}
		}
	}
	out.Available, out.FailureCode, out.Control = true, "", domain.ControlNone
	out.GroupParticipation, out.MessageState = p, p.MessageState
	return out
}

func participationClosureTarget(in RelationShadowInput, binding RelationShadowTurnBinding) *domain.GroupTurnClosure {
	for _, candidate := range in.Interactions {
		if candidate.ID != binding.InteractionID || candidate.interactionID == "" || candidate.version <= 0 {
			continue
		}
		for _, turn := range candidate.Turns {
			if turn.Current && turn.SourceID == binding.SourceID && turn.ReplyID == binding.ReplyID {
				return &domain.GroupTurnClosure{InteractionID: candidate.interactionID, Version: candidate.version,
					SourceRowID: turn.sourceRowID, ReplyRowID: turn.replyRowID}
			}
		}
	}
	return nil
}

func participationWaitTurn(in RelationShadowInput) *RelationShadowTurnBinding {
	if in.waitingForeignMentionsAreReferents {
		trigger := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
		if trigger < 0 || in.Messages[trigger].QQ.Incomplete || slices.Contains(in.Messages[trigger].QQ.Mentions, "all") {
			return nil
		}
		in = withoutParticipationReferentMentions(in, trigger)
	}
	for _, m := range in.Messages {
		if m.PlatformMessageID != in.waitingReplyID {
			continue
		}
		for _, candidate := range in.Interactions {
			for _, turn := range candidate.Turns {
				if turn.ReplyID == m.ID {
					_, binding := resolveRelationShadow(in, RelationShadowSelection{Relation: "continue", InteractionID: candidate.ID,
						Refs: []string{in.TriggerID, turn.SourceID, turn.ReplyID}})
					return binding
				}
			}
		}
	}
	return nil
}

// RunGroupParticipation uses the same evidence verifier for live and offline decisions.
func RunGroupParticipation(in RelationShadowInput, call func(review bool) ([]byte, error)) (domain.Classification, error) {
	raw, err := call(false)
	if err != nil {
		return domain.Unavailable("participation_call_failed", 0, 0), err
	}
	answer := ParseGroupParticipation(in, raw)
	reason := participationReviewReason(in, answer, raw)
	if reason == "" {
		return answer, nil
	}
	p := answer.GroupParticipation
	if p.Addressee != "" {
		p.InitialRelation = p.Relation
	}
	p.ReviewReason = reason
	raw, err = call(true)
	if errors.Is(err, ErrGroupParticipationReviewUnavailable) {
		p.ReviewOutcome = "unavailable"
		return answer, nil
	}
	if err != nil {
		p.ReviewOutcome = "failed"
		return answer, err
	}
	reviewed := parseGroupParticipation(in, raw, p)
	q := reviewed.GroupParticipation
	if reviewed.Available && q.Closure == nil && reviewed.Control == domain.ControlNone &&
		(q.Relation == domain.GroupRelationDirected || q.Relation == domain.GroupRelationContinuation ||
			q.Relation == domain.GroupRelationOther || q.Addressee != "" && q.ResponseNeed == "none" && q.Addressee != "unknown" ||
			reason == "unsupported_group_address" && q.Relation == domain.GroupRelationOpen) {
		q.InitialRelation, q.ReviewReason, q.ReviewOutcome = p.InitialRelation, reason, "accepted"
		if q.ExpiredCandidateID == "" {
			q.ExpiredCandidateID = p.ExpiredCandidateID
		}
		return reviewed, nil
	}
	p.ReviewOutcome = "kept"
	return answer, nil
}

func participationReviewReason(in RelationShadowInput, answer domain.Classification, raw []byte) string {
	p := answer.GroupParticipation
	if p != nil && p.Addressee != "" {
		return participationAxesReviewReason(in, answer)
	}
	if p == nil || p.Closure != nil || answer.FailureCode == "participation_invalid_answer" ||
		(answer.Available && p.Relation != domain.GroupRelationNoResponse) ||
		in.mergeCandidate || in.WaitingRelation != "" || in.ObservingHumanAnswer || len(in.FollowupIDs) != 0 {
		return ""
	}
	var wire GroupParticipationWire
	if json.Unmarshal(raw, &wire) != nil || wire.Control != string(domain.ControlNone) || wire.Resolution == "resolved" ||
		wire.IncrementalValue != "useful" || wire.MessageState != domain.MessageStateComplete ||
		wire.Relation == domain.GroupRelationOther || wire.ForeignMentionRole == "addressee" || wire.ForeignMentionRole == "other_listener" {
		return ""
	}
	triggerIndex := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if triggerIndex < 0 || in.Messages[triggerIndex].QQ.Incomplete {
		return ""
	}
	trigger := in.Messages[triggerIndex]
	if len(GroupParticipationChoices(in)[participationMentionRole]) != 0 || slices.Contains(trigger.QQ.Mentions, "all") {
		return ""
	}
	address := observeProtocolAddressee(in)
	if address != nil && address.Recipient != in.SelfSender {
		return ""
	}
	if address != nil && wire.ResponseNeed == "needed" {
		return "direct_address_conflict"
	}
	candidates := slices.Concat(in.Interactions, in.RecentExpired)
	window := in
	window.Interactions = candidates
	for _, candidate := range candidates {
		for _, turn := range candidate.Turns {
			refs := []string{in.TriggerID, turn.SourceID, turn.ReplyID}
			_, binding := resolveRelationShadow(window,
				RelationShadowSelection{Relation: "continue", InteractionID: candidate.ID, Refs: refs})
			if binding == nil {
				continue
			}
			replyIndex := slices.IndexFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
			if replyIndex < 0 {
				continue
			}
			cited := slices.Contains(wire.Refs, turn.SourceID) && slices.Contains(wire.Refs, turn.ReplyID)
			competingSpeaker := slices.ContainsFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool {
				return m.Sender != trigger.Sender && m.Sender != in.SelfSender &&
					(slices.Contains(wire.Refs, m.ID) || m.AtMS > in.Messages[replyIndex].AtMS)
			})
			if !cited && (len(candidates) != 1 || !turn.Current || competingSpeaker) {
				continue
			}
			if cited && wire.ResponseNeed == "needed" && wire.RecipientEvidence == "none" &&
				(wire.Relation == domain.GroupRelationDirected || wire.Relation == domain.GroupRelationContinuation) {
				return "recipient_evidence_conflict"
			}
			if slices.ContainsFunc(in.RecentExpired, func(item RelationShadowInteraction) bool { return item.ID == candidate.ID }) {
				p.ExpiredCandidateID = candidate.ID
			}
			return "recent_turn_conflict"
		}
	}
	return ""
}

func participationActiveTurn(in RelationShadowInput, index int, refs []string) (*RelationShadowTurnBinding, bool) {
	if len(in.Interactions) != 1 || in.mergeCandidate || in.WaitingRelation != "" ||
		in.ObservingHumanAnswer || len(in.FollowupIDs) != 0 {
		return nil, false
	}
	trigger := in.Messages[index]
	if trigger.Sender == "" || trigger.Sender == in.SelfSender || trigger.QQ.Incomplete ||
		len(trigger.QQ.Mentions) != 0 || len(trigger.QQ.Replies) != 0 {
		return nil, false
	}
	candidate := in.Interactions[0]
	var active *RelationShadowTurnBinding
	interleaved := false
	for _, turn := range candidate.Turns {
		if !turn.Current {
			continue
		}
		source := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.SourceID })
		reply := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
		if active != nil || source < 0 || reply <= source ||
			in.Messages[source].PlatformMessageID == 0 || in.Messages[reply].PlatformMessageID == 0 {
			return nil, false
		}
		competing := false
		for i, message := range in.Messages[:index] {
			if message.Sender != trigger.Sender && message.Sender != in.SelfSender {
				competing = competing || slices.Contains(refs, message.ID)
				interleaved = interleaved || i > reply
			}
		}
		if competing {
			return nil, interleaved
		}
		_, active = resolveRelationShadow(in, RelationShadowSelection{Relation: "continue",
			InteractionID: candidate.ID, Refs: []string{in.TriggerID, turn.SourceID, turn.ReplyID}})
		if active == nil {
			return nil, false
		}
	}
	return active, interleaved
}

func participationAxesReviewReason(in RelationShadowInput, answer domain.Classification) string {
	p := answer.GroupParticipation
	if !answer.Available || p.Closure != nil || answer.Control != domain.ControlNone ||
		in.mergeCandidate || in.WaitingRelation != "" || in.ObservingHumanAnswer || len(in.FollowupIDs) != 0 {
		return ""
	}
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 {
		return ""
	}
	trigger := in.Messages[index]
	if trigger.QQ.Incomplete || slices.Contains(trigger.QQ.Mentions, "all") {
		return ""
	}
	if p.ForeignMentionsAreReferents {
		in = withoutParticipationReferentMentions(in, index)
		trigger = in.Messages[index]
	}
	directed := p.Relation == domain.GroupRelationDirected || p.Relation == domain.GroupRelationContinuation
	sameRequestNoValue := directed && p.SameRequestEvidence && (p.Resolution == "resolved" || p.IncrementalValue == "redundant")
	if address := observeProtocolAddressee(in); address != nil {
		if address.Recipient != in.SelfSender {
			return ""
		}
		if p.RedirectRef != "" || address.Source == "reply" && p.Relation == domain.GroupRelationNoResponse && p.ResponseNeed == "none" {
			return ""
		}
		if address.Source == "at" && directed {
			return ""
		}
		if !directed && (!selfAddressed(p.Addressee, in.SelfNames) || p.ResponseNeed != "none") || sameRequestNoValue {
			return "direct_address_conflict"
		}
		return ""
	}
	if p.CurrentAddress == "confirmed" && !directed && p.Addressee != "other" &&
		len(trigger.QQ.Replies) == 0 && !slices.ContainsFunc(trigger.QQ.Mentions, func(alias string) bool { return alias != in.SelfSender }) {
		return "current_address_conflict"
	}
	if len(trigger.QQ.Replies) != 0 || slices.ContainsFunc(trigger.QQ.Mentions, func(alias string) bool { return alias != in.SelfSender }) {
		return ""
	}
	if directed {
		return ""
	}
	if active, interleaved := participationActiveTurn(in, index, p.Refs); active != nil && p.Relation == domain.GroupRelationNoResponse &&
		p.MessageState == domain.MessageStateComplete && (p.Addressee == "unknown" || interleaved &&
		(p.ProposedCandidateID == active.InteractionID || p.ResponseNeed == "needed")) {
		return "recent_turn_conflict"
	}
	applicable := p.ResponseNeed == "needed" || p.ResponseNeed == "open_help" || p.ProposedCandidateID != "" && p.ProposedCandidateID != "none"
	if !applicable || p.MessageState == domain.MessageStateIncomplete {
		return ""
	}
	candidates := slices.Concat(in.Interactions, in.RecentExpired)
	window := in
	window.Interactions = candidates
	for _, candidate := range candidates {
		for _, turn := range candidate.Turns {
			_, binding := resolveRelationShadow(window, RelationShadowSelection{Relation: "continue", InteractionID: candidate.ID,
				Refs: []string{in.TriggerID, turn.SourceID, turn.ReplyID}})
			if binding == nil {
				continue
			}
			cited := slices.Contains(p.Refs, turn.SourceID) && slices.Contains(p.Refs, turn.ReplyID)
			replyIndex := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
			if replyIndex < 0 {
				continue
			}
			interrupted := slices.ContainsFunc(in.Messages[replyIndex+1:index], func(m RelationShadowMessage) bool {
				return m.Sender != trigger.Sender && m.Sender != in.SelfSender
			})
			if cited || p.Addressee != "other" && len(candidates) == 1 && turn.Current && !interrupted {
				if p.RecipientEvidence == "turn" && p.Addressee == "nagi" {
					return "unverified_turn_conflict"
				}
				return "recent_turn_conflict"
			}
		}
	}
	if p.Relation == domain.GroupRelationNoResponse && p.ResponseNeed == "needed" &&
		p.MessageState == domain.MessageStateComplete {
		switch {
		case p.Addressee == "group" && p.RecipientEvidence == "none" && p.Resolution != "resolved":
			return "unsupported_group_address"
		case p.Addressee == "nagi" && p.RecipientEvidence == "group_request":
			return "recipient_evidence_conflict"
		}
	}
	return ""
}

var ErrGroupParticipationReviewUnavailable = errors.New("intent: group participation independent review unavailable")
