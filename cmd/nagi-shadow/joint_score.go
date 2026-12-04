package main

import (
	"math"
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
)

func jointAction(result application.RelationShadowModelResult) *string {
	if result.Status != "BOUND" {
		return nil
	}
	action := "silent"
	if result.Resolution.Recipient == "agent" {
		if result.ResponseExpected == nil {
			return nil
		}
		if *result.ResponseExpected {
			action = "reply"
		}
	}
	return &action
}

func percentile(values []int64) map[string]any {
	var p50, p95 any
	if len(values) > 0 {
		slices.Sort(values)
		p50 = values[(len(values)+1)/2-1]
		p95 = values[(95*len(values)+99)/100-1]
	}
	return map[string]any{"n": len(values), "p50": p50, "p95": p95}
}

func summarizeJoint(prepared []jointPrepared, rows []jointRow) map[string]any {
	counts := map[string]int{"recipient_correct": 0, "relation_correct": 0, "topic_correct": 0, "anchor_correct": 0, "action_correct": 0, "strict_correct": 0, "recipient_complete_pairs": 0, "strict_complete_pairs": 0, "agent_reply_recall": 0, "human_false_reply": 0, "agent_action_known": 0, "human_action_known": 0, "covered_action": 0}
	matched := map[string]int{"recipient_correct": 0, "relation_correct": 0, "topic_correct": 0, "anchor_correct": 0, "action_correct": 0, "strict_correct": 0, "recipient_complete_pairs": 0, "strict_complete_pairs": 0}
	base := map[string]int{"legacy_target_correct": 0, "legacy_relation_correct": 0, "legacy_target_relation_candidate_correct": 0, "legacy_target_complete_pairs": 0, "legacy_complete_pairs": 0}
	statuses := map[string]int{}
	var latency, baseLatency, inputTokens, outputTokens, baselineInput, baselineOutput []int64
	var costs []float64
	var attempts, httpOK int
	previousStrict, previousRecipient, previousBase, previousBaseStrict := false, false, false, false
	for i, r := range rows {
		p := prepared[i]
		g := p.label
		model := r.ModelResult
		statuses[model.Status]++
		attempts += r.Attempts
		if r.HTTP == 200 {
			httpOK++
		}
		if r.Attempts > 0 {
			latency = append(latency, r.DurationMS)
		}
		appendTokens := func(dst *[]int64, src *int) {
			if src != nil {
				*dst = append(*dst, int64(*src))
			}
		}
		appendTokens(&inputTokens, r.Usage.Input)
		appendTokens(&outputTokens, r.Usage.Output)
		if r.Usage.Cost != nil {
			costs = append(costs, *r.Usage.Cost)
		}
		if r.ShadowAction != nil {
			counts["covered_action"]++
			counts[g.Arm+"_action_known"]++
		}
		recipient := model.Status == "BOUND" && model.Resolution.Recipient == g.Recipient
		relation, topic, anchor := false, false, false
		if c := model.Candidate; c != nil {
			relation = c.Relation == g.Relation
			topic = c.TopicRelation == g.Topic
			if model.Status == "BOUND" {
				anchor = c.AnchorID == g.Anchor && slices.Contains(c.Refs, g.Anchor)
				if binding := model.TurnBinding; binding != nil {
					anchor = binding.ReplyID == g.Anchor
				}
			}
		}
		action := r.ShadowAction != nil && *r.ShadowAction == g.Action
		strict := recipient && relation && topic && anchor && action
		if g.Arm == "agent" && action {
			counts["agent_reply_recall"]++
		}
		if g.Arm == "human" && r.ShadowAction != nil && *r.ShadowAction == "reply" {
			counts["human_false_reply"]++
		}
		for k, v := range map[string]bool{"recipient_correct": recipient, "relation_correct": relation, "topic_correct": topic, "anchor_correct": anchor, "action_correct": action, "strict_correct": strict, "recipient_complete_pairs": i%2 == 1 && recipient && previousRecipient, "strict_complete_pairs": i%2 == 1 && strict && previousStrict} {
			if v {
				counts[k]++
				if i < 8 {
					matched[k]++
				}
			}
		}
		previousStrict, previousRecipient = strict, recipient
		if i < 8 {
			b := p.baseline
			appendTokens(&baselineInput, b.Input)
			appendTokens(&baselineOutput, b.Output)
			baseLatency = append(baseLatency, b.DurationMS)
			for k, v := range map[string]bool{"legacy_target_correct": b.TargetCorrect, "legacy_relation_correct": b.RelationCorrect, "legacy_target_relation_candidate_correct": b.AllThreeCorrect, "legacy_target_complete_pairs": i%2 == 1 && b.TargetCorrect && previousBase, "legacy_complete_pairs": i%2 == 1 && b.AllThreeCorrect && previousBaseStrict} {
				if v {
					base[k]++
				}
			}
			previousBase, previousBaseStrict = b.TargetCorrect, b.AllThreeCorrect
		}
	}
	tokens := func(v []int64) map[string]any {
		s := percentile(v)
		total := int64(0)
		for _, x := range v {
			total += x
		}
		var sum any
		if len(v) > 0 {
			sum = total
		}
		s["observed_sum"] = sum
		return s
	}
	cost := map[string]any{"n": len(costs), "p50": nil, "p95": nil, "observed_sum": nil}
	if len(costs) > 0 {
		slices.Sort(costs)
		total := 0.
		for _, v := range costs {
			total += v
		}
		cost["observed_sum"] = total
		cost["p50"] = costs[(len(costs)+1)/2-1]
		cost["p95"] = costs[int(math.Ceil(.95*float64(len(costs))))-1]
	}
	return map[string]any{"event": "summary", "rows": len(rows), "pairs": len(rows) / 2, "attempts": attempts, "http_200": httpOK, "statuses": statuses, "metrics": counts, "applicable_candidate_rows_on_baseline": 8, "applicable_candidate_pairs_on_baseline": 4, "candidate_on_baseline_rows": matched, "paired_systemone": base, "systemone_latency_ms": percentile(baseLatency), "systemone_input_tokens": tokens(baselineInput), "systemone_output_tokens": tokens(baselineOutput), "systemone_cost_usd": nil, "latency_ms": percentile(latency), "input_tokens": tokens(inputTokens), "output_tokens": tokens(outputTokens), "cost_usd": cost, "delivery_evidence_rows": 0, "qq_actions": 0}
}
