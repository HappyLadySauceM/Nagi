package domain

import "time"

// ContactHistoryQuery selects either a person or a group on one bot.
// ContactHistoryQuery 以当前账号中的用户或群为查看范围。
type ContactHistoryQuery struct {
	BotID, UserID, GroupID int64
	ConversationID         string
	Before, Anchor         int64
	Search                 string
	From, Until            *time.Time
}

type ContactSource struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	TargetID string `json:"target_id"`
	Name     string `json:"name"`
}

type ContactMessage struct {
	SourceID  string    `json:"source_id"`
	ID        string    `json:"id"`
	SenderID  string    `json:"sender_id"`
	Name      string    `json:"name"`
	Outgoing  bool      `json:"outgoing"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type ContactPage struct {
	Items []ContactMessage `json:"items"`
	More  bool             `json:"more"`
}
