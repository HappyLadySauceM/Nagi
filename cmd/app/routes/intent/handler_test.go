//go:build integration

// Tests for the decision log endpoints.
// 决策记录接口的测试。
package intent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	v1 "github.com/HappyLadySauceM/Nagi/cmd/app/types/v1"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
)

// fakeReader serves canned decisions and records the query it received.
// fakeReader 返回预设决策并记录收到的查询。
type fakeReader struct {
	rows   []intentcontracts.DecisionRecord
	detail intentcontracts.DecisionRecord
	err    error
	query  intentcontracts.DecisionQuery
}

func (f *fakeReader) List(_ context.Context, q intentcontracts.DecisionQuery) ([]intentcontracts.DecisionRecord, error) {
	f.query = q
	return f.rows, f.err
}

func (f *fakeReader) Get(_ context.Context, id int64) (intentcontracts.DecisionRecord, error) {
	if f.err != nil {
		return intentcontracts.DecisionRecord{}, f.err
	}
	if id != f.detail.ID {
		return intentcontracts.DecisionRecord{}, intentinfra.ErrDecisionNotFound
	}
	return f.detail, nil
}

func newServer(reader intentcontracts.DecisionReader) *http.ServeMux {
	mux := http.NewServeMux()
	NewHandler(&svc.ServiceContext{Decisions: reader}).Register(mux)
	return mux
}

// envelope decodes the shared response envelope.
// envelope 解码统一响应信封。
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func TestListRequiresBotID(t *testing.T) {
	mux := newServer(&fakeReader{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestListRejectsInvalidLimit(t *testing.T) {
	mux := newServer(&fakeReader{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions?bot_id=1&limit=500", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestListPassesFiltersAndReturnsItems(t *testing.T) {
	reader := &fakeReader{rows: []intentcontracts.DecisionRecord{{
		ID: 7, JobID: 9, BotID: 42, ConversationID: "conv-1",
		Decision: "reply", ReasonCode: "always_reply", Provider: "systemone", Model: "fixture-systemone",
		LatencyMS: 12, CreatedAt: time.Unix(0, 0).UTC(),
	}}}
	mux := newServer(reader)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/api/v1/intent/decisions?bot_id=42&conversation_id=conv-1&limit=5&before_id=99", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if reader.query.BotID != 42 || reader.query.ConversationID != "conv-1" ||
		reader.query.Limit != 5 || reader.query.BeforeID != 99 {
		t.Fatalf("query = %+v", reader.query)
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	var data struct {
		Items []struct {
			ID         int64
			ReasonCode string
		}
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if len(data.Items) != 1 || data.Items[0].ID != 7 || data.Items[0].ReasonCode != "always_reply" {
		t.Fatalf("items = %+v", data.Items)
	}
}

func TestGetReturnsSteps(t *testing.T) {
	reader := &fakeReader{detail: intentcontracts.DecisionRecord{
		ID: 5, Decision: "reply", ReasonCode: "explicit_mention",
		Steps: []intentcontracts.DecisionStep{
			{Index: 0, Phase: "rules", ReasonCode: "explicit_mention", Detail: map[string]any{"explicit": true}},
			{Index: 1, Phase: "final", ReasonCode: "explicit_mention"},
		},
	}}
	mux := newServer(reader)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions/5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	var data struct {
		Steps []struct {
			Phase  string
			Detail map[string]any
		}
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if len(data.Steps) != 2 || data.Steps[0].Detail["explicit"] != true {
		t.Fatalf("steps = %+v", data.Steps)
	}
}

func TestGroupParticipationDetailOnlyShowsRetainedVerifiedEvidence(t *testing.T) {
	snapshot := intentdomain.DecisionSnapshot{
		Input: intentdomain.SnapshotInput{
			GroupParticipation: true,
			Task:               intentdomain.Task{Kind: "group", Message: intentdomain.Message{MessageID: 30, RowID: 3, Text: "Current question"}},
			BotName:            "角色名",
			CallIdentity:       &intentdomain.CallIdentity{CallName: "小雪", GroupNickname: "群名片"},
			Recent: []intentdomain.Message{
				{MessageID: 10, RowID: 1, Text: "Unreferenced history"},
				{MessageID: 20, RowID: 2, Text: "Expired history"},
			},
			GroupParticipationEvidence: []intentdomain.Message{
				{MessageID: 15, RowID: 5, Text: "Evidence outside the baseline window"},
			},
		},
		Classification: intentdomain.Classification{GroupParticipation: &intentdomain.GroupParticipationResult{
			Status: "complete", Relation: intentdomain.GroupRelationContinuation,
			Action: "answer@t2", Participation: "required", InformationNeeds: []string{"task_context"},
			CandidateBound: true, CandidateID: "i2",
			Addressee: "bot", SemanticRelation: "supplement", ResponseNeed: "needed",
			ReplyPath: intentdomain.ReplyPathHistory, SemanticControl: intentdomain.ControlNone,
			Refs: []string{"m1", "m2", "m3"}, EvidenceMessageIDs: []int64{20, 15, 30},
		}},
	}
	filter := func(messages []map[string]any) []map[string]any {
		if len(messages) != 3 || messages[0]["MessageID"] != int64(20) || messages[1]["MessageID"] != int64(15) || messages[2]["MessageID"] != int64(30) {
			t.Fatalf("expected authorization lookup for the verified evidence only, got %+v", messages)
		}
		return messages[1:]
	}
	p := snapshot.Classification.GroupParticipation
	p.PreviousTaskEffect.Effect = "pause"
	p.PreviousTaskEffect.CandidateID = "internal-task-effect-candidate"
	p.TaskEffectTarget = &intentdomain.GroupTurnBinding{InteractionID: "internal-task-effect-binding"}
	out := groupParticipationDetail(snapshot, filter)
	if out == nil || out.Relation != intentdomain.GroupRelationContinuation || out.CandidateID != "i2" {
		t.Fatalf("participation detail lost verified metadata: %+v", out)
	}
	if action := out.DialogueAction; action == nil || action.Action != "answer" || action.Participation != "required" ||
		action.PreviousTaskEffect != "pause" || !action.TaskEffectTargetBound {
		t.Fatalf("public dialogue action = %+v", action)
	}
	raw, err := json.Marshal(out)
	if err != nil || strings.Contains(string(raw), "internal-task-effect-") || strings.Contains(string(raw), "answer@t2") {
		t.Fatalf("public detail disclosed an internal action identity: %s (%v)", raw, err)
	}
	if out.BotName != "群名片" || out.Addressee != "bot" || out.SemanticRelation != "supplement" ||
		out.ResponseNeed != "needed" || out.ReplyPath != string(intentdomain.ReplyPathHistory) || out.Control != "none" {
		t.Fatalf("participation detail lost structured model evidence: %+v", out)
	}
	if len(out.Evidence) != 2 || out.Evidence[0].Ref != "m2" || out.Evidence[0].Text != "Evidence outside the baseline window" || out.Evidence[1].Ref != "m3" || out.Evidence[1].Text != "Current question" {
		t.Fatalf("participation detail returned unauthorized or incorrect evidence: %+v", out.Evidence)
	}
	snapshot.Input.GroupParticipation = false
	if out := groupParticipationDetail(snapshot, filter); out != nil {
		t.Fatalf("participation detail rendered for an inactive path: %+v", out)
	}
	snapshot.Classification.GroupParticipation.ShadowDecision = "reply"
	snapshot.Classification.GroupParticipation.ShadowReason = "focus_followup"
	if out := groupParticipationDetail(snapshot, filter); out == nil || out.ShadowDecision != "reply" || out.ShadowReason != "focus_followup" {
		t.Fatalf("participation detail lost the shadow decision: %+v", out)
	}
}

func TestGetAttachesSnapshotContext(t *testing.T) {
	reader := &snapshotReader{fakeReader: fakeReader{detail: intentcontracts.DecisionRecord{
		ID: 5, Decision: "reply", ReasonCode: "explicit_mention",
		Steps: []intentcontracts.DecisionStep{{
			Index: 1, Phase: "context", NodeID: "context", Detail: map[string]any{"HistoryCount": 1},
		}},
	}}, snapshot: intentdomain.DecisionSnapshot{Input: intentdomain.SnapshotInput{
		Task: intentdomain.Task{Message: intentdomain.Message{MessageID: 8, SenderID: 3, Text: "当前这句话"}},
		Recent: []intentdomain.Message{
			{MessageID: 7, SenderID: 1, IsBot: true, Text: "上一句"},
			{MessageID: 8, SenderID: 3, Text: "当前这句话"},
		},
	}}}
	mux := newServer(reader)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions/5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	var data struct {
		Run struct {
			Nodes []struct {
				NodeID string
				Detail map[string]any
			}
		}
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if len(data.Run.Nodes) != 1 || data.Run.Nodes[0].NodeID != "context" {
		t.Fatalf("nodes = %+v", data.Run.Nodes)
	}
	raw, _ := json.Marshal(data.Run.Nodes[0].Detail["Messages"])
	var messages []struct {
		Text    string
		Current bool
	}
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(messages) != 2 || messages[0].Text != "上一句" || !messages[1].Current || messages[1].Text != "当前这句话" {
		t.Fatalf("messages = %+v", messages)
	}
}

func TestGetProjectsGroupClassification(t *testing.T) {
	for _, historical := range []bool{false, true} {
		result := &intentdomain.GroupParticipationResult{
			Status: "complete", Relation: intentdomain.GroupRelationDirected,
			Addressee: "bot", ResponseNeed: "needed", SemanticRelation: "new",
		}
		if !historical {
			result.ModelAddressee, result.MatchedName = "other", "小折"
			result.NamePosition, result.AddressReason = "middle", "direct_name"
		}
		reader := &snapshotReader{fakeReader: fakeReader{detail: intentcontracts.DecisionRecord{
			ID: 5, Decision: "reply", Steps: []intentcontracts.DecisionStep{{
				Index: 2, Phase: "classify", NodeID: "classify", Status: "executed",
				Summary: "场景=U00 目标=unknown 置信度=0.00",
				Detail:  map[string]any{"Scene": "U00", "Target": "unknown", "Confidence": 0},
			}},
		}}, snapshot: intentdomain.DecisionSnapshot{
			Input: intentdomain.SnapshotInput{
				GroupParticipation: true,
				Task:               intentdomain.Task{Kind: "group", Message: intentdomain.Message{MessageID: 8}},
			},
			Classification: intentdomain.Classification{Available: true, GroupParticipation: result},
		}}
		rec := httptest.NewRecorder()
		newServer(reader).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions/5", nil))
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "U00") {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var env envelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		var got v1.DecisionDetail
		if err := json.Unmarshal(env.Data, &got); err != nil {
			t.Fatal(err)
		}
		if got.GroupParticipation == nil || got.GroupParticipation.ModelAddressee != result.ModelAddressee ||
			got.GroupParticipation.Addressee != "bot" || got.GroupParticipation.MatchedName != result.MatchedName ||
			got.GroupParticipation.NamePosition != result.NamePosition || got.GroupParticipation.AddressReason != result.AddressReason {
			t.Fatalf("group participation = %+v", got.GroupParticipation)
		}
		if len(got.Run.Nodes) != 1 || got.Run.Nodes[0].Detail["ResponseNeed"] != "needed" ||
			!strings.Contains(got.Run.Nodes[0].Summary, "需要回应") || got.Run.Nodes[0].Detail["Confidence"] != nil {
			t.Fatalf("nodes = %+v", got.Run.Nodes)
		}
	}
}

type snapshotReader struct {
	fakeReader
	snapshot intentdomain.DecisionSnapshot
}

func (s *snapshotReader) Snapshot(context.Context, int64) (intentdomain.DecisionSnapshot, error) {
	return s.snapshot, nil
}

func TestGetMissingDecisionReturns404(t *testing.T) {
	mux := newServer(&fakeReader{detail: intentcontracts.DecisionRecord{ID: 1}})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions/999", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestFlowReturnsFixedDefinition(t *testing.T) {
	mux := http.NewServeMux()
	NewHandler(&svc.ServiceContext{}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/flow", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	var data struct {
		FlowVersion string
		Nodes       []struct{ NodeID string }
		Edges       []struct{ EdgeID string }
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode flow: %v", err)
	}
	if data.FlowVersion != intentdomain.FlowVersion || len(data.Nodes) != 6 || len(data.Edges) != 8 {
		t.Fatalf("flow = %+v", data)
	}
}

func TestDialogueEvidenceOnlyShowsRetainedSources(t *testing.T) {
	for _, tc := range []struct {
		label        string
		version      int
		allowHistory bool
	}{
		{"current", intentdomain.GroupParticipationFreezeVersion, true},
		{"legacy v4", 4, true},
		{"legacy v4 without history", 4, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			record := intentcontracts.DecisionRecord{FlowVersion: intentdomain.FlowVersion, Steps: []intentcontracts.DecisionStep{
				{NodeID: intentdomain.NodeContext, Detail: map[string]any{"TurnRefs": []any{"m1", "m2"}}},
				{NodeID: intentdomain.NodeReview, Detail: map[string]any{
					"EvidenceRefs": []any{"m1", "m2"},
					"Judgment":     map[string]any{"addressee": "bot", "refs": []any{"m1", "m2"}},
				}},
				{NodeID: intentdomain.NodeDecision, Detail: map[string]any{
					"ResponseObligation": "direct_name",
					"ObligationRefs":     []any{"m1", "m2"},
				}},
			}}
			input := intentdomain.SnapshotInput{Task: intentdomain.Task{Kind: "private"}}
			input.Policy.AllowHistoryRead = tc.allowHistory
			input.GroupParticipationFreeze = &intentdomain.GroupParticipationFreeze{
				Version: tc.version,
				Window:  json.RawMessage(`{"trigger_id":"m1","messages":[{"id":"m1","text":"retained source"},{"id":"m2","text":"revoked source"}]}`),
				Messages: []intentdomain.ParticipationMessage{
					{Alias: "m1", RowID: 101, PlatformMessageID: 10, SenderID: 11},
					{Alias: "m2", RowID: 102, PlatformMessageID: 20, SenderID: 11},
				},
			}
			messages := []map[string]any{{"sourceRowID": int64(101), "MessageID": int64(10), "SenderID": int64(11), "Text": "retained source"}}
			checked := map[int64]int{}
			attachDialogueEvidence(record, input, messages, func(row int64) bool {
				checked[row]++
				return row == 101
			})
			for _, step := range record.Steps {
				if !tc.allowHistory {
					if len(step.Evidence) != 0 {
						t.Fatalf("unauthorized step = %+v", step)
					}
					continue
				}
				if len(step.Evidence) != 1 || step.Evidence[0].Text != "retained source" || step.Evidence[0].Kind != "m1" {
					t.Fatalf("step = %+v", step)
				}
			}
			payload, err := json.Marshal(record.Steps)
			if err != nil {
				t.Fatal(err)
			}
			revokedChecks := 0
			if tc.allowHistory {
				revokedChecks = 1
			}
			if checked[101] != 0 || checked[102] != revokedChecks || strings.Contains(string(payload), "revoked source") ||
				strings.Contains(string(payload), "SenderID") || strings.Contains(string(payload), "m2") {
				t.Fatalf("checked = %+v, steps = %s", checked, payload)
			}
		})
	}
}

func TestGetDialogueDecisionWithoutSnapshotStripsUnresolvedRefs(t *testing.T) {
	record := intentcontracts.DecisionRecord{ID: 5, FlowVersion: intentdomain.FlowVersion, Steps: []intentcontracts.DecisionStep{
		{NodeID: intentdomain.NodeDecision, Detail: map[string]any{
			"DecisionSource":     "evidence",
			"ResponseObligation": "direct_name",
			"ObligationRefs":     []any{"private-evidence-alias"},
			"Judgment":           map[string]any{"addressee": "bot", "refs": []any{"private-evidence-alias"}},
		}},
	}}
	rec := httptest.NewRecorder()
	newServer(&fakeReader{detail: record}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/intent/decisions/5", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "DecisionSource") ||
		!strings.Contains(body, "direct_name") || strings.Contains(body, "private-evidence-alias") {
		t.Fatalf("status = %d, body = %s", rec.Code, body)
	}
}
