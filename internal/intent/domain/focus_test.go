package domain

import (
	"testing"
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestFocusContinuation(t *testing.T) {
	cases := []struct {
		name, prompt, text string
		age                time.Duration
		segment            ob.SegmentType
		want               string
	}{
		{"choice across titles", "你是指《老友记》里的菲比，还是游戏《鸣潮》里的角色？或者其他人？", "鸣潮里面的", 300 * time.Second, "", ReasonFocusChoice},
		{"open clarification", "你说的是哪个作品里的角色？", "星海里面的", 120 * time.Second, "", ReasonFocusChoice},
		{"unrelated to open clarification", "你说的是哪个作品里的角色？", "今天晴天", time.Second, "", ""},
		{"unrelated short answer", "你要橘子还是苹果？", "早上好", time.Second, "", ""},
		{"choice after expiry", "短篇还是长篇？", "长篇", 301 * time.Second, "", ""},
		{"invited topic switch", "可以呀，我能联网搜索，你想查什么发我就行。", "你知道文明6嘛？", 120 * time.Second, "", ReasonFocusQuestion},
		{"requested picture", "可以发张截图吗？", "", 180 * time.Second, ob.SegImage, ReasonFocusMaterial},
		{"verb material recipient", "发截图给我。", "", time.Second, ob.SegImage, ReasonFocusMaterial},
		{"negated material", "不要发截图给我。", "", time.Second, ob.SegImage, ""},
		{"excluded material", "不要发图，请发链接。", "", time.Second, ob.SegImage, ""},
		{"requested alternative", "不要发图，请发链接。", "https://example.test/topic", time.Second, "", ReasonFocusMaterial},
		{"wrong medium", "请发链接", "", time.Second, ob.SegImage, ""},
		{"requested link", "请发链接", "https://example.test/topic", time.Second, "", ReasonFocusMaterial},
		{"requested file", "请上传文件", "", time.Second, "file", ReasonFocusMaterial},
		{"yes to confirmation", "需要我继续整理吗？", "好的", time.Second, "", ReasonFocusConfirmation},
		{"ordinary followup", "这个功能可以打开。", "那怎么打开呢？", 90 * time.Second, "", ReasonFocusFollowup},
		{"ordinary expired", "这个功能可以打开。", "那怎么打开呢？", 91 * time.Second, "", ""},
		{"ordinary unrelated question", "这个功能可以打开。", "你知道这部电影吗？", time.Second, "", ""},
		{"ordinary statement", "这个功能可以打开。", "今天晴天", time.Second, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := testInput("group", testPolicy())
			in.Task.Message.Text = tc.text
			in.Task.Message.CreatedAt = in.Now
			in.Focus = &FocusTurn{Text: tc.prompt, SentAt: in.Now.Add(-tc.age)}
			if tc.segment != "" {
				in.Task.Segments = []ob.Segment{{Type: tc.segment}}
			}
			cls := classified("C01", nil)
			if tc.want == ReasonFocusChoice {
				cls.PrimaryScene = "D01"
				cls.Target = TargetHuman
			}
			if got := FocusContinuation(in, cls); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if tc.want != "" {
				hard := EvaluateHardRules(in, cls, MetadataSignals{})
				if hard.RuleID != "R09" || hard.Action != DecisionReply || hard.ReasonCode != tc.want {
					t.Fatal(hard)
				}
				in.Task.Message.CreatedAt = in.Focus.SentAt.Add(-time.Second)
				if got := FocusContinuation(in, cls); got != "" {
					t.Fatalf("future outbound accepted: %q", got)
				}
			}
		})
	}
}

func TestFocusHardRulePriority(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		segments   []ob.Segment
		focus      bool
		meta       MetadataSignals
		want       string
	}{
		{"mixed mention", "那怎么办？", []ob.Segment{ob.At(100), ob.At(200)}, true, MetadataSignals{Explicit: true}, ReasonFocusOther},
		{"other without focus", "那怎么办？", []ob.Segment{ob.At(200)}, false, MetadataSignals{}, ReasonFocusOther},
		{"other quoted", "那怎么办？", []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "222"}}}, false, MetadataSignals{}, ReasonFocusOther},
		{"named recipient despite invitation", "小王你知道文明6吗？", nil, true, MetadataSignals{}, ReasonFocusOther},
		{"group despite invitation", "大家知道文明6吗？", nil, true, MetadataSignals{}, ReasonFocusOther},
		{"reported question", "小陈问：“你知道文明6吗？”", nil, true, MetadataSignals{}, ReasonFocusOther},
		{"quoted question", "“你知道文明6吗？”", nil, true, MetadataSignals{}, ReasonFocusOther},
		{"end despite B02", "谢谢啦！", nil, true, MetadataSignals{}, ReasonFocusClosed},
		{"mute", "那怎么办？", nil, true, MetadataSignals{Silenced: true}, ReasonSilenced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := testInput("group", testPolicy())
			in.Task.BotID = 100
			in.Task.Segments = tc.segments
			in.Task.Message.Text = tc.text
			in.Task.Message.CreatedAt = in.Now
			in.Recent = []Message{{MessageID: 222, SenderID: 200}}
			if tc.focus {
				in.Focus = &FocusTurn{Text: "有问题可以问我。", SentAt: in.Now.Add(-time.Second)}
			}
			cls := classified("B02", func(c *Classification) { c.Target = TargetSelfAgent })
			hard := EvaluateHardRules(in, cls, tc.meta)
			if hard.Action != DecisionSilent || hard.ReasonCode != tc.want {
				t.Fatal(hard)
			}
		})
	}
}
