#!/bin/bash
# Check one of the review policy's security checklist: every line that sets a
# Terraform log variable or turns on shell tracing in the task files, the
# pipeline, the scripts and the env template. Exit 0 with hits printed, 1 with
# no hits, and 2 when grep itself failed, which is a failed check.
# Usage: log-ceiling-grep.sh [path...]; the default paths are the policy's.
set -u
pattern='TF_(ACC_)?LOG|TF_LOG_(PROVIDER|CORE)|(set|bash|sh|zsh) +[-+][a-zA-Z]*x([a-zA-Z]*)?( |$)|-x( |$)|xtrace|SHELLOPTS|PS4=|BASH_XTRACEFD|^[[:space:]]*set:[[:space:]]*\[[^]]*x'
if [ $# -gt 0 ]; then paths=("$@"); else paths=(Taskfile.yml .tasks .buildkite scripts taskw .env.example); fi
grep -rnE "$pattern" "${paths[@]}"
rc=$?
[ $rc -eq 2 ] && echo "log-ceiling-grep: grep failed; the check did not run" >&2
exit $rc
