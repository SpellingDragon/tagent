#!/usr/bin/env bash
# preflight.sh — local commit-time preflight mirroring GitHub Actions CI:
#   1. lint             : bash scripts/lint.sh (fmt, 3-module build/vet, policy,
#                         ADR-0006/0008 guards, architecture contracts, CI check)
#   2. race             : bash scripts/gates/race_check.sh (3-module go test -race)
#   3. scheduling floor : GOMAXPROCS=1 execution & assembly witness tests
#   4. smoke symptoms   : wechat-bot user-voice symptom anchors (-tags smoke)
#   5. tracked hygiene  : codetools tracked-hygiene (clean index / no artifacts)
#
# usage: bash scripts/preflight.sh [--skip-smoke] [--skip-hygiene]
set -euo pipefail
cd "$(dirname "$0")/../.."

skip_smoke=""
skip_hygiene=""
while [ $# -gt 0 ]; do
  case "$1" in
    --skip-smoke)
      skip_smoke=1
      shift
      ;;
    --skip-hygiene)
      skip_hygiene=1
      shift
      ;;
    -h|--help)
      sed -n '2,11p' "$0"
      exit 0
      ;;
    *)
      echo "preflight.sh: unknown argument $1" >&2
      exit 2
      ;;
  esac
done

step() {
  printf '\n=== preflight: %s ===\n' "$1"
}

step "lint (static, policy, guards, contracts, CI)"
bash scripts/lint.sh

step "race suite (all three Go modules)"
bash scripts/gates/race_check.sh

step "scheduling floor (GOMAXPROCS=1 execution & assembly)"
GOMAXPROCS=1 go test ./tests/integration/execution ./assembly -count=1

if [ -z "$skip_smoke" ]; then
  step "wechat-bot symptom smoke anchors"
  smoke_log="$(mktemp)"
  trap 'rm -f "$smoke_log"' EXIT
  (cd examples/wechat-bot && go test -tags smoke . -run '^TestLocalSmokeSymptom' -count=1 -v -timeout 10m) | tee "$smoke_log"
  if grep -q -- '--- SKIP' "$smoke_log"; then
    echo "preflight: a symptom smoke anchor skipped; symptom anchors must never skip" >&2
    exit 1
  fi
  if grep -q 'no tests to run' "$smoke_log"; then
    echo "preflight: TestLocalSmokeSymptom matched zero tests" >&2
    exit 1
  fi
  if ! grep -q -- '--- PASS: TestLocalSmokeSymptom' "$smoke_log"; then
    echo "preflight: no PASS line for TestLocalSmokeSymptom" >&2
    exit 1
  fi
else
  step "wechat-bot symptom smoke anchors (skipped via --skip-smoke)"
fi

if [ -z "$skip_hygiene" ]; then
  step "tracked hygiene"
  go run ./scripts/codetools tracked-hygiene
else
  step "tracked hygiene (skipped via --skip-hygiene)"
fi

printf '\npreflight: ok\n'
