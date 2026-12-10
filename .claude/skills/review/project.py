#!/usr/bin/env python3
"""Print a review workflow's output file as one line per candidate.

Usage: project.py <output file>. The file is the workflow task's output:
the script's return value under "result", beside the agent count and the
token total. A bare return value is accepted too. A file with no candidates
list exits non-zero: an unreadable result is never an empty review.
"""
import json
import sys

with open(sys.argv[1], encoding="utf-8") as f:
    text = f.read()


def refuse(why):
    sys.exit(f"project.py: {sys.argv[1]} is not a review result ({why}); the review did not complete")


start = text.find("{")
if start < 0:
    refuse("no JSON object")
try:
    envelope = json.loads(text[start:])
except json.JSONDecodeError as err:
    refuse(f"unparsable JSON: {err}")
result = envelope.get("result", envelope)
if not isinstance(result, dict) or "candidates" not in result:
    refuse("no candidates list")

for c in result.get("candidates", []):
    print(f"{c.get('file')}:{c.get('line')} | {c.get('category')} | {c.get('angle')} | {c.get('summary')}")
prior = result.get("prior", [])
for status in ("resolved", "moot"):
    for p in prior:
        if p.get("status") == status:
            print(f"prior {status}: {p.get('file')}:{p.get('line')} | {p.get('summary')}")
failed = result.get("failed", [])
if failed:
    print("FAILED finders (review incomplete): " + ", ".join(failed))
counts = result.get("counts", {})
print(f"counts: {json.dumps(counts)}")
if "totalTokens" in envelope:
    print(f"workflow: agents {envelope.get('agentCount')}, tokens {envelope.get('totalTokens')}")
