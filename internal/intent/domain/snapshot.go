// Decision snapshots make fixed-input replay possible without pretending that
// historical rows had data they never stored.
// 决策快照让固定输入回放成为可能，同时不伪造历史行未保存的数据。
package domain

import (
	"errors"
	"time"

	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"

	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// ErrSnapshotNotFound reports a decision recorded before snapshots existed.
// ErrSnapshotNotFound 表示决策记录早于快照功能，没有可回放快照。
var ErrSnapshotNotFound = errors.New("intent: decision snapshot not found")

// Snapshot status values exposed by the console.
// 控制台暴露的快照状态。
const (
	SnapshotStatusComplete = "complete"
	SnapshotStatusPartial  = "partial"
	SnapshotStatusMissing  = "missing"
	SnapshotStatusLegacy   = "legacy"

	// SnapshotVersion identifies the scene-engine snapshot shape. Rows stored
	// by the participation-question engine are legacy and never replayed.
	// SnapshotVersion 标识场景引擎的快照形态。参与问题引擎写入的行是 legacy，
	// 一律不回放。
	SnapshotVersion = "intent-decision-snapshot-v2"
)

// SnapshotInput is the exact decision input needed by the replay paths.
// SnapshotInput 是回放路径所需的精确决策输入。
type SnapshotInput struct {
	Pictures             *media.PictureSummary `json:",omitempty"`
	WorkerAuditRunID     string                `json:",omitempty"`
	GenerationEligible   bool                  `json:",omitempty"`
	IntentAsked          bool                  `json:",omitempty"`
	MediaEvidenceVersion int                   `json:",omitempty"`
	Task                 Task
	BotName              string        `json:",omitempty"`
	CallIdentity         *CallIdentity `json:",omitempty"`
	Recent               []Message
	Request              *RequestContext `json:",omitempty"`
	SemanticV3           bool            `json:",omitempty"`
	FocusCandidates      []FocusTurn     `json:",omitempty"`
	Focus                *FocusTurn      `json:",omitempty"`
	GroupContext         *GroupContext   `json:",omitempty"`
	HistoryWindowSkipped bool            `json:",omitempty"`
	Activity             BotActivity
	Policy               scopedomain.Policy
	Engine               EngineConfig
	Now                  time.Time

	ReviewAddresseeBeforeSend  bool      `json:",omitempty"`
	IndependentQuestion        bool      `json:",omitempty"`
	GroupParticipation         bool      `json:",omitempty"`
	GroupParticipationEvidence []Message `json:",omitempty"`
}

// DecisionSnapshot stores the original input, classification and prompt
// version. MissingFields is non-empty when a legacy or partial row cannot be
// replayed faithfully.
// DecisionSnapshot 保存原始输入、场景分类与 Prompt 版本。
// 当历史或部分记录无法忠实回放时 MissingFields 非空。
type DecisionSnapshot struct {
	Version        string
	FlowVersion    string
	RunID          string
	Input          SnapshotInput
	Classification Classification
	Prompt         Prompt
	HardRule       HardRule
	MissingFields  []string
}

// SnapshotStatus returns the explicit status of a snapshot.
// SnapshotStatus 返回快照的明确状态。
func (s *DecisionSnapshot) SnapshotStatus() string {
	if s == nil {
		return SnapshotStatusMissing
	}
	if len(s.MissingFields) > 0 {
		return SnapshotStatusPartial
	}
	return SnapshotStatusComplete
}

// Legacy reports whether the snapshot was stored by the replaced engine.
// Legacy 报告快照是否由已替换的引擎写入。
func (s *DecisionSnapshot) Legacy() bool {
	return s != nil && s.Version != SnapshotVersion
}
