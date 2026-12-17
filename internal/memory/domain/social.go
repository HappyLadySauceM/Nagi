package domain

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

type TopicLine struct {
	PlatformID int64 `json:",omitempty"`
	At         int64 `json:",omitempty"`
	ID, Sender int64
	Text       string
	PriorFact  string
	Thread     int64  `json:",omitempty"`
	Topic      string `json:",omitempty"`
}
type Signal struct {
	Source, Root                              int64
	Trait, Detail, Scene, Topic, Action, Fact string
}
type TopicAnalysis struct {
	ThreadCount, Continued, ImageCount, ImagesRead int
	Rejected                                       int
	Titles                                         map[int64]string
	Roots                                          map[int64]int64
	Background                                     []TopicLine
	Signals                                        []Signal
	Initialized                                    bool
	Tokens                                         int
}
