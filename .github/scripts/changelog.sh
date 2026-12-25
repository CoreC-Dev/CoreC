#!/bin/bash
# Release Changelog & Download Table Generator
#
# Parses Conventional Commits between two tags, generates categorized changelog,
# and appends a shields.io badge download table.
#
# Usage: changelog.sh <current_tag>
#   e.g. changelog.sh v1.0.0

set -euo pipefail

CURRENT_TAG="${1:-}"
if [ -z "$CURRENT_TAG" ]; then
    echo "Usage: changelog.sh <current_tag>" >&2
    exit 1
fi

VERSION="${CURRENT_TAG#v}"
SHIELDS="https://img.shields.io/badge"
BASE_URL="https://github.com/${GITHUB_REPOSITORY}/releases/download/${CURRENT_TAG}"

# ============================================================
# Part 1: Conventional Commits Changelog
# ============================================================

# A root commit has no parents. With no reachable tag, --always returns a
# commit hash, not an error. Other Git failures must stop the release.
current="refs/tags/$CURRENT_TAG"
parents=$(git log -1 --format=%P "$current" --)
PREV_TAG=""
if [[ -n $parents ]]; then
    previous=$(git describe --tags --match 'v[0-9]*' --abbrev=0 --always "${parents%% *}")
    if [[ $previous == v* ]]; then
        PREV_TAG=$previous
    fi
fi

if [ -n "$PREV_TAG" ]; then
    RANGE="refs/tags/${PREV_TAG}..${current}"
    echo "Generating changelog: ${PREV_TAG}..${CURRENT_TAG}" >&2
else
    RANGE="$current"
    echo "Generating changelog: first release (${CURRENT_TAG})" >&2
fi

# Category definitions: prefix => (emoji, title)
declare -a CATEGORIES=(
    "feat|🚀|Features"
    "fix|🐛|Bug Fixes"
    "perf|⚡|Performance"
    "refactor|♻️|Code Refactoring"
    "docs|📝|Documentation"
    "test|✅|Tests"
    "ci|👷|CI/CD"
    "build|📦|Build"
    "chore|🔧|Maintenance"
    "style|🎨|Style"
)

declare -A CAT_LINES
for cat_def in "${CATEGORIES[@]}"; do
    CAT_LINES[${cat_def%%|*}]=""
done

OTHER_LINES=""
commits=$(git log --no-merges --format='%h %s' "$RANGE" --)
total_commits=$(git rev-list --count --no-merges "$RANGE" --)
while IFS= read -r commit_line; do
    [[ -n $commit_line ]] || continue
    subject=${commit_line#* }
    [[ -n $subject ]] || subject=${commit_line%% *}

    cc_regex='^([a-z]+)(\([^)]+\))?(!)?:\ (.+)$'
    if [[ "$subject" =~ $cc_regex ]]; then
        type="${BASH_REMATCH[1]}"
        scope="${BASH_REMATCH[2]}"
        breaking_marker="${BASH_REMATCH[3]}"
        desc="${BASH_REMATCH[4]}"

        scope_name="${scope#(}"; scope_name="${scope_name%)}"
        if [ -n "$scope" ]; then
            formatted="- **${scope_name}** ${desc}"
        else
            formatted="- ${desc}"
        fi
        [ -n "$breaking_marker" ] && formatted="${formatted} ⚠️ **BREAKING**"

        found=false
        for cat_def in "${CATEGORIES[@]}"; do
            IFS='|' read -r cat_prefix cat_emoji cat_title <<< "$cat_def"
            if [ "$type" = "$cat_prefix" ]; then
                CAT_LINES[$type]="${CAT_LINES[$type]}${formatted}"$'\n'
                found=true; break
            fi
        done
        $found || OTHER_LINES="${OTHER_LINES}- ${subject}"$'\n'
    else
        OTHER_LINES="${OTHER_LINES}- ${subject}"$'\n'
    fi
done <<< "$commits"

# --- Output changelog ---
echo "## Release v${VERSION}"
echo ""
echo "> ${total_commits} commits since ${PREV_TAG:-initial commit}"
echo ""

has_content=false
for cat_def in "${CATEGORIES[@]}"; do
    IFS='|' read -r cat_prefix cat_emoji cat_title <<< "$cat_def"
    lines="${CAT_LINES[$cat_prefix]}"
    if [ -n "$lines" ]; then
        echo "### ${cat_emoji} ${cat_title}"
        echo ""
        echo "$lines" | sed '/^$/d'
        echo ""
        has_content=true
    fi
done

if [ -n "$OTHER_LINES" ]; then
    echo "### 📦 Other Changes"
    echo ""
    echo "$OTHER_LINES" | sed '/^$/d'
    echo ""
    has_content=true
fi

if ! $has_content; then
    echo "_No changes found in this range._"
    echo ""
fi

echo "---"
echo ""

# ============================================================
# Part 2: Download Table (shields.io badges)
# ============================================================

echo "## 📦 Downloads"
echo ""
echo "Download based on your OS:"
echo ""
echo "| OS | 下载 |"
echo "|:---|:-----|"

# Windows — blue #0078D6
echo "| Windows | [![x64](${SHIELDS}/x64-0078D6?style=flat-square&logo=windows)](${BASE_URL}/corec-v${VERSION}-windows-amd64.zip) [![arm64](${SHIELDS}/arm64-0078D6?style=flat-square&logo=windows)](${BASE_URL}/corec-v${VERSION}-windows-arm64.zip) |"

# macOS — black #000000
echo "| macOS | [![Apple_Silicon](${SHIELDS}/Apple_Silicon-000000?style=flat-square&logo=apple)](${BASE_URL}/corec-v${VERSION}-darwin-arm64.tar.gz) [![Intel_x64](${SHIELDS}/Intel_x64-000000?style=flat-square&logo=apple)](${BASE_URL}/corec-v${VERSION}-darwin-amd64.tar.gz) |"

# Linux — Ubuntu orange #E95420
echo "| Linux | [![x64](${SHIELDS}/x64-E95420?style=flat-square&logo=linux)](${BASE_URL}/corec-v${VERSION}-linux-amd64.tar.gz) [![arm64](${SHIELDS}/arm64-E95420?style=flat-square&logo=linux)](${BASE_URL}/corec-v${VERSION}-linux-arm64.tar.gz) [![armv7](${SHIELDS}/armv7-E95420?style=flat-square&logo=linux)](${BASE_URL}/corec-v${VERSION}-linux-arm-arm7.tar.gz) |"

echo ""
echo "校验文件: [![checksums](${SHIELDS}/checksums.txt-blue?style=flat-square)](${BASE_URL}/checksums.txt)"
echo ""
echo "验证下载完整性:"
echo ""
echo '```bash'
echo "sha256sum -c checksums.txt --ignore-missing"
echo '```'
