#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "$0")/../.."
dir=testdata/turn-owned-uptake
scratch=$(mktemp -d)
trap 'rm -- "$scratch/overlay.json"; rmdir -- "$scratch"' EXIT
python3 - "$dir" "$scratch" <<'PY'
import json, pathlib, sys
root = pathlib.Path.cwd()
source = root / sys.argv[1] / 'owned_uptake_test.go'
target = root / 'internal/intent/infrastructure/owned_uptake_test.go'
(pathlib.Path(sys.argv[2]) / 'overlay.json').write_text(json.dumps({'Replace': {str(target): str(source)}}))
PY
"${GO:-go}" test -overlay "$scratch/overlay.json" ./internal/intent/infrastructure -run '^TestTurnOwnedUptake$' -count=1
