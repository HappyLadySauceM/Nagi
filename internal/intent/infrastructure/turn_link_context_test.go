package infrastructure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
)

const turnContextBase = "cf6cd2d2bb427b1b7625b8835c5b99c8f0c60b9f"
const turnContextFreeze = "source-context.freeze.json"
const turnContextLedger = "source-context.predictions.jsonl"

type turnContextSealRow struct {
	ID       string `json:"id"`
	Input    string `json:"input_row_sha256"`
	Baseline string `json:"baseline_payload_sha256"`
	Payload  string `json:"payload_sha256"`
}

type relationMessage = app.RelationShadowMessage

func turnContextOptions(row turnLinkRow) []map[string]string {
	wire := row.WireState.(map[string]any)
	messages := row.Input.Messages
	out := make([]map[string]string, 0, len(row.OptionByID))
	normalized := wire["messages"].([]relationMessage)
	for _, option := range wire["options"].([]map[string]string) {
		description := maps.Clone(option)
		id := option["message_id"]
		reply := slices.IndexFunc(messages, func(m relationMessage) bool { return m.ID == id })
		sourceID := row.Turns[id].Source
		anchor := messages[reply]
		if anchor.Sender != row.Input.SelfSender && !anchor.QQ.Incomplete && len(anchor.QQ.Replies) == 1 {
			sourceID = anchor.QQ.Replies[0]
		}
		description["source_id"], description["source_text"] = "unknown", "unknown"
		for _, m := range normalized[:reply] {
			if m.ID == sourceID {
				description["source_id"], description["source_text"] = sourceID, m.Text
				break
			}
		}
		out = append(out, description)
	}
	return out
}

func turnContextBody(t *testing.T, row pilotRow) []byte {
	t.Helper()
	var body []byte
	answers, _, err := pilotAsk(t, row, "https://pilot.invalid/systemone", "", pilotTransport(func(r *http.Request) (*http.Response, error) {
		if body != nil {
			t.Fatal("duplicate local request")
		}
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		pilotAssertSpeakerWire(t, row, body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"answers":{"antecedent_message":{"choice":"unknown"}}}`))}, nil
	}))
	if err != nil || len(answers[turnLinkQuestion]) == 0 || body == nil {
		t.Fatal("local payload capture failed")
	}
	return body
}

func turnContextAssertDelta(t *testing.T, baseline, treatment []byte, want []map[string]string) {
	t.Helper()
	type payload struct {
		State struct{ Options []map[string]string }
	}
	var b, v payload
	if json.Unmarshal(baseline, &b) != nil || json.Unmarshal(treatment, &v) != nil || !reflect.DeepEqual(v.State.Options, want) || len(b.State.Options) != len(want) {
		t.Fatal("invalid serialized options")
	}
	stripped := treatment
	for i, option := range v.State.Options {
		original, _ := json.Marshal(option)
		delete(option, "source_id")
		delete(option, "source_text")
		reduced, _ := json.Marshal(option)
		if bytes.Count(stripped, original) != 1 {
			t.Fatal("option bytes not unique")
		}
		stripped = bytes.Replace(stripped, original, reduced, 1)
		if !maps.Equal(option, b.State.Options[i]) {
			t.Fatal("parsed option changed beyond source fields")
		}
	}
	if !bytes.Equal(stripped, baseline) {
		t.Fatal("serialized request changed beyond the two added fields per option")
	}
}

func TestTurnLinkSourceContext(t *testing.T) {
	read := func(name, hash string) []byte {
		t.Helper()
		data, err := os.ReadFile(turnLinkDir + name)
		if err != nil || hash != "" && pilotDigest(data) != hash {
			t.Fatalf("file mismatch: %s", name)
		}
		return data
	}
	var archive struct {
		Input string `json:"unseen_input_sha256"`
		Gold  string `json:"unseen_gold_commitment_sha256"`
		Rows  []turnContextSealRow
	}
	if json.Unmarshal(read("freeze.json", "87fb8052796361d46c39c6828d9b5ada51951d53a9ff4a7521f20003a96c0772"), &archive) != nil || len(archive.Rows) != 14 {
		t.Fatal("invalid baseline seal")
	}
	inputs := read("unseen-inputs.jsonl", archive.Input)
	read("unseen-gold.jsonl", archive.Gold)
	var rows []turnLinkRow
	var seals []turnContextSealRow
	for i, raw := range bytes.Split(bytes.TrimSpace(inputs), []byte("\n")) {
		var input pilotInput
		var meta struct {
			State struct{ Messages []struct{ Mentions []string } }
		}
		if i >= 6 || json.Unmarshal(raw, &input) != nil || json.Unmarshal(raw, &meta) != nil || input.ID != fmt.Sprintf("u%02d", i+1) || input.Source != "synthetic" || input.Provenance != "handcrafted_turn_link_unseen_v1" {
			t.Fatal("invalid diagnostic input")
		}
		mentions := make([][]string, len(meta.State.Messages))
		for j, m := range meta.State.Messages {
			mentions[j] = m.Mentions
		}
		row := prepareTurnLink(t, input, mentions)
		baseline := turnContextBody(t, row.pilotRow)
		archived := archive.Rows[8+i]
		if archived.ID != row.ID || archived.Input != pilotDigest(raw) || archived.Payload != pilotDigest(baseline) {
			t.Fatal("baseline payload differs from historical dispatch")
		}
		options := turnContextOptions(row)
		if len(options) != 3 || options[0]["source_id"] != "m1" || options[1]["source_id"] != "m3" || options[2]["source_id"] != "unknown" || options[2]["source_text"] != "unknown" {
			t.Fatal("unexpected source evidence coverage")
		}
		if i == 0 {
			linked := row
			linked.Input.Messages = slices.Clone(row.Input.Messages)
			linked.Input.Messages[4].QQ.Replies = []string{"m3"}
			human := turnContextOptions(linked)[2]
			if human["source_id"] != options[1]["source_id"] || human["source_text"] != options[1]["source_text"] {
				t.Fatal("human reply source must use the same representation")
			}
		}
		row.WireState.(map[string]any)["options"] = options
		treatment := turnContextBody(t, row.pilotRow)
		turnContextAssertDelta(t, baseline, treatment, options)
		row.SHA256 = pilotDigest(treatment)
		rows = append(rows, row)
		seals = append(seals, turnContextSealRow{row.ID, archived.Input, archived.Payload, row.SHA256})
	}
	if len(rows) != 6 {
		t.Fatal("incomplete cohort")
	}
	freeze, err := json.MarshalIndent(map[string]any{
		"base": turnContextBase, "model": pilotModel, "destination_sha256": pilotDestinationHash, "max_requests": 6, "retries": 0,
		"input_sha256": archive.Input, "gold_sha256": archive.Gold, "rows": seals,
		"acceptance": "Raw results must newly complete at least two pairs; no human-gold row may bind a bot turn; retain every baseline-correct row. Full row: exact antecedent, target, recipient, interaction and receipt.",
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	freeze = append(freeze, '\n')
	live := os.Getenv("NAGI_TURN_CONTEXT_LIVE") == "1"
	if os.Getenv("NAGI_TURN_CONTEXT_FREEZE") == "1" {
		if live {
			t.Fatal("freeze and dispatch are mutually exclusive")
		}
		f := turnLinkCreate(t, turnContextFreeze)
		if _, err := f.Write(freeze); err != nil || f.Close() != nil {
			t.Fatal("cannot persist freeze")
		}
		return
	}
	if !bytes.Equal(freeze, read(turnContextFreeze, "")) {
		t.Fatal("frozen payloads differ")
	}
	if !live {
		return
	}
	git := func(args ...string) string {
		out, err := exec.Command("git", args...).Output()
		if err != nil {
			t.Fatal("cannot verify pre-dispatch commit")
		}
		return strings.TrimSpace(string(out))
	}
	if git("status", "--porcelain") != "" || git("rev-parse", "HEAD^") != turnContextBase {
		t.Fatal("dispatch requires the clean pre-dispatch commit on the experiment base")
	}
	endpoint, key := pilotCredential(t)
	if pilotDigest([]byte(endpoint)) != pilotDestinationHash {
		t.Fatal("designated destination differs from archived run")
	}
	f := turnLinkCreate(t, turnContextLedger)
	defer f.Close()
	record := func(entry map[string]any) {
		if json.NewEncoder(f).Encode(entry) != nil || f.Sync() != nil {
			t.Fatal("cannot persist prediction ledger")
		}
	}
	record(map[string]any{"event": "preflight", "at": time.Now().UTC(), "freeze_sha256": pilotDigest(freeze), "seal_commit": git("rev-parse", "HEAD"), "destination_sha256": pilotDestinationHash})
	transport := &http.Transport{DisableKeepAlives: true}
	for _, row := range rows {
		calls, httpStatus := 0, 0
		began := time.Now()
		answers, _, err := pilotAsk(t, row.pilotRow, endpoint, key, pilotTransport(func(r *http.Request) (*http.Response, error) {
			if calls != 0 || r.Method != http.MethodPost || r.URL.String() != endpoint || r.GetBody != nil {
				return nil, fmt.Errorf("transport fence")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || pilotDigest(body) != row.SHA256 {
				return nil, fmt.Errorf("frozen payload mismatch")
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			calls++
			resp, err := transport.RoundTrip(r)
			if resp != nil {
				httpStatus = resp.StatusCode
			}
			return resp, err
		}))
		answer := answers[turnLinkQuestion]
		choice, field, refs := turnLinkChoice(answer, row)
		status := "valid"
		if err != nil {
			status = "call_failed"
		} else if choice == "" {
			status = "invalid_choice"
		}
		raw := row.bind(choice)
		fixed, reason := row.reconcile(choice, raw)
		record(map[string]any{"event": "row", "id": row.ID, "status": status, "requests": calls, "http_status": httpStatus, "duration_us": time.Since(began).Microseconds(),
			"payload_sha256": row.SHA256, "model_choice": choice, "model_choice_field": field, "model_answer_sha256": pilotDigest(answer), "model_emitted_refs": refs,
			"raw": raw, "raw_recipient": row.FixtureSenders[raw.Resolution.Recipient], "reconciled": fixed, "reconciled_recipient": row.FixtureSenders[fixed.Resolution.Recipient], "reconciled_by": reason})
	}
}
