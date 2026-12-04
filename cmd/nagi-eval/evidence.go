package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type evidenceLabel struct {
	Participation  string `json:"participation"`
	Continuation   *bool  `json:"continuation"`
	ExpectedTarget string `json:"expectedTarget,omitempty"`
	ExpectedTopic  string `json:"expectedTopic,omitempty"`
	HumanValid     *bool  `json:"humanValid,omitempty"`
	DuplicateReply *bool  `json:"duplicateReply,omitempty"`
}

type sourceReview struct {
	Reviewer string        `json:"reviewer"`
	Label    evidenceLabel `json:"label"`
}

type sourceRequest struct {
	Authorized       bool           `json:"authorized"`
	BotID            int64          `json:"botId"`
	Request          string         `json:"request"`
	Group            string         `json:"group"`
	Conversation     string         `json:"conversation"`
	Messages         []string       `json:"messages"`
	Source           string         `json:"source"`
	Split            string         `json:"split"`
	ExpressionFamily string         `json:"expressionFamily"`
	PairID           string         `json:"pairId,omitempty"`
	LabelVersion     string         `json:"labelVersion"`
	ArrivedAt        time.Time      `json:"arrivedAt"`
	ObservedAt       time.Time      `json:"observedAt"`
	DeadlineMS       *int64         `json:"deadlineMs"`
	Eligible         *bool          `json:"eligibleAtArrival"`
	ArrivalEvidence  string         `json:"arrivalEvidence,omitempty"`
	State            string         `json:"state"`
	Revoked          *bool          `json:"revoked"`
	Decision         string         `json:"decision"`
	Delivery         string         `json:"delivery"`
	Receipt          string         `json:"receipt,omitempty"`
	DeliveredAt      time.Time      `json:"deliveredAt,omitempty"`
	ActualTarget     string         `json:"actualTarget,omitempty"`
	ActualTopic      string         `json:"actualTopic,omitempty"`
	ExpectedOutput   *evidenceLabel `json:"expectedOutput,omitempty"`
	Reviews          []sourceReview `json:"reviews,omitempty"`
}

type requestEvidence struct {
	Members         []string  `json:"members"`
	G6              g6Request `json:"g6"`
	ArrivalEvidence string    `json:"arrivalEvidence,omitempty"`
}

func prepareEvidence(r sourceRequest, key []byte, aliasVersion string) (freezeRow, error) {
	var f freezeRow
	if !r.Authorized || r.BotID <= 0 || strings.TrimSpace(r.Request) == "" || strings.TrimSpace(r.Group) == "" || strings.TrimSpace(r.Conversation) == "" || len(r.Messages) == 0 {
		return f, errors.New("need source authorization and request membership")
	}
	scoped := selection{secret: key, bot: r.BotID}
	global := selection{secret: key}
	alias := func(namespace, ref string) string {
		if strings.TrimSpace(ref) == "" {
			return ""
		}
		return scoped.alias(namespace, ref)
	}
	f = freezeRow{
		ID: alias("logical-request", r.Request), Group: global.alias("group", r.Group),
		Conversation: alias("conversation", r.Conversation), Source: r.Source, Split: r.Split,
		AliasVersion: aliasVersion, LabelVersion: r.LabelVersion, ExpressionFamily: r.ExpressionFamily, PairID: r.PairID,
	}
	ids := make([]string, 0, len(r.Messages))
	seen := map[string]bool{}
	for _, ref := range r.Messages {
		if strings.TrimSpace(ref) == "" || seen[ref] {
			return f, errors.New("invalid request member")
		}
		seen[ref] = true
		ids = append(ids, alias("request-member", ref))
	}
	f.Input, _ = json.Marshal(struct {
		OriginMessageID string `json:"originMessageId"`
	}{ids[0]})
	if r.ArrivedAt.IsZero() || (!r.ObservedAt.IsZero() && r.ObservedAt.Before(r.ArrivedAt)) || (r.DeadlineMS != nil && *r.DeadlineMS <= 0) {
		return f, errors.New("invalid arrival, observation cutoff or predefined SLA")
	}
	var elapsed *int64
	if !r.ObservedAt.IsZero() {
		ms := r.ObservedAt.Sub(r.ArrivedAt).Milliseconds()
		elapsed = &ms
	}
	g := g6Request{
		RequestID: f.ID, Source: r.Source, Split: r.Split, EligibleAtArrival: r.Eligible,
		ObservedMS: elapsed, DeadlineMS: r.DeadlineMS, Revoked: r.Revoked, State: r.State,
		Decision: r.Decision, Delivery: r.Delivery, ActualTarget: alias("target", r.ActualTarget), ActualTopic: alias("topic", r.ActualTopic),
	}
	if r.Eligible != nil && strings.TrimSpace(r.ArrivalEvidence) == "" {
		return f, errors.New("known eligibility requires an arrival-time evidence reference")
	}
	if !slices.Contains([]string{"terminal", "pending", "wait"}, g.State) || !slices.Contains([]string{"reply", "wait", "silent", "unknown"}, g.Decision) || !slices.Contains([]string{"sent", "failed", "none", "unknown"}, g.Delivery) {
		return f, errors.New("invalid state, decision or delivery")
	}
	if r.Receipt != "" || !r.DeliveredAt.IsZero() {
		if g.Delivery != "sent" || strings.TrimSpace(r.Receipt) == "" || r.DeliveredAt.Before(r.ArrivedAt) || r.DeliveredAt.After(r.ObservedAt) {
			return f, errors.New("inconsistent confirmed delivery evidence")
		}
		ms := r.DeliveredAt.Sub(r.ArrivedAt).Milliseconds()
		g.DeliveredMS = &ms
		g.ReceiptID = alias("receipt", r.Receipt)
	}
	projectLabel := func(l evidenceLabel) (json.RawMessage, error) {
		if !slices.Contains([]string{"must_reply", "must_be_silent", "optional"}, l.Participation) || l.Continuation == nil {
			return nil, errors.New("incomplete participation label")
		}
		l.ExpectedTarget = alias("target", l.ExpectedTarget)
		l.ExpectedTopic = alias("topic", l.ExpectedTopic)
		return json.Marshal(l)
	}
	var err error
	if r.ExpectedOutput != nil {
		f.ExpectedOutput, err = projectLabel(*r.ExpectedOutput)
		if err != nil {
			return f, err
		}
	}
	for _, review := range r.Reviews {
		if strings.TrimSpace(review.Reviewer) == "" {
			return f, errors.New("missing reviewer")
		}
		label, err := projectLabel(review.Label)
		if err != nil {
			return f, err
		}
		f.Reviews = append(f.Reviews, freezeReview{global.alias("reviewer", review.Reviewer), label})
	}
	f.Evidence = &requestEvidence{G6: g, ArrivalEvidence: alias("arrival-proof", r.ArrivalEvidence), Members: ids}
	return f, f.validate()
}

func runEvidence(args []string, in io.Reader, out io.Writer, key []byte) error {
	prepare := len(args) == 2 && args[0] == "prepare" && freezeTag.MatchString(args[1])
	score := len(args) == 1 && args[0] == "g6"
	if !prepare && !score {
		return errors.New("usage: nagi-eval evidence prepare ALIAS_VERSION | nagi-eval evidence g6")
	}
	if prepare && len(key) < 32 {
		return errors.New("NAGI_EVAL_HMAC_KEY needs at least 32 bytes")
	}
	var frozen, projected bytes.Buffer
	seenMembers := map[string]bool{}
	missingEligibility, missingLabels, missingRevocation, missingWindow := 0, 0, 0, 0
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 4096), 4<<20)
	for line := 1; scan.Scan(); line++ {
		var f freezeRow
		var raw sourceRequest
		var dst any = &f
		if prepare {
			dst = &raw
		}
		dec := json.NewDecoder(bytes.NewReader(scan.Bytes()))
		dec.DisallowUnknownFields()
		if !utf8.Valid(scan.Bytes()) || dec.Decode(dst) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
			return fmt.Errorf("row %d: invalid evidence JSON", line)
		}
		if prepare {
			var err error
			f, err = prepareEvidence(raw, key, args[1])
			if err != nil {
				return fmt.Errorf("row %d: %w", line, err)
			}
		}
		if f.Evidence == nil {
			return fmt.Errorf("row %d: missing request evidence", line)
		}
		e := f.Evidence
		g := e.G6
		if g.RequestID != f.ID || g.Source != f.Source || g.Split != f.Split || len(e.Members) == 0 || (g.EligibleAtArrival != nil && !freezeAlias.MatchString(e.ArrivalEvidence)) {
			return fmt.Errorf("row %d: inconsistent request evidence", line)
		}
		for _, m := range e.Members {
			if !freezeAlias.MatchString(m) || seenMembers[m] {
				return fmt.Errorf("row %d: invalid or reused request member", line)
			}
			seenMembers[m] = true
		}
		if err := json.NewEncoder(&frozen).Encode(f); err != nil {
			return err
		}
		if prepare {
			continue
		}
		if g.EligibleAtArrival == nil {
			missingEligibility++
		}
		if g.ObservedMS == nil || g.DeadlineMS == nil {
			missingWindow++
		}
		if g.Revoked == nil {
			missingRevocation++
		}
		if len(f.ExpectedOutput) == 0 {
			missingLabels++
		} else {
			var l evidenceLabel
			if json.Unmarshal(f.ExpectedOutput, &l) != nil {
				return fmt.Errorf("row %d: invalid expectedOutput", line)
			}
			g.Participation, g.Continuation, g.ExpectedTarget, g.ExpectedTopic, g.HumanValid, g.DuplicateReply = l.Participation, l.Continuation, l.ExpectedTarget, l.ExpectedTopic, l.HumanValid, l.DuplicateReply
		}
		if g.ObservedMS == nil || g.DeadlineMS == nil || g.EligibleAtArrival == nil || g.Revoked == nil || len(f.ExpectedOutput) == 0 {
			continue
		}
		if err := g.validate(); err != nil {
			return fmt.Errorf("row %d: %w", line, err)
		}
		if err := json.NewEncoder(&projected).Encode(g); err != nil {
			return err
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	if _, err := makeFreezeManifest(bytes.NewReader(frozen.Bytes())); err != nil {
		return err
	}
	if prepare {
		_, err := frozen.WriteTo(out)
		return err
	}
	if missingEligibility+missingLabels+missingRevocation+missingWindow > 0 {
		return fmt.Errorf("G6 projection incomplete: unknown_eligibility=%d unlabeled=%d unknown_revocation=%d missing_window=%d", missingEligibility, missingLabels, missingRevocation, missingWindow)
	}
	_, err := projected.WriteTo(out)
	return err
}
