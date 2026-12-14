package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const groupSnapshot = `{"Snapshot":{"Version":"intent-decision-snapshot-v2","Input":{"DialogueVersion":5,"Task":{"BotID":1,"Kind":"group","TargetID":2,"Segments":[],"Message":{"SenderID":3,"Text":"private fixture text"}},"Now":"2026-01-01T00:00:00Z","Policy":{"Enabled":true,"StoreMessages":true,"ReplyMode":"intent_based"},"GroupParticipation":true},"Classification":{"Available":true,"group_participation":{"status":"complete","action":"new_to_bot","participation":"required","relation":"directed_to_nagi","message_state":"complete"}}},"Metadata":{"Explicit":true}}`

func TestShadowProjectsDecisionOnly(t *testing.T) {
	const atSelf = `[{"Type":"at","Data":{"qq":"1"}}]`
	const atPeer = `[{"Type":"at","Data":{"qq":"4"}}]`
	for _, tc := range []struct{ name, fields, segments, action, reason string }{
		{"reply", ``, `[]`, "reply", "scene_directed"},
		{"incomplete directed request", ``, `[]`, "reply", "scene_directed"},
		{"mute", `,"Control":"mute_request"`, atSelf, "silent", "mute_requested"},
		{"unmute", `,"Control":"unmute_request"`, atSelf, "silent", "unmute_requested"},
		{"mute metadata alone", `,"Control":"mute_request"`, `[]`, "silent", "control_not_addressed"},
		{"unmute directed to peer", `,"Control":"unmute_request"`, atPeer, "silent", "control_not_addressed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(groupSnapshot, `"Available":true`, `"Available":true`+tc.fields, 1)
			if tc.name == "incomplete directed request" {
				in = strings.Replace(in, `"message_state":"complete"`, `"message_state":"incomplete"`, 1)
			}
			in = strings.Replace(in, `"Segments":[]`, `"Segments":`+tc.segments, 1)
			var out bytes.Buffer
			if err := run([]string{"-enable", "-bot=1", "-group=2"}, strings.NewReader(in), &out); err != nil {
				t.Fatal(err)
			}
			var got map[string]string
			if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got) != 2 || got["Decision"] != tc.action || got["ReasonCode"] != tc.reason {
				t.Fatalf("unexpected projection %s", out.Bytes())
			}
		})
	}
}

func TestShadowReadsRecordedHistoricalActions(t *testing.T) {
	const input = `{"Snapshot":{"Input":{"Task":{"BotID":1,"Kind":"group","TargetID":2}},"Classification":{"Target":"other_agent","group_participation":{"shadow_decision":"defer","shadow_reason":"wait_merge"}}},"Observed":{"Decision":"silent","ReasonCode":"target_other_recipient"}}`
	args := []string{"-enable", "-bot=1", "-group=2"}
	var out bytes.Buffer
	if err := run(args, strings.NewReader(input), &out); err == nil || out.Len() != 0 {
		t.Fatalf("historical recalculation: err=%v output=%q", err, out.String())
	}
	if err := run(append(args, "-compare-participation"), strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	var got map[string]shadowDecision
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["Baseline"] != (shadowDecision{"silent", "target_other_recipient"}) ||
		got["Candidate"] != (shadowDecision{"defer", "wait_merge"}) {
		t.Fatalf("historical actions: %s", out.Bytes())
	}
}

func TestShadowScopeAndInputGates(t *testing.T) {
	args := []string{"-enable", "-bot=1", "-group=2"}
	for _, tc := range []struct {
		name  string
		args  []string
		input string
	}{
		{"not enabled", args[1:], groupSnapshot},
		{"missing group", args[:2], groupSnapshot},
		{"different bot", args, strings.Replace(groupSnapshot, `"BotID":1`, `"BotID":9`, 1)},
		{"different group", args, strings.Replace(groupSnapshot, `"TargetID":2`, `"TargetID":3`, 1)},
		{"private", args, strings.Replace(groupSnapshot, `"group"`, `"private"`, 1)},
		{"legacy", args, strings.Replace(groupSnapshot, "snapshot-v2", "snapshot-v1", 1)},
		{"retired policy", args, strings.Replace(groupSnapshot, `"DialogueVersion":5`, `"DialogueVersion":1`, 1)},
		{"partial", args, strings.Replace(groupSnapshot, `"Version"`, `"MissingFields":["history"],"Version"`, 1)},
		{"missing metadata", args, strings.Replace(groupSnapshot, `,"Metadata":{"Explicit":true}`, ``, 1)},
		{"extra snapshot", args, groupSnapshot + groupSnapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(tc.args, strings.NewReader(tc.input), &out); err == nil || out.Len() != 0 {
				t.Fatalf("error=%v output=%q", err, out.String())
			}
		})
	}
}
