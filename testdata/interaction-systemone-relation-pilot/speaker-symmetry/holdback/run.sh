#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "$0")/../../../.."
dir=testdata/interaction-systemone-relation-pilot/speaker-symmetry/holdback
scratch=$(mktemp -d)
trap 'rm -f -- "$scratch/holdback_test.go" "$scratch/helpers_test.go" "$scratch/overlay.json"; rmdir -- "$scratch"' EXIT
python3 - "$dir" "$scratch" <<'PY'
import json, pathlib, sys

dir, scratch = map(pathlib.Path, sys.argv[1:])
package = pathlib.Path('internal/intent/infrastructure')
source = (package / 'interaction_systemone_pilot_test.go').read_text()

# Use the preregistered helper bodies. Separate wire construction from
# four-row-only gold assertions and adapt only fixture shape/QQ facts.
used = {'bytes', 'encoding/json', 'fmt', 'strings', 'testing', 'time'}
imports = '\n'.join(line for line in source[:source.index('const pilotDir')].splitlines()
                    if not line.lstrip().startswith('media ') and
                    (not line.lstrip().startswith('"') or 'github.com/' in line or line.strip(' \t"') in used)) + '\n'
input_type = source[source.index('type pilotInput'):source.index('type pilotOption')].replace('pilotInput', 'holdbackInput').replace('Bot              bool', 'Bot              bool\n\t\t\tMentions []string')
projector = source[source.index('func pilotProject'):source.index('func pilotOptions')].replace('func pilotProject(t *testing.T, fixture pilotInput) app.RelationShadowInput', 'func holdbackProject(t *testing.T, fixture holdbackInput) (app.RelationShadowInput, bool)').replace('t.Fatal("synthetic reply does not identify prior speaker")', 'return app.RelationShadowInput{}, false')
projector = projector.replace('\t\tbyID[m.ID] = msg', '''		for _, mention := range m.Mentions {
			var seg ob.Segment
			if mention == "all" {
				seg = ob.Segment{Type: ob.SegAt, Data: map[string]string{"qq": "all"}}
			} else if ids[mention] != 0 {
				seg = ob.At(ob.UserID(ids[mention]))
			} else {
				return app.RelationShadowInput{}, false
			}
			if len(msg.Segments) == 0 {
				msg.Segments = []ob.Segment{ob.Text(m.Text)}
			}
			msg.Segments = append(msg.Segments, seg)
		}
		byID[m.ID] = msg''').replace('len(in.Messages) != 4', 'len(in.Messages) != len(fixture.State.Messages)').replace('t.Fatalf("unexpected pilot projection: %v", err)', 'return in, false').replace('return in\n', 'return in, true\n')
symmetry = source[source.index('func pilotSpeakerState'):source.index('\n\tvar gold struct{ ID, Target, PairID string }')].replace('func pilotSpeakerState(t *testing.T, row *pilotRow, rawGold []byte, reverse bool) pilotSpeakerSeal', 'func holdbackSpeakerState(t *testing.T, row *pilotRow, reverse bool) (pilotSpeakerSeal, bool)').replace('t.Fatal("unexpected off-window mention")', 'return seal, false') + '\n\treturn seal, true\n}\n'
fence = source[source.index('func pilotAssertSpeakerWire'):source.index('func pilotSpeakerBinding')].replace('func pilotAssertSpeakerWire(t *testing.T, row pilotRow, body []byte) {\n\tt.Helper()', 'func holdbackWireIssue(row pilotRow, body []byte) string {').replace('t.Fatalf("role marker in speaker request: %s", key)', 'return "role_marker:" + key').replace('t.Fatal("account name in speaker request")', 'return "account_name_in_wire"').replace('t.Fatal("adapter changed neutral wire")', 'return "adapter_changed_wire"').rstrip().removesuffix('}') + '\treturn ""\n}\n'
(scratch / 'helpers_test.go').write_text(imports + input_type + projector + symmetry + fence)
overlay = {str((package / 'speaker_holdback_test.go').resolve()): str((dir / 'holdback_test.go').resolve()), str((package / 'speaker_holdback_helpers_test.go').resolve()): str(scratch / 'helpers_test.go')}
(scratch / 'overlay.json').write_text(json.dumps({'Replace': overlay}))
PY
if [[ ${NAGI_SYSTEMONE_SPEAKER_LIVE:-} == 1 ]]; then
    test -z "$(git status --porcelain)"
    export NAGI_SYSTEMONE_HOLDBACK_SEAL=$(git rev-parse HEAD)
    git ls-files --error-unmatch "$dir/freeze.json" "$dir/payloads.jsonl" >/dev/null
fi
"${GO:-go}" test -overlay "$scratch/overlay.json" ./internal/intent/infrastructure -run '^TestInteractionSystemOneSpeakerHoldback$' -count=1
