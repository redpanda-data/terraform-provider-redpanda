#!/usr/bin/env python3
"""Print a review workflow's output file as one line per candidate.

Usage: project.py <output file>. The file is the JSON the review script
returns; the projection is what the session reads instead of the full result.
"""
import json
import sys

with open(sys.argv[1], encoding="utf-8") as f:
    text = f.read()
start = text.find("{")
result = json.loads(text[start:]) if start >= 0 else {}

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
