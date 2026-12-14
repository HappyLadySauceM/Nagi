package application

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/syntheticdata"
)

func (s *syntheticPreview) Regression(ctx context.Context, request contracts.SyntheticRegressionRequest) (contracts.SyntheticRegression, error) {
	requestCases := request.Cases
	if request.Dataset != "" {
		if request.Dataset != syntheticdata.DialogueConsistency || request.Cases != nil {
			return contracts.SyntheticRegression{}, contracts.ErrInvalidSyntheticCase
		}
		var err error
		requestCases, err = decodeSyntheticRows[contracts.SyntheticCase](syntheticdata.DialogueInputs())
		if err != nil {
			return contracts.SyntheticRegression{}, contracts.ErrSyntheticUnavailable
		}
	}
	if len(requestCases) == 0 || len(requestCases) > 32 {
		return contracts.SyntheticRegression{}, contracts.ErrInvalidSyntheticCase
	}
	prepared := make([]SyntheticParticipationInput, len(requestCases))
	seen := make(map[string]bool, len(requestCases))
	for i, sample := range requestCases {
		if seen[sample.ID] {
			return contracts.SyntheticRegression{}, contracts.ErrInvalidSyntheticCase
		}
		in, err := PrepareSyntheticParticipation(sample, s.role, s.engine)
		if err != nil {
			return contracts.SyntheticRegression{}, err
		}
		prepared[i], seen[sample.ID] = in, true
	}

	result := contracts.SyntheticRegression{Dataset: request.Dataset, Results: make([]contracts.SyntheticDecision, 0, len(prepared))}
	for i, in := range prepared {
		row, err := s.evaluate(ctx, requestCases[i].ID, in)
		if err != nil {
			return contracts.SyntheticRegression{}, err
		}
		result.Results = append(result.Results, row)
		if row.Status == "failed" {
			result.Failed++
			continue
		}
		result.Valid++
		if row.FirstOutcome != "" && row.FirstOutcome != row.Outcome {
			result.Corrections++
		}
	}
	if request.Dataset != "" {
		scores, err := scoreDialogueConsistency(result.Results)
		if err != nil {
			return contracts.SyntheticRegression{}, contracts.ErrSyntheticUnavailable
		}
		result.Score = &scores
	}
	return result, nil
}

type syntheticGold struct {
	ID             string
	ExpectedOutput struct {
		AcceptableActions    []string
		AcceptableAddressees []string
		AcceptableReplyPaths []string
		ExpectedBoundTurn    *struct{ SourceID, ReplyID string }
	}
}

func scoreDialogueConsistency(rows []contracts.SyntheticDecision) (contracts.SyntheticRegressionScore, error) {
	labels, err := decodeSyntheticRows[syntheticGold](syntheticdata.DialogueGold())
	if err != nil {
		return contracts.SyntheticRegressionScore{}, err
	}
	byID := make(map[string]syntheticGold, len(labels))
	for _, label := range labels {
		byID[label.ID] = label
	}
	score := contracts.SyntheticRegressionScore{Total: len(rows)}
	if len(rows) != len(byID) {
		return score, contracts.ErrSyntheticUnavailable
	}
	for _, row := range rows {
		label, ok := byID[row.ID]
		if !ok {
			return score, contracts.ErrSyntheticUnavailable
		}
		expected := label.ExpectedOutput
		if row.Status == "complete" && slices.Contains(expected.AcceptableActions, row.Outcome) &&
			(len(expected.AcceptableAddressees) == 0 || slices.Contains(expected.AcceptableAddressees, row.Target)) &&
			(len(expected.AcceptableReplyPaths) == 0 || slices.Contains(expected.AcceptableReplyPaths, row.ReplyPath)) &&
			(expected.ExpectedBoundTurn == nil || expected.ExpectedBoundTurn.SourceID == row.BoundSourceID && expected.ExpectedBoundTurn.ReplyID == row.BoundReplyID) {
			score.Matched++
		}
	}
	return score, nil
}

func decodeSyntheticRows[T any](input io.Reader) ([]T, error) {
	decoder := json.NewDecoder(input)
	var rows []T
	for {
		var row T
		if err := decoder.Decode(&row); err != nil {
			if errors.Is(err, io.EOF) {
				return rows, nil
			}
			return nil, err
		}
		rows = append(rows, row)
	}
}
