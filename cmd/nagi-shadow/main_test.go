package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const groupSnapshot = `{"Snapshot":{"Version":"intent-decision-snapshot-v2","Input":{"Task":{"BotID":1,"Kind":"group","TargetID":2,"Segments":[],"Message":{"SenderID":3,"Text":"private fixture text"}},"Now":"2026-01-01T00:00:00Z","Policy":{"Enabled":true}},"Classification":{"Available":true,"PrimaryScene":"A01","Target":"self_agent"}},"Metadata":{"Explicit":true}}`

func TestShadowProjectsDecisionOnly(t *testing.T) {
	const atSelf = `[{"Type":"at","Data":{"qq":"1"}}]`
	const atPeer = `[{"Type":"at","Data":{"qq":"4"}}]`
	for _, tc := range []struct{ name, fields, segments, action, reason string }{
		{"reply", ``, `[]`, "reply", "scene_directed"},
		{"wait", `,"MessageState":"incomplete"`, `[]`, "defer", "wait_merge"},
		{"mute", `,"Control":"mute_request"`, atSelf, "silent", "mute_requested"},
		{"unmute", `,"Control":"unmute_request"`, atSelf, "silent", "unmute_requested"},
		{"mute metadata alone", `,"Control":"mute_request"`, `[]`, "silent", "control_not_addressed"},
		{"unmute directed to peer", `,"Control":"unmute_request"`, atPeer, "silent", "control_not_addressed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(groupSnapshot, `"Available":true`, `"Available":true`+tc.fields, 1)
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

func TestShadowAcceptsArchivedOtherAgentAsHumanGuard(t *testing.T) {
	for _, target := range []string{"human", "other_agent"} {
		input := strings.Replace(groupSnapshot, `"Target":"self_agent"`, `"Target":"`+target+`"`, 1)
		input = strings.Replace(input, `"Explicit":true`, `"Explicit":false`, 1)
		var out bytes.Buffer
		if err := run([]string{"-enable", "-bot=1", "-group=2"}, strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["Decision"] != "silent" || got["ReasonCode"] != "target_other_recipient" {
			t.Fatalf("target %q: %s", target, out.Bytes())
		}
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
