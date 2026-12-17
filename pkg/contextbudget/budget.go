// Package contextbudget accounts for input and output within one model window.
// Package contextbudget 计算单次模型调用的输入和输出预算。
package contextbudget

import (
	"encoding/json"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tiktoken-go/tokenizer"
)

type Config struct {
	IntentTokens                int  `yaml:"intent-tokens"`
	AgentTokens                 int  `yaml:"agent-tokens"`
	IntentOutputTokens          int  `yaml:"intent-output-tokens"`
	AgentOutputTokens           int  `yaml:"agent-output-tokens"`
	LearningTokens              int  `yaml:"learning-tokens"`
	LearningOutputTokens        int  `yaml:"learning-output-tokens"`
	CompressionEnabled          bool `yaml:"-" json:"-"`
	CompressionThresholdPercent int  `yaml:"-" json:"-"`
	CompressionTargetPercent    int  `yaml:"-" json:"-"`
	RecentPercent               int  `yaml:"-" json:"-"`
	SummaryPercent              int  `yaml:"-" json:"-"`
	FactPercent                 int  `yaml:"-" json:"-"`
	StagePercent                int  `yaml:"-" json:"-"`
	EpisodePercent              int  `yaml:"-" json:"-"`
	PortraitPercent             int  `yaml:"-" json:"-"`
	RelationPercent             int  `yaml:"-" json:"-"`
	IntentHistoryPercent        int  `yaml:"-" json:"-"`
	IntentFactPercent           int  `yaml:"-" json:"-"`
	IntentStylePercent          int  `yaml:"-" json:"-"`
	LearningPercent             int  `yaml:"-" json:"-"`
}

func Default() Config {
	return Config{32768, 262144, 2048, 16384, 16384, 16384, true, 70, 35, 45, 10, 15, 10, 10, 6, 4, 80, 15, 5, 20}
}
func (c Config) InvalidField() string {
	for _, v := range []struct {
		name string
		n    int
	}{{"IntentTokens", c.IntentTokens}, {"AgentTokens", c.AgentTokens}, {"LearningTokens", c.LearningTokens}} {
		if v.n < 1024 || v.n > 1<<20 {
			return v.name
		}
	}
	for _, v := range []struct {
		name string
		n    int
	}{{"IntentOutputTokens", c.IntentOutputTokens}, {"AgentOutputTokens", c.AgentOutputTokens}, {"LearningOutputTokens", c.LearningOutputTokens}} {
		if v.n < 1 || v.n > 1<<20 {
			return v.name
		}
	}
	if !balanced(c.RecentPercent, c.SummaryPercent, c.FactPercent, c.StagePercent, c.EpisodePercent, c.PortraitPercent, c.RelationPercent) {
		return "RecentPercent"
	}
	if !balanced(c.IntentHistoryPercent, c.IntentFactPercent, c.IntentStylePercent) {
		return "IntentHistoryPercent"
	}
	if c.LearningPercent < 1 || c.LearningPercent > 100 {
		return "LearningPercent"
	}
	if c.CompressionThresholdPercent < 2 || c.CompressionThresholdPercent > 95 {
		return "CompressionThresholdPercent"
	}
	if c.CompressionTargetPercent < 1 || c.CompressionTargetPercent >= c.CompressionThresholdPercent {
		return "CompressionTargetPercent"
	}
	return ""
}

func Window(requested, capacity int) int {
	if capacity <= 0 {
		capacity = 32768
	}
	if requested <= 0 {
		return capacity
	}
	return min(requested, capacity)
}
func Input(window, output int) int {
	if output <= 0 {
		output = min(4096, window/8)
	}
	return max(0, window-output-window/20)
}

type Meter struct{ codec tokenizer.Codec }

var modern = sync.OnceValue(func() tokenizer.Codec { c, _ := tokenizer.Get(tokenizer.O200kBase); return c })
var classic = sync.OnceValue(func() tokenizer.Codec { c, _ := tokenizer.Get(tokenizer.Cl100kBase); return c })

func For(model string) Meter {
	switch {
	case strings.HasPrefix(model, "gpt-4o"), strings.HasPrefix(model, "gpt-4.1"), strings.HasPrefix(model, "gpt-5"), strings.HasPrefix(model, "o1-"), strings.HasPrefix(model, "o3-"):
		return Meter{modern()}
	case strings.HasPrefix(model, "gpt-4-"), strings.HasPrefix(model, "gpt-3.5"), model == "gpt-4":
		return Meter{classic()}
	}
	return Meter{}
}
func (m Meter) Method() string {
	if m.codec != nil {
		return m.codec.GetName()
	}
	return "conservative-estimate"
}
func (m Meter) Count(s string) int {
	if s == "" {
		return 0
	}
	if m.codec != nil {
		if n, err := m.codec.Count(s); err == nil {
			return n
		}
	}
	return (len(s) + utf8.RuneCountInString(s) + 1) / 2
}

func balanced(shares ...int) bool {
	total := 0
	for _, n := range shares {
		if n < 0 || n > 100 {
			return false
		}
		total += n
	}
	return total == 100
}

// Share returns a whole-token allocation after mandatory inputs.
// Share 将扣除必要输入后的预算按比例向下取整。
func Share(available, percent int) int { return max(0, available) * percent / 100 }

// UnmarshalJSON discards legacy allocation overrides while preserving saved caps.
// UnmarshalJSON 保留已有上限，忽略旧版自定义分配比例。
func (c *Config) UnmarshalJSON(data []byte) error {
	type wire Config
	next := wire(Default())
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	*c = Config(next)
	return nil
}

// Limits reserves output and safety margin once, before applying the input cap.
// Limits 先预留输出和安全空间，再应用输入上限。
func Limits(input, output, capacity, modelOutput int) (int, int) {
	window := Window(0, capacity)
	if modelOutput > 0 {
		output = min(output, modelOutput)
	}
	output = min(output, window/2)
	return min(input, Input(window, output)), output
}
func (c Config) Reply(window, output int) (int, int) {
	return Limits(c.AgentTokens, c.AgentOutputTokens, window, output)
}
func (c Config) Intent(window, output int) (int, int) {
	return Limits(c.IntentTokens, c.IntentOutputTokens, window, output)
}
