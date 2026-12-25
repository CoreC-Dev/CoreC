#!/usr/bin/env bash
# Requires a full checkout of the push event, including origin/main and tags.
set -euo pipefail

if [[ $# != 2 || ! $1 =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo 'Usage: check-release-source.sh vX.Y.Z <event-sha>' >&2
    exit 1
fi

tag_commit=$(git rev-parse --verify "refs/tags/$1^{commit}")
event_commit=$(git rev-parse --verify --end-of-options "$2^{commit}")
checkout_commit=$(git rev-parse --verify HEAD)
if [[ $tag_commit != "$event_commit" || $checkout_commit != "$tag_commit" ]]; then
    echo "Tag $1 ($tag_commit), push ($event_commit) and checkout ($checkout_commit) must match" >&2
    exit 1
fi
if ! git merge-base --is-ancestor "$tag_commit" refs/remotes/origin/main; then
    echo "Tag $1 ($tag_commit) is not reachable from origin/main" >&2
    exit 1
fi
