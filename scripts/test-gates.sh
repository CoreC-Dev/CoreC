#!/usr/bin/env bash
# Black-box regressions for the Makefile, Git hook and coverage gate.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/corec-test-gates.XXXXXXXX")
work=$(cd "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT
out="$work/output"
tools="$work/bin:$PATH"

# Never inherit a caller's hooksPath, index, workspace or make overrides.
unset "${!GIT_@}" MAKEFLAGS MFLAGS GNUMAKEFLAGS MAKEFILES GOLANGCI GOFLAGS COVERPROFILE
unset FAIL_GATE LINT_VERSION VERSION_STATUS
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GOWORK=off GOENV=off
export TMPDIR="$work/tmp"
mkdir "$TMPDIR"

fail() { echo "❌ $*" >&2; cat "$out" >&2; exit 1; }
pass() { "$@" >"$out" 2>&1 || fail "expected success: $*"; }
reject() {
  if "$@" >"$out" 2>&1; then fail "expected failure: $*"; fi
  if grep -Eq 'pre-commit gates passed|All gates passed|All coverage thresholds met' "$out"; then
    fail "success reported after failure: $*"
  fi
}
contains() { grep -Fq -- "$1" "$out" || fail "missing diagnostic: $1"; }

# Run the actual Makefile through Git, replacing only the tools it invokes.
(
  git init -q --template= "$work/repo"
  cd "$work/repo"
  tree=$(git mktree </dev/null)
  base=$(git -c user.name=fixture -c user.email=fixture@example.invalid commit-tree "$tree" -m fixture)
  git worktree add -q --detach "$work/linked tree" "$base"
  cd "$work/linked tree"
  mkdir scripts "$work/bin"
  cp "$root/Makefile" .
  cp "$root/scripts/install-hooks.sh" scripts/
  export GOBIN="$work/bin" PATH="$tools" TRACE="$work/trace" GOLANGCI_VERSION=v1.2.3
  cat >"$GOBIN/gate" <<'SH'
#!/bin/sh
echo "$1" >>"$TRACE"
[ "$1" != "$FAIL_GATE" ]
SH
  cat >"$GOBIN/go" <<'SH'
#!/bin/sh
case "$*" in
  'env GOBIN') echo "$GOBIN" ;;
  "install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$GOLANGCI_VERSION")
    cp "$GOBIN/lint-fixture" "$GOBIN/golangci-lint" ;;
  'vet ./...') exec gate vet ;;
  'fix -diff ./...') exec gate fix-check ;;
  'test -v ./archtest/') exec gate arch ;;
  'test -v ./tastetest/') exec gate taste ;;
  test\ *-short*) exec gate test ;;
  *) exit 2 ;;
esac
SH
  cat >"$GOBIN/lint-fixture" <<'SH'
#!/bin/sh
case "$1" in
  version) echo "${LINT_VERSION-1.2.3}"; exit "${VERSION_STATUS:-0}" ;;
  run) exec gate lint ;;
  *) exit 2 ;;
esac
SH
  printf '%s\n' '#!/bin/sh' '[ "$*" = "scripts/check-tools-parity.mjs --skip-if-missing" ] && exec gate parity' >"$GOBIN/node"
  chmod +x "$GOBIN"/*
  echo 'exec gate docs' > scripts/check-docs.sh
  echo 'exec gate cover-gate' > scripts/check-coverage.sh
  echo 'exec gate test-gates' > scripts/test-gates.sh

  pass make install-hooks
  pass make install-hooks
  [[ -x "$work/repo/.git/hooks/pre-commit" ]] || fail 'missing shared hook'
  expected=()
  for gate in vet lint fix-check arch taste docs parity; do
    expected+=("$gate")
    : >"$TRACE"
    reject env FAIL_GATE="$gate" git hook run pre-commit
    printf '%s\n' "${expected[@]}" | cmp -s - "$TRACE" || fail "did not stop at $gate"
  done
  : >"$TRACE"
  reject env LINT_VERSION=1.2.30 make lint
  contains 'expected v1.2.3'
  reject env LINT_VERSION= make lint
  reject env VERSION_STATUS=1 make lint
  [[ ! -s "$TRACE" ]] || fail 'ran an unverified linter'
  pass make gates
  printf '%s\n' "${expected[@]}" test cover-gate test-gates | cmp -s - "$TRACE" || fail 'wrong full gate set'
  contains 'All gates passed'

  git config core.hooksPath 'custom hooks'
  pass make install-hooks
  pass git hook run pre-commit
  contains 'pre-commit gates passed'
  hook='custom hooks/pre-commit'
  echo 'user hook' >"$hook"
  reject make install-hooks
  [[ $(<"$hook") == 'user hook' ]] || fail 'replaced user hook'
  rm "$hook"
  ln -s "$work/missing" "$hook"
  reject make install-hooks
  [[ -L "$hook" && ! -e "$work/missing" ]] || fail 'followed user symlink'
)
echo '✅ Git hook, shared gates and linter version'

# A real failed test in a test-only package must win over valid coverage elsewhere.
mkdir -p "$work/module/core" "$work/module/testonly"
cd "$work/module"
echo 'module github.com/CoreC-Dev/CoreC' > go.mod
printf 'package fixture\nfunc Value() int { return 1 }\n' > core/value.go
cat >core/value_test.go <<'GO'
package fixture
import "testing"
func TestValue(t *testing.T) { if Value() != 1 { t.Fail() } }
GO
cat >testonly/long_test.go <<'GO'
package testonly
import "testing"
func TestLong(t *testing.T) {
  if !testing.Short() { t.Fatal("non-short failure sentinel") }
}
GO
coverage="$root/scripts/check-coverage.sh"
pass go test -short ./...
reject env GOFLAGS=-short bash "$coverage"
contains 'non-short failure sentinel'
echo '✅ Non-short test failure and diagnostics'

# Simulate partial or damaged go test / go tool reports without rerunning CoreC.
export COVERPROFILE="$work/saved.out"
REAL_GO=$(command -v go)
export REAL_GO
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
set -eu
packages='core config engine hub hub/executor hub/route log rule common/metrics common/observable common/trace common/util transport/parser transport/mqtt transport/httppush driver/modbus driver/opcua driver/s7 cmd/corec cmd/corec-mcp'
if [[ $1 == test ]]; then
  for arg in "$@"; do
    if [[ $arg == -coverprofile=* ]]; then profile=${arg#*=}; fi
  done
  echo 'ok github.com/CoreC-Dev/CoreC/testonly 0s coverage: [no statements]'
  for pkg in $packages; do
    pct=100.0
    if [[ $pkg == core ]]; then
      case $CASE in
        missing-pkg) continue ;;
        low-pkg) pct=94.9 ;;
        bad-pkg) pct=unknown ;;
      esac
    fi
    echo "ok github.com/CoreC-Dev/CoreC/$pkg 0s coverage: $pct% of statements"
  done
  case $CASE in
    missing) exit 0 ;;
    empty) : >"$profile" ;;
    corrupt) echo 'not a Go coverage profile' >"$profile" ;;
    *) echo 'mode: set' >"$profile" ;;
  esac
  if [[ $CASE == test-error ]]; then exit 1; fi
elif [[ $1 == tool && $2 == cover ]]; then
  if [[ $CASE == corrupt ]]; then exec "$REAL_GO" "$@"; fi
  for pkg in $packages; do
    if [[ $pkg == core && $CASE == missing-profile-pkg ]]; then continue; fi
    echo "github.com/CoreC-Dev/CoreC/$pkg/file.go:1: Value 100.0%"
  done
  case $CASE in
    bad-total) echo 'total: (statements) NaN%' ;;
    low-total) echo 'total: (statements) 74.9%' ;;
    no-total) exit 0 ;;
    tool-error) echo 'total: (statements) 100.0%'; exit 1 ;;
    *) echo 'total: (statements) 100.0%' ;;
  esac
else
  exit 2
fi
SH
chmod +x "$work/bin/go"
pass env PATH="$tools" CASE=valid bash "$coverage"
contains 'All coverage thresholds met'
[[ -s "$COVERPROFILE" ]] || fail 'no saved coverage profile'
for scenario in missing empty corrupt test-error bad-total no-total tool-error low-total missing-pkg missing-profile-pkg low-pkg bad-pkg; do
  reject env PATH="$tools" CASE="$scenario" bash "$coverage"
done
mkdir -p engine/statistic
reject env PATH="$tools" CASE=valid bash "$coverage"
contains 'engine/statistic: missing'
[[ ! -e cover.out ]] || fail 'wrote a shared coverage profile'
echo '✅ Coverage thresholds, missing reports and packages, [no statements]'
