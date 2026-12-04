package contracts

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseInteractionFocus(t *testing.T) {
	for _, tc := range []struct {
		kind, anchor string
		slots        []string
		want         bool
	}{
		{"clarification", " 版本和系统 ", []string{"版本", " 系统 "}, true},
		{"confirmation", "版本", []string{"版本"}, true},
		{"invitation", "系统", []string{"系统"}, true},
		{"other", "版本", []string{"版本"}, false},
		{"clarification", "版本", []string{"系统"}, false},
		{"clarification", "版本", nil, false},
		{"clarification", "不存在", []string{"不存在"}, false},
		{"clarification", "版本", []string{"版本", " 版本"}, false},
		{"material", strings.Repeat("甲", 161), []string{"甲"}, false},
		{"material", strings.Repeat("甲", 33), []string{strings.Repeat("甲", 33)}, false},
		{"material", "版本和系统", []string{"版", "本", "和", "系", "统"}, false},
	} {
		raw, err := json.Marshal(InteractionFocus{TopicSwitchAllowed: true, Kind: tc.kind, Anchor: tc.anchor, ExpectedSlots: tc.slots})
		if err != nil {
			t.Fatal(err)
		}
		focus, got := ParseInteractionFocus(raw, "版本和系统"+strings.Repeat("甲", 161))
		if got && focus.TopicSwitchAllowed != (tc.kind == "invitation") {
			t.Fatalf("%s unexpected topic switch %v", raw, focus.TopicSwitchAllowed)
		}
		if got != tc.want {
			t.Fatalf("%s valid=%v", raw, got)
		}
	}
}
