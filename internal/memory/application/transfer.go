package application

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type transferRepository interface {
	ExportKnowledge(context.Context, int64) (domain.Transfer, error)
	ImportKnowledge(context.Context, domain.Transfer, bool) (domain.TransferReport, error)
}

// TransferFile keeps 64-bit identifiers intact across browser downloads.
// 将数据作为独立字节串传输，避免浏览器舍入 64 位编号。
type TransferFile struct {
	Payload []byte
	SHA256  string
}

const TransferLimit = 12 << 20

func (s *Service) ExportKnowledge(ctx context.Context, bot int64) (TransferFile, error) {
	repo, ok := s.repo.(transferRepository)
	if !ok || bot <= 0 {
		return TransferFile{}, ErrMemoryInvalid
	}
	data, err := repo.ExportKnowledge(ctx, bot)
	if err != nil {
		return TransferFile{}, err
	}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > TransferLimit {
		return TransferFile{}, ErrMemoryInvalid
	}
	return TransferFile{Payload: raw, SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}, nil
}

func (s *Service) ImportKnowledge(ctx context.Context, bot int64, file TransferFile, apply bool) (domain.TransferReport, error) {
	repo, ok := s.repo.(transferRepository)
	var data domain.Transfer
	if !ok || bot <= 0 || len(file.Payload) > TransferLimit || fmt.Sprintf("%x", sha256.Sum256(file.Payload)) != file.SHA256 ||
		json.Unmarshal(file.Payload, &data) != nil || data.Bot != bot || data.Version != 1 || len(data.Messages) > 50000 || len(data.Facts)+len(data.Observations)+len(data.Relations)+len(data.Portraits) > 50000 {
		return domain.TransferReport{}, ErrMemoryInvalid
	}
	return repo.ImportKnowledge(ctx, data, apply)
}
