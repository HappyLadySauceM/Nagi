package contextbudget

import "testing"

func TestBudget(t *testing.T) {
	c := Default()
	if c.InvalidField() != "" || Window(c.AgentTokens, 0) != 32768 || Window(c.AgentTokens, 65536) != 65536 || Input(10000, 500) != 9000 || Input(1024, 4096) != 0 {
		t.Fatal(c)
	}
	c.CompressionTargetPercent = c.CompressionThresholdPercent
	if c.InvalidField() != "CompressionTargetPercent" {
		t.Fatal("accepted overlapping thresholds")
	}
	for _, model := range []string{"gpt-4o", "gpt-4", "unknown"} {
		m := For(model)
		if m.Count("中文 GTNH 2.9.0") <= 0 || m.Count("") != 0 || m.Count("hello") != 1 && model != "unknown" {
			t.Fatal(model, m.Method())
		}
	}
}
