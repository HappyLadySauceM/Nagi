package domain

const SemanticV3Schema = "intent-semantic-v3"

// SemanticV3Input contains only the authorized, visible messages and request-local references.
// SemanticV3Input 仅包含本次获准可见的消息与请求内引用。
type SemanticV3Image struct {
	MIME    string
	Data    []byte
	Segment int
}

type SemanticV3Input struct {
	CurrentImages  []SemanticV3Image     `json:"-"`
	CurrentImage   map[string]string     `json:"current_image_evidence_untrusted,omitempty"`
	SelfSender     string                `json:"self_sender"`
	SelfNames      map[string]string     `json:"self_names,omitempty"`
	ReplyMode      string                `json:"reply_mode,omitempty"`
	AllowProactive bool                  `json:"allow_proactive,omitempty"`
	Reevaluation   bool                  `json:"reevaluation,omitempty"`
	NewEvidenceIDs []string              `json:"new_evidence_ids,omitempty"`
	Messages       []SemanticV3Message   `json:"messages"`
	TriggerID      string                `json:"trigger_id"`
	DecisionAtMS   int64                 `json:"decision_at_ms"`
	Candidates     []SemanticV3Candidate `json:"candidates"`
	Truncated      bool                  `json:"truncated"`
}

type SemanticV3Message struct {
	Mentions      []string `json:"mentions,omitempty"`
	ID            string   `json:"id"`
	Sender        string   `json:"sender"`
	Text          string   `json:"text"`
	AtMS          int64    `json:"at_ms"`
	Bot           bool     `json:"bot"`
	ReplyToSender string   `json:"reply_to_sender,omitempty"`
	ReplyTo       string   `json:"reply_to,omitempty"`
}

type SemanticV3Candidate struct {
	InteractionKind string   `json:"interaction_kind,omitempty"`
	ExpectedSlots   []string `json:"expected_slots,omitempty"`
	ID              string   `json:"id"`
	SourceID        string   `json:"source_id"`
	ReplyID         string   `json:"reply_id"`
}

type SemanticV3Prediction struct {
	SchemaVersion      string        `json:"schema_version,omitempty"`
	PrimaryScene       string        `json:"primary_scene,omitempty"`
	Target             SceneTarget   `json:"target,omitempty"`
	SpeechAct          string        `json:"speech_act,omitempty"`
	FocusRelation      FocusRelation `json:"focus_relation,omitempty"`
	FocusCandidateID   string        `json:"focus_candidate_id,omitempty"`
	MessageState       string        `json:"message_state,omitempty"`
	ResponseNeed       string        `json:"response_need,omitempty"`
	TopicRelation      string        `json:"topic_relation,omitempty"`
	Resolution         string        `json:"resolution,omitempty"`
	IncrementalValue   string        `json:"incremental_value,omitempty"`
	Control            ControlIntent `json:"control,omitempty"`
	EvidenceMessageIDs []string      `json:"evidence_message_ids,omitempty"`
	Confidence         *float64      `json:"confidence,omitempty"`
}

// SystemOneWire records metadata from a SystemOne request that returned answers.
// SystemOneWire 记录已收到回答的 SystemOne 请求元数据。
type SystemOneWire struct {
	QuestionHash    string `json:"question_hash"`
	CallNamePresent bool   `json:"call_name_present"`
}

// SemanticV3WindowEvidence records request-local aliases and the observed dispatch outcome.
// SemanticV3WindowEvidence 记录仅在本次请求内有效的别名及观测到的派发结果。
type SemanticV3WindowEvidence struct {
	SchemaVersion string                     `json:"schema_version"`
	Outcome       string                     `json:"outcome"`
	TriggerID     string                     `json:"trigger_id"`
	Truncated     bool                       `json:"truncated"`
	Candidates    []SemanticV3CandidateAlias `json:"candidates"`
}

type SemanticV3CandidateAlias struct {
	ID       string `json:"id"`
	SourceID string `json:"source_id"`
	ReplyID  string `json:"reply_id"`
}

type SemanticV3Result struct {
	SystemOneWire *SystemOneWire `json:"systemone_wire,omitempty"`
	// TriggerEvidenceBound records whether validated evidence cites the current trigger.
	// TriggerEvidenceBound 记录通过校验的证据是否引用当前触发消息。
	TriggerEvidenceBound bool `json:"trigger_evidence_bound,omitempty"`
	// WaitEvidenceBound requires the trigger and every new contribution to be cited.
	WaitEvidenceBound bool `json:"wait_evidence_bound,omitempty"`
	// FocusEvidenceBound records server validation of both the candidate reply and the trigger.
	// FocusEvidenceBound 记录服务端对候选回复与本次触发消息双重引用的校验结果。
	FocusEvidenceBound bool                 `json:"focus_evidence_bound,omitempty"`
	Status             string               `json:"status"`
	Prediction         SemanticV3Prediction `json:"prediction"`
	Issues             []string             `json:"issues,omitempty"`
	Usage              SemanticUsage        `json:"usage"`
}
