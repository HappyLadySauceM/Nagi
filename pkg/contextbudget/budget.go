// Package contextbudget accounts for input and output within one model window.
// Package contextbudget 计算单次模型调用的输入和输出预算。
package contextbudget

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tiktoken-go/tokenizer"
)

type Config struct {
	IntentTokens                int  `yaml:"intent-tokens"`
	AgentTokens                 int  `yaml:"agent-tokens"`
	CompressionEnabled          bool `yaml:"compression-enabled"`
	CompressionThresholdPercent int  `yaml:"compression-threshold-percent"`
	CompressionTargetPercent    int  `yaml:"compression-target-percent"`
	RecentTokens                int  `yaml:"recent-tokens"`
	SummaryTokens               int  `yaml:"summary-tokens"`
}

func Default() Config {
	return Config{32768, 262144, true, 70, 35, 32768, 8192}
}
func (c Config) InvalidField() string {
	for _, v := range []struct {
		name string
		n    int
	}{{"IntentTokens", c.IntentTokens}, {"AgentTokens", c.AgentTokens}, {"RecentTokens", c.RecentTokens}, {"SummaryTokens", c.SummaryTokens}} {
		if v.n < 1024 || v.n > 1<<20 {
			return v.name
		}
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
