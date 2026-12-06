package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type handlerMemoryRepo struct{}

func (handlerMemoryRepo) Insert(context.Context, domain.Memory) (string, error) { return "", nil }
func (handlerMemoryRepo) Get(context.Context, string) (domain.Memory, bool, error) {
	return domain.Memory{}, false, nil
}
func (handlerMemoryRepo) Update(context.Context, domain.Memory) error  { return nil }
func (handlerMemoryRepo) Delete(context.Context, string) (bool, error) { return false, nil }
func (handlerMemoryRepo) List(context.Context, domain.ListFilter) ([]domain.Memory, int64, error) {
	return nil, 0, nil
}
func (handlerMemoryRepo) FindSame(context.Context, int64, domain.Visibility, string, string) (domain.Memory, bool, error) {
	return domain.Memory{}, false, nil
}
func (handlerMemoryRepo) SearchVisible(context.Context, domain.SearchRequest) ([]domain.Memory, error) {
	return nil, nil
}
func (handlerMemoryRepo) ListExtractionJobs(context.Context, domain.ExtractionJobFilter) ([]domain.ExtractionJob, int64, error) {
	return []domain.ExtractionJob{}, 0, nil
}
func (handlerMemoryRepo) GetExtractionJob(context.Context, string) (domain.ExtractionJob, bool, error) {
	return domain.ExtractionJob{}, false, nil
}
func (handlerMemoryRepo) RetryExtractionJob(context.Context, string, int) (bool, error) {
	return false, nil
}

func TestGetRejectsMalformedMemoryID(t *testing.T) {
	service, err := memoryapp.NewService(handlerMemoryRepo{})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := NewHandler(&svc.ServiceContext{Memory: service})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/memories/not-a-uuid?bot_id=1&kind=group&scope_id=700", nil)
	req.SetPathValue("id", "not-a-uuid")
	rec := httptest.NewRecorder()
	h.Get(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid memory id") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestListExtractionJobsRequiresBotID(t *testing.T) {
	service, err := memoryapp.NewService(handlerMemoryRepo{})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := NewHandler(&svc.ServiceContext{Memory: service})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/memory-extraction/jobs", nil)
	rec := httptest.NewRecorder()
	h.ListExtractionJobs(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestListExtractionJobsReturnsSafeEnvelope(t *testing.T) {
	service, err := memoryapp.NewService(handlerMemoryRepo{})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := NewHandler(&svc.ServiceContext{Memory: service})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/memory-extraction/jobs?bot_id=1", nil)
	rec := httptest.NewRecorder()
	h.ListExtractionJobs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"items"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestRetryExtractionJobRejectsMalformedID(t *testing.T) {
	service, err := memoryapp.NewService(handlerMemoryRepo{})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := NewHandler(&svc.ServiceContext{Memory: service})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/memory-extraction/jobs/not-a-uuid/retry", nil)
	req.SetPathValue("id", "not-a-uuid")
	rec := httptest.NewRecorder()
	h.RetryExtractionJob(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestRecallPreviewExampleReturnsAudit verifies the read-only example preview
// exposes hit keywords and selection reasons without touching the repository.
// TestRecallPreviewExampleReturnsAudit 验证只读示例预览返回命中词与选入原因，
// 且不访问仓库。
func TestRecallPreviewExampleReturnsAudit(t *testing.T) {
	service, err := memoryapp.NewService(handlerMemoryRepo{})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := NewHandler(&svc.ServiceContext{Memory: service})
	rec := httptest.NewRecorder()
	h.RecallPreview(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memories/recall-preview", strings.NewReader(`{"preview_mode":"example","query":"咖啡","subject_type":"unknown"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			Items     []map[string]any
			NoKeyword bool
			Limit     int
			Reason    string
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(envelope.Data.Items) != 1 || envelope.Data.NoKeyword {
		t.Fatalf("preview = %+v", envelope.Data)
	}
	item := envelope.Data.Items[0]
	if item["SubjectMatch"] != "shared" || item["SelectionReason"] != "shared_fallback" {
		t.Fatalf("item audit = %#v", item)
	}
	keywords, _ := item["HitKeywords"].([]any)
	if len(keywords) != 1 || keywords[0] != "咖啡" {
		t.Fatalf("hit keywords = %#v", item["HitKeywords"])
	}

	rec = httptest.NewRecorder()
	h.RecallPreview(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memories/recall-preview", strings.NewReader(`{"preview_mode":"example","query":"hi"}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"NoKeyword":true`) {
		t.Fatalf("hi preview status = %d body=%s", rec.Code, rec.Body.String())
	}
}
