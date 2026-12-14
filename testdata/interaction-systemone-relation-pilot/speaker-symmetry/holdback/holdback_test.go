package infrastructure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
)

const holdbackDir = pilotDir + "speaker-symmetry/holdback/"
const holdbackInputHash = "98e71cecc8c8c9625be7b36da6671340c25dcd3502fc7bd18547d7498a561bc7"
const holdbackGoldHash = "23e6b35760da6b9f61ef913dad64598b2dbdc6cd7cc53297b7fabb653583ac03"

func TestInteractionSystemOneSpeakerHoldback(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	fixture := func(name, hash string) [][]byte {
		pilotHoldback(t, name, hash)
		return bytes.Split(bytes.SplitN(read(pilotFixtures+name), []byte("\n"), 5)[4], []byte("\n"))[:14]
	}
	inputs := fixture("synthetic-inputs.jsonl", holdbackInputHash)
	var payloads, freezeRows []map[string]any
	var rows []pilotRow
	var seals []pilotSpeakerSeal
	var issues []string
	for i, raw := range inputs {
		id := fmt.Sprintf("syn-%02d", i+5)
		var input holdbackInput
		if json.Unmarshal(raw, &input) != nil || input.ID != id || input.Source != "synthetic" || input.Provenance != "handcrafted_regression_v1" {
			t.Fatal("holdback input fence failed")
		}
		var origin struct{ ConversationID string }
		if json.Unmarshal(raw, &origin) != nil || origin.ConversationID == "" {
			t.Fatal("missing fixture conversation")
		}
		row := pilotRow{ID: id}
		var seal pilotSpeakerSeal
		issue := ""
		var ok bool
		row.Input, ok = holdbackProject(t, input)
		if !ok {
			issue = "projection_unavailable"
		} else {
			seal, ok = holdbackSpeakerState(t, &row, strings.HasPrefix(origin.ConversationID, "synthetic-theater-"))
			if !ok {
				issue = "off_window_mention"
			} else if len(row.Options) < 2 || len(row.Options) > 3 {
				issue = "pilot_option_bound"
			} else {
				captured := 0
				answers, _, err := pilotAsk(t, row, "https://pilot.invalid/systemone", "", pilotTransport(func(r *http.Request) (*http.Response, error) {
					captured++
					body, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					issue = holdbackWireIssue(row, body)
					row.SHA256 = pilotDigest(body)
					payloads = append(payloads, map[string]any{"id": id, "body": json.RawMessage(body), "wire_issue": issue})
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"answers":{"interlocutor_relationship":{"choice":"unknown"}}}`))}, nil
				}))
				if captured != 1 || err != nil || pilotChoice(answers, row.Options) != "unknown" {
					t.Fatal("holdback local preflight failed")
				}
			}
		}
		turnIDs := map[string]string{}
		if ok {
			for n, interaction := range row.Input.Interactions {
				candidate := input.State.Candidates[n]
				if len(interaction.Turns) != 1 || interaction.Turns[0].SourceID != candidate.SourceID || interaction.Turns[0].ReplyID != candidate.ReplyID {
					t.Fatal("projected candidate crosswalk mismatch")
				}
				turnIDs[interaction.ID] = candidate.ID
			}
		}
		rows = append(rows, row)
		seals = append(seals, seal)
		issues = append(issues, issue)
		freezeRows = append(freezeRows, map[string]any{"id": id, "payload_sha256": row.SHA256, "wire_issue": issue, "aliases": seal.Aliases, "projected_to_fixture_candidate": turnIDs, "local_projected_state": row.Input})
	}

	for i, raw := range fixture("synthetic-gold.jsonl", holdbackGoldHash) {
		var gold struct{ ID, Target, ExplicitReplyTo, FocusCandidateID, Source, Provenance string }
		if json.Unmarshal(raw, &gold) != nil || gold.ID != rows[i].ID || gold.Source != "synthetic" || gold.Provenance != "handcrafted_regression_v1" {
			t.Fatal("holdback gold fence failed")
		}
		freezeRows[i]["gold"] = json.RawMessage(raw)
		in := rows[i].Input
		var expected []string
		for alias, speaker := range seals[i].Aliases {
			if _, eligible := rows[i].Options[alias]; !eligible {
				continue
			}
			if gold.Target == "self_agent" && speaker == in.SelfSender {
				expected = append(expected, alias)
			}
			if gold.Target == "human" && speaker != in.SelfSender {
				if gold.ExplicitReplyTo == "" {
					expected = append(expected, alias)
				} else {
					for _, msg := range in.Messages {
						if msg.ID == gold.ExplicitReplyTo && msg.Sender == speaker {
							expected = append(expected, alias)
						}
					}
				}
			}
		}
		if len(expected) == 1 {
			freezeRows[i]["gold_speaker"] = expected[0]
		}
	}
	freeze, err := json.MarshalIndent(map[string]any{
		"base": "f73c800905eb783e8e1c9b68f904ab05d89c53e4", "corpus_commit": "b4bff2654e185099879aae73542adfcb49b29fa0",
		"holdback_input_sha256": holdbackInputHash, "holdback_gold_sha256": holdbackGoldHash, "rows": freezeRows,
		"alias_policy": "First appearance. Swap speaker_b and speaker_c in both synthetic-theater arms, the same input-defined topic-change family as the pilot's drums pair. No other swaps.",
		"model":        pilotModel, "timeout_ms": 5000, "max_per_row": 1, "destination_sha256": pilotDestinationHash,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	freeze = append(freeze, '\n')
	var payloadLines bytes.Buffer
	for _, payload := range payloads {
		if err := json.NewEncoder(&payloadLines).Encode(payload); err != nil {
			t.Fatal(err)
		}
	}
	live := os.Getenv("NAGI_SYSTEMONE_SPEAKER_LIVE") == "1"
	if os.Getenv("NAGI_SYSTEMONE_HOLDBACK_FREEZE") == "1" {
		if live {
			t.Fatal("freeze and live are mutually exclusive")
		}
		for name, data := range map[string][]byte{"freeze.json": freeze, "payloads.jsonl": payloadLines.Bytes()} {
			f, err := os.OpenFile(holdbackDir+name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.Write(data)
			closeErr := f.Close()
			if err != nil || closeErr != nil {
				t.Fatal("cannot write freeze")
			}
		}
		return
	}
	for name, expected := range map[string][]byte{"freeze.json": freeze, "payloads.jsonl": payloadLines.Bytes()} {
		if !bytes.Equal(read(holdbackDir+name), expected) {
			t.Fatalf("holdback preflight mismatch: %s", name)
		}
	}
	if !live {
		return
	}
	sealCommit := os.Getenv("NAGI_SYSTEMONE_HOLDBACK_SEAL")
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sealCommit) {
		t.Fatal("requires committed holdback seal")
	}
	endpoint, key := pilotCredential(t)
	if pilotDigest([]byte(endpoint)) != pilotDestinationHash {
		t.Fatal("designated destination differs from historical pilot")
	}
	ledger, err := os.OpenFile(holdbackDir+"results.jsonl", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal("live run ledger already exists or cannot be created")
	}
	defer ledger.Close()
	record := func(v any) {
		if json.NewEncoder(ledger).Encode(v) != nil || ledger.Sync() != nil {
			t.Fatal("cannot persist holdback ledger")
		}
	}
	record(map[string]any{"event": "preflight", "at": time.Now().UTC(), "seal_commit": sealCommit, "freeze_sha256": pilotDigest(freeze), "destination_sha256": pilotDestinationHash})
	transport := &http.Transport{DisableKeepAlives: true}
	for i, row := range rows {
		if issues[i] != "" {
			record(map[string]any{"event": "row", "id": row.ID, "status": "not_dispatched", "reason": issues[i], "requests": 0, "payload_sha256": row.SHA256})
			continue
		}
		calls, httpStatus := 0, 0
		guarded := pilotTransport(func(r *http.Request) (*http.Response, error) {
			if calls != 0 || r.Method != http.MethodPost || r.URL.String() != endpoint || r.GetBody != nil {
				return nil, fmt.Errorf("holdback transport fence")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || pilotDigest(body) != row.SHA256 {
				return nil, fmt.Errorf("holdback payload mismatch")
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			calls++
			resp, err := transport.RoundTrip(r)
			if resp != nil {
				httpStatus = resp.StatusCode
			}
			return resp, err
		})
		began := time.Now()
		answers, attempt, err := pilotAsk(t, row, endpoint, key, guarded)
		elapsed := time.Since(began).Microseconds()
		choice := pilotChoice(answers, row.Options)
		status := "invalid_choice"
		if err != nil {
			status = "call_failed"
		} else if choice != "" {
			status = "valid"
		}
		var option pilotOption
		resolved := app.RelationShadowResolution{Status: "no_selection"}
		if choice != "" {
			option, resolved = pilotSpeakerBinding(row.Input, seals[i].Aliases[choice], choice)
		}
		record(map[string]any{"event": "row", "id": row.ID, "status": status, "requests": calls, "http_status": httpStatus, "duration_us": elapsed, "payload_sha256": row.SHA256,
			"choice": choice, "choice_sha256": pilotDigest(answers[pilotQuestion]), "selected_option": option, "resolution": resolved, "usage": attempt.Usage})
	}
}
