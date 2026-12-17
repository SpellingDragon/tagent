#!/usr/bin/env bash
# preflight.sh — stable local preflight entry point forwarding to scripts/gates/preflight.sh.
#
# usage: bash scripts/preflight.sh [--skip-smoke] [--skip-hygiene]
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec bash "$here/gates/preflight.sh" "$@"
