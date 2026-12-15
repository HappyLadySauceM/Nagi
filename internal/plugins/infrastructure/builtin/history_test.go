package builtin

import "testing"

func TestHistoryArgumentRange(t *testing.T) {
	q, err := historyArguments(`{"query":"版本","since":"2026-01-01T00:00:00Z","until":"2026-01-02T00:00:00Z","with_context":true}`)
	if err != nil || !q.WithContext || !q.Until.After(q.After) {
		t.Fatal(q, err)
	}
	if _, err := historyArguments(`{"since":"2026-01-01T00:00:00Z","until":"2025-12-01T00:00:00Z"}`); err == nil {
		t.Fatal("reversed range")
	}
}
