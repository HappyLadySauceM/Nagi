package domain

import "time"

// SocialSource is an authorized incoming message. Only its ordinal is exposed to the model.
// SocialSource 表示已授权的原始发言，模型仅用批内序号引用消息。
type SocialSource struct {
	ID, Bot, User, Target, Event int64
	Conversation, Kind, Text     string
	At                           time.Time
}
type Observation struct {
	Source        int
	Trait, Detail string
}

// TraitDimensions restricts automatic observations to observable communication signals.
// TraitDimensions 限制自动观察只能记录可观察的交流行为。
var TraitDimensions = map[string]string{
	"表达简短": "表达方式", "展开解释": "表达方式", "直接提问": "表达方式", "委婉表达": "表达方式",
	"接梗": "幽默习惯", "自嘲": "幽默习惯", "调侃": "幽默习惯", "反讽": "幽默习惯",
	"使用表情": "语言习惯", "使用口头禅": "语言习惯", "讨论话题": "兴趣方向",
	"希望先给结论": "交流偏好", "希望详细说明": "交流偏好", "希望给出步骤": "交流偏好", "不喜欢玩笑": "交流偏好",
	"主动帮忙": "群内行为", "分享经验": "群内行为", "组织讨论": "群内行为",
	"向助手求助": "助手互动", "与助手闲聊": "助手互动",
}
