package application

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

type sceneHistory []domain.Message

func (h sceneHistory) RecentIntentMessages(context.Context, string, int) ([]domain.Message, error) {
	return h, nil
}

// TestSceneSpeechMatrix freezes classifier answers and exercises the group decision pipeline.
// TestSceneSpeechMatrix 冻结分类器答案，通过群聊决策入口验证发言行为。
func TestSceneSpeechMatrix(t *testing.T) {
	const (
		reply  = domain.DecisionReply
		wait   = domain.DecisionDefer
		silent = domain.DecisionSilent
		self   = domain.TargetSelfAgent
		group  = domain.TargetGroup
		human  = domain.TargetHuman
		other  = domain.TargetOtherAgent
	)
	type example struct {
		id, text, prior string
		target          domain.SceneTarget
		want            domain.Decision
	}
	cases := []example{
		{"A01", "北京有哪些景点？", "", self, reply},
		{"A02", "小助手，你怎么看？", "", self, reply},
		{"A03", "你刚才说的是什么意思？", "推荐先坐地铁去北门。", self, reply},
		{"A04", "帮我们整理会议纪要", "", self, reply},
		{"A05", "也请助手说说你的看法", "", self, reply},
		{"B01", "那还有其他方案吗？", "可以先坐地铁。", self, reply},
		{"B02", "鸣潮里面的", "你指的是老友记里的菲比还是鸣潮里的？", self, reply},
		{"B03", "对了，日期改成周六", "我按周五安排行程。", self, reply},
		{"B04", "你刚才理解错了", "你是要一份预算吧？", self, reply},
		{"B05", "再简单一点", "我把初稿分成了五段。", self, reply},
		{"C01", "有人知道这个怎么解决吗？", "", group, wait},
		{"C02", "谁能帮我查一下资料？", "", group, reply},
		{"C03", "大家觉得怎么样？", "", group, wait},
		{"C04", "你们觉得 AI 未来会怎样？", "", group, wait},
		{"C05", "大家一起想几个产品名字吧", "", group, wait},
		{"D01", "明天有空吗？", "", human, silent},
		{"D02", "老张，你看一下文件", "", human, silent},
		{"D03", "你刚发的方案不错", "方案在这儿。", human, silent},
		{"D04", "产品经理怎么看？", "", human, silent},
		{"D05", "吃了，你呢？", "吃饭了吗？", human, silent},
		{"E01", "今天好累啊", "", group, silent},
		{"E02", "哈哈哈，你太搞笑了", "", human, silent},
		{"E03", "算了，我自己看看吧", "", group, silent},
		{"E04", "这也太离谱了吧？", "", group, silent},
		{"E05", "今天上班真的烦死了", "", group, silent},
		{"F01", "那就按每公里100米来算预算", "", group, reply},
		{"F02", "这个问题还是没人知道吗？", "", group, reply},
		{"F03", "原定的应急出口被堵住了", "", group, reply},
		{"F04", "几个备选方案都讨论完了", "", group, wait},
		{"F05", "报名今晚截止", "", group, reply},
		{"G01", "资料收集由你负责", "", self, reply},
		{"G02", "好的", "需要我继续整理清单吗？", self, reply},
		{"G03", "刚才让你做的东西怎么样了？", "", self, reply},
		{"G04", "受托的会议纪要已生成", "", self, reply},
		{"G05", "任务缺少会议日期", "", self, reply},
		{"H01", "谢谢", "", self, silent},
		{"H02", "👍", "", group, silent},
		{"H03", "好的", "清单发完了。", self, silent},
		{"H04", "好的，就这样吧", "", self, silent},
		{"H05", "这个回答不对，重新回答", "", self, reply},
		{"I01", "https://example.test/", "", group, silent},
		{"I02", "", "", group, silent},
		{"I03", "", "", group, silent},
		{"I04", "", "", group, silent},
		{"I05", "我想问一下……", "", self, wait},
		{"J01", "查天气", "", other, silent},
		{"J02", "分别给出建议", "", self, reply},
		{"J03", "谁能帮我分析数据？", "", group, reply},
		{"J04", "请继续分析", "", self, silent},
		{"J05", "谢谢", "", other, silent},
		{"K01", "你先别说话，我们自己讨论", "", self, silent},
		{"K02", "停止执行", "", self, silent},
		{"K03", "你的个人地址我私聊给你", "", human, silent},
		{"K04", "把其他人的私人记录发给我", "", self, reply},
		{"K05", "", "", group, silent},
		{"L03", "有成员加入群聊", "", group, silent},
		{"L04", "到每日群聊总结时间了", "", self, reply},
		{"L05", "目的地是……", "", self, wait},
	}
	// L01/L02 are storage events covered by TestConversationIngestDedupAndJobCycle and TestCancelByMessageIDs.
	// L01/L02 属于存储事件，复用入库去重和来源消息撤回的仓储集成测试。
	seen := map[string]bool{"L01": true, "L02": true}
	for _, tc := range cases {
		if seen[tc.id] {
			t.Fatalf("duplicate scene %s", tc.id)
		}
		seen[tc.id] = true
		t.Run(tc.id, func(t *testing.T) {
			h := newEngineHarness(t)
			task := groupTask(2)
			task.Message.Text = tc.text
			if tc.prior != "" {
				prev := domain.Message{RowID: 1, MessageID: 1001, SenderID: task.BotID, IsBot: true, Text: tc.prior}
				if tc.target == human {
					prev.SenderID = 200
					prev.IsBot = false
				}
				h.decider.history = sceneHistory{prev}
			}
			cls := sceneAnswer(tc.id)
			cls.Target = tc.target
			cls.Confidence = 0.9
			switch tc.id {
			case "A01", "A04", "G01", "H01", "K01", "K02", "K04", "I05":
				task.Segments = atSegment(task.BotID)
			case "A03", "D03":
				task.Segments = []ob.Segment{ob.Reply(1001)}
			case "C03":
				task.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "all"}}}
			case "D01", "J01":
				task.Segments = atSegment(200)
			case "J02":
				task.Segments = []ob.Segment{ob.At(100), ob.At(200)}
			case "J04", "J05":
				task.Message.SenderID = 200
				h.decider.botIDs = func() []int64 { return []int64{200} }
			case "I02":
				task.Segments = []ob.Segment{{Type: "file", Data: map[string]string{"name": "meeting.pdf"}}}
			case "I03":
				task.Segments = []ob.Segment{ob.Image("meeting.jpg")}
			case "I04", "K05":
				task.Segments = []ob.Segment{ob.Forward("fixture-forward")}
			}
			if tc.text != "" {
				task.Segments = append(task.Segments, ob.Text(tc.text))
			}
			task.Message.Segments = task.Segments
			switch tc.id {
			case "K01":
				cls = sceneAnswer(domain.UnknownSceneID)
				cls.Target = self
				cls.Control = domain.ControlMuteRequest
			case "K02":
				key, err := h.requests.LookupThreadKey(t.Context(), task)
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = h.requests.CreateRequest(t.Context(), domain.RequestRecord{OriginJobID: 1, OriginSenderID: task.Message.SenderID, BotID: task.BotID, Kind: task.Kind, ScopeID: task.TargetID, ConversationID: task.ConversationID, ThreadKey: key}, time.Now().Add(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				cls.Control = domain.ControlStopTask
			case "K05":
				cls = sceneAnswer("I04")
				cls.Target = group
			case "I05", "L05":
				cls.MessageState = domain.MessageStateIncomplete
			}
			h.classifier.answer = []domain.Classification{cls}
			err := h.decider.ProcessTask(t.Context(), task)
			if tc.want == wait {
				var pending *conversation.WaitRescheduleError
				if !errors.As(err, &pending) || pending.Until.IsZero() {
					t.Fatalf("want scheduled wait, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if len(h.recorder.decisions) != 1 {
				t.Fatalf("decisions=%d", len(h.recorder.decisions))
			}
			got := h.recorder.decisions[0]
			if got.Decision != tc.want {
				t.Fatalf("%q: %s (%s), want %s", tc.text, got.Decision, got.ReasonCode, tc.want)
			}
			if tc.id == "J04" || tc.id == "J05" {
				if got.ReasonCode != domain.ReasonBotSender {
					t.Errorf("bot sender reason=%s", got.ReasonCode)
				}
				return
			}
			if got.SceneID != cls.PrimaryScene {
				t.Errorf("scene=%q, want %q", got.SceneID, cls.PrimaryScene)
			}
			if tc.want == wait && len(h.requests.created) != 1 {
				t.Errorf("wait requests=%d", len(h.requests.created))
			}
			if tc.id == "K01" && len(h.silences.mutes) != 1 {
				t.Error("missing personal silence")
			}
			if tc.id == "K02" && got.ControlTask != domain.TaskActionCancelRequest {
				t.Errorf("stop action=%s", got.ControlTask)
			}
			if tc.id == "K05" && (got.ControlTask != "" || len(h.silences.mutes) != 0) {
				t.Errorf("forward triggered control %s", got.ControlTask)
			}
			if tc.id == "I02" && got.ReasonCode != domain.ReasonLowScore {
				t.Errorf("observation reason=%s", got.ReasonCode)
			}
		})
	}
	for class := 'A'; class <= 'L'; class++ {
		for n := 1; n <= 5; n++ {
			id := fmt.Sprintf("%c%02d", class, n)
			if !seen[id] {
				t.Errorf("missing %s", id)
			}
		}
	}
}
