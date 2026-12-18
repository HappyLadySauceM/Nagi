package application

import (
	"context"
	"strings"
	"testing"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func TestCurrentPageReply(t *testing.T) {
	const link = "https://www.mcmod.cn/modpack/1115.html"
	for _, tc := range []struct {
		text                 string
		granted, fail, fetch bool
	}{
		{"就是这个" + link + "。https://example.org", true, false, true},
		{link, false, false, false},
		{link, true, true, true},
		{"你没有联网搜索功能嘛？", true, false, false},
	} {
		task := groupTaskForAgent()
		task.Message.Text = tc.text
		task.ReplyPlan = &intentdomain.ReplyPlan{Participation: intentdomain.ParticipationRequired, ReplyStyle: intentdomain.ReplyStyleCompleteTask, Action: "answer"}
		policies := enabledGroupPolicy()
		for key, policy := range policies {
			policy.ToolPermissions = map[string]bool{"web.search": tc.granted}
			policies[key] = policy
		}
		runtime := &fakeRuntime{text: "收到。"}
		r := newReplier(t, runtime, &fakeSender{}, &fakeRecorder{}, policies)
		calls := 0
		r.readPage = func(_ context.Context, address string) (string, error) {
			calls++
			if address != link {
				t.Errorf("read %q", address)
			}
			if tc.fail {
				return "", context.DeadlineExceeded
			}
			return "网页内容", nil
		}
		if err := r.ExecuteReply(t.Context(), task, []intentdomain.Message{{Text: "https://example.org", SenderID: 300}}); err != nil {
			t.Fatal(err)
		}
		m := runtime.req.Messages
		if calls > 1 || (calls == 1) != tc.fetch || strings.Contains(m[0].Content, "已授权联网搜索") != tc.granted ||
			strings.Contains(m[0].Content, "未读到链接正文") != tc.fail ||
			strings.Contains(m[len(m)-1].Content, "网页内容") != (tc.fetch && !tc.fail) || tc.fetch && !tc.fail && !runtime.req.DisableTools {
			t.Errorf("case %+v, calls %d", tc, calls)
		}
	}
}
