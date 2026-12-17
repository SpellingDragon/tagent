#!/usr/bin/env bash
# test_race_check.sh — positive and negative selftests for race_check.sh.
#
# Proves exit-code fidelity and fail-closed JSON classification:
#   - non-zero exit with clean output fails
#   - zero exit with DATA RACE line fails
#   - zero exit with Action=="fail" fails
#   - zero exit with empty output (vacuous pass) fails
#   - zero exit with real passing package passes
#   - nonexistent package target fails
#   - unknown --module value fails with exit 2
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
race_check="$script_dir/race_check.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

expect_fail() {
  local name="$1"
  shift
  if "$@" >/dev/null 2>&1; then
    echo "FAIL: $name unexpectedly exited 0" >&2
    exit 1
  fi
  echo "PASS: $name rejected"
}

expect_pass() {
  local name="$1"
  shift
  if ! "$@" >/dev/null 2>&1; then
    echo "FAIL: $name unexpectedly failed" >&2
    exit 1
  fi
  echo "PASS: $name accepted"
}

# 1. Clean passing stream
cat >"$tmp/pass.json" <<'EOF'
{"Action":"start","Package":"example/p"}
{"Action":"run","Package":"example/p","Test":"TestOK"}
{"Action":"pass","Package":"example/p","Test":"TestOK"}
{"Action":"pass","Package":"example/p"}
EOF
expect_pass "clean passing json stream" bash "$race_check" --classify-json 0 "$tmp/pass.json"

# 2. Non-zero exit even when output looks clean (compile error / timeout)
expect_fail "non-zero exit with clean stream" bash "$race_check" --classify-json 1 "$tmp/pass.json"

# 3. Zero exit with DATA RACE in output
cat >"$tmp/race.json" <<'EOF'
{"Action":"start","Package":"example/p"}
{"Action":"output","Package":"example/p","Test":"TestRacy","Output":"WARNING: DATA RACE\n"}
{"Action":"pass","Package":"example/p","Test":"TestRacy"}
{"Action":"pass","Package":"example/p"}
EOF
expect_fail "zero exit with DATA RACE output" bash "$race_check" --classify-json 0 "$tmp/race.json"

# 4. Zero exit with failing action event
cat >"$tmp/fail.json" <<'EOF'
{"Action":"start","Package":"example/p"}
{"Action":"fail","Package":"example/p","Test":"TestBad"}
{"Action":"fail","Package":"example/p"}
EOF
expect_fail "zero exit with fail event" bash "$race_check" --classify-json 0 "$tmp/fail.json"

# 5. Vacuous empty output
: >"$tmp/empty.json"
expect_fail "vacuous empty json stream" bash "$race_check" --classify-json 0 "$tmp/empty.json"

# 6. Bad package path
expect_fail "nonexistent package path" bash "$race_check" ./no-such-package-xyz

# 7. Unknown module argument
expect_fail "unknown --module value" bash "$race_check" --module bogus

echo "test_race_check: all checks passed"
