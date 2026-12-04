package contracts

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// InteractionFocus describes information explicitly requested in a delivered message.
// InteractionFocus 描述已投递正文中明确索取的信息。
type InteractionFocus struct {
	TopicSwitchAllowed bool     `json:"topic_switch_allowed,omitempty"`
	Kind               string   `json:"kind"`
	Anchor             string   `json:"anchor"`
	ExpectedSlots      []string `json:"expected_slots"`
}

// ParseInteractionFocus verifies the proposed slots against the actual outbound text.
// ParseInteractionFocus 用实际出站正文核验建议的待补信息。
func ParseInteractionFocus(raw []byte, text string) (InteractionFocus, bool) {
	var f InteractionFocus
	if json.Unmarshal(raw, &f) != nil {
		return InteractionFocus{}, false
	}
	switch f.Kind {
	case "clarification", "confirmation", "material", "invitation":
	default:
		return InteractionFocus{}, false
	}
	f.TopicSwitchAllowed = f.TopicSwitchAllowed && f.Kind == "invitation"
	f.Anchor = strings.TrimSpace(f.Anchor)
	if f.Anchor == "" || utf8.RuneCountInString(f.Anchor) > 160 || !strings.Contains(text, f.Anchor) || len(f.ExpectedSlots) < 1 || len(f.ExpectedSlots) > 4 {
		return InteractionFocus{}, false
	}
	for i, slot := range f.ExpectedSlots {
		slot = strings.TrimSpace(slot)
		if slot == "" || utf8.RuneCountInString(slot) > 32 || !strings.Contains(f.Anchor, slot) || slices.Contains(f.ExpectedSlots[:i], slot) {
			return InteractionFocus{}, false
		}
		f.ExpectedSlots[i] = slot
	}
	return f, true
}

type focusSuggestionKey struct{}

// WithFocusSuggestion carries optional model metadata for one send call outside the protocol command.
// WithFocusSuggestion 为单次发送携带可选模型建议，与协议命令隔离。
func WithFocusSuggestion(ctx context.Context, raw json.RawMessage) context.Context {
	return context.WithValue(ctx, focusSuggestionKey{}, raw)
}

// FocusSuggestion validates the current tool suggestion before adding it to the ledger.
// FocusSuggestion 在建议进入台账前以当前工具正文验证它。
func FocusSuggestion(ctx context.Context, text string) (InteractionFocus, bool) {
	raw, _ := ctx.Value(focusSuggestionKey{}).(json.RawMessage)
	return ParseInteractionFocus(raw, text)
}
