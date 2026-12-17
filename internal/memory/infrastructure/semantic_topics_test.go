package infrastructure

import "testing"

func TestSemanticEvidence(t *testing.T) {
	rows := []snippet{{ID: 1, Root: 1, Speaker: 4}, {ID: 2, Root: 2, Speaker: 4}, {ID: 3, Root: 3, Speaker: 5}}
	for _, raw := range []string{`{"ids":[1,3],"category":"game"}`, `{"ids":[1,4],"category":"game"}`, `{"ids":[1,1],"category":"game"}`, `{"ids":[1],"category":"unknown"}`, "not json"} {
		if _, cat := selectSnippets(raw, rows, 4); cat != "invalid" {
			t.Fatal(raw)
		}
	}
	got, cat := selectSnippets(`{"ids":[1,2],"category":"game"}`, rows, 4)
	if len(got) != 2 || cat != "game" || got[0].ID != 2 || got[1].ID != 1 {
		t.Fatal(got)
	}
}
