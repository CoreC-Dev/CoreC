#!/usr/bin/env bash
# Git runs pre-commit from the committing worktree, even for shared hooks.
set -euo pipefail

hooks=$(git rev-parse --path-format=absolute --git-path hooks)
hook="$hooks/pre-commit"
mkdir -p -- "$hooks"
staging=$(mktemp -d "$hooks/.corec-hooks.XXXXXXXX")
trap 'rm -rf -- "$staging"' EXIT

printf '%s\n' '#!/bin/sh' 'exec make pre-commit' > "$staging/pre-commit"
chmod 755 "$staging/pre-commit"

if [[ -f "$hook" && ! -L "$hook" && -x "$hook" ]] && cmp -s "$staging/pre-commit" "$hook"; then
  echo "CoreC pre-commit already installed: $hook"
elif [[ -e "$hook" || -L "$hook" ]]; then
  echo "Refusing to replace existing hook: $hook. Integrate 'make pre-commit' manually." >&2
  exit 1
else
  # Publish the complete executable without replacing a concurrently created hook.
  ln "$staging/pre-commit" "$hooks/"
  echo "Installed CoreC pre-commit: $hook"
fi
