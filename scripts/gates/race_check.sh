#!/usr/bin/env bash
# race_check.sh — race gate across all three Go modules of tagent.
#
# Exit-code fidelity rules:
#   - `go test`'s exit status is authoritative: compile errors, bad package
#     paths, timeouts and assertion failures always fail the gate.
#   - Absence of "DATA RACE" text alone is never a pass.
#   - Every `go test -race -count=1 -json` stream is parsed strictly: any
#     non-zero exit code, any Action=="fail" event, any "DATA RACE" output
#     line, or a vacuous run executing zero packages fails closed.
#
# usage:
#   race_check.sh [--module all|root|cli-host|wechat-bot]
#   race_check.sh <pkg>...
#   race_check.sh --classify-json <exit-code> <json-log>
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

classify_json() {
  local rc="$1"
  local log_file="$2"
  local label="$3"
  python3 - "$rc" "$log_file" "$label" <<'PY'
import json
import sys

rc = int(sys.argv[1])
log_path = sys.argv[2]
label = sys.argv[3]

packages = set()
passed_tests = 0
failed_events = []
race_lines = []
raw_errors = []
pkg_outputs = {}
test_outputs = {}

with open(log_path, "r", encoding="utf-8", errors="replace") as fh:
    for line in fh:
        stripped = line.strip()
        if not stripped:
            continue
        try:
            ev = json.loads(stripped)
        except ValueError:
            raw_errors.append(stripped)
            if "DATA RACE" in stripped:
                race_lines.append(stripped)
            continue
        pkg = ev.get("Package", "")
        test = ev.get("Test", "")
        action = ev.get("Action", "")
        output = ev.get("Output", "")
        if pkg:
            packages.add(pkg)
            pkg_outputs.setdefault(pkg, []).append(output)
            if test and output:
                test_outputs.setdefault((pkg, test), []).append(output)
        if output and "DATA RACE" in output:
            race_lines.append(f"{pkg} {test}: {output.rstrip()}".strip())
        if action == "pass" and test:
            passed_tests += 1
        elif action == "fail":
            failed_events.append((pkg, test))

reasons = []
if rc != 0:
    reasons.append(f"go test exited {rc}")
if race_lines:
    reasons.append(f"DATA RACE detected ({len(race_lines)} line(s))")
if failed_events:
    reasons.append(f"failed test/package events ({len(failed_events)})")
if not packages:
    reasons.append("vacuous run: zero packages recorded in go test -json output")

if reasons:
    sys.stderr.write(f"race_check [{label}]: FAIL — {'; '.join(reasons)}\n")
    for line in raw_errors[:40]:
        sys.stderr.write(f"  {line}\n")
    for line in race_lines[:20]:
        sys.stderr.write(f"  RACE: {line}\n")
    seen_tests = set()
    for pkg, test in failed_events:
        if not test or (pkg, test) in seen_tests:
            continue
        seen_tests.add((pkg, test))
        sys.stderr.write(f"  --- failing test {pkg} :: {test} ---\n")
        for chunk in test_outputs.get((pkg, test), [])[-80:]:
            if chunk:
                sys.stderr.write(f"    {chunk}")
    seen_pkgs = set()
    for pkg, test in failed_events:
        if pkg in seen_pkgs:
            continue
        seen_pkgs.add(pkg)
        sys.stderr.write(f"  --- output for failing package {pkg} ---\n")
        for chunk in pkg_outputs.get(pkg, [])[-80:]:
            if chunk:
                sys.stderr.write(f"    {chunk}")
    sys.exit(1)

print(f"race_check [{label}]: ok ({len(packages)} package(s), {passed_tests} test(s))")
PY
}

run_module_race() {
  local dir="$1"
  local label="$2"
  shift 2
  local targets=("$@")
  if [ "${#targets[@]}" -eq 0 ]; then
    targets=("./...")
  fi

  local json_log
  json_log="$(mktemp)"
  trap 'rm -f "$json_log"' RETURN

  local rc=0
  (
    cd "$dir"
    go test -race -count=1 -json "${targets[@]}" >"$json_log" 2>&1
  ) || rc=$?

  classify_json "$rc" "$json_log" "$label"
}

if [ "${1:-}" = "--classify-json" ]; then
  if [ $# -ne 3 ]; then
    echo "usage: race_check.sh --classify-json <exit-code> <json-log>" >&2
    exit 2
  fi
  classify_json "$2" "$3" "selftest"
  exit $?
fi

module="all"
custom_targets=()
while [ $# -gt 0 ]; do
  case "$1" in
    --module)
      module="${2:-}"
      shift 2
      ;;
    -h|--help)
      sed -n '2,15p' "$0"
      exit 0
      ;;
    -*)
      echo "race_check.sh: unknown option $1" >&2
      exit 2
      ;;
    *)
      custom_targets+=("$1")
      shift
      ;;
  esac
done

if [ "${#custom_targets[@]}" -gt 0 ]; then
  run_module_race "$repo_root" "custom" "${custom_targets[@]}"
  exit 0
fi

case "$module" in
  root)
    run_module_race "$repo_root" "root" "./..."
    ;;
  cli-host)
    run_module_race "$repo_root/examples/cli-host" "examples/cli-host" "./..."
    ;;
  wechat-bot)
    run_module_race "$repo_root/examples/wechat-bot" "examples/wechat-bot" "./..."
    ;;
  all)
    run_module_race "$repo_root" "root" "./..."
    run_module_race "$repo_root/examples/cli-host" "examples/cli-host" "./..."
    run_module_race "$repo_root/examples/wechat-bot" "examples/wechat-bot" "./..."
    ;;
  *)
    echo "race_check.sh: unknown --module value '$module' (want all|root|cli-host|wechat-bot)" >&2
    exit 2
    ;;
esac
