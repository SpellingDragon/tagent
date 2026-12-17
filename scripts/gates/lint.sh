#!/usr/bin/env bash
# lint.sh — the repository's unified static & structural lint gate:
#   * fmt       : gofmt across all three Go modules
#   * build     : go mod verify + go build across all three Go modules
#   * vet       : go vet across all three Go modules
#   * policy    : comment_policy, scripts Go unit tests, event-body prefix guard,
#                 iteration-number name check across all three Go modules
#   * guards    : ADR-0006/0008 mechanical guards + negative selftests
#                 (feature boundary, schema allowlist, assembly symbols,
#                 durable truth registry, plugin mounting, dead producers,
#                 race_check selftest, restart-prefix verifier selftest)
#   * contracts : runtime architecture policy & implementation coverage,
#                 frozen event-ownership direct-call surface
#   * ci        : GitHub Actions workflow contract selftest
#
# This file holds the single source of lint rules; scripts/lint.sh forwards here
# so local runs, pre-commit, preflight, and CI execute the exact same checks.
#
# usage: lint.sh [--only fmt|build|vet|policy|guards|contracts|ci]
set -euo pipefail
cd "$(dirname "$0")/../.."

MODULES=(. examples/cli-host examples/wechat-bot)

only=""
while [ $# -gt 0 ]; do
  case "$1" in
    --only)
      only="${2:-}"
      shift 2
      ;;
    -h|--help)
      sed -n '2,19p' "$0"
      exit 0
      ;;
    *)
      echo "lint.sh: unknown argument $1" >&2
      exit 2
      ;;
  esac
done

case "$only" in
  ""|fmt|build|vet|policy|guards|contracts|ci) ;;
  *)
    echo "lint.sh: unknown --only target '$only' (want fmt|build|vet|policy|guards|contracts|ci)" >&2
    exit 2
    ;;
esac

want() {
  [ -z "$only" ] || [ "$only" = "$1" ]
}

run() {
  printf '  $ %s\n' "$*"
  "$@"
}

if want fmt; then
  echo "lint: gofmt"
  unformatted="$(gofmt -l "${MODULES[@]}" 2>/dev/null | grep -v '^$' || true)"
  if [ -n "$unformatted" ]; then
    echo "lint: gofmt needs these files:" >&2
    echo "$unformatted" | sed 's/^/  /' >&2
    exit 1
  fi
fi

if want build; then
  echo "lint: modules & build"
  for mod in "${MODULES[@]}"; do
    printf '  $ (cd %s && go mod verify && go build ./...)\n' "$mod"
    (cd "$mod" && go mod verify && go build ./...)
  done
fi

if want vet; then
  echo "lint: vet"
  for mod in "${MODULES[@]}"; do
    printf '  $ (cd %s && go vet ./...)\n' "$mod"
    (cd "$mod" && go vet ./...)
  done
fi

if want policy; then
  echo "lint: comment policy"
  policy_out="$(go run ./scripts/comment_policy "${MODULES[@]}")"
  printf '  %s\n' "$policy_out"
  finding_count="$(printf '%s\n' "$policy_out" | sed -n 's/^comment_policy: \([0-9][0-9]*\) finding(s).*/\1/p')"
  if [ "$finding_count" != "0" ]; then
    echo "lint: comment_policy reported '${finding_count:-unparsed}' finding(s)" >&2
    exit 1
  fi

  echo "lint: script Go tool tests"
  run go test -count=1 ./scripts/comment_policy/... ./scripts/codetools/...

  echo "lint: event-body prefix guard"
  prefix_hits="$(grep -rEn "HasPrefix\(|TrimPrefix\(|strings\.Split\(" --include="*.go" . \
    | grep -v "_test\.go:" | grep -v "/examples/" | grep -v "/scripts/" \
    | grep -E "\.Content|\.Summary|Meta\[" || true)"
  if [ -n "$prefix_hits" ]; then
    echo "lint: text-prefix parsing on event bodies in production code:" >&2
    printf '%s\n' "$prefix_hits" | sed 's/^/  /' >&2
    exit 1
  fi

  echo "lint: test identifier hygiene"
  if ! go run ./scripts/codetools name-check "${MODULES[@]}"; then
    echo "lint: test identifiers carry batch/round numbering (rename them; keep domain vocabulary like Int64/L1/V2)" >&2
    exit 1
  fi
fi

if want guards; then
  echo "lint: ADR-0006/0008 mechanical guards & selftests"
  run python3 scripts/gates/test_check_feature_boundary.py
  run python3 scripts/gates/check_feature_boundary.py
  run python3 scripts/gates/test_check_schema_allowlist.py
  run python3 scripts/gates/check_schema_allowlist.py
  run python3 scripts/gates/test_check_assembly_symbols.py
  run python3 scripts/gates/check_assembly_symbols.py
  run python3 scripts/gates/test_check_durable_truth_registry.py
  run python3 scripts/gates/check_durable_truth_registry.py
  run python3 scripts/gates/test_check_plugin_mounting.py
  run python3 scripts/gates/check_plugin_mounting.py
  run python3 scripts/gates/test_check_dead_producers.py
  run python3 scripts/gates/check_dead_producers.py
  run bash scripts/gates/test_race_check.sh
  run python3 scripts/scenarios/test_verify_restart_prefix.py
fi

if want contracts; then
  echo "lint: architecture policy & implementation coverage"
  run python3 scripts/gates/test_check_runtime_architecture.py
  run python3 scripts/gates/check_runtime_architecture.py --check-policy --json
  run python3 scripts/gates/check_runtime_architecture.py --implementation --json

  echo "lint: event ownership (frozen direct-call surface)"
  if ! go run ./scripts/codetools event-ownership --check; then
    echo "lint: a frozen owner makes a forbidden/unregistered direct call, or a frozen symbol cannot be resolved" >&2
    exit 1
  fi
fi

if want ci; then
  echo "lint: CI workflow contract"
  run python3 scripts/gates/test_ci_workflows.py
fi

echo "lint: ok"
