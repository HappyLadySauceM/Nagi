package directory

import (
	"net/http/httptest"
	"testing"
)

func TestContactHistoryRequiresOneOwner(t *testing.T) {
	for _, params := range []string{"bot_id=1", "bot_id=1&user_id=2&group_id=3", "user_id=2", "user_id=2&bot_id=1&before=-1", "user_id=2&bot_id=1&anchor=9&before=8", "bot_id=1&group_id=4&from=wrong"} {
		if _, ok := historyQuery(httptest.NewRequest("GET", "/api/v1/conversations?"+params, nil)); ok {
			t.Fatalf("accepted %s", params)
		}
	}
	q, ok := historyQuery(httptest.NewRequest("GET", "/api/v1/conversations?bot_id=1&user_id=2&anchor=91234567890123456", nil))
	if !ok || q.BotID != 1 || q.UserID != 2 || q.Anchor != 91234567890123456 {
		t.Fatalf("bad query: %+v", q)
	}
}
