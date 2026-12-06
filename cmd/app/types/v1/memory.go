package v1

// RecallPreviewRequest is the read-only recall diagnostic input.
// RecallPreviewRequest 是只读召回诊断输入。
type RecallPreviewRequest struct {
	BotID            int64  `json:"bot_id"`
	PreviewMode      string `json:"preview_mode"`
	Kind             string `json:"kind"`
	TargetType       string `json:"target_type"`
	TargetID         int64  `json:"target_id"`
	ConversationID   string `json:"conversation_id"`
	Query            string `json:"query"`
	Limit            int    `json:"limit"`
	SpeakerType      string `json:"speaker_type"`
	SpeakerID        string `json:"speaker_id"`
	SubjectType      string `json:"subject_type"`
	SubjectID        string `json:"subject_id"`
	SubjectSource    string `json:"subject_source"`
	SubjectEvidence  string `json:"subject_evidence"`
	SubjectAmbiguous bool   `json:"subject_ambiguous"`
}
