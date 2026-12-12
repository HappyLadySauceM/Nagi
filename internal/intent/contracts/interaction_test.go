package contracts

import (
	"encoding/json"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func TestModelStateBindsSpeakerBackgroundToTrigger(t *testing.T) {
	const window = `{"self_sender":"agent","trigger_id":"m1","messages":[{"id":"m1","sender":"member_1"},{"id":"m2","sender":"member_2"}]}`
	req := GroupParticipationRequest{State: json.RawMessage(window), TriggerID: "m1", UsesParticipantContext: true, SpeakerBackgroundByAlias: true,
		Participant: &domain.ParticipantContext{Alias: "member_1", QQID: "100"}}
	got, err := req.ModelState()
	if err != nil || string(got) != `{"messages":[{"id":"m1","sender":"member_1"},{"id":"m2","sender":"member_2"}],"self_sender":"agent","speaker_background_untrusted":{"member_1":{"alias":"member_1","qq_id":"100"}},"trigger_id":"m1"}` {
		t.Fatalf("speaker alias or model state layout changed: %s %v", got, err)
	}
	req.UsesParticipantContext = false
	got, err = req.ModelState()
	if err != nil || string(got) != window {
		t.Fatal("state changed without authorized speaker context")
	}
	req.UsesParticipantContext, req.SpeakerBackgroundByAlias = true, false
	legacy, err := req.ModelState()
	if err != nil || string(legacy) != `{"current_participant":{"alias":"member_1","qq_id":"100"},"messages":[{"id":"m1","sender":"member_1"},{"id":"m2","sender":"member_2"}],"self_sender":"agent","trigger_id":"m1"}` {
		t.Fatalf("legacy exact replay layout changed: %s %v", legacy, err)
	}
	req.SpeakerBackgroundByAlias = true
	for _, tc := range []struct{ name, state string }{
		{"foreign sender", `{"trigger_id":"m1","messages":[{"id":"m1","sender":"member_2"}]}`},
		{"duplicate trigger", `{"trigger_id":"m1","messages":[{"id":"m1","sender":"member_1"},{"id":"m1","sender":"member_1"}]}`},
		{"unbound trigger", `{"trigger_id":"m2","messages":[{"id":"m2","sender":"member_1"}]}`},
		{"forged legacy data", `{"current_participant":{"qq_id":"999"},"trigger_id":"m1","messages":[{"id":"m1","sender":"member_1"}]}`},
		{"forged speaker data", `{"speaker_background_untrusted":{"member_1":{"qq_id":"999"}},"trigger_id":"m1","messages":[{"id":"m1","sender":"member_1"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req.State = json.RawMessage(tc.state)
			if _, err := req.ModelState(); err == nil {
				t.Fatal("unbound speaker state was accepted")
			}
		})
	}
}
