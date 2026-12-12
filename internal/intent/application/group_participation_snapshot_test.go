package application

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestGroupParticipationFreezeRestoresPrivateBindings(t *testing.T) {
	window := participationTestWindow()
	for i := range window.Messages {
		window.Messages[i].rowID = int64(i + 1)
		window.Messages[i].senderID = 42
	}
	window.Messages[1].senderID = 43
	candidate := &window.Interactions[0]
	candidate.interactionID, candidate.version = "stored-interaction", 9
	candidate.Turns[0].Current = true
	candidate.Turns[0].sourceRowID, candidate.Turns[0].replyRowID = window.Messages[0].rowID, window.Messages[1].rowID
	window.waitingReplyID, window.waitingForeignMentionsAreReferents = window.Messages[1].PlatformMessageID, true
	freeze := FreezeParticipationWindow(window)
	raw, err := json.Marshal(freeze)
	if err != nil {
		t.Fatal(err)
	}
	var loaded domain.GroupParticipationFreeze
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	got, ok := RestoreParticipationWindow(&loaded)
	if !ok || got.waitingReplyID != window.waitingReplyID || !got.waitingForeignMentionsAreReferents ||
		got.Messages[1].PlatformMessageID != window.Messages[1].PlatformMessageID ||
		got.Interactions[0].interactionID != candidate.interactionID || got.Interactions[0].version != candidate.version ||
		got.Interactions[0].Turns[0] != candidate.Turns[0] {
		t.Fatalf("restored window = %+v, valid=%v", got, ok)
	}
	loaded.Turns[0].ReplyRowID++
	if _, ok := RestoreParticipationWindow(&loaded); ok {
		t.Fatal("accepted a broken reply binding")
	}
}

func TestGroupParticipationSnapshotKeepsImageReferenceOnly(t *testing.T) {
	const embedded = "base64://cGljdHVyZQ=="
	segments := []ob.Segment{{Type: ob.SegText, Data: map[string]string{"text": "看这张图"}},
		{Type: ob.SegImage, Data: map[string]string{"file": embedded, "url": "https://images.example/image"}}}
	in := domain.Input{GroupParticipation: true, Task: domain.Task{Segments: segments, Message: domain.Message{Segments: segments}}}
	task := snapshotTask(in)
	ref := ParticipationImageRefs([]domain.SemanticV3Image{{MIME: "image/png", Data: []byte("picture"), Segment: 1}})
	raw, err := json.Marshal(domain.SnapshotInput{Task: task, GroupParticipationFreeze: &domain.GroupParticipationFreeze{Images: ref}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(embedded)) || bytes.Contains(raw, []byte("images.example")) ||
		len(ref) != 1 || ref[0].Segment != 1 || len(ref[0].SHA256) != 64 || in.Task.Segments[1].Data["file"] != embedded {
		t.Fatalf("unexpected image projection: %s", raw)
	}
}

func TestRetiredGroupParticipationFreezeCannotReplay(t *testing.T) {
	snapshot := domain.DecisionSnapshot{Input: domain.SnapshotInput{
		Task: domain.Task{Kind: "group"}, GroupParticipation: true,
	}}
	for _, version := range []int{1, 2} {
		snapshot.Input.GroupParticipationFreeze = &domain.GroupParticipationFreeze{Version: version}
		for _, model := range []bool{false, true} {
			// A retired freeze must stop before resolving the live model or its budget.
			if got := (&ReplayService{}).groupReplayReason(context.Background(), snapshot, model); got != domain.RetiredIntentPolicy {
				t.Errorf("version=%d model=%t reason=%q", version, model, got)
			}
		}
	}
}
