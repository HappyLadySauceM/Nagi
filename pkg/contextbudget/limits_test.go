package contextbudget

import (
	"encoding/json"
	"testing"
)

func TestSavedCapsIgnoreLegacyShares(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"RecentPercent":100,"CompressionEnabled":false,"AgentTokens":8192,"AgentOutputTokens":2048}`), &c); err != nil {
		t.Fatal(err)
	}
	if !c.CompressionEnabled || c.RecentPercent != Default().RecentPercent || c.InvalidField() != "" {
		t.Fatal(c)
	}
	if i, o := c.Reply(32768, 1024); i != 8192 || o != 1024 {
		t.Fatal(i, o)
	}
	if i, o := c.Intent(0, 0); i != Input(32768, 2048) || o != 2048 {
		t.Fatal(i, o)
	}
	b, _ := json.Marshal(c)
	var keys map[string]int
	if err := json.Unmarshal(b, &keys); err != nil || len(keys) != 6 {
		t.Fatal(string(b), err)
	}
}
