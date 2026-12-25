#!/usr/bin/env bash
# Local Git fixtures only; no remotes or changes to the caller's repository.
set -euo pipefail

scripts=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GITHUB_REPOSITORY=example/CoreC GIT_CONFIG_GLOBAL=/dev/null
git init -q -b main "$work/repo"
cd "$work/repo"
git config user.email release@example.invalid
git config user.name Release

reject() {
    if "$@" >"$work/out" 2>"$work/err"; then
        echo "Unexpected success: $*" >&2
        exit 1
    fi
    test -s "$work/err"
}

source_check=(bash "$scripts/check-release-source.sh")
changelog=(bash "$scripts/changelog.sh")
tree=$(git mktree </dev/null)
root=$(git commit-tree "$tree" -m 'feat: bootstrap')
docs=$(git commit-tree "$tree" -p "$root" -m 'chore: Merge docs')
# Both parents are already reachable at the previous tag.
merge=$(git commit-tree "$tree" -p "$docs" -p "$root" -m 'fix: nonstandard merge subject')
git tag v1.0.0 "$root"
git tag -a v1.0.1 -m 'annotated release' "$docs"
git tag v1.0.2 "$merge"
git update-ref refs/remotes/origin/main "$merge"

git update-ref HEAD "$docs"
"${source_check[@]}" v1.0.1 "$(git rev-parse v1.0.1)"
reject "${source_check[@]}" v1.0.1 "$root"
reject "${source_check[@]}" v1.0.0 "$root"
reject "${source_check[@]}" v1.0 "$docs"
git update-ref HEAD "$merge"
"${source_check[@]}" v1.0.2 "$merge"
git update-ref refs/remotes/origin/main "$docs"
reject "${source_check[@]}" v1.0.2 "$merge"

body=$("${changelog[@]}" v1.0.0)
[[ $body == *'1 commits since initial commit'* && $body == *'- bootstrap'* ]]
body=$("${changelog[@]}" v1.0.1)
[[ $body == *'1 commits since v1.0.0'* && $body == *'- Merge docs'* ]]
body=$("${changelog[@]}" v1.0.2)
[[ $body == *'0 commits since v1.0.1'* && $body == *'No changes found'* ]]
[[ $body != *'nonstandard merge subject'* && $body == *'/checksums.txt)'* ]]
reject "${changelog[@]}" v9.9.9

# A failing log producer must not turn into a successful empty changelog.
REAL_GIT=$(command -v git)
export REAL_GIT
mkdir "$work/bin"
cat > "$work/bin/git" <<'SH'
#!/bin/sh
if [ "$1" = log ] && [ "$2" = --no-merges ]; then
    echo 'injected git log failure' >&2
    exit 1
fi
exec "$REAL_GIT" "$@"
SH
chmod +x "$work/bin/git"
export PATH="$work/bin:$PATH"
reject "${changelog[@]}" v1.0.1
grep -Fq 'injected git log failure' "$work/err"
echo 'Release source and changelog checks passed'
