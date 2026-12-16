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

func TestShares(t *testing.T) {
	c := Default()
	for _, window := range []int{32768, 262144, 512000, 1048576} {
		available := Input(Window(window, window), 4096) - 1200
		used := 0
		for _, pct := range []int{c.RecentPercent, c.SummaryPercent, c.FactPercent, c.StagePercent, c.EpisodePercent, c.PortraitPercent, c.RelationPercent} {
			used += Share(available, pct)
		}
		if used > available || available-used > 6 {
			t.Fatal(window, used, available)
		}
	}
	c.SummaryPercent++
	if c.InvalidField() == "" || Share(-1, 100) != 0 {
		t.Fatal("invalid allocation")
	}
}
