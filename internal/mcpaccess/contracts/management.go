package contracts

import "time"

type ClientSettings struct {
	Name        string       `json:"name"`
	Permissions []Permission `json:"permissions"`
	Scopes      []Scope      `json:"scopes"`
}

type Client struct {
	ClientSettings
	ID          int64     `json:"id,string"`
	Version     int64     `json:"version"`
	Status      string    `json:"status"`
	TokenPrefix string    `json:"token_prefix"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type IssuedClient struct {
	Client Client `json:"client"`
	Token  string `json:"token"`
}

type AuditEntry struct {
	ID         int64     `json:"id,string"`
	ClientID   int64     `json:"client_id,string"`
	Version    int64     `json:"client_version"`
	Tool       Tool      `json:"tool"`
	Scope      *Scope    `json:"scope,omitempty"`
	Outcome    Outcome   `json:"outcome"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	Usage      Usage     `json:"usage"`
}
