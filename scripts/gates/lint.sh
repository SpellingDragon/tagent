#!/usr/bin/env bash
# lint.sh — the repository's retained code checks, in one place:
#   * gofmt, go mod verify, build and vet across all three modules
#   * comment policy over the whole repository
#   * checker selftests (runtime/feature-boundary/config-liveness/restart/race)
#   * ADR 0006 three-hook guards (schema allowlist, assembly symbols,
#     durable truth registry, plugin mounting), each with its negative selftest
#   * dead-producer gate
#   * runtime contracts (plan/architecture policy/architecture implementation,
#     event ownership, event scenarios)
#   * name-check and event-body prefix check
#
# This file holds the rules; scripts/lint.sh is the stable forwarding entry point
# every caller uses, so CI and a local run share one command.
#
# usage: lint.sh [--only fmt|build|vet|policy|contracts]
set -euo pipefail
cd "$(dirname "$0")/../.."

POLICY_DIRS=(. examples/wechat-bot examples/cli-host)

only=""
while [ $# -gt 0 ]; do
  case "$1" in
    --only) only="${2:-}"; shift 2 ;;
    *) echo "lint.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done

run() {
  printf '  \$ %s\n' "$*"
  "$@"
}

if [ -z "$only" ] || [ "$only" = "fmt" ]; then
  echo "lint: gofmt"
  unformatted="$(gofmt -l "${POLICY_DIRS[@]}" 2>/dev/null | grep -v '^$' || true)"
  if [ -n "$unformatted" ]; then
    echo "lint: gofmt needs these files:"
    echo "$unformatted" | sed 's/^/  /'
    exit 1
  fi
fi

if [ -z "$only" ] || [ "$only" = "build" ]; then
  echo "lint: modules"
  run go mod verify
  echo "lint: build"
  run go build ./...
  (cd examples/wechat-bot && go build ./...)
  (cd examples/cli-host && go build ./...)
fi

if [ -z "$only" ] || [ "$only" = "vet" ]; then
  echo "lint: vet"
  run go vet ./...
  (cd examples/wechat-bot && go vet ./...)
  (cd examples/cli-host && go vet ./...)
fi

if [ -z "$only" ] || [ "$only" = "policy" ]; then
  echo "lint: comment policy"
  run go run ./scripts/comment_policy "${POLICY_DIRS[@]}"
fi

echo "lint: checker selftests"
run python3 -m unittest discover -s scripts/gates -p "test_check_runtime_*.py"
run python3 scripts/gates/test_check_feature_boundary.py
run python3 scripts/gates/check_feature_boundary.py
run python3 scripts/gates/test_check_config_liveness.py
run python3 scripts/gates/check_config_liveness.py
run python3 scripts/scenarios/test_verify_restart_prefix.py
run bash scripts/gates/test_race_check.sh

echo "lint: three-hook guards (ADR 0006)"
run python3 scripts/gates/test_check_schema_allowlist.py
run python3 scripts/gates/check_schema_allowlist.py
run python3 scripts/gates/test_check_assembly_symbols.py
run python3 scripts/gates/check_assembly_symbols.py
run python3 scripts/gates/test_check_durable_truth_registry.py
run python3 scripts/gates/check_durable_truth_registry.py
run python3 scripts/gates/test_check_plugin_mounting.py
run python3 scripts/gates/check_plugin_mounting.py

echo "lint: dead producers (no producer without a consumer)"
run python3 scripts/gates/test_check_dead_producers.py
run python3 scripts/gates/check_dead_producers.py

shopt -s nullglob
active_graphs=(openspec/changes/*/task-graph.json)
shopt -u nullglob
echo "lint: runtime plan contract"
if [ "${#active_graphs[@]}" -gt 0 ]; then
  for active_graph in "${active_graphs[@]}"; do
    run python3 scripts/gates/check_runtime_plan.py --change-dir "$(dirname "$active_graph")" --json
  done
else
  echo "  (no active task-graph.json; the plan contract gate has no object, skipped)"
fi
echo "lint: architecture policy"
run python3 scripts/gates/check_runtime_architecture.py --check-policy --json
echo "lint: architecture implementation coverage"
run python3 scripts/gates/check_runtime_architecture.py --implementation --json
echo "lint: event ownership (frozen direct-call surface)"
if ! go run ./scripts/codetools event-ownership --check; then
  echo "lint: a frozen owner makes a forbidden/unregistered direct call, or a frozen symbol cannot be resolved"
  exit 1
fi
echo "lint: scenarios contract"
if [ "${#active_graphs[@]}" -gt 0 ]; then
  event_graph=""
  for active_graph in "${active_graphs[@]}"; do
    if grep -q '"domain_profile"[[:space:]]*:[[:space:]]*"event-integrity"' "$active_graph"; then
      event_graph="$active_graph"
    fi
  done
  if [ -n "$event_graph" ]; then
    echo "lint: event scenarios contract"
    run python3 scripts/gates/check_runtime_evidence.py --check-contract --contract golden/runtime/event_integrity_scenarios.json --plan-graph "$event_graph" --json
  fi
else
  echo "  (no active task-graph.json; the scenarios contract gate has no object, skipped)"
fi

prefix_hits=$(grep -rEn "HasPrefix\(|TrimPrefix\(|strings\.Split\(" --include="*.go" . \
  | grep -v "_test.go" | grep -v "/examples/" \
  | grep -E "\.Content|\.Summary|Meta\[" || true)
if [ -n "$prefix_hits" ]; then
  echo "lint: text-prefix parsing on event bodies in production code:" >&2
  printf '%s\n' "$prefix_hits" | sed 's/^/  /' >&2
  exit 1
fi
echo "lint: event bodies carry no text-prefix parsing"

if ! go run ./scripts/codetools name-check . examples/wechat-bot; then
  echo "lint: test identifiers carry batch/round numbering (rename them; keep domain vocabulary like Int64/L1/V2)"
  exit 1
fi

echo "lint: ok"
