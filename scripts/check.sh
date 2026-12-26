#!/usr/bin/env bash
# The checks that have to pass before a PR. Runs from a fresh clone on Ubuntu, in cloud
# sessions and in CI. Runs every check, ends with a list of what failed, and exits 1 if
# anything did. Usage: bash scripts/check.sh
set -u
cd "$(dirname "$0")/.."

failed=()
skipped=()
run() {  # run NAME COMMAND...
  local name=$1; shift
  echo "==> $name"
  if "$@"; then echo "ok: $name"; else echo "FAILED: $name"; failed+=("$name"); fi
}
skip() { echo "==> $1: SKIPPED ($2)"; skipped+=("$1 ($2)"); }
finish() {
  [ ${#skipped[@]} -gt 0 ] && { echo "Skipped:"; printf '  - %s\n' "${skipped[@]}"; }
  if [ ${#failed[@]} -gt 0 ]; then echo "Failed:"; printf '  - %s\n' "${failed[@]}"; exit 1; fi
  echo "All checks passed."
}

gofmt_clean() { local out; out=$(gofmt -l .); [ -z "$out" ] || { echo "Not gofmt-formatted:"; echo "$out"; return 1; }; }
run "gofmt" gofmt_clean
run "go vet" go vet ./...
run "go build" go build -o /dev/null ./cmd/server
run "go test" go test ./...
finish
