package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"unicode/utf8"
)

type freezeReview struct {
	Reviewer string          `json:"reviewer"`
	Label    json.RawMessage `json:"label"`
}

type freezeRow struct {
	InboundCount     *int             `json:"inboundCount,omitempty"`
	LatencyClass     string           `json:"latencyClass,omitempty"`
	DeliveryClass    string           `json:"deliveryClass,omitempty"`
	Evidence         *requestEvidence `json:"requestEvidence,omitempty"`
	ID               string           `json:"id"`
	Source           string           `json:"source"`
	Split            string           `json:"split"`
	Group            string           `json:"group"`
	Conversation     string           `json:"conversation"`
	UserAliases      []string         `json:"userAliases,omitempty"`
	ExpressionFamily string           `json:"expressionFamily"`
	PairID           string           `json:"pairId,omitempty"`
	AliasVersion     string           `json:"aliasVersion"`
	LabelVersion     string           `json:"labelVersion"`
	Input            json.RawMessage  `json:"input"`
	ExpectedOutput   json.RawMessage  `json:"expectedOutput,omitempty"`
	Reviews          []freezeReview   `json:"reviews,omitempty"`
}

type freezeCoverage struct {
	Rows           int `json:"rows"`
	Labeled        int `json:"labeled"`
	DoubleReviewed int `json:"doubleReviewed"`
}

type freezeManifest struct {
	Schema        string                    `json:"schema"`
	DatasetSHA256 string                    `json:"datasetSHA256"`
	AliasVersion  string                    `json:"aliasVersion"`
	LabelVersion  string                    `json:"labelVersion"`
	Rows          int                       `json:"rows"`
	Pairs         int                       `json:"pairs"`
	Coverage      map[string]freezeCoverage `json:"coverage"`
}

var freezeAlias = regexp.MustCompile(`^[0-9a-f]{32}$`)
var freezeTag = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func freezeObject(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	return json.Unmarshal(raw, &fields) == nil && len(fields) > 0
}

func (r freezeRow) validate() error {
	if (r.InboundCount != nil && *r.InboundCount < 1) || !slices.Contains([]string{"", "non_wait", "wait"}, r.LatencyClass) || !slices.Contains([]string{"", "ordinary_text", "other"}, r.DeliveryClass) {
		return errors.New("invalid G8 cohort metadata")
	}
	if !freezeAlias.MatchString(r.ID) || !freezeAlias.MatchString(r.Group) || !freezeAlias.MatchString(r.Conversation) {
		return errors.New("need stable item, group and conversation aliases")
	}
	if !slices.Contains([]string{"real", "reconstructed", "synthetic"}, r.Source) || !slices.Contains([]string{"holdout", "tuning", "regression"}, r.Split) {
		return errors.New("invalid source or split")
	}
	if !freezeTag.MatchString(r.ExpressionFamily) || !freezeTag.MatchString(r.LabelVersion) || !freezeTag.MatchString(r.AliasVersion) || (r.PairID != "" && !freezeTag.MatchString(r.PairID)) {
		return errors.New("need stable family, versions and optional pair id")
	}
	if !freezeObject(r.Input) || (len(r.ExpectedOutput) > 0 && !freezeObject(r.ExpectedOutput)) {
		return errors.New("input and supplied expectedOutput must be nonempty objects")
	}
	users := map[string]bool{}
	for _, user := range r.UserAliases {
		if !freezeAlias.MatchString(user) || users[user] {
			return errors.New("need distinct stable user aliases")
		}
		users[user] = true
	}
	seen := map[string]bool{}
	for _, review := range r.Reviews {
		if !freezeAlias.MatchString(review.Reviewer) || seen[review.Reviewer] || !freezeObject(review.Label) {
			return errors.New("need distinct reviewer aliases and nonempty labels")
		}
		seen[review.Reviewer] = true
	}
	return nil
}

func makeFreezeManifest(input io.Reader) (freezeManifest, error) {
	m := freezeManifest{Schema: "nagi.freeze.v1", Coverage: map[string]freezeCoverage{}}
	hash := sha256.New()
	s := bufio.NewScanner(io.TeeReader(input, hash))
	s.Buffer(make([]byte, 4096), 4<<20)
	ids, convGroup, pairs := map[string]bool{}, map[string]string{}, map[string]int{}
	splits := map[[2]string]string{}
	inputSplits := map[[sha256.Size]byte]string{}
	for s.Scan() {
		row := m.Rows + 1
		if !utf8.Valid(s.Bytes()) {
			return m, fmt.Errorf("row %d: invalid UTF-8", row)
		}
		var r freezeRow
		dec := json.NewDecoder(bytes.NewReader(s.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
			return m, fmt.Errorf("row %d: invalid freeze JSON record", row)
		}
		if err := r.validate(); err != nil {
			return m, fmt.Errorf("row %d: %w", row, err)
		}
		if ids[r.ID] {
			return m, fmt.Errorf("row %d: duplicate sample id", row)
		}
		ids[r.ID] = true
		if row == 1 {
			m.LabelVersion, m.AliasVersion = r.LabelVersion, r.AliasVersion
		}
		if m.LabelVersion != r.LabelVersion || m.AliasVersion != r.AliasVersion {
			return m, fmt.Errorf("row %d: inconsistent label or alias version", row)
		}
		if group, ok := convGroup[r.Conversation]; ok && group != r.Group {
			return m, fmt.Errorf("row %d: conversation changed group", row)
		}
		convGroup[r.Conversation] = r.Group
		keys := [][2]string{{"group", r.Group}, {"conversation", r.Conversation}, {"family", r.ExpressionFamily}, {"pair", r.PairID}}
		for _, user := range r.UserAliases {
			keys = append(keys, [2]string{"user", user})
		}
		for _, key := range keys {
			if key[1] == "" {
				continue
			}
			if old, ok := splits[key]; ok && old != r.Split {
				return m, fmt.Errorf("row %d: %s crosses splits", row, key[0])
			}
			splits[key] = r.Split
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, r.Input); err != nil {
			return m, fmt.Errorf("row %d: invalid input", row)
		}
		inputHash := sha256.Sum256(compact.Bytes())
		if split, seen := inputSplits[inputHash]; seen && split != r.Split {
			return m, fmt.Errorf("row %d: identical input crosses splits", row)
		}
		inputSplits[inputHash] = r.Split
		if r.PairID != "" {
			pairs[r.PairID]++
		}
		key := r.Source + "/" + r.Split
		c := m.Coverage[key]
		c.Rows++
		if len(r.ExpectedOutput) > 0 {
			c.Labeled++
		}
		if len(r.Reviews) >= 2 {
			c.DoubleReviewed++
		}
		m.Coverage[key] = c
		m.Rows++
	}
	if err := s.Err(); err != nil {
		return m, fmt.Errorf("read freeze records: %w", err)
	}
	if m.Rows == 0 {
		return m, errors.New("empty dataset")
	}
	for _, n := range pairs {
		if n != 2 {
			return m, errors.New("each pair must contain exactly two rows")
		}
	}
	m.Pairs = len(pairs)
	m.DatasetSHA256 = hex.EncodeToString(hash.Sum(nil))
	return m, nil
}

func runFreeze(args []string, input io.Reader, output io.Writer) error {
	if len(args) != 0 && (len(args) != 2 || args[0] != "--check") {
		return errors.New("usage: nagi-eval freeze [--check manifest.json] < dataset.jsonl")
	}
	m, err := makeFreezeManifest(input)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(args) != 0 {
		f, err := os.Open(args[1])
		if err != nil {
			return err
		}
		defer f.Close()
		expected, err := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
		if err != nil {
			return err
		}
		if !bytes.Equal(expected, data) {
			return errors.New("frozen manifest mismatch")
		}
		return nil
	}
	_, err = output.Write(data)
	return err
}
