package contracts

import (
	"encoding/json"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func TestModelStateKeepsSpeakerAfterConversationEvidence(t *testing.T) {
	const window = `{"self_sender":"agent","trigger_id":"m1","messages":[]}`
	req := GroupParticipationRequest{State: json.RawMessage(window), UsesParticipantContext: true, ParticipantLast: true,
		Participant: &domain.ParticipantContext{Alias: "member_1", QQID: "100"}}
	got, err := req.ModelState()
	if err != nil || string(got) != `{"self_sender":"agent","trigger_id":"m1","messages":[],"current_participant":{"alias":"member_1","qq_id":"100"}}` {
		t.Fatalf("conversation evidence reordered or participant missing: %s %v", got, err)
	}
	req.ParticipantLast = false
	legacy, err := req.ModelState()
	if err != nil || string(legacy) != `{"current_participant":{"alias":"member_1","qq_id":"100"},"messages":[],"self_sender":"agent","trigger_id":"m1"}` {
		t.Fatalf("legacy exact replay layout changed: %s %v", legacy, err)
	}
	req.ParticipantLast = true
	req.State = json.RawMessage(`{"current_participant":{"qq_id":"999"}}`)
	if _, err := req.ModelState(); err == nil {
		t.Fatal("state already carrying participant data was accepted")
	}
}
