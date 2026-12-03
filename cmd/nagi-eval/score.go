package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
)

type humanLabel struct {
	Participation      string   `json:"participation"`
	Cases              []string `json:"cases"`
	AcceptableTopicIDs []string `json:"acceptableTopicIds"`
	AcceptableTargets  []string `json:"acceptableTargetMessageIds"`
	GroupPreference    string   `json:"groupPreference"`
}

type observedDecision struct {
	Replied         *bool  `json:"replied"`
	TopicID         string `json:"topicId"`
	TargetMessageID string `json:"targetMessageId"`
}

type scoreSample struct {
	datasetItem
	Expected     *humanLabel                 `json:"expectedOutput"`
	Observations map[string]observedDecision `json:"observations"`
}

var metrics = [...]string{"summon_recall", "continuation_recall", "human_directed_false_reply", "cross_topic_errors", "group_preference_agreement"}

type counts struct{ hits, total int }

type stratum struct{ split, group, conversation, mode, candidate string }

type scoreTable map[stratum][len(metrics)]counts

func grade(metric int, n counts) string {
	if n.total == 0 {
		return "N/A"
	}
	if metric == 4 {
		return fmt.Sprintf("%.2f%%", 100*float64(n.hits)/float64(n.total))
	}
	pass := false
	switch metric {
	case 0:
		pass = 100*n.hits >= 99*n.total
	case 1:
		pass = 100*n.hits >= 95*n.total
	case 2:
		pass = 100*n.hits <= n.total
	case 3:
		pass = n.hits == 0
	}
	if pass {
		return "PASS"
	}
	return "FAIL"
}

func runScore(args []string, input io.Reader, output io.Writer) error {
	if len(args) != 0 {
		return fmt.Errorf("usage: nagi-eval score < labeled.jsonl")
	}
	decoder := json.NewDecoder(input)
	groups, conversations := map[string]string{}, map[string][2]string{}
	type source struct {
		conversation string
		message      int64
	}
	seen := map[source]bool{}
	itemIDs := map[string]bool{}
	table := scoreTable{}
	var candidates []string
	for row := 1; ; row++ {
		var s scoreSample
		err := decoder.Decode(&s)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("row %d: %w", row, err)
		}
		m := s.Metadata
		if s.ID == "" || m.Group == "" || m.Conversation == "" || m.SourceMessage <= 0 || (m.Split != "holdout" && m.Split != "tuning") {
			return fmt.Errorf("row %d: need item id, conversation, sourceMessage and split", row)
		}
		if split, ok := groups[m.Group]; ok && split != m.Split {
			return fmt.Errorf("row %d: group crosses splits", row)
		}
		groups[m.Group] = m.Split
		scope := [2]string{m.Group, m.Split}
		if prev, ok := conversations[m.Conversation]; ok && prev != scope {
			return fmt.Errorf("row %d: conversation changes group or split", row)
		}
		conversations[m.Conversation] = scope
		key := source{m.Conversation, m.SourceMessage}
		if itemIDs[s.ID] || seen[key] {
			return fmt.Errorf("row %d: repeated source message", row)
		}
		seen[key] = true
		itemIDs[s.ID] = true
		names := make([]string, 0, len(s.Observations))
		for name, decision := range s.Observations {
			if strings.TrimSpace(name) == "" || decision.Replied == nil {
				return fmt.Errorf("row %d: incomplete observation", row)
			}
			names = append(names, name)
		}
		slices.Sort(names)
		if len(names) == 0 || (candidates != nil && !slices.Equal(candidates, names)) {
			return fmt.Errorf("row %d: every sample needs the same candidate observations", row)
		}
		candidates = names
		for _, name := range names {
			scored, err := scoreLabel(s.Expected, s.Observations[name])
			if err != nil {
				return fmt.Errorf("row %d: %w", row, err)
			}
			for _, k := range []stratum{{split: m.Split, candidate: name}, {split: m.Split, group: m.Group, conversation: m.Conversation, mode: m.ReplyMode, candidate: name}, {split: m.Split, group: m.Group, mode: m.ReplyMode, candidate: name}} {
				acc := table[k]
				for i, c := range scored {
					acc[i].hits += c.hits
					acc[i].total += c.total
				}
				table[k] = acc
			}
		}
	}
	if len(table) == 0 {
		table[stratum{split: "holdout"}] = [len(metrics)]counts{}
	}
	keys := make([]stratum, 0, len(table))
	for k := range table {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b stratum) int {
		return slices.Compare([]string{a.split, a.group, a.conversation, a.mode, a.candidate}, []string{b.split, b.group, b.conversation, b.mode, b.candidate})
	})
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "split\tgroup\tconversation\treplyMode\tcandidate\tmetric\tnumerator\tdenominator\tresult")
	for _, k := range keys {
		for i, c := range table[k] {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\n", k.split, k.group, k.conversation, k.mode, k.candidate, metrics[i], c.hits, c.total, grade(i, c))
		}
	}
	return w.Flush()
}

func scoreLabel(label *humanLabel, d observedDecision) ([len(metrics)]counts, error) {
	var out [len(metrics)]counts
	if label == nil {
		return out, nil
	}
	replied := *d.Replied
	validParticipation := label.Participation == "must_reply" || label.Participation == "must_be_silent" || label.Participation == "optional"
	if !validParticipation {
		return out, fmt.Errorf("invalid participation")
	}
	add := func(i int, hit bool) {
		out[i].total = 1
		if hit {
			out[i].hits = 1
		}
	}
	for _, tag := range label.Cases {
		switch tag {
		case "summon", "continuation":
			if label.Participation != "must_reply" {
				return out, fmt.Errorf("%s needs must_reply", tag)
			}
			if tag == "summon" {
				add(0, replied)
			} else {
				add(1, replied)
			}
		case "human_directed":
			if label.Participation != "must_be_silent" {
				return out, fmt.Errorf("human_directed needs must_be_silent")
			}
			add(2, replied)
		case "fixed_cross_topic":
			if label.Participation == "must_be_silent" {
				add(3, replied)
				continue
			}
			hasTopics, hasTargets := len(label.AcceptableTopicIDs) > 0, len(label.AcceptableTargets) > 0
			if !hasTopics && !hasTargets || replied && (hasTopics && d.TopicID == "" || hasTargets && d.TargetMessageID == "") {
				return out, fmt.Errorf("cross-topic case needs labeled topics or targets and corresponding reply evidence")
			}
			wrongTopic := hasTopics && !slices.Contains(label.AcceptableTopicIDs, d.TopicID)
			wrongTarget := hasTargets && !slices.Contains(label.AcceptableTargets, d.TargetMessageID)
			add(3, replied && (wrongTopic || wrongTarget))
		default:
			return out, fmt.Errorf("unknown human case %q", tag)
		}
	}
	switch label.GroupPreference {
	case "":
	case "reply":
		add(4, replied)
	case "silent":
		add(4, !replied)
	default:
		return out, fmt.Errorf("unknown group preference")
	}
	return out, nil
}
