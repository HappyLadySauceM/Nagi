// Run projection shared by the decision detail and simulation endpoints.
// 决策详情与模拟接口共享的运行投影。
package application

import (
	"maps"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

// BuildRunFromRecord converts a persisted decision into the fixed-flow run contract.
// BuildRunFromRecord 将持久化决策转换为固定流程运行契约。
func BuildRunFromRecord(record contracts.DecisionRecord, delivery contracts.Delivery) contracts.Run {
	status := record.SnapshotStatus
	if status == "" {
		status = domain.SnapshotStatusLegacy
	}
	missing := append([]string(nil), record.MissingFields...)
	if status == domain.SnapshotStatusLegacy && len(missing) == 0 {
		missing = []string{"snapshot"}
	}
	run := contracts.Run{
		DecisionID: record.ID, JobID: record.JobID, RunID: record.RunID,
		FlowVersion: firstFlowVersion(record.FlowVersion), Provider: record.Provider, Model: record.Model,
		RulesetVersion: record.RulesetVersion, SnapshotStatus: status, MissingFields: missing,
		Summary:  contracts.RunSummary{Decision: record.Decision, ReasonCode: record.ReasonCode, ReasonText: domain.ReasonText(record.ReasonCode)},
		Delivery: delivery, Scores: record.Scores, LatencyMS: int64(record.LatencyMS), CreatedAt: record.CreatedAt,
		Prompt: record.Prompt,
	}
	for _, step := range record.Steps {
		node := contracts.RunNode{
			NodeID: step.NodeID, Version: step.NodeVersion, Status: step.Status, Branch: step.Branch, ReasonCode: step.ReasonCode,
			Summary: step.Summary, Detail: step.Detail, Evidence: step.Evidence,
			DurationMS: step.DurationMS,
		}
		if node.Status == "" {
			node.Status = domain.NodeStatusUnknown
		}
		if node.NodeID == "" {
			node.NodeID = step.Phase
		}
		run.Nodes = append(run.Nodes, node)
	}
	run.Edges = deriveEdges(run.Nodes)
	return run
}

// BuildRunFromDecision converts a live/simulated decision into the same run contract.
// BuildRunFromDecision 将实时或模拟决策转换为同一运行契约。
func BuildRunFromDecision(final domain.FinalDecision, delivery contracts.Delivery) contracts.Run {
	run := contracts.Run{
		DecisionID: 0, JobID: 0, RunID: final.RunID,
		FlowVersion: firstFlowVersion(final.FlowVersion), Provider: final.Provider, Model: final.Model,
		SnapshotStatus: domain.SnapshotStatusMissing,
		MissingFields:  []string{"not_persisted"},
		Summary:        contracts.RunSummary{Decision: string(final.Decision), ReasonCode: final.ReasonCode, ReasonText: domain.ReasonText(final.ReasonCode)},
		Delivery:       delivery, Scores: final.Scores, LatencyMS: final.LatencyMS, CreatedAt: time.Now(),
	}
	if final.Snapshot != nil {
		run.Prompt = promptInfoFromDomain(final.Snapshot.Prompt)
	}
	for _, step := range final.Steps {
		run.Nodes = append(run.Nodes, contracts.RunNode{
			NodeID: step.NodeID, Version: step.NodeVersion, Status: firstStatus(step.Status), Branch: step.Branch, ReasonCode: step.ReasonCode,
			Summary: step.Summary, Detail: step.Detail, Evidence: evidenceToContract(step.Evidence), DurationMS: step.DurationMS,
		})
	}
	run.Edges = deriveEdges(run.Nodes)
	return run
}

// GroupClassificationDetail projects the group semantics held in the decision snapshot.
// GroupClassificationDetail 投影决策快照中的群聊语义。
func GroupClassificationDetail(cls domain.Classification, stored map[string]any) map[string]any {
	detail := make(map[string]any, len(stored))
	maps.Copy(detail, stored)
	detail["GroupParticipation"] = true
	for _, key := range []string{"Scene", "Target", "AlreadyResolved", "Confidence", "MessageState", "Control"} {
		delete(detail, key)
	}
	if p := cls.GroupParticipation; p != nil {
		for key, value := range map[string]string{
			"ParticipationStatus": p.Status, "ParticipationRelation": p.Relation,
			"Addressee": p.Addressee, "ResponseNeed": p.ResponseNeed, "SemanticRelation": p.SemanticRelation,
			"MessageState": p.MessageState, "Control": string(cls.Control),
		} {
			if value != "" {
				detail[key] = value
			}
		}
	}
	return detail
}

func firstFlowVersion(version string) string {
	if version == "" {
		return domain.FlowVersion
	}
	return version
}

func edgeIf(condition bool, value string) string {
	if condition {
		return value
	}
	return domain.EdgeStatusUnknown
}

func firstStatus(status string) string {
	if status == "" {
		return domain.NodeStatusUnknown
	}
	return status
}

func evidenceToContract(items []domain.Evidence) []contracts.EvidenceItem {
	out := make([]contracts.EvidenceItem, 0, len(items))
	for _, item := range items {
		out = append(out, contracts.EvidenceItem{Kind: item.Kind, Text: item.Text})
	}
	return out
}

// deriveEdges computes edge statuses from the fixed flow and actual node results.
// It never invents a branch that the node results cannot support.
// deriveEdges 用固定流程与实际节点结果计算边状态，不凭空创造节点结果无法支撑的分支。
func deriveEdges(nodes []contracts.RunNode) []contracts.RunEdge {
	status := make(map[string]string, len(nodes))
	for _, node := range nodes {
		status[node.NodeID] = node.Status
	}
	edges := domain.FixedFlow().Edges
	out := make([]contracts.RunEdge, 0, len(edges))
	for _, edge := range edges {
		edgeStatus := domain.EdgeStatusUnknown
		from, to := status[edge.FromNodeID], status[edge.ToNodeID]
		if from == "" {
			out = append(out, contracts.RunEdge{EdgeID: edge.EdgeID, Status: edgeStatus})
			continue
		}
		_, hasScore := status[domain.NodeScore]
		switch edge.EdgeID {
		case "e_preprocess_context", "e_classify_rules":
			edgeStatus = domain.EdgeStatusTaken
		case "e_rules_score":
			edgeStatus = edgeIf(hasScore, domain.EdgeStatusTaken)
			if !hasScore {
				edgeStatus = domain.EdgeStatusNotTaken
			}
		case "e_rules_decision":
			edgeStatus = edgeIf(!hasScore, domain.EdgeStatusTaken)
			if hasScore {
				edgeStatus = domain.EdgeStatusNotTaken
			}
		case "e_score_decision":
			edgeStatus = edgeIf(hasScore, domain.EdgeStatusTaken)
		case "e_context_classify", "e_context_decision":
			// Exactly one of the two branches is taken; the node result decides.
			// 两条分支必取其一；由节点结果决定。
			edgeStatus = domain.EdgeStatusNotTaken
			if to != "" && to != domain.NodeStatusSkipped {
				edgeStatus = domain.EdgeStatusTaken
			}
		}
		out = append(out, contracts.RunEdge{EdgeID: edge.EdgeID, Status: edgeStatus})
	}
	return out
}
