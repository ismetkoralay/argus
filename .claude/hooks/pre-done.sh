#!/usr/bin/env bash
# Stop hook: lint only what this session actually touched.
#
# Why not plain `make lint`: linting the whole module after every turn is slow,
# and a pre-existing failure in an untouched package would block completion in a
# way the session cannot fix by correcting its own work.
#
# Exit 0 => allow completion. Exit 2 => block, stderr goes back to Claude.
set -uo pipefail

input="$(cat)"

# Stop hooks re-fire after they block. Without this guard a lint failure the
# model cannot fix would loop forever.
if [ "$(printf '%s' "$input" | jq -r '.stop_hook_active // false' 2>/dev/null)" = "true" ]; then
  exit 0
fi

root="${CLAUDE_PROJECT_DIR:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
cd "$root" 2>/dev/null || exit 0

command -v golangci-lint >/dev/null 2>&1 || exit 0

# Packages containing uncommitted .go changes (staged, unstaged, or untracked).
pkgs=()
while IFS= read -r line; do
  [ -n "$line" ] && pkgs+=("$line")
done < <(
  git status --porcelain --untracked-files=all 2>/dev/null \
    | awk '{ print $NF }' \
    | grep -E '\.go$' \
    | xargs -r -n1 dirname \
    | sort -u \
    | sed 's|^|./|'
)

# No Go changes this turn (docs-only edit, etc.) — nothing to check.
[ "${#pkgs[@]}" -eq 0 ] && exit 0

if ! out="$(golangci-lint run "${pkgs[@]}" 2>&1)"; then
  {
    echo "pre-done: lint failures in packages you changed. Fix these before finishing:"
    echo "$out"
  } >&2
  exit 2
fi

exit 0
