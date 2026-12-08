#!/bin/bash
# The cleanup tasks must refuse prod named as a CLI variable and accept it only
# when exported. task --dry evaluates preconditions and prints the command
# instead of running it, so no sweeper starts; the dummy credentials satisfy
# nothing but the task's own variable defaults.
set -u
cd "$(dirname "$0")/.." || exit 1
export REDPANDA_CLIENT_ID=dummy-client-id REDPANDA_CLIENT_SECRET=dummy-client-secret
unset REDPANDA_CLOUD_ENVIRONMENT
fails=0
fail() { echo "FAIL: $1"; fails=$((fails + 1)); }

out=$(task --dry cleanup:redpanda:dry REDPANDA_CLOUD_ENVIRONMENT=prod 2>&1)
case "$out" in *"refuses prod unless the caller exports it"*) ;; *) fail "prod as a CLI variable was not refused: $out" ;; esac
case "$out" in *"cleanup_test_resources.go"*) fail "prod as a CLI variable reached the sweeper command: $out" ;; esac

out=$(REDPANDA_CLOUD_ENVIRONMENT=prod task --dry cleanup:redpanda:dry 2>&1)
case "$out" in *'REDPANDA_CLOUD_ENVIRONMENT="prod"'*"cleanup_test_resources.go"*) ;; *) fail "exported prod did not reach the sweeper command: $out" ;; esac

out=$(task --dry cleanup:redpanda:dry 2>&1)
case "$out" in *'REDPANDA_CLOUD_ENVIRONMENT="pre"'*"cleanup_test_resources.go"*) ;; *) fail "the unset variable did not default to pre: $out" ;; esac

if [ $fails -eq 0 ]; then echo "cleanup guard: all checks passed"; else echo "cleanup guard: $fails check(s) failed"; exit 1; fi
