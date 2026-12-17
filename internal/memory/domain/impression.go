package domain

import (
	"math"
	"sort"
	"strings"
	"time"
)

type SocialView struct {
	Topics        []TopicStep        `json:"topics,omitempty"`
	Summary       string             `json:"summary"`
	Guidance      string             `json:"guidance"`
	Traits        []ImpressionTrait  `json:"traits,omitempty"`
	Observations  []Behavior         `json:"observations,omitempty"`
	Relationships []Relationship     `json:"relationships,omitempty"`
	Revisions     []ImpressionChange `json:"revisions,omitempty"`
}
type Behavior struct {
	Dimension    string    `json:"dimension"`
	Excerpt      string    `json:"excerpt,omitempty"`
	ID           string    `json:"id"`
	User         string    `json:"user"`
	Conversation string    `json:"conversation"`
	Kind         string    `json:"kind"`
	Target       string    `json:"target"`
	Message      string    `json:"message"`
	Trait        string    `json:"trait"`
	Detail       string    `json:"detail"`
	At           time.Time `json:"at"`
	Revision     int64     `json:"revision"`
	Digest       string    `json:"-"`
}
type ImpressionChange struct {
	ID     string    `json:"id"`
	Action string    `json:"action"`
	At     time.Time `json:"at"`
}
type ImpressionTrait struct {
	Label     string    `json:"label"`
	Dimension string    `json:"dimension"`
	Level     string    `json:"level"`
	Count     int       `json:"count"`
	Recent    int       `json:"recent"`
	Last      time.Time `json:"last"`
	Score     float64   `json:"-"`
}
type Relationship struct {
	Groups       int       `json:"groups"`
	Help         int       `json:"help"`
	Humor        int       `json:"humor"`
	Group        string    `json:"group"`
	User         string    `json:"user"`
	Peer         string    `json:"peer"`
	Sent         int       `json:"sent"`
	Received     int       `json:"received"`
	Days         int       `json:"days"`
	Level        string    `json:"level"`
	Last         time.Time `json:"last"`
	Conversation string    `json:"conversation"`
	Message      string    `json:"message"`
}

func socialDay(t time.Time) int64 { return (t.Unix() + 8*3600) / 86400 }

// Describe stable behavior as a tendency, without assigning personality types.
// 只描述长期表现出的倾向，不判定人格类型。
var stableDescriptions = map[string]string{
	"主动帮忙": "遇到别人求助时通常很热心，愿意一起排查",
	"分享经验": "乐于用亲身经验帮助别人理解问题",
	"组织讨论": "常主动梳理话题、带动讨论",
	"接梗":   "聊天时很会顺着别人的玩笑接话",
	"自嘲":   "有时会拿自己开玩笑来活跃气氛",
	"反讽":   "有时会用反话表达看法，需要结合上下文理解",
	"委婉表达": "表达意见时比较委婉",
	"直接提问": "习惯直奔问题",
	"展开解释": "解释事情时往往很细致",
	"表达简短": "说话通常简短直接",
}
var suggestions = map[string]string{"希望先给结论": "先说结论", "希望详细说明": "补充具体解释", "希望给出步骤": "按步骤说明", "不喜欢玩笑": "避免开玩笑", "表达简短": "尽量简洁", "接梗": "气氛合适时可轻松接梗", "主动帮忙": "可以邀请对方补充经验"}

// SummarizeBehavior receives newest-first evidence. Each thread contributes once per signal.
// SummarizeBehavior 按从新到旧的证据归纳，同一连续讨论对同一特征只贡献一次。
func SummarizeBehavior(rows []Behavior, group bool, now time.Time) SocialView {
	type cluster struct {
		ImpressionTrait
		trait  string
		first  time.Time
		last   map[string]time.Time
		seen   map[string]bool
		days   map[int64]bool
		people map[string]bool
	}
	byLabel := map[string]*cluster{}
	for _, b := range rows {
		dim := TraitDimensions[b.Trait]
		if dim == "" || b.At.After(now) {
			continue
		}
		label := b.Trait
		if b.Detail != "" {
			label += "「" + b.Detail + "」"
		}
		c := byLabel[label]
		if c == nil {
			c = &cluster{ImpressionTrait: ImpressionTrait{Label: label, Dimension: dim, Last: b.At}, trait: b.Trait, last: map[string]time.Time{}, seen: map[string]bool{}, days: map[int64]bool{}, people: map[string]bool{}}
			byLabel[label] = c
		}
		prev := c.last[b.Conversation]
		c.last[b.Conversation] = b.At
		c.people[b.User] = true
		if (!prev.IsZero() && prev.Sub(b.At) < 30*time.Minute) || c.seen[b.Digest] {
			continue
		}
		c.seen[b.Digest] = true
		c.days[socialDay(b.At)] = true
		c.Count++
		c.first = b.At
		if now.Sub(b.At) <= 7*24*time.Hour {
			c.Recent++
		}
	}
	v := SocialView{Observations: rows}
	for _, c := range byLabel {
		half := 30.
		c.Level = "初次观察"
		if c.Count >= 3 && len(c.days) >= 2 && (!group || len(c.people) >= 2) {
			c.Level = "初步印象"
			if c.Count >= 5 && socialDay(c.Last)-socialDay(c.first) >= 6 {
				c.Level = "稳定印象"
				half = 90
			}
		}
		age := now.Sub(c.Last).Hours() / 24
		c.Score = math.Log1p(float64(c.Count+c.Recent)) * math.Exp2(-age/half)
		if age > half*2 {
			c.Level = "已淡化"
		}
		if !group && (c.trait == "希望先给结论" || c.trait == "希望详细说明") {
			other := "希望详细说明"
			if c.trait == other {
				other = "希望先给结论"
			}
			if o := byLabel[other]; o != nil && now.Sub(o.Last) < 30*24*time.Hour && o.Last.After(c.first) {
				c.Level = "待确认"
			}
		}
		v.Traits = append(v.Traits, c.ImpressionTrait)
	}
	sort.Slice(v.Traits, func(i, j int) bool {
		a, b := v.Traits[i], v.Traits[j]
		if a.Score == b.Score {
			return a.Label < b.Label
		}
		return a.Score > b.Score
	})
	var labels, tips []string
	for _, t := range v.Traits {
		if t.Level != "初步印象" && t.Level != "稳定印象" {
			continue
		}
		if len(labels) < 6 {
			prefix := "多次"
			if t.Recent >= 2 {
				prefix = "最近常"
			} else if t.Level == "稳定印象" {
				prefix = "长期常"
			}
			phrase := prefix + t.Label
			if desc := stableDescriptions[t.Label]; !group && t.Level == "稳定印象" && desc != "" {
				phrase = desc
			}
			labels = append(labels, phrase)
		}
		if t.Label == "接梗" {
			if boundary := byLabel["不喜欢玩笑"]; boundary != nil && now.Sub(boundary.Last) < 90*24*time.Hour {
				continue
			}
		}
		if tip := suggestions[t.Label]; tip != "" && len(tips) < 3 {
			tips = append(tips, tip)
		}
	}
	if len(labels) > 0 {
		who := "对方"
		if group {
			who = "群成员"
		}
		v.Summary = who + strings.Join(labels, "，") + "。"
		v.Guidance = strings.Join(tips, "，")
	}
	return v
}

type ObservationEdit struct {
	Action   string `json:"action"`
	Trait    string `json:"trait"`
	Revision int64  `json:"revision"`
}

type TopicStep struct {
	Root         string    `json:"root"`
	Title        string    `json:"title"`
	Message      string    `json:"message"`
	Conversation string    `json:"conversation"`
	Sender       string    `json:"sender"`
	Kind         string    `json:"kind"`
	Target       string    `json:"target"`
	At           time.Time `json:"at"`
	Text         string    `json:"text"`
}
