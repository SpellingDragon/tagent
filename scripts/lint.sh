#!/usr/bin/env bash
# lint.sh — stable repository lint entry point forwarding to scripts/gates/lint.sh.
#
# usage: bash scripts/lint.sh [--only fmt|build|vet|policy|guards|contracts|ci]
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec bash "$here/gates/lint.sh" "$@"
