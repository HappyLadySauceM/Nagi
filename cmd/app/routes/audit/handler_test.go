package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	"github.com/google/uuid"
)

type fakeReader struct {
	runs     []auditdomain.AIRun
	run      auditdomain.AIRun
	artifact auditdomain.AIArtifact
	err      error
	query    auditdomain.AIRunQuery
}

type fakeSigner struct{ url string }

func (f fakeSigner) Presign(context.Context, auditdomain.AIArtifact) (string, error) {
	return f.url, nil
}

func (f *fakeReader) ListRuns(_ context.Context, query auditdomain.AIRunQuery) ([]auditdomain.AIRun, error) {
	f.query = query
	return f.runs, f.err
}

func (f *fakeReader) GetRun(_ context.Context, id string) (auditdomain.AIRun, error) {
	if f.err != nil {
		return auditdomain.AIRun{}, f.err
	}
	if f.run.ID != id {
		return auditdomain.AIRun{}, auditdomain.ErrNotFound
	}
	return f.run, nil
}

func (f *fakeReader) GetArtifact(_ context.Context, id string) (auditdomain.AIArtifact, error) {
	if f.err != nil {
		return auditdomain.AIArtifact{}, f.err
	}
	if f.artifact.ID != id {
		return auditdomain.AIArtifact{}, auditdomain.ErrNotFound
	}
	return f.artifact, nil
}

var _ auditcontracts.AIReader = (*fakeReader)(nil)

func newServer(reader auditcontracts.AIReader) *http.ServeMux {
	mux := http.NewServeMux()
	NewHandler(&svc.ServiceContext{AIAudit: reader}).Register(mux)
	return mux
}

func TestListRunsPassesFilters(t *testing.T) {
	conversationID := uuid.NewString()
	reader := &fakeReader{runs: []auditdomain.AIRun{{ID: uuid.NewString(), ConversationID: conversationID}}}
	rec := httptest.NewRecorder()
	newServer(reader).ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/api/v1/audit/runs?bot_id=12&conversation_id="+conversationID+"&job_id=4&limit=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if reader.query.BotID != 12 || reader.query.ConversationID != conversationID || reader.query.JobID != 4 || reader.query.Limit != 5 {
		t.Fatalf("query = %+v", reader.query)
	}
	var envelope struct {
		Data struct {
			Items []auditdomain.AIRun `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Data.Items) != 1 {
		t.Fatalf("items = %+v", envelope.Data.Items)
	}
}

func TestListRunsRejectsMalformedFilters(t *testing.T) {
	for _, target := range []string{
		"/api/v1/audit/runs?bot_id=1&conversation_id=bad",
		"/api/v1/audit/runs?bot_id=1&job_id=0",
		"/api/v1/audit/runs?bot_id=1&limit=101",
	} {
		rec := httptest.NewRecorder()
		newServer(&fakeReader{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d", target, rec.Code)
		}
	}
}

func TestGetRunAndArtifactReturnNotFound(t *testing.T) {
	reader := &fakeReader{err: auditdomain.ErrNotFound}
	mux := newServer(reader)
	for _, target := range []string{"/api/v1/audit/runs/" + uuid.NewString(), "/api/v1/audit/artifacts/" + uuid.NewString()} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d: %s", target, rec.Code, rec.Body.String())
		}
	}
}

func TestGetRunSurfacesStorageFailure(t *testing.T) {
	reader := &fakeReader{err: errors.New("database unavailable")}
	rec := httptest.NewRecorder()
	newServer(reader).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/audit/runs/"+uuid.NewString(), nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGetArtifactIncludesFreshReplayURL(t *testing.T) {
	artifact := auditdomain.AIArtifact{ID: uuid.NewString(), Status: "uploaded", Kind: "audio.outbound.synthesized"}
	mux := http.NewServeMux()
	NewHandler(&svc.ServiceContext{
		AIAudit:      &fakeReader{artifact: artifact},
		MediaArchive: fakeSigner{url: "https://media.example/nagi/audio.mp3?temporary=1"},
	}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/audit/artifacts/"+artifact.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			ID  string `json:"ID"`
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.ID != artifact.ID {
		t.Fatalf("id = %q", envelope.Data.ID)
	}
	if envelope.Data.URL != "https://media.example/nagi/audio.mp3?temporary=1" {
		t.Fatalf("url = %q", envelope.Data.URL)
	}
}

func TestReplyContextAuditProjectsMemoryCountsWithoutSourceContent(t *testing.T) {
	input := map[string]json.RawMessage{"history_allowed": []byte(`true`)}
	output := map[string]json.RawMessage{
		"history_requested": []byte(`true`),
		"memory_reads": []byte(`[{"need":"personal_memory","subject_type":"user","allowed":true,"queried":true,
          "hits":2,"subject_hits":1,"usable":1,"outcome":"matched","evidence_strength":["self_report","private material"],
          "subject_id":"hidden sender","source_text":"private material"}]`),
	}
	for _, retained := range []bool{false, true} {
		projection := replyContextMetadata(input, output, retained)
		reads, ok := projection["memory_reads"].([]replyMemoryAudit)
		if !ok || len(reads) != 1 || reads[0].Allowed != true || reads[0].Queried != true {
			t.Fatalf("missing authorized read audit: %+v", projection)
		}
		if retained && (reads[0].Usable != 1 || len(reads[0].EvidenceStrength) != 1 || reads[0].EvidenceStrength[0] != "self_report") ||
			!retained && (reads[0].Usable != 0 || len(reads[0].EvidenceStrength) != 0 || reads[0].Outcome == "matched") {
			t.Fatalf("unexpected memory audit for retained=%t: %+v", retained, reads)
		}
		raw, err := json.Marshal(projection)
		if err != nil || strings.Contains(string(raw), "private material") || strings.Contains(string(raw), "hidden sender") {
			t.Fatalf("sensitive evidence metadata leaked: %s, %v", raw, err)
		}
	}
}

func TestReplySubjectAuditKeepsLeisureScope(t *testing.T) {
	output := map[string]json.RawMessage{
		"subject_materials": []byte(`[{"alias":"member_2","source":"same_group_member","category":"leisure",
			"outcome":"matched","queried":true,"adopted":1,"value":"fixture memory body"},
			{"alias":"member_3","source":"same_group_member","category":"private fixture category","adopted":0}]`),
	}
	raw, err := json.Marshal(replySubjectMetadata(output, true))
	if err != nil || !strings.Contains(string(raw), `"category":"leisure"`) ||
		strings.Contains(string(raw), "fixture memory body") || strings.Contains(string(raw), "private fixture category") {
		t.Fatalf("unexpected sanitized subject materials: %s, %v", raw, err)
	}
}

func TestReplySubjectAuditKeepsEvidenceCountsOnlyWhileRetained(t *testing.T) {
	output := map[string]json.RawMessage{"subject_materials": []byte(`[{"source":"same_group_member","outcome":"matched","adopted":5,"progress_count":3,"episode_count":2}]`)}
	for _, retained := range []bool{true, false} {
		raw, err := json.Marshal(replySubjectMetadata(output, retained))
		if err != nil || !strings.Contains(string(raw), "same_group_member") ||
			strings.Contains(string(raw), `"progress_count":3`) != retained || strings.Contains(string(raw), `"episode_count":2`) != retained {
			t.Fatalf("retained=%t output=%s err=%v", retained, raw, err)
		}
	}
}

func TestTopicAuditRetainsCountsWhenTokensRedacted(t *testing.T) {
	run := auditdomain.AIRun{Events: []auditdomain.AIEvent{{Stage: "memory.topics", Output: []byte(`{"metrics":{"Stage":"intent","Tokens":"[REDACTED]","InputTokens":"[REDACTED]","OutputTokens":"[REDACTED]","ReasoningTokens":"[REDACTED]","Milliseconds":2,"Candidates":0,"Roots":null}}`)}}}
	(&Handler{}).projectRun(t.Context(), nil, &run, false)
	var result map[string]any
	if json.Unmarshal(run.Events[0].Output, &result) != nil || result["ms"] != float64(2) || result["hits"] != float64(0) || result["candidates"] != float64(0) || result["tokens"] != nil {
		t.Fatalf("invalid metrics: %v", result)
	}
}
