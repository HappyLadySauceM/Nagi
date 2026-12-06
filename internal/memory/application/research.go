package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

var (
	ErrResearchInvalid     = errors.New("memory research: invalid input")
	ErrResearchUnavailable = errors.New("memory research: study unavailable")
	ErrResearchConflict    = errors.New("memory research: state conflict")
)

type researchRepository interface {
	CreateResearchStudy(context.Context, contracts.ResearchStudyInput) (string, error)
	InviteResearchParticipant(context.Context, int64, string, int64, string) (time.Time, string, error)
	ApplyResearchProof(context.Context, contracts.ResearchProof, string) error
	CaptureResearchCheckpoint(context.Context, int64, string, contracts.ResearchCheckpoint) error
	ResearchExport(context.Context, int64, string) (contracts.ResearchExport, error)
}

func (s *Service) CreateResearchStudy(ctx context.Context, input contracts.ResearchStudyInput) (string, error) {
	hash, err := hex.DecodeString(input.ProtocolHash)
	duration := input.EndsAt.Sub(input.StartsAt)
	if err != nil || len(hash) != sha256.Size || input.BotID <= 0 || !input.StartsAt.After(time.Now()) ||
		duration < 48*time.Hour || duration > 90*24*time.Hour {
		return "", ErrResearchInvalid
	}
	repo, ok := s.repo.(researchRepository)
	if !ok {
		return "", ErrResearchUnavailable
	}
	input.ProtocolHash = hex.EncodeToString(hash)
	return repo.CreateResearchStudy(ctx, input)
}

func (s *Service) InviteResearchParticipant(ctx context.Context, botID int64, studyID string, subjectID int64) (contracts.ResearchInvitation, error) {
	study, err := uuid.Parse(studyID)
	if err != nil || study == uuid.Nil || subjectID <= 0 || subjectID == botID || botID <= 0 {
		return contracts.ResearchInvitation{}, ErrResearchInvalid
	}
	repo, ok := s.repo.(researchRepository)
	if !ok {
		return contracts.ResearchInvitation{}, ErrResearchUnavailable
	}
	challenge, err := uuid.NewRandom()
	if err != nil {
		return contracts.ResearchInvitation{}, fmt.Errorf("memory research: generate challenge: %w", err)
	}
	expires, protocolHash, err := repo.InviteResearchParticipant(ctx, botID, study.String(), subjectID, researchChallengeHash(challenge.String()))
	if err != nil {
		return contracts.ResearchInvitation{}, err
	}
	return contracts.ResearchInvitation{
		ConfirmationCommand: contracts.ResearchCommandPrefix + " confirm " + challenge.String() + " " + protocolHash,
		WithdrawalCommand:   contracts.ResearchCommandPrefix + " withdraw " + challenge.String(),
		ProtocolHash:        protocolHash,
		ExpiresAt:           expires,
	}, nil
}

// ApplyResearchProof receives provenance exclusively from the OneBot ingress.
// ApplyResearchProof 仅从 OneBot 入站接收可核验的本人证明。
func (s *Service) ApplyResearchProof(ctx context.Context, proof contracts.ResearchProof) error {
	if proof.BotID <= 0 || proof.SubjectID <= 0 || proof.SubjectID == proof.BotID || proof.PlatformMessageID == 0 {
		return nil
	}
	if proof.Control.Challenge == "" || (!proof.Control.Withdraw && proof.Control.ProtocolHash == "") {
		return nil
	}
	repo, ok := s.repo.(researchRepository)
	if !ok {
		return ErrResearchUnavailable
	}
	return repo.ApplyResearchProof(ctx, proof, researchChallengeHash(proof.Control.Challenge))
}

func (s *Service) CaptureResearchCheckpoint(ctx context.Context, botID int64, studyID string, phase contracts.ResearchCheckpoint) error {
	study, err := uuid.Parse(studyID)
	if err != nil || study == uuid.Nil || botID <= 0 || (phase != contracts.ResearchBaseline && phase != contracts.ResearchFollowUp) {
		return ErrResearchInvalid
	}
	repo, ok := s.repo.(researchRepository)
	if !ok {
		return ErrResearchUnavailable
	}
	return repo.CaptureResearchCheckpoint(ctx, botID, study.String(), phase)
}

func (s *Service) ResearchExport(ctx context.Context, botID int64, studyID string) (contracts.ResearchExport, error) {
	study, err := uuid.Parse(studyID)
	if err != nil || study == uuid.Nil || botID <= 0 {
		return contracts.ResearchExport{}, ErrResearchInvalid
	}
	repo, ok := s.repo.(researchRepository)
	if !ok {
		return contracts.ResearchExport{}, ErrResearchUnavailable
	}
	return repo.ResearchExport(ctx, botID, study.String())
}

func researchChallengeHash(challenge string) string {
	sum := sha256.Sum256([]byte(challenge))
	return hex.EncodeToString(sum[:])
}
