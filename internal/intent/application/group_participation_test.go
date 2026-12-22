package application

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func dialogue85Window() RelationShadowInput {
	return RelationShadowInput{ConversationKind: "group", HistoryAllowed: true, SelfSender: "agent", SelfNames: map[string]string{"call": "nagi"}, TriggerID: "m14",
		Messages: []RelationShadowMessage{
			{ID: "m12", Sender: "member_1", PlatformMessageID: -112, AtMS: -23000, Text: "nagi 在不在？", rowID: 12, senderID: 1},
			{ID: "m13", Sender: "agent", PlatformMessageID: 113, AtMS: -22260, Text: "在，怎么啦？", rowID: 13, senderID: 9},
			{ID: "m14", Sender: "member_1", PlatformMessageID: 114, Text: "你知道我喜欢吃什么嘛？", rowID: 14, senderID: 1},
		}, Interactions: []RelationShadowInteraction{{ID: "i1", interactionID: "delivered", version: 2,
			Turns: []RelationShadowTurn{{SourceID: "m12", ReplyID: "m13", Current: true, Kind: "general", sourceRowID: 12, replyRowID: 13}}}}}
}

func participationTestWindow() RelationShadowInput {
	return RelationShadowInput{ConversationKind: "group", HistoryAllowed: true, SelfSender: "agent", SelfNames: map[string]string{"call": "Nagi"}, TriggerID: "m4",
		Messages: []RelationShadowMessage{
			{ID: "m1", Sender: "member_1", PlatformMessageID: 101, Text: "火星有多大？"},
			{ID: "m2", Sender: "agent", PlatformMessageID: 102, Text: "大约 6779 公里。"},
			{ID: "m3", Sender: "member_2", PlatformMessageID: 103, Text: "这个游戏我玩过。"},
			{ID: "m4", Sender: "member_1", PlatformMessageID: 104, rowID: 4, senderID: 1, Text: "你知道文明6嘛？"},
		}, Interactions: []RelationShadowInteraction{{ID: "i1", interactionID: "first", version: 2, Turns: []RelationShadowTurn{{SourceID: "m1", ReplyID: "m2", Current: true, sourceRowID: 1, replyRowID: 2}}}}}
}

func TestGroupParticipationChecksNameAgainstCurrentText(t *testing.T) {

	for _, tc := range []struct {
		name, text, model, need, position, reason, addressee string
		segments                                             []ob.Segment
		history, historyAuthorized, image                    bool
		want                                                 domain.Decision
	}{
		{name: "issue #71", text: "nagi 在不在？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "连写的句中呼语", text: "我想问下NaGi你怎么看？", model: "unknown", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "主题后没有停顿", text: "这个报错nagi你怎么看？", model: "group", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "名字后没有空格", text: "nagi这个报错怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "无停顿的句末呼语", text: "你觉得呢nagi", model: "group", position: "end", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "有间隔的主题问句", text: "nagi 这个报错怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "完整名字后承接一般问句", text: "nagi Python 里怎么读文件？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "群名片", text: "你先等下，白鹭姐你怎么看？", model: "other", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "QQ 昵称", text: "能解释一下吗，花海？", model: "other", position: "end", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "引用其他人的发言", text: "nagi 在不在？", model: "other", segments: []ob.Segment{ob.Reply(401), ob.Text("nagi 在不在？")}, history: true, historyAuthorized: true, position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "真实艾特在呼语前", text: "nagi帮我分析一下", model: "other", segments: []ob.Segment{ob.At(55), ob.Text(" nagi帮我分析一下")}, position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "公开谈论", text: "大家知道nagi在不在吗？", model: "bot", position: "middle", reason: domain.AddressReference, addressee: "group", want: domain.DecisionSilent},
		{name: "转述", text: "nagi 昨天说了什么？", model: "bot", position: "start", reason: domain.AddressReference, addressee: "unknown", want: domain.DecisionSilent},
		{name: "转述后另有问句", text: "nagi 已经说了不需要了，你还问我做什么？", model: "other", position: "start", reason: domain.AddressReference, addressee: "other", want: domain.DecisionSilent},
		{name: "引号未闭合仍为转述", text: "群友刚发了一句：“nagi你怎么看？", model: "other", position: "middle", reason: domain.AddressReference, addressee: "other", want: domain.DecisionSilent},
		{name: "第二个真实呼语", text: "nagi，这个我先看看，小陈，你觉得呢？", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "明确改问", text: "nagi不用回答了，我问小陈", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "改问普通全名", text: "nagi，我改问王小明怎么配置？", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "把当前主题交给另一听者", text: "nagi，这个还是问王小明吧，怎么配置？", model: "bot", position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "改问真实艾特", text: "nagi，这个我改问怎么配置？", model: "bot", segments: []ob.Segment{ob.Text("nagi，这个我改问"), ob.At(55), ob.Text("怎么配置？")}, position: "start", reason: domain.AddressRedirect, addressee: "other", want: domain.DecisionSilent},
		{name: "真实艾特是方案的作者", text: "nagi，帮我看看 的方案", model: "other", segments: []ob.Segment{ob.Text("nagi，帮我看看"), ob.At(55), ob.Text("的方案")}, position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "改用同一机器人的群名片", text: "nagi，还是问白鹭姐你，这个怎么部署？", model: "other", position: "middle", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "交给我不是改向", text: "nagi，把这个交给我，你看看", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "提问主题不是改问对象", text: "nagi，我问一下这个报错怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "重提问题不是改向", text: "nagi，我再问个问题，这怎么处理？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "建议问主题不是改向", text: "nagi，还是问下阈值范围怎么设比较好？", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "待翻译内容中的第二个称呼", text: "nagi，你觉得下面这句怎么翻译？“先等等，小陈你怎么看？”", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "明天不是改向", text: "nagi，明天，你帮忙看看", model: "other", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionReply},
		{name: "致谢", text: "nagi谢谢", model: "other", need: "none", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionSilent},
		{name: "单独称呼", text: "nagi", model: "other", need: "none", position: "start", reason: domain.AddressDirectName, addressee: "bot", want: domain.DecisionSilent},
		{name: "截断正文", text: "nagi 在不在？" + strings.Repeat("字", 256), model: "other", addressee: "other", want: domain.DecisionSilent},
		{name: "截短昵称", text: "nag在不在？", model: "other", addressee: "other", want: domain.DecisionSilent},
		{name: "引用无历史授权", text: "nagi 在不在？", model: "other", segments: []ob.Segment{ob.Reply(401), ob.Text("nagi 在不在？")}, history: true, addressee: "other", want: domain.DecisionSilent},
		{name: "URL 或复合词", text: "看 https://foo.example/nagi 和 nagios", model: "bot", addressee: "bot", want: domain.DecisionSilent},
		{name: "不能从图片说明提取", text: "看图", model: "bot", image: true, segments: []ob.Segment{ob.Text("看图"), {Type: ob.SegImage}}, addressee: "bot", want: domain.DecisionSilent},
		{name: "不能从历史提取", text: "这个呢？", model: "bot", history: true, historyAuthorized: true, addressee: "bot", want: domain.DecisionSilent},
		{name: "不能拼接跨图片正文片段", text: "nagi 在不在？", model: "other", segments: []ob.Segment{ob.Text("na"), {Type: ob.SegImage}, ob.Text("gi 在不在？")}, addressee: "other", want: domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			in := domain.Input{GroupParticipation: true, Now: now,
				CallIdentity: &domain.CallIdentity{BotID: 22, CallName: "nagi", GroupNickname: "白鹭姐", QQNickname: "花海"},
				Task: domain.Task{BotID: 22, TargetID: 91, Kind: "group", ConversationID: "test-group", Segments: tc.segments,
					Message: domain.Message{RowID: 2, MessageID: 402, SenderID: 44, CreatedAt: now, Text: tc.text}},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: tc.historyAuthorized, ReplyMode: scope.ModeIntentBased},
			}
			if tc.history {
				in.Recent = []domain.Message{{RowID: 1, MessageID: 401, SenderID: 55, CreatedAt: now.Add(-time.Second), Text: "nagi 在不在？"}}
			}
			window, err := BuildRelationShadowInput(in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.image {
				window.CurrentImage = map[string]string{"description": "nagi 在不在？"}
			}
			action := map[string]string{"bot": "new_to_bot", "group": "to_group", "other": "to_other", "unknown": "uncertain"}[tc.model]
			if tc.need == "none" {
				action = "ack"
			}
			cls, _, err := RunDialogueParticipation(window, func() ([]byte, error) {
				return v4Answer(window.TriggerID, action, nil), nil
			}, nil)
			p := cls.GroupParticipation
			if err != nil || !cls.Available || p.AddressReason != tc.reason || p.NamePosition != tc.position {
				t.Fatalf("收话证据 = %+v, want %s/%s", p, tc.reason, tc.position)
			}
			if rule := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); rule.Action != tc.want {
				t.Fatalf("回复规则 = %+v, want %s", rule, tc.want)
			}
		})
	}
}

func TestGroupParticipationNameDoesNotGrantControlOrBypassPolicy(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].Text = "我想问下nagi你能不能停一下"
	window.Messages[3].QQ.Mentions = []string{"member_2"}
	input := domain.Input{GroupParticipation: true,
		Task:   domain.Task{Kind: "group", BotID: 22, TargetID: 91, Message: domain.Message{SenderID: 44}, Segments: []ob.Segment{ob.At(55)}},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased}}

	for _, control := range []string{"mute_request", "unmute_request", "stop_task", "overreach_request"} {
		answer := ParseGroupParticipation(window, v4Answer("m4", "to_other", map[string]any{"control": control}))
		if p := answer.GroupParticipation; p.SemanticControl != domain.ControlIntent(control) || answer.Control != domain.ControlNone {
			t.Fatalf("点名扩大了 %s 的控制权限: %+v / %s", control, p, answer.Control)
		}
		if rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{}); rule.Action != domain.DecisionSilent || rule.TaskAction != "" {
			t.Fatalf("未授权的控制产生回复或副作用: %+v", rule)
		}
	}
	ordinary := v4Answer("m4", "new_to_bot", nil)
	answer := ParseGroupParticipation(window, ordinary)
	if rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{Silenced: true}); rule.ReasonCode != domain.ReasonSilenced {
		t.Fatalf("静默未生效: %+v", rule)
	}
	mentionOnly := input
	mentionOnly.Policy.ReplyMode = scope.ModeMentionOnly
	mentionOnly.Task.Segments = nil
	if rule := domain.EvaluateHardRules(mentionOnly, answer, domain.MetadataSignals{}); rule.ReasonCode != domain.ReasonNotAddressed {
		t.Fatalf("仅 @ 模式接受了正文成为寻址: %+v", rule)
	}
	window.Messages[3].QQ.Mentions = []string{"all"}
	input.Task.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "all"}}}
	if rule := domain.EvaluateHardRules(input, ParseGroupParticipation(window, ordinary), domain.MetadataSignals{}); rule.Action != domain.DecisionSilent {
		t.Fatalf("@全体消息通过正文获得了定向回复: %+v", rule)
	}
}

func TestLegacyTrailingNameCallWithUnicodeCase(t *testing.T) {
	window := participationTestWindow()
	window.legacyNameAddress = true
	window.SelfNames = map[string]string{"call_name": "Kagi"}
	window.Messages[3].Text = "能解释这个吗，KAGI？"
	answer := ParseGroupParticipation(window, v4Answer("m4", "new_to_bot", nil))
	if p := answer.GroupParticipation; !answer.Available || p.Relation != domain.GroupRelationDirected {
		t.Fatalf("旧句尾称呼的 Unicode 大小写核验失败: %+v", p)
	}
}

func v4Answer(trigger, action string, overrides map[string]any) []byte {
	answer := map[string]any{
		"action": action, "previous_task_effect": domain.PreviousTaskEffect{Effect: "keep"},
		"task_effect_evidence": "none", "previous_task_progress": "none",
		"information_needs": []string{}, "capability_needs": []string{}, "social_intent": "none",
		"memory_action": "none", "control": "none", "refs": []string{trigger},
	}
	for key, value := range overrides {
		answer[key] = value
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestV4CandidateActionRestoresDeliveredIDs(t *testing.T) {
	for _, tc := range []struct {
		name, action, participation string
		prepare                     func(*RelationShadowInput)
		bound, available            bool
	}{
		{"answer despite interruption", "answer@t2", domain.ParticipationRequired, nil, true, true},
		{"revise", "revise@t2", domain.ParticipationRequired, nil, true, true},
		{"follow up", "follow_up@t2", domain.ParticipationRequired, nil, true, true},
		{"social return", "social_return@t2", domain.ParticipationRequired, func(w *RelationShadowInput) {
			w.Interactions[0].Turns[0].Kind = "invitation"
		}, true, true},
		{"temporary interruption", "to_other", domain.ParticipationSilent, nil, false, true},
		{"active alone does not answer", "ack", domain.ParticipationSilent, nil, false, true},
		{"explicit other before old task", "revise@t2", domain.ParticipationSilent, func(w *RelationShadowInput) { w.Messages[3].QQ.Mentions = []string{"member_2"} }, false, true},
		{"reply to bot is evidence, not a mandatory answer", "ack", domain.ParticipationSilent, func(w *RelationShadowInput) { w.Messages[3].QQ.Replies = []string{"m2"} }, false, true},
		{"foreign owner", "answer@t2", "", func(w *RelationShadowInput) { w.Messages[0].Sender = "member_2" }, false, false},
		{"forged candidate", "answer@t3", "", nil, false, false},
		{"missing receipt", "answer@t2", "", func(w *RelationShadowInput) { w.Messages[1].PlatformMessageID = 0 }, false, false},
		{"history denied", "answer@t2", "", func(w *RelationShadowInput) { w.HistoryAllowed = false }, false, false},
		{"old active", "answer@t2", "", func(w *RelationShadowInput) { w.Messages[3].AtMS = (6 * time.Minute).Milliseconds() }, false, false},
		{"unrelated paused task", "answer@t2", "", func(w *RelationShadowInput) {
			w.Interactions[0].Paused = true
			w.Messages[3].AtMS = (20 * time.Minute).Milliseconds()
		}, false, false},
		{"paused restoration", "answer@t2", domain.ParticipationRequired, func(w *RelationShadowInput) {
			w.Messages[3].Text = "继续讨论火星有多大"
			w.Interactions[0].Paused = true
			w.Messages[3].AtMS = (20 * time.Minute).Milliseconds()
		}, true, true},
		{"aged pause", "answer@t2", "", func(w *RelationShadowInput) {
			w.Interactions[0].Paused = true
			w.Messages[3].AtMS = (31 * time.Minute).Milliseconds()
		}, false, false},
		{"closed task", "answer@t2", "", func(w *RelationShadowInput) { w.Interactions[0].TaskState = "cancelled" }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Messages[1].PlatformMessageID = -102
			if tc.prepare != nil {
				tc.prepare(&window)
			}
			var fields map[string]any
			if slices.Contains(window.Messages[3].QQ.Mentions, "member_2") {
				fields = map[string]any{"mention_roles": map[string]string{"member_2": "addressee"}, "subject_resolution": "none", "memory_category": "general", "memory_subjects": []string{}}
			}
			p := ParseGroupParticipation(window, v4Answer("m4", tc.action, fields))
			if p.Available != tc.available || p.GroupParticipation.Participation != tc.participation || p.GroupParticipation.CandidateBound != tc.bound {
				t.Fatalf("classification %+v", p.GroupParticipation)
			}
			if tc.bound && (p.GroupParticipation.Binding == nil || p.GroupParticipation.Binding.ReplyRowID != 2 ||
				p.GroupParticipation.BoundSourceMessageID != 101 || p.GroupParticipation.BoundReplyMessageID != -102 ||
				!slices.Equal(p.GroupParticipation.EvidenceMessageIDs, []int64{104, 101, -102}) ||
				!slices.Contains(p.GroupParticipation.InformationNeeds, "task_context")) {
				t.Fatalf("candidate evidence was lost: %+v", p.GroupParticipation)
			}
		})
	}
}

func TestV4OldTaskEffectAndNewActionAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		action, effect, evidence, relation string
		closed                             bool
	}{
		{"ack", "complete", "m4", domain.GroupRelationNoResponse, true},
		{"to_other", "transfer", "m4", domain.GroupRelationOther, true},
		{"to_group", "cancel", "m4", domain.GroupRelationNoResponse, true},
		{"new_to_bot", "cancel", "m4", domain.GroupRelationDirected, true},
		{"revise@t2", "cancel", "m4", domain.GroupRelationNoResponse, false},
		{"to_other", "transfer", "none", domain.GroupRelationOther, false},
		{"to_other", "transfer", "m1", domain.GroupRelationOther, false},
	} {
		t.Run(tc.action+"/"+tc.effect+"/"+tc.evidence, func(t *testing.T) {
			window := participationTestWindow()
			window.Messages[3].Text = "旧题不用继续了，顺便问新问题。"
			roles := map[string]string{}
			if tc.action == "to_other" {
				window.Messages[3].QQ.Mentions = []string{"member_2"}
				roles["member_2"] = "addressee"
			}
			refs := []string{"m4"}
			if tc.evidence == "m1" {
				refs = append(refs, "m1")
			}
			raw := v4Answer("m4", tc.action, map[string]any{"previous_task_effect": domain.PreviousTaskEffect{Effect: tc.effect, CandidateID: "t2"},
				"task_effect_evidence": tc.evidence, "refs": refs, "mention_roles": roles, "subject_resolution": "none", "memory_category": "general", "memory_subjects": []string{}})
			cls := ParseGroupParticipation(window, raw)
			p := cls.GroupParticipation
			if !cls.Available || p.Relation != tc.relation || (p.TaskEffectTarget != nil) != tc.closed || p.Binding != nil ||
				p.BoundSourceMessageID != 0 || p.BoundReplyMessageID != 0 {
				t.Fatalf("action and task effect: %+v", p)
			}
			if tc.action == "new_to_bot" {
				in := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group"},
					Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}}
				if hard := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); hard.Action != domain.DecisionReply {
					t.Fatalf("prior-task closure suppressed a new question: %+v", hard)
				}
			}
		})
	}
}

func TestV4HumanRecipientEvidenceCompetesWithDeliveredTask(t *testing.T) {
	for _, tc := range []struct {
		name, first, evidence, reviewed, reviewedEvidence, want string
		explicit, wantReview, wantBinding                       bool
	}{
		{"human turn wins review", "follow_up@t2", "m3", "to_other", "m3", "to_other", false, true, false},
		{"robot turn wins review", "follow_up@t2", "m3", "answer@t2", "none", "answer@t2", false, true, true},
		{"unresolved review stays silent", "follow_up@t2", "m3", "follow_up@t2", "m3", "uncertain", false, true, false},
		{"unrelated interjection keeps binding", "answer@t2", "none", "", "", "answer@t2", false, false, true},
		{"concrete human recipient takes precedence over memory", "to_other", "m3", "", "", "to_other", false, false, false},
		{"trusted address takes precedence over competition", "answer@t2", "m3", "", "", "answer@t2", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Messages[0].Text = "帮我找一下旧笔记。"
			window.Messages[1].Text = "你还记得那本笔记的收藏编号吗？"
			window.Messages[2].Text = "刚看到球赛比分。"
			if tc.evidence == "m3" {
				window.Messages[2].Text = "你之前说的收藏编号是多少？"
			}
			window.Messages[3].Text = "44号，和我之前说的一样。"
			if tc.explicit {
				window.Messages[3].QQ.Mentions = []string{"agent"}
			}
			req := GroupParticipationRequest(window)
			if !slices.Equal(req.Choices["human_recipient_evidence"], []string{"none", "m3"}) {
				t.Fatalf("human recipient options = %v", req.Choices["human_recipient_evidence"])
			}
			reviews := 0
			cls, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
				roles := map[string]string{}
				if tc.explicit {
					roles["agent"] = "addressee"
				}
				return v4Answer("m4", tc.first, map[string]any{"human_recipient_evidence": tc.evidence, "memory_action": "none",
					"information_needs": []string{"personal_memory"}, "previous_task_progress": "awaiting_input@t2",
					"mention_roles": roles, "subject_resolution": "resolved", "memory_category": "general", "memory_subjects": []string{"member_1"}}), nil
			}, func(plan ParticipationReview) ([]byte, error) {
				reviews++
				req := plan.Request()
				if !slices.Contains(plan.Reasons, DialogueConflictHumanRecipient) ||
					req.ReviewHumanEvidence != "m3" || !strings.Contains(string(req.State), window.Messages[2].Text) ||
					!slices.Contains(req.Choices["action"], "follow_up@t2") {
					t.Fatalf("review omitted competing evidence: %+v", req)
				}
				return v4Answer("m4", tc.reviewed, map[string]any{"human_recipient_evidence": tc.reviewedEvidence}), nil
			})
			p := cls.GroupParticipation
			if err != nil || !cls.Available || p.Action != tc.want || p.CandidateBound != tc.wantBinding ||
				p.PreviousTaskEffect.Effect != "keep" || p.Closure != nil || reviews > 1 || (reviews == 1) != tc.wantReview {
				t.Fatalf("classification = %+v, audit = %+v, error = %v", p, audit, err)
			}
			if tc.want == "to_other" && !slices.Contains(p.Refs, "m3") {
				t.Fatalf("classification omitted verified human evidence: %+v", p)
			}
		})
	}

	window := participationTestWindow()
	if _, valid := DecodeGroupParticipation(window, v4Answer("m4", "to_other", map[string]any{"human_recipient_evidence": "m2"})); valid {
		t.Fatal("bot message accepted as evidence of a human recipient")
	}
	window.HistoryAllowed = false
	if choices := GroupParticipationRequest(window).Choices["human_recipient_evidence"]; len(choices) != 0 {
		t.Fatalf("history denied but human recipient candidates exposed: %v", choices)
	}
}

func TestV4ReviewOnlyWhenConflictCanChangePlan(t *testing.T) {
	for _, tc := range []struct {
		name, action, reviewed, reason string
		explicit                       bool
		reviewErr                      error
		want                           string
	}{
		{"acknowledgment conflicts with a general promise", "ack", "answer@t13", DialogueConflictAwaiting, false, nil, "answer@t13"},
		{"direct trusted address survives a second disagreement", "to_other", "to_other", DialogueConflictAddress, true, nil, "new_to_bot"},
		{"direct trusted address survives timeout", "uncertain", "", DialogueConflictAddress, true, context.DeadlineExceeded, "new_to_bot"},
		{"ordinary action has one call", "new_to_bot", "", "", false, nil, "new_to_bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := dialogue85Window()
			window.Messages[0].Text = "Nagi，可以帮我找旧菜谱吗？"
			window.Messages[1].Text = "我可以找。你记得是哪家餐馆的吗？"
			if tc.explicit {
				window.Messages[2].QQ.Mentions = []string{"agent"}
			}
			window.Messages = append([]RelationShadowMessage{{ID: "old", Sender: "member_2", Text: "unrelated topic"},
				{ID: "older1"}, {ID: "older2"}, {ID: "older3"}, {ID: "older4"}}, window.Messages...)
			overrides := map[string]any{}
			if tc.reason == DialogueConflictAwaiting {
				overrides["previous_task_progress"] = "awaiting_input@t13"
			}
			first, reviewed := 0, 0
			got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
				first++
				return v4Answer("m14", tc.action, overrides), nil
			}, func(plan ParticipationReview) ([]byte, error) {
				reviewed++
				req := plan.Request()
				if !slices.Contains(plan.Reasons, tc.reason) || strings.Contains(string(req.State), "unrelated topic") ||
					!slices.Contains(req.Choices["action"], "answer@t13") {
					t.Fatalf("review window: %+v", plan)
				}
				return v4Answer("m14", tc.reviewed, nil), tc.reviewErr
			})
			if err != nil || first != 1 || (reviewed == 1) != (tc.reason != "") || got.GroupParticipation.Action != tc.want || audit.Final == nil {
				t.Fatalf("classification=%+v audit=%+v err=%v", got.GroupParticipation, audit, err)
			}
		})
	}
}

func TestV4IndependentInformationAndCapabilityNeeds(t *testing.T) {
	window := dialogue85Window()
	got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
		return v4Answer("m14", "new_to_bot", map[string]any{"memory_action": "none",
			"information_needs": []string{"personal_memory", "group_memory"}, "capability_needs": []string{"tool", "media"},
			"mention_roles": map[string]string{}, "subject_resolution": "resolved", "memory_category": "food", "memory_subjects": []string{"member_1"}}), nil
	}, nil)
	p := got.GroupParticipation
	if err != nil || audit.ReviewStatus != "not_needed" || p.Binding != nil || p.BoundSourceMessageID != 0 || p.BoundReplyMessageID != 0 ||
		!slices.Equal(p.InformationNeeds, []string{"personal_memory", "group_memory"}) || !slices.Equal(p.CapabilityNeeds, []string{"tool", "media"}) {
		t.Fatalf("new topic lost requirements or inherited the old task: %+v %+v %v", p, audit, err)
	}
}

func TestV4StrictFieldsAndRefs(t *testing.T) {
	in := participationTestWindow()
	valid := string(v4Answer("m4", "answer@t2", nil))
	for _, raw := range []string{
		strings.Replace(valid, "{", `{"action":"ack",`, 1),
		strings.Replace(valid, "{", `{"addressee":"bot",`, 1),
		strings.Replace(valid, `"refs":["m4"]`, `"refs":["m4","m4"]`, 1),
		strings.Replace(valid, `"refs":["m4"]`, `"refs":["m1"]`, 1),
		strings.Replace(valid, `"refs":["m4"]`, `"refs":["m4","outside"]`, 1),
		strings.Replace(valid, `"refs":["m4"]`, `"refs":["m4",null]`, 1),
		strings.Replace(valid, `"information_needs":[]`, `"information_needs":["x"]`, 1),
		strings.Replace(valid, `"capability_needs":[]`, `"capability_needs":null`, 1),
		strings.Replace(valid, `"effect":"keep"`, `"effect":"cancel","candidate_id":"t9"`, 1),
		valid + "{}",
	} {
		if out := ParseGroupParticipation(in, []byte(raw)); out.Available {
			t.Fatalf("malformed answer accepted: %s", raw)
		}
	}
	failed := errors.New("upstream unavailable")
	calls := 0
	out, _, err := RunDialogueParticipation(in, func() ([]byte, error) { calls++; return nil, failed }, nil)
	if calls != 1 || !errors.Is(err, failed) || out.Available {
		t.Fatalf("unavailable classifier retried: calls=%d output=%+v err=%v", calls, out, err)
	}
}

func TestV4OpenHelpRespectsProactivePolicy(t *testing.T) {
	window := participationTestWindow()
	cls := ParseGroupParticipation(window, v4Answer("m4", "to_group", map[string]any{"social_intent": "open_help"}))
	in := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group"},
		Policy: scope.Policy{Enabled: true, ReplyMode: scope.ModeIntentBased, StoreMessages: true, AllowHistoryRead: true}}
	hard := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{})
	if hard.Action != domain.DecisionSilent || hard.ReasonCode != domain.ReasonProactiveDisabled {
		t.Fatalf("open request bypassed proactive policy: %+v", hard)
	}
}

func TestV4PrivateAcknowledgmentStaysSilent(t *testing.T) {
	window := participationTestWindow()
	window.ConversationKind = "private"
	cls := ParseGroupParticipation(window, v4Answer("m4", "ack", nil))
	in := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "private"},
		Policy: scope.Policy{Enabled: true, ReplyMode: scope.ModeIntentBased, StoreMessages: true, AllowHistoryRead: true}}
	if hard := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{PrivateQuestion: true}); hard.Action != domain.DecisionSilent {
		t.Fatalf("acknowledgment should stay silent: %+v", hard)
	}
}

func TestV4PersonalRecallUsesRecentListenerWithoutOldTaskBinding(t *testing.T) {
	for _, tc := range []struct {
		name, priorReply string
		hadMemory        bool
	}{
		{"85", "在，怎么啦？", false},
		{"93", "在，小岚。", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := dialogue85Window()
			window.Messages[1].Text = tc.priorReply
			overrides := map[string]any{"memory_action": "none", "information_needs": []string{"personal_memory"},
				"mention_roles": map[string]string{}, "subject_resolution": "resolved", "memory_category": "food", "memory_subjects": []string{"member_1"}}
			got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
				return v4Answer("m14", "to_other", overrides), nil
			}, func(review ParticipationReview) ([]byte, error) {
				req := review.Request()
				if tc.hadMemory {
					req.UsesParticipantContext = true
					req.SpeakerBackgroundByAlias = true
					req.Participant = &domain.ParticipantContext{Alias: "member_1", QQID: "1",
						Memories: []domain.ParticipantMemory{{Kind: "preference", Value: "喜欢栗子南瓜汤。"}}}
				}
				state, err := req.ModelState()
				if !slices.Contains(review.Reasons, DialogueConflictAddress) || err != nil ||
					strings.Contains(string(state), "栗子南瓜汤") != tc.hadMemory || !strings.Contains(string(state), tc.priorReply) {
					t.Fatalf("review reason or authorized evidence mismatch: %+v %s %v", review.Reasons, state, err)
				}
				return v4Answer("m14", "new_to_bot", overrides), nil
			})
			p := got.GroupParticipation
			if err != nil || audit.ReviewStatus != "applied" || p.Participation != domain.ParticipationRequired ||
				p.Addressee != "bot" || p.ReplyPath != domain.ReplyPathHistory || p.Binding != nil ||
				p.BoundSourceMessageID != 0 || p.BoundReplyMessageID != 0 || !slices.Equal(p.InformationNeeds, []string{"personal_memory"}) {
				t.Fatalf("new personal query did not keep the listener or carried prior task: %+v %+v %v", p, audit, err)
			}
		})
	}
}

func TestV4SameReplyTextCanFinishOrContinue(t *testing.T) {
	window := participationTestWindow()
	window.Messages[0].Text = "能给一个表头和数据分开的示例吗？"
	window.Messages[1].Text = "备注列需要填值吗？你决定后我就给例子。"
	window.Messages[3].Text = "空着也行"
	initial := func() ([]byte, error) {
		return v4Answer("m4", "ack", map[string]any{"previous_task_progress": "awaiting_input@t2"}), nil
	}
	answer, _, err := RunDialogueParticipation(window, initial, func(review ParticipationReview) ([]byte, error) {
		if !slices.Contains(review.Reasons, DialogueConflictAwaiting) {
			t.Fatalf("missing general turn conflict: %+v", review)
		}
		return v4Answer("m4", "answer@t2", nil), nil
	})
	if err != nil || answer.GroupParticipation.Participation != domain.ParticipationRequired ||
		answer.GroupParticipation.BoundSourceMessageID != 101 || answer.GroupParticipation.BoundReplyMessageID != 102 {
		t.Fatalf("reply was not attached to the promised example: %+v %v", answer.GroupParticipation, err)
	}

	window.Messages[3].ID = "m5"
	window.Messages[3].Text = "这份不用补了。"
	window.Messages = append(window.Messages, RelationShadowMessage{ID: "m4", Sender: "member_1", Text: "空着也行", PlatformMessageID: 106})
	answer, _, err = RunDialogueParticipation(window, func() ([]byte, error) {
		return v4Answer("m4", "ack", map[string]any{"previous_task_effect": domain.PreviousTaskEffect{Effect: "cancel", CandidateID: "t2"},
			"task_effect_evidence": "m5", "refs": []string{"m4", "m5"}}), nil
	}, nil)
	if err != nil || answer.GroupParticipation.Participation != domain.ParticipationSilent ||
		answer.GroupParticipation.TaskEffectTarget == nil || answer.GroupParticipation.Binding != nil {
		t.Fatalf("prior explicit cancellation was lost: %+v %v", answer.GroupParticipation, err)
	}
}

func TestV4ExplicitOldQuoteRestoresEvidenceWithoutClaimingTheCurrentTask(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].AtMS = (20 * time.Minute).Milliseconds()
	window.Interactions[0].Turns[0].Current = false
	window.Messages[3].QQ.Replies = []string{"m2"}
	cls := ParseGroupParticipation(window, v4Answer("m4", "follow_up@t2", nil))
	p := cls.GroupParticipation
	if !cls.Available || !p.CandidateBound || p.TaskScope != "historical_request" || p.Binding != nil ||
		p.BoundSourceMessageID != 101 || p.BoundReplyMessageID != 102 {
		t.Fatalf("latest task was claimed or explicitly quoted evidence was lost: %+v", p)
	}

	window.Messages[3].AtMS = (30 * time.Minute).Milliseconds()
	if cls := ParseGroupParticipation(window, v4Answer("m4", "follow_up@t2", nil)); cls.Available {
		t.Fatalf("a quote at the 30 minute expiration boundary is not a bindable turn: %+v", cls.GroupParticipation)
	}
	window.Messages[3].AtMS = (5 * time.Minute).Milliseconds()
	window.Messages[3].QQ.Replies = nil
	window.Interactions[0].Turns[0].Current = true
	if cls := ParseGroupParticipation(window, v4Answer("m4", "follow_up@t2", nil)); cls.Available {
		t.Fatalf("implicit turn at the five minute expiration boundary was treated as active: %+v", cls.GroupParticipation)
	}
}

func TestV4PureQQTransferProducesAnAuditablePendingEffect(t *testing.T) {
	for _, tc := range []struct {
		text string
		want string
	}{
		{"member_2", "transfer"},
		{"member_2 只是给你看看", "keep"},
	} {
		window := participationTestWindow()
		window.PendingRequestID = "m1"
		window.Messages[3].Text = tc.text
		window.Messages[3].QQ = RelationShadowQQFacts{Mentions: []string{"member_2"}, Replies: []string{"m1"}}
		cls, audit, err := RunDialogueParticipation(window, func() ([]byte, error) {
			return v4Answer("m4", "to_other", nil), nil
		}, nil)
		p := cls.GroupParticipation
		if err != nil || p.PreviousTaskEffect.Effect != tc.want || p.PendingRequestBound != (tc.want == "transfer") ||
			audit.Final.PreviousTaskEffect != p.PreviousTaskEffect {
			t.Fatalf("pending task and audit disagreed about the protocol transfer: %+v %+v %v", p, audit, err)
		}
	}
}

func TestV4OptionalParticipationNeedsAnOpeningAndAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, social, reason string
		prepare              func(*RelationShadowInput, *domain.Input)
		overrides            map[string]any
	}{
		{name: "open help", social: "open_help", reason: domain.ReasonOpenGroupReply},
		{name: "room for a joke", social: "playful", reason: domain.ReasonOpenGroupReply},
		{name: "help missing a detail", social: "open_help_partial", reason: domain.ReasonOpenGroupReply, overrides: map[string]any{"refs": []string{"m4", "m3"}}},
		{name: "reported question", social: "open_help", reason: domain.ReasonNoResponseNeeded, prepare: func(w *RelationShadowInput, _ *domain.Input) {
			w.Messages[3].Text = "公告里写的是“有人能帮忙吗？”"
		}},
		{name: "independent question", social: "open_help", reason: domain.ReasonOpenGroupReply, prepare: func(w *RelationShadowInput, _ *domain.Input) {
			w.Messages[3].Text = "有人知道“超时”怎么解决吗？"
		}},
		{name: "stale answer", social: "open_help_partial", reason: domain.ReasonNoResponseNeeded, overrides: map[string]any{"refs": []string{"m4", "m3"}}, prepare: func(w *RelationShadowInput, _ *domain.Input) {
			w.Messages[3].AtMS = participationAddressAge.Milliseconds()
		}},
		{name: "partial answer without proof", social: "open_help_partial", reason: domain.ReasonNoResponseNeeded},
		{name: "disabled group", social: "open_help", reason: domain.ReasonProactiveDisabled, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Policy.AllowProactive = false
		}},
		{name: "human already answered", social: "none", reason: domain.ReasonNoResponseNeeded},
		{name: "explicit group lookup", social: "open_lookup", reason: domain.ReasonOpenGroupReply, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Policy.ScopeType, in.Policy.ScopeID, in.Task.TargetID = scope.ScopeGroup, 42, 42
			in.Policy.ToolPermissions = map[string]bool{"proactive.web.search": true}
			in.Policy.EffectiveToolPermissions["web.search"] = true
		}},
		{name: "direct grant cannot authorize proactive search", social: "open_lookup", reason: domain.ReasonNoResponseNeeded, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Policy.ScopeType, in.Policy.ScopeID, in.Task.TargetID = scope.ScopeGroup, 42, 42
			in.Policy.EffectiveToolPermissions["web.search"] = true
		}},
		{name: "needs an actual search", social: "open_help", reason: domain.ReasonNoResponseNeeded, overrides: map[string]any{"capability_needs": []string{"tool"}}},
		{name: "needs unavailable history", social: "open_help", reason: domain.ReasonNoResponseNeeded, overrides: map[string]any{"information_needs": []string{"history"}}},
		{name: "given to another person", social: "open_help", reason: domain.ReasonFocusOther, prepare: func(w *RelationShadowInput, _ *domain.Input) {
			w.Messages[3].QQ.Replies = []string{"m3"}
		}, overrides: map[string]any{"mention_roles": map[string]string{"member_2": "addressee"}, "subject_resolution": "none",
			"memory_category": "general", "memory_subjects": []string{}}},
		{name: "cooldown", social: "open_help", reason: domain.ReasonRateLimited, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Engine.ProactiveMinIntervalMS = 30000
			in.Activity.LastReplyAt = in.Now.Add(-time.Second)
		}},
		{name: "hourly limit", social: "open_help", reason: domain.ReasonRateLimited, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Policy.MaxRepliesPerHour, in.Activity.RepliesLastHour = 2, 2
		}},
		{name: "reply access denied", social: "open_help", reason: domain.ReasonNoResponseNeeded, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Policy.EffectiveToolPermissions["qq.reply.current"] = false
		}},
		{name: "history access denied", social: "open_help", reason: domain.ReasonNoResponseNeeded, prepare: func(w *RelationShadowInput, in *domain.Input) {
			w.HistoryAllowed, in.Policy.AllowHistoryRead = false, false
		}},
		{name: "mention only", social: "open_help", reason: domain.ReasonNotAddressed, prepare: func(_ *RelationShadowInput, in *domain.Input) {
			in.Policy.ReplyMode = scope.ModeMentionOnly
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := participationTestWindow()
			w.Messages[3].Text = "宿舍的窗纱破了，有人知道先找谁吗？"
			w.Messages[2].Text = "物业能修，但我不知道怎么报。"
			w.Messages[2].rowID, w.Messages[2].senderID = 3, 20
			in := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group"}, Now: time.Now(),
				Engine: domain.EngineConfig{AllowProactive: true}, Activity: domain.BotActivity{Known: true},
				Policy: scope.Policy{Enabled: true, ReplyMode: scope.ModeIntentBased, StoreMessages: true,
					AllowHistoryRead: true, AllowProactive: true, EffectiveToolPermissions: map[string]bool{"qq.reply.current": true}}}
			if tc.prepare != nil {
				tc.prepare(&w, &in)
			}
			fields := map[string]any{"social_intent": tc.social}
			for key, value := range tc.overrides {
				fields[key] = value
			}
			cls := ParseGroupParticipation(w, v4Answer("m4", "to_group", fields))
			rule := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{})
			if rule.ReasonCode != tc.reason || (rule.Action == domain.DecisionReply) != (tc.reason == domain.ReasonOpenGroupReply) {
				t.Fatalf("rule=%+v participation=%+v", rule, cls.GroupParticipation)
			}
			if tc.social == "open_help_partial" && rule.Action == domain.DecisionReply {
				plan := domain.PlanReply(rule.Action, cls.GroupParticipation)
				if len(plan.TaskMaterials) != 1 || plan.TaskMaterials[0].MessageID != 103 || plan.TaskMaterials[0].Role != "partial_answer" {
					t.Fatalf("missing verified existing answer: %+v", plan)
				}
			}
		})
	}
}

func TestV4SocialInvitationAndListeningKeepTasksSeparate(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].Text = "我拿到资格了！"
	window.Interactions[0].Turns[0].Kind = "invitation"
	invitation := v4Answer("m4", "social_return@t2", map[string]any{"social_intent": "celebrate"})
	requireAction := func(w RelationShadowInput, raw []byte, participation string, available bool) {
		t.Helper()
		cls := ParseGroupParticipation(w, raw)
		if cls.Available != available || cls.GroupParticipation.Participation != participation || cls.GroupParticipation.TaskEffectTarget != nil {
			t.Fatalf("unexpected classification: %+v", cls.GroupParticipation)
		}
	}
	requireAction(window, invitation, domain.ParticipationRequired, true)
	window.Messages[3].QQ.Replies = []string{"m3"}
	requireAction(window, v4Answer("m4", "social_return@t2", map[string]any{"social_intent": "celebrate",
		"mention_roles": map[string]string{"member_2": "addressee"}, "subject_resolution": "none",
		"memory_category": "general", "memory_subjects": []string{}}), domain.ParticipationSilent, true)
	window.Messages[3].QQ.Replies = nil
	window.Messages[3].AtMS = (5 * time.Minute).Milliseconds()
	requireAction(window, invitation, "", false)
	window.Messages[3].AtMS = 0
	window.Interactions[0].Turns[0].Kind = "clarification"
	requireAction(window, invitation, "", false)

	window.Messages[3].Text = "Nagi，听我讲讲今天的事。"
	listen := v4Answer("m4", "direct_social", map[string]any{"social_intent": "listen"})
	requireAction(window, listen, domain.ParticipationRequired, true)
	window.Messages[3].Text = "Nagi，我刚讲到会议散了，后面的还没说完。"
	window.Interactions[0].Turns[0].Kind = "social"
	window.Interactions[0].Turns[0].ExpectedSlots = []string{domain.SocialListening}
	continuation := v4Answer("m4", "direct_social", map[string]any{"social_intent": "listen_continuation"})
	requireAction(window, continuation, domain.ParticipationSilent, true)
	requireAction(window, listen, domain.ParticipationSilent, true)
	requireAction(window, v4Answer("m4", "new_to_bot", nil), domain.ParticipationRequired, true)
	window.Messages[3].Text = "KK 想听我的故事吗？"
	requireAction(window, v4Answer("m4", "to_other", nil), domain.ParticipationSilent, true)
}

func TestV4KeepsVerifiedHumanAddressBeforeReview(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		alter        func(*RelationShadowInput)
		wantReview   bool
	}{
		{name: "same speaker quoted a human after the bot reply"},
		{name: "ambiguous mention cannot establish the previous listener", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[3].QQ = RelationShadowQQFacts{Mentions: []string{"member_2"}}
		}},
		{name: "third person's later address does not change the speaker's recipient", alter: func(in *RelationShadowInput) {
			in.Messages[4].Sender = "member_3"
			in.Messages[4].QQ = RelationShadowQQFacts{Mentions: []string{"agent"}}
		}},
		{name: "speaker explicitly returns to the bot before the trigger", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[4].QQ = RelationShadowQQFacts{Replies: []string{"m2"}}
		}},
		{name: "speaker names the bot in a later request", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[4].Text = "Nagi，能帮我看看吗？"
		}},
		{name: "trigger explicitly addresses the bot again", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[5].QQ = RelationShadowQQFacts{Mentions: []string{"agent"}}
		}},
		{name: "other speaker's quote is not evidence", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[3].Sender = "member_3"
		}},
		{name: "quoted message has no verified platform identifier", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[2].PlatformMessageID = 0
		}},
		{name: "mention of an unobserved member does not establish context", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[3].QQ = RelationShadowQQFacts{Mentions: []string{"member_3"}}
		}},
		{name: "later explicit addresses disagree", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[4].QQ = RelationShadowQQFacts{Replies: []string{"m3"}, Mentions: []string{"agent"}}
		}},
		{name: "incomplete history cannot establish a continued address", wantReview: true, alter: func(in *RelationShadowInput) {
			in.HistoryGap = true
		}},
		{name: "evidence predates the latest verified bot reply", wantReview: true, alter: func(in *RelationShadowInput) {
			in.Messages[4].Sender = "agent"
			in.Interactions = append(in.Interactions, RelationShadowInteraction{ID: "i2",
				Turns: []RelationShadowTurn{{SourceID: "m4", ReplyID: "m5", Current: true}}})
		}},
		{name: "bot first decision remains eligible for review", action: "new_to_bot", wantReview: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.TriggerID = "m6"
			window.Messages[2].Text = "我可以帮忙核对库存。"
			window.Messages[3].Text = "好的，你刚提到的是哪个仓库？"
			window.Messages[3].QQ.Replies = []string{"m3"}
			window.Messages = append(window.Messages,
				RelationShadowMessage{ID: "m5", Sender: "member_1", Text: "我这边可以再看一下。", PlatformMessageID: 105},
				RelationShadowMessage{ID: "m6", Sender: "member_1", Text: "你记得编号是多少吗？", PlatformMessageID: 106},
			)
			if tc.alter != nil {
				tc.alter(&window)
			}
			action := tc.action
			if action == "" {
				action = "to_other"
			}
			wire := v4Answer(window.TriggerID, action, map[string]any{
				"memory_action": "none", "previous_task_progress": "awaiting_input@t2",
			})
			reviews := 0
			answer, audit, err := RunDialogueParticipation(window, func() ([]byte, error) { return wire, nil },
				func(review ParticipationReview) ([]byte, error) {
					reviews++
					return v4Answer(review.Window.TriggerID, "new_to_bot", nil), nil
				})
			if err != nil || !answer.Available || (reviews == 1) != tc.wantReview {
				t.Fatalf("unexpected review count %d, audit=%+v, error=%v", reviews, audit, err)
			}
			if !tc.wantReview && (answer.GroupParticipation.Action != "to_other" ||
				answer.GroupParticipation.Participation != domain.ParticipationSilent || audit.FinalStage != "first") {
				t.Fatalf("verified human address did not preserve the no-reply decision: %+v", answer.GroupParticipation)
			}
		})
	}
}

func TestDialogueV5SeparatesThirdPersonFromTheListener(t *testing.T) {
	in := dialogue85Window()
	in.subjectUsers = map[string]int64{"member_1": 1, "member_2": 55, "agent": 9}
	trigger := &in.Messages[2]
	trigger.Text = "你知道 @member_2 平常玩什么吗"
	trigger.QQ.Mentions = []string{"member_2"}
	raw := func(action string, role domain.MentionRole) []byte {
		return v4Answer(in.TriggerID, action, map[string]any{
			"subject_resolution": "resolved", "memory_subjects": []string{"member_2"}, "memory_category": "game",
			"mention_roles":     map[string]domain.MentionRole{"member_2": role},
			"information_needs": []string{"personal_memory"}, "memory_action": "none",
		})
	}
	initial := raw("to_other", domain.MentionReferent)
	attempts := 0
	classification, audit, err := RunDialogueParticipation(in, func() ([]byte, error) { return initial, nil },
		func(review ParticipationReview) ([]byte, error) {
			attempts++
			if !slices.Contains(review.Reasons, DialogueConflictAddress) || review.Window.Messages[0].ID != "m12" {
				t.Fatalf("expected delivered turn and recipient conflict: %+v", review)
			}
			return raw("new_to_bot", domain.MentionReferent), nil
		})
	if err != nil || attempts != 1 || audit.FinalStage != "review" {
		t.Fatalf("review = %+v (%v)", audit, err)
	}
	rule := domain.EvaluateParticipationRules(domain.Input{Task: domain.Task{Kind: "group", BotID: 9, Segments: []ob.Segment{ob.At(55)}},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}}, classification, domain.MetadataSignals{})
	p := classification.GroupParticipation
	plan := domain.PlanReply(rule.Action, p)
	if rule.Action != domain.DecisionReply || plan.Binding != nil || plan.SubjectResolution != domain.SubjectResolved || len(plan.MemorySubjects) != 1 {
		t.Fatalf("unexpected plan: %+v, rule=%+v", plan, rule)
	}
	if subject := plan.MemorySubjects[0]; subject.UserID != 55 || subject.Role != domain.MentionReferent ||
		subject.EvidenceRowID != trigger.rowID || subject.EvidenceMessageID != trigger.PlatformMessageID || subject.Category != "game" {
		t.Fatalf("invalid verified subject: %+v", subject)
	}

	unavailable, audit, err := RunDialogueParticipation(in, func() ([]byte, error) { return initial, nil },
		func(ParticipationReview) ([]byte, error) { return nil, context.DeadlineExceeded })
	if err != nil || audit.ReviewStatus != "timeout" || unavailable.GroupParticipation.Participation != domain.ParticipationRequired ||
		unavailable.GroupParticipation.Closure != nil {
		t.Fatalf("failed review discarded verified listener or released the turn: %+v (%+v, %v)", unavailable.GroupParticipation, audit, err)
	}
}

func TestDialogueV5SubjectLimitAndContinuation(t *testing.T) {
	in := dialogue85Window()
	in.subjectUsers = map[string]int64{"member_1": 1, "member_2": 55, "member_3": 56, "member_4": 57}
	trigger := &in.Messages[2]
	trigger.QQ.Mentions = []string{"member_2", "member_3", "member_4"}
	roles := map[string]domain.MentionRole{"member_2": domain.MentionReferent, "member_3": domain.MentionReferent, "member_4": domain.MentionReferent}
	answer := func(action string, subjects []string, roles map[string]domain.MentionRole) *domain.GroupParticipationResult {
		t.Helper()
		return ParseGroupParticipation(in, v4Answer(in.TriggerID, action, map[string]any{
			"mention_roles": roles, "subject_resolution": "resolved", "memory_subjects": subjects,
			"memory_category": "game", "memory_action": "none", "information_needs": []string{"personal_memory"},
		})).GroupParticipation
	}
	for _, aliases := range [][]string{{"member_2", "member_3", "member_4"}, {"member_1", "member_2", "member_3"}} {
		p := answer("new_to_bot", aliases, roles)
		if p.SubjectResolution != domain.SubjectResolved || len(p.MemorySubjects) != 3 {
			t.Fatalf("could not resolve three selected people: %+v", p)
		}
	}
	p := answer("new_to_bot", []string{"member_1", "member_2", "member_3", "member_4"}, roles)
	if p.SubjectResolution != domain.SubjectAmbiguous || len(p.MemorySubjects) != 0 {
		t.Fatalf("over-limit subjects should be clarified together: %+v", p)
	}
	first := answer("new_to_bot", []string{"member_2"}, roles)
	in.Interactions[0].Turns[0].memorySubjects = first.MemorySubjects
	trigger.QQ.Mentions = nil
	roles = map[string]domain.MentionRole{}
	p = answer("follow_up@t13", []string{"member_2"}, roles)
	if p.SubjectResolution != domain.SubjectResolved || len(p.MemorySubjects) != 1 || p.MemorySubjects[0].EvidenceKind != domain.SubjectContinuation ||
		p.MemorySubjects[0].OriginalEvidenceKind != domain.SubjectMention {
		t.Fatalf("completed task did not retain original proof: %+v", p)
	}
	p = answer("new_to_bot", []string{"member_2"}, roles)
	if p.SubjectResolution != domain.SubjectAmbiguous || len(p.MemorySubjects) != 0 {
		t.Fatalf("new request inherited an old subject: %+v", p)
	}
	trigger.Text = "所以你现在觉得小林喜欢玩什么？"
	unknown, ok := DecodeGroupParticipation(in, v4Answer(in.TriggerID, "new_to_bot", map[string]any{
		"memory_action": "none", "information_needs": []string{"personal_memory"},
	}))
	if !ok || !slices.Contains(PlanParticipationReview(in, unknown).Reasons, DialogueConflictSubject) {
		t.Fatalf("missing review for unresolved repeat query: %+v", unknown)
	}
	in.Messages[0].Sender = "different_speaker"
	if slices.Contains(PlanParticipationReview(in, unknown).Reasons, DialogueConflictSubject) {
		t.Fatal("another speaker triggered a continuation review")
	}
	if choices := GroupParticipationRequest(in).Choices["memory_subjects"]; slices.Contains(choices, "member_2") {
		t.Fatalf("another speaker's subject became a candidate: %v", choices)
	}
}

func TestDialogueV6ResolvesVerifiedPersonalRecallWithoutBindingAnOpening(t *testing.T) {
	window := dialogue85Window()
	window.Messages[1].Text = "在的，请说。"
	window.Messages[0].Text = "Nagi，方便说话吗？"
	request := GroupParticipationRequest(window)
	if slices.Contains(request.Choices["action"], "follow_up@t13") || len(request.Choices["subject_resolution"]) != 0 {
		t.Fatalf("opening or redundant subject choice exposed: %v", request.Choices)
	}
	initial := v4Answer(window.TriggerID, "new_to_bot", map[string]any{
		"mention_roles": map[string]string{}, "memory_subjects": []string{"member_1"}, "memory_category": "food",
		"subject_resolution": "none", "memory_action": "none", "information_needs": []string{"history"},
	})
	got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) { return initial, nil },
		func(ParticipationReview) ([]byte, error) {
			t.Fatal("verified subject should not trigger review")
			return nil, nil
		})
	if err != nil || audit.FinalStage != "first" || got.GroupParticipation.SubjectResolution != domain.SubjectResolved ||
		got.GroupParticipation.CandidateBound || got.GroupParticipation.Binding != nil ||
		!slices.Contains(got.GroupParticipation.InformationNeeds, "personal_memory") {
		t.Fatalf("unexpected resolution: %+v, %+v, %v", got.GroupParticipation, audit, err)
	}
}

func TestDialogueV6HumanRecipientEvidenceSurvivesAnUnrelatedReview(t *testing.T) {
	window := participationTestWindow()
	window.Messages[2].Text = "我把迁移脚本改完了，你来检查一下吗"
	window.Messages[3].Text = "好，我现在看"
	raw := v4Answer("m4", "to_other", map[string]any{
		"refs": []string{"m4", "m3"}, "mention_roles": map[string]string{}, "memory_subjects": []string{"member_1"}, "memory_category": "general",
	})
	got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) { return raw, nil },
		func(review ParticipationReview) ([]byte, error) {
			if !slices.Contains(review.Reasons, DialogueConflictSubject) || slices.Contains(review.Reasons, DialogueConflictAddress) {
				t.Fatalf("unexpected review reasons: %v", review.Reasons)
			}
			return v4Answer("m4", "follow_up@t2", nil), nil
		})
	if err != nil || audit.ReviewVeto != "verified_human_recipient" || got.GroupParticipation.Relation != domain.GroupRelationOther ||
		got.GroupParticipation.PreviousTaskEffect.Effect != "keep" || got.GroupParticipation.Binding != nil {
		t.Fatalf("review changed a verified human recipient: %+v, %+v, %v", got.GroupParticipation, audit, err)
	}
}

func TestDialogueV6ContinuedHumanAddressCompetesWithEarlierBotReceipt(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].QQ.Replies = []string{"m3"}
	window.Messages[3].Text = "你当时在哪里拍的？"
	window.TriggerID = "m5"
	window.Messages = append(window.Messages, RelationShadowMessage{ID: "m5", Sender: "member_1", Text: "可以把另外那张也发出来吗？", PlatformMessageID: 105})
	raw := v4Answer("m5", "new_to_bot", nil)
	got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) { return raw, nil },
		func(review ParticipationReview) ([]byte, error) {
			if !slices.Contains(review.Reasons, DialogueConflictHumanRecipient) || review.HumanRecipientEvidence != "m4" {
				t.Fatalf("latest verified human thread missing from review: %+v", review)
			}
			return raw, nil
		})
	if err != nil || audit.ReviewStatus != "applied" || got.GroupParticipation.Participation != domain.ParticipationSilent ||
		got.GroupParticipation.PreviousTaskEffect.Effect != "keep" {
		t.Fatalf("earlier robot turn overrode human address: %+v, %+v, %v", got.GroupParticipation, audit, err)
	}
}

func TestDialogueV6MentionedBotCanBeAReferent(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].QQ.Mentions = []string{"agent", "member_2"}
	window.Messages[3].Text = "member_2，你觉得 agent 也会参加吗？"
	raw := v4Answer("m4", "new_to_bot", map[string]any{
		"mention_roles":   map[string]string{"agent": "referent", "member_2": "addressee"},
		"memory_subjects": []string{}, "memory_category": "general",
	})
	result := ParseGroupParticipation(window, raw).GroupParticipation
	if result.Relation != domain.GroupRelationOther || result.VerifiedDirectAddress ||
		result.Participation != domain.ParticipationSilent || result.Closure != nil {
		t.Fatalf("mention promoted a referent into recipient: %+v", result)
	}
}

func TestDialogueV6LinguisticEvidenceKeepsOldListenerWithoutPublishingSilentSubjects(t *testing.T) {
	window := dialogue85Window()
	window.subjectUsers = map[string]int64{"member_1": 1, "member_2": 2}
	trigger := &window.Messages[2]
	trigger.Text = "你听说 member_2 的新项目用什么引擎吗？"
	trigger.QQ.Mentions = []string{"member_2"}
	raw := func(role string) []byte {
		return v4Answer(window.TriggerID, "to_other", map[string]any{
			"mention_roles": map[string]string{"member_2": role}, "memory_subjects": []string{"member_2"}, "memory_category": "general",
			"memory_action": "none", "information_needs": []string{"personal_memory"},
		})
	}
	got, audit, err := RunDialogueParticipation(window, func() ([]byte, error) { return raw("addressee"), nil },
		func(ParticipationReview) ([]byte, error) { return raw("referent"), nil })
	if err != nil || got.GroupParticipation.Participation != domain.ParticipationRequired || got.GroupParticipation.Binding != nil ||
		got.GroupParticipation.SubjectResolution != domain.SubjectResolved || got.GroupParticipation.MentionRoles["member_2"] != domain.MentionReferent ||
		!slices.Equal(audit.ObligationRefs, []string{"m12", "m13", "m14"}) ||
		audit.First.MentionRoles["member_2"] != domain.MentionAddressee {
		t.Fatalf("current grammar and delivered listener did not resolve conflict: %+v, %+v, %v", got.GroupParticipation, audit, err)
	}
	trigger.Text = "讨论到这里。member_2，你的新项目用什么引擎？"
	got, audit, err = RunDialogueParticipation(window, func() ([]byte, error) { return raw("referent"), nil },
		func(ParticipationReview) ([]byte, error) { return raw("addressee"), nil })
	if err != nil || got.GroupParticipation.Participation != domain.ParticipationSilent || len(got.GroupParticipation.MemorySubjects) != 0 ||
		len(audit.Final.MemorySubjects) != 0 || !slices.Equal(audit.First.MemorySubjects, []string{"member_2"}) {
		t.Fatalf("human-directed turn published a downstream subject or lost diagnostics: %+v, %+v, %v", got.GroupParticipation, audit, err)
	}
}

func TestDialogueV6UncertainForeignMentionIsNotRecordedAsARedirect(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].QQ.Mentions = []string{"member_2"}
	in := domain.Input{Task: domain.Task{Kind: "group", BotID: 9, Segments: []ob.Segment{ob.At(55)}},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased}}
	for _, item := range []struct {
		action, role, reason string
	}{{"uncertain", "uncertain", domain.ReasonParticipationUncertain}, {"to_other", "addressee", domain.ReasonFocusOther}} {
		cls := ParseGroupParticipation(window, v4Answer(window.TriggerID, item.action, map[string]any{
			"mention_roles": map[string]string{"member_2": item.role}, "memory_subjects": []string{}, "memory_category": "general",
		}))
		rule := domain.EvaluateParticipationRules(in, cls, domain.MetadataSignals{})
		if rule.Action != domain.DecisionSilent || rule.ReasonCode != item.reason {
			t.Fatalf("action %s, role %s: %+v", item.action, item.role, rule)
		}
	}
}

func TestMissingSubjectFromMentionAndBoundAnswer(t *testing.T) {
	in := dialogue85Window()
	in.subjectUsers = map[string]int64{"member_1": 1, "member_2": 55}
	m := &in.Messages[2]
	m.Text = "nagi 你知道 member_2 的游戏玩到什么阶段了吗？"
	m.QQ.Mentions = []string{"member_2"}
	parse := func(action string, roles map[string]string) *domain.GroupParticipationResult {
		return ParseGroupParticipation(in, v4Answer(in.TriggerID, action, map[string]any{"mention_roles": roles, "memory_subjects": []string{}, "memory_action": "none", "memory_category": "game", "information_needs": []string{"group_memory", "history", "personal_memory"}})).GroupParticipation
	}
	first := parse("new_to_bot", map[string]string{"member_2": "referent"})
	if first == nil || len(first.MemorySubjects) != 1 || first.MemorySubjects[0].UserID != 55 {
		t.Fatalf("mention: %+v", first)
	}
	in.Interactions[0].Turns[0].memorySubjects = first.MemorySubjects
	m.Text = "gtnh"
	m.QQ.Mentions = nil
	second := parse("answer@t13", map[string]string{})
	if second == nil || len(second.MemorySubjects) != 1 || second.MemorySubjects[0].EvidenceKind != domain.SubjectContinuation {
		t.Fatalf("answer: %+v", second)
	}
	taskOnly := ParseGroupParticipation(in, v4Answer(in.TriggerID, "answer@t13", map[string]any{
		"mention_roles": map[string]string{}, "memory_subjects": []string{"member_2"},
		"memory_category": "game", "information_needs": []string{"task_context"},
	})).GroupParticipation
	if taskOnly == nil || !slices.Contains(taskOnly.InformationNeeds, "personal_memory") || len(taskOnly.MemorySubjects) != 1 || taskOnly.MemorySubjects[0].UserID != 55 {
		t.Fatal(taskOnly)
	}
	raw := v4Answer(in.TriggerID, "follow_up@t13", map[string]any{
		"mention_roles": map[string]string{}, "memory_subjects": []string{}, "memory_category": "game",
		"memory_action": "none", "information_needs": []string{"personal_memory", "task_context"},
	})
	got, audit, err := RunDialogueParticipation(in, func() ([]byte, error) { return raw, nil }, func(ParticipationReview) ([]byte, error) { return nil, context.DeadlineExceeded })
	if err != nil || audit.ReviewStatus != "timeout" || got.GroupParticipation == nil || len(got.GroupParticipation.MemorySubjects) != 1 || got.GroupParticipation.MemorySubjects[0].UserID != 55 {
		t.Fatalf("timeout: %+v %+v %v", got.GroupParticipation, audit, err)
	}
	m.Text = "那我自己呢？"
	if p := parse("answer@t13", map[string]string{}); p == nil || len(p.MemorySubjects) != 0 {
		t.Fatal(p)
	}
	m.Text = "gtnh"
	fresh := parse("new_to_bot", map[string]string{})
	if len(fresh.MemorySubjects) != 0 || !slices.Contains(fresh.InformationNeeds, "personal_memory") {
		t.Fatal(fresh)
	}
}

func TestBoundTaskRetainsReferencedCorrection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sender int64
		ref    string
		want   string
	}{
		{"same speaker", 1, "m3", "correction"},
		{"another speaker", 2, "m3", ""},
		{"split correction", 1, "m1", "correction"},
		{"plain followup", 1, "m1", ""},
		{"referenced followup", 1, "m3", "supplement"},
		{"addressed elsewhere", 1, "m1", ""},
		{"unrelated speaker", 2, "m1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			for i, id := range []int64{1, 9, tc.sender} {
				in.Messages[i].rowID, in.Messages[i].senderID = int64(i+1), id
			}
			if tc.sender == 1 {
				in.Messages[2].Sender = "member_1"
			}
			in.Messages[0].Text = "小林喜欢玩什么？"
			in.Messages[1].Text = "GTNH。"
			in.Messages[2].Text = "他其实喜欢玩农场物语"
			in.Messages[3].Text = "就是这个 https://example.org/game"
			switch tc.name {
			case "plain followup", "referenced followup":
				in.Messages[3].Text = "你再想想"
			case "addressed elsewhere":
				in.Messages[2].QQ.Mentions = []string{"member_2"}
			}
			got := ParseGroupParticipation(in, v4Answer("m4", "revise@t2", map[string]any{"refs": []string{"m4", tc.ref}}))
			p := got.GroupParticipation
			var role string
			for _, m := range p.TaskMaterials {
				if m.RowID == 3 {
					role = m.Role
				}
			}
			if !got.Available || !p.CandidateBound || role != tc.want {
				t.Fatalf("unexpected task materials %+v", p)
			}
		})
	}
}

func TestReviewAcknowledgmentWithNewMaterial(t *testing.T) {
	in := dialogue85Window()
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"就是这个 https://example.org/game", true},
		{"好的，谢谢", false},
	} {
		in.Messages[2].Text = tc.text
		first, ok := DecodeGroupParticipation(in, v4Answer(in.TriggerID, "ack", nil))
		if !ok || slices.Contains(PlanParticipationReview(in, first).Reasons, DialogueConflictMaterial) != tc.want {
			t.Fatalf("unexpected review for %q", tc.text)
		}
	}
}

func TestTaskEvidenceChoicesFollowReceipt(t *testing.T) {
	w := participationTestWindow()
	w.Messages[2].Sender = w.Messages[3].Sender
	choices := GroupParticipationRequest(w).Choices["task_effect_evidence"]
	if !slices.Equal(choices, []string{"none", "m3", "m4"}) {
		t.Fatalf("task evidence: %v", choices)
	}
}

func TestWindowIdentifiesAdjacentGreetingWithoutInheritingTask(t *testing.T) {
	w := dialogue85Window()
	for _, tc := range []struct {
		name   string
		change func(*RelationShadowInput)
		want   bool
	}{
		{"adjacent", func(*RelationShadowInput) {}, true},
		{"addressed peer", func(w *RelationShadowInput) { w.Messages[2].QQ.Mentions = []string{"member_2"} }, false},
		{"intervening peer", func(w *RelationShadowInput) {
			w.Messages = slices.Insert(w.Messages, 2, RelationShadowMessage{ID: "aside", Sender: "member_2"})
		}, false},
		{"expired", func(w *RelationShadowInput) { w.Messages[1].AtMS = -310000 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := w
			w.Messages = slices.Clone(w.Messages)
			tc.change(&w)
			req := GroupParticipationRequest(w)
			if req.AdjacentListener != tc.want || slices.Contains(req.Choices["action"], "answer@t13") {
				t.Fatalf("unexpected listener or binding: %s", req.State)
			}
		})
	}
}

func TestDeliveredClarificationKeepsQuestionSwitchIndependent(t *testing.T) {
	w := participationTestWindow()
	w.Interactions[0].Turns[0].Kind = "general"
	w.Messages[0].Text = "怎么安装这个软件？"
	w.Messages[1].Text = "没太看懂，你说的是哪个软件？"
	w.Messages[3].Text = "浏览器"
	req := GroupParticipationRequest(w)
	if !strings.Contains(req.SystemPrompt(), "clarifying") || !strings.Contains(string(req.State), `"clarifying":true`) {
		t.Fatal("missing delivered question")
	}
	for _, action := range []string{"answer@t2", "new_to_bot", "to_other", "ack"} {
		first, ok := DecodeGroupParticipation(w, v4Answer("m4", action, nil))
		if !ok {
			t.Fatal(action)
		}
		if action == "ack" {
			if !slices.Contains(PlanParticipationReview(w, first).Reasons, DialogueConflictAwaiting) {
				t.Fatal("unanswered clarification lost")
			}
			continue
		}
		p := applyParticipationDecision(w, first, false).GroupParticipation
		if (p.Binding != nil) != (action == "answer@t2") {
			t.Fatalf("unexpected binding for %s", action)
		}
	}
	w.Messages[1].TextTruncated = true
	if participationCandidates(w)[0].Clarifying {
		t.Fatal("truncated clarification")
	}
}

func TestPendingTargetCannotOverrideExplicitQuote(t *testing.T) {
	w := participationTestWindow()
	w.Messages[2].Sender = "member_1"
	w.PendingRequestID = "m3"
	w.Messages[3].QQ.Replies = []string{"m2"}
	for _, action := range []string{"answer@pending", "revise@pending", "ack"} {
		fields := map[string]any{}
		if action == "ack" {
			fields["previous_task_effect"] = domain.PreviousTaskEffect{CandidateID: "pending", Effect: "cancel"}
			fields["task_effect_evidence"] = "m4"
			fields["control"] = "stop_task"
		}
		cls := ParseGroupParticipation(w, v4Answer("m4", action, fields))
		if !cls.Available || cls.GroupParticipation.PendingRequestBound || cls.GroupParticipation.PreviousTaskEffect.Effect != "keep" {
			t.Fatalf("quote changed pending task for %s: %+v", action, cls.GroupParticipation)
		}
	}
}

func TestPriorSpeakerRequestIsPlannedAfterFirstDecision(t *testing.T) {
	for _, tc := range []struct {
		text    string
		history bool
	}{
		{"我上次让你怎么称呼我来着？", true},
		{"把我昨天跟你说的计划找出来", true},
		{"你知道气凝胶是什么吗？", false},
		{"我上次说过这个，现在想了解什么是光年。", false},
		{"小李之前说过什么？", false},
	} {
		w := dialogue85Window()
		w.Messages[2].Text = tc.text
		calls := 0
		cls, audit, err := RunDialogueParticipation(w, func() ([]byte, error) { calls++; return v4Answer("m14", "new_to_bot", nil), nil }, nil)
		if err != nil || calls != 1 || audit.ReviewStatus != "not_needed" || audit.First.ReplyPath != domain.ReplyPathOrdinary || (cls.GroupParticipation.ReplyPath == domain.ReplyPathHistory) != tc.history || len(cls.GroupParticipation.MemorySubjects) > 0 {
			t.Fatalf("%s: %+v err=%v", tc.text, cls.GroupParticipation, err)
		}
	}
}

func TestUnplacedHumanMentionRequiresRecentSpeakerEvidence(t *testing.T) {
	for _, tc := range []struct {
		text, sender string
		other        bool
	}{
		{"你把表格再发一次吧", "member_2", true},
		{"你知道 member_2 的成绩吗？", "member_2", false},
		{"你把表格再发一次吧", "member_3", false},
	} {
		w := participationTestWindow()
		w.Messages[2].Sender = tc.sender
		w.Messages[3].Text = tc.text
		w.Messages[3].QQ.Mentions = []string{"member_2"}
		wire := GroupParticipationWire{MentionRoles: map[string]domain.MentionRole{"member_2": domain.MentionReferent}}
		if got := verifiedParticipationAddress(w, 3, wire); got.other != tc.other {
			t.Fatalf("%s: %+v", tc.text, got)
		}
	}
}

func TestOpenPreferenceNeedsVerifiedReferentAndGrant(t *testing.T) {
	w := participationTestWindow()
	w.subjectUsers = map[string]int64{"member_1": 1, "member_2": 2}
	w.Messages[3].Text = "大家知道 member_2 喜欢吃什么？"
	w.Messages[3].QQ.Mentions = []string{"member_2"}
	cls := ParseGroupParticipation(w, v4Answer("m4", "to_group", map[string]any{"social_intent": "open_help", "memory_category": "general", "memory_subjects": []string{}, "mention_roles": map[string]string{"member_2": "referent"}}))
	p := domain.PlanReply(domain.DecisionReply, cls.GroupParticipation)
	if p.Participation != domain.ParticipationOptional || len(p.MemorySubjects) != 1 || p.MemorySubjects[0].UserID != 2 {
		t.Fatalf("%+v", cls.GroupParticipation)
	}
	policy := scope.Policy{ScopeType: scope.ScopeGroup, ScopeID: 700, Enabled: true, AllowProactive: true, ReplyMode: scope.ModeIntentBased, StoreMessages: true, AllowHistoryRead: true, AllowMemoryRead: true, ToolPermissions: map[string]bool{"qq.reply.current": true, "proactive.personal_memory": true}}
	if !p.ProactiveReadsAllowed(policy, 700, 1) || p.ProactiveReadsAllowed(policy, 700, 2) {
		t.Fatal("invalid subject grant")
	}
	delete(policy.ToolPermissions, "proactive.personal_memory")
	if p.ProactiveReadsAllowed(policy, 700, 1) {
		t.Fatal("missing proactive grant")
	}
}

func TestSocialLabelPreservesExplicitSelfRecall(t *testing.T) {
	for _, tc := range []struct {
		text   string
		recall bool
	}{{"你还记得我说过喜欢哪本书吗", true}, {"你知道Negev嘛", false}, {"你记得我吗", false}} {
		w := participationTestWindow()
		w.subjectUsers = map[string]int64{"member_1": 1}
		w.Messages[3].Text = tc.text
		cls := ParseGroupParticipation(w, v4Answer("m4", "direct_social", nil))
		p := domain.PlanReply(domain.DecisionReply, cls.GroupParticipation)
		if p.NeedsInformation("personal_memory") != tc.recall || p.SocialTurn() == tc.recall || tc.recall && (len(p.MemorySubjects) != 1 || p.MemorySubjects[0].UserID != 1) {
			t.Fatalf("%s: %+v", tc.text, p)
		}
	}
}

func TestParallelGreetingPreservesHumanRecipientChoice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*RelationShadowInput)
		want   bool
	}{
		{"same opening", func(*RelationShadowInput) {}, true},
		{"peer replied to bot", func(w *RelationShadowInput) { w.Messages[2].QQ.Replies = []string{"m13"} }, false},
		{"no quote", func(w *RelationShadowInput) { w.Messages[2].QQ.Replies = nil }, false},
		{"partial quote", func(w *RelationShadowInput) { w.Messages[2].QQ.Incomplete = true }, false},
		{"speaker quoted peer", func(w *RelationShadowInput) { w.Messages[3].QQ.Replies = []string{"peer"} }, false},
		{"speaker mentioned peer", func(w *RelationShadowInput) { w.Messages[3].QQ.Mentions = []string{"member_2"} }, false},
		{"public question", func(w *RelationShadowInput) { w.Messages[3].Text = "大家认识这个机器人吗？" }, false},
		{"expired", func(w *RelationShadowInput) { w.Messages[0].AtMS = -320000; w.Messages[1].AtMS = -310000 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := dialogue85Window()
			w.Messages[2].Text = "什么是光年？"
			w.Messages = slices.Insert(w.Messages, 2, RelationShadowMessage{ID: "peer", Sender: "member_2", PlatformMessageID: 117, AtMS: -1000, Text: "在，有什么事吗？", QQ: RelationShadowQQFacts{Replies: []string{"m12"}}})
			tc.change(&w)
			req := GroupParticipationRequest(w)
			if req.AdjacentListener || (req.TurnInstructions != "") != tc.want || slices.Contains(req.Choices["action"], "answer@t13") {
				t.Fatal("unexpected greeting context or task binding")
			}
			if tc.want && (!slices.Contains(req.Choices["action"], "to_other") || !slices.Contains(req.Choices["human_recipient_evidence"], "peer")) {
				t.Fatal("peer evidence lost")
			}
		})
	}
}

func TestPausedGroupRequiresEvidence(t *testing.T) {
	w := participationTestWindow()
	w.Messages[3].AtMS = (5*time.Minute + 4779*time.Millisecond).Milliseconds()
	w.Messages[3].Text = "[图片]"
	w.CurrentImage = map[string]string{"status": domain.IntentImageDeferred}
	a := &w.Interactions[0]
	a.Paused, a.ConversationExpired, a.ConversationSuperseded, a.TaskState = true, true, true, "delivered"
	check := func(want bool) {
		t.Helper()
		if got := slices.Contains(GroupParticipationRequest(w).Choices["action"], "answer@t2"); got != want {
			t.Fatalf("answer offered=%t", got)
		}
		if _, ok := DecodeGroupParticipation(w, v4Answer("m4", "answer@t2", nil)); ok != want {
			t.Fatalf("answer accepted=%t", ok)
		}
	}
	check(false)
	a.TaskState = "awaiting_input"
	a.Turns[0].ExpectedSlots = []string{"失败时间"}
	w.Messages[1].Text = "把失败时间发给我"
	check(false)
	a.Turns[0].ExpectedSlots = []string{"错误截图"}
	w.Messages[1].Text = "请发错误截图"
	check(true)
	w.CurrentImage = nil
	check(false)
	a.TaskState = "delivered"
	w.Messages[0].Text = "分析备份任务的运行情况"
	w.Messages[3].Text = "继续分析备份任务"
	check(true)
	w.Messages[3].Text = "继续"
	check(false)
	w.Messages[3].QQ.Replies = []string{"m1"}
	check(true)
	w.Messages[3].QQ.Incomplete = true
	check(false)
}

func TestExpiredImageCannotRestoreDeliveredTask(t *testing.T) {
	w := participationTestWindow()
	for i, id := range []string{"m3", "m4", "m5", "m6"} {
		w.Messages[i].ID = id
	}
	w.TriggerID = "m6"
	w.Messages[3].AtMS = 304779
	w.Messages[3].Text = "[图片]"
	w.CurrentImage = map[string]string{"status": domain.IntentImageDeferred}
	a := &w.Interactions[0]
	a.Paused, a.ConversationExpired, a.ConversationSuperseded, a.TaskState = true, true, true, "delivered"
	a.Turns[0].SourceID, a.Turns[0].ReplyID = "m3", "m4"
	wire := v4Answer("m6", "answer@t4", map[string]any{"refs": []string{"m6", "m3"}})
	if _, ok := DecodeGroupParticipation(w, wire); ok {
		t.Fatal("an old model decision restored a delivered turn")
	}
	a.TaskState = "awaiting_input"
	a.Turns[0].ExpectedSlots = []string{"截图"}
	w.Messages[1].Text = "请发截图"
	if _, ok := DecodeGroupParticipation(w, wire); !ok {
		t.Fatal("missing requested material")
	}
	other := *a
	other.ID = "i2"
	other.Turns = []RelationShadowTurn{{SourceID: "m1", ReplyID: "m2", Current: true, ExpectedSlots: []string{"截图"}}}
	w.Interactions = append(w.Interactions, other)
	w.Messages = append([]RelationShadowMessage{{ID: "m1", Sender: "member_1", PlatformMessageID: 91}, {ID: "m2", Sender: "agent", PlatformMessageID: 92, Text: "发截图"}}, w.Messages...)
	if _, ok := DecodeGroupParticipation(w, wire); ok {
		t.Fatal("ambiguous screenshot")
	}
}
