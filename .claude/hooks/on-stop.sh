#!/bin/bash
# Stop hook, wired in .claude/settings.json. In cloud sessions it runs scripts/check.sh when
# Claude tries to finish; exit 2 sends Claude back to fix what failed (it reads stderr).
# Local sessions skip it, so run the script yourself there. A clean tree with nothing
# unpushed skips it too. After 3 failed tries in a row it lets Claude stop, so an impossible
# check can't stall the session: run the checks once more before merging.
[ "$CLAUDE_CODE_REMOTE" = "true" ] || exit 0
cd "$CLAUDE_PROJECT_DIR" || exit 2

if [ -z "$(git status --porcelain 2>/dev/null)" ] && [ "$(git rev-list --count '@{u}..HEAD' 2>/dev/null || echo 1)" = "0" ]; then
  exit 0
fi

session=$(jq -r '.session_id // "default"' 2>/dev/null || echo default)
tries_file="${TMPDIR:-/tmp}/claude-stop-tries-$session"

if timeout 540 bash scripts/check.sh >&2; then
  rm -f "$tries_file"
  exit 0
fi

tries=$(( $(cat "$tries_file" 2>/dev/null || echo 0) + 1 ))
echo "$tries" > "$tries_file"
if [ "$tries" -ge 3 ]; then
  echo "scripts/check.sh still fails after 3 tries; letting Claude stop." >&2
  echo "Checks failed"
  exit 0
fi
echo "scripts/check.sh failed. Fix what it lists, then finish." >&2
echo "Checks failed"
exit 2
