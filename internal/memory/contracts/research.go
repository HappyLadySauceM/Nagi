package contracts

import (
	"context"
	"encoding/hex"
	"strings"
	"time"

	"github.com/google/uuid"
)

const ResearchCommandPrefix = "/memory-research"

type ResearchControl struct {
	Challenge    string
	ProtocolHash string
	Withdraw     bool
}

func ParseResearchControl(text string) (ResearchControl, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 || fields[0] != ResearchCommandPrefix {
		return ResearchControl{}, false
	}
	if len(fields) < 3 {
		return ResearchControl{}, true
	}
	challenge, err := uuid.Parse(fields[2])
	if err != nil || challenge == uuid.Nil || challenge.String() != fields[2] {
		return ResearchControl{}, true
	}
	if len(fields) == 3 && fields[1] == "withdraw" {
		return ResearchControl{Challenge: fields[2], Withdraw: true}, true
	}
	if len(fields) == 4 && fields[1] == "confirm" {
		if hash, err := hex.DecodeString(fields[3]); err == nil && len(hash) == 32 {
			return ResearchControl{Challenge: fields[2], ProtocolHash: hex.EncodeToString(hash)}, true
		}
	}
	return ResearchControl{}, true
}

type ResearchProof struct {
	BotID             int64
	SubjectID         int64
	PlatformMessageID int64
	Control           ResearchControl
}

type ResearchIngress interface {
	ApplyResearchProof(context.Context, ResearchProof) error
}

type ResearchStudyInput struct {
	BotID        int64
	ProtocolHash string
	StartsAt     time.Time
	EndsAt       time.Time
}

type ResearchInvitation struct {
	ConfirmationCommand string    `json:"confirmation_command"`
	WithdrawalCommand   string    `json:"withdrawal_command"`
	ProtocolHash        string    `json:"protocol_sha256"`
	ExpiresAt           time.Time `json:"expires_at"`
}

type ResearchCheckpoint string

const (
	ResearchBaseline ResearchCheckpoint = "baseline"
	ResearchFollowUp ResearchCheckpoint = "follow_up"
)

type ResearchBin struct {
	Checkpoint ResearchCheckpoint `json:"checkpoint"`
	Metric     string             `json:"metric"`
	Bin        string             `json:"bin"`
	Count      int64              `json:"participant_count_rounded"`
}

type ResearchExport struct {
	Version      int           `json:"version"`
	ProtocolHash string        `json:"protocol_sha256,omitempty"`
	Bins         []ResearchBin `json:"bins"`
}
