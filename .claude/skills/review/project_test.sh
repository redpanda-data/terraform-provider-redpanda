#!/usr/bin/env bash
# The workflow task writes its result wrapped in the task envelope; the
# projection must read through the envelope and still accept a bare result.
set -u
cd "$(dirname "$0")"
rc=0
want() { # want <label> <needle> <<< output
  local label=$1 needle=$2 out; out=$(cat)
  if grep -qF -- "$needle" <<<"$out"; then echo "ok   $label"; else echo "FAIL $label: missing '$needle'"; echo "$out" | sed 's/^/     /'; rc=1; fi
}
wrapped=$(python3 project.py testdata/workflow-output.json)
want "wrapped candidate" "scripts/a.sh:12 | secrets | security | token on argv" <<<"$wrapped"
want "wrapped prior" "prior resolved: scripts/b.sh:3 | old one" <<<"$wrapped"
want "wrapped failed" "FAILED finders (review incomplete): find:conventions" <<<"$wrapped"
want "wrapped counts" 'counts: {"finders": 2, "raw": 1}' <<<"$wrapped"
want "wrapped spend" "workflow: agents 2, tokens 4321" <<<"$wrapped"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
python3 -c 'import json,sys; print(json.dumps(json.load(open(sys.argv[1]))["result"]))' testdata/workflow-output.json > "$tmp/bare.json"
bare=$(python3 project.py "$tmp/bare.json")
want "bare candidate" "scripts/a.sh:12 | secrets | security | token on argv" <<<"$bare"
want "bare counts" 'counts: {"finders": 2, "raw": 1}' <<<"$bare"

# A file the projection cannot read as a review result is an error, never an
# empty review.
refuses() { # refuses <label> <file content>
  printf '%s' "$2" > "$tmp/bad.json"
  if out=$(python3 project.py "$tmp/bad.json" 2>&1); then echo "FAIL $1: exit 0 with: $out"; rc=1; else echo "ok   $1"; fi
}
refuses "no json" 'workflow failed before returning'
refuses "result is not an object" '{"summary":"x","result":"stopped"}'
refuses "no candidates key" '{"summary":"x","result":{"counts":{}}}'
refuses "truncated json" '{"result":{"candidates":['
exit $rc
