#!/usr/bin/env bash
# Run the non-short suite, then check overall and registered package coverage.
set -euo pipefail
export LC_ALL=C

work=$(mktemp -d "${TMPDIR:-/tmp}/corec-coverage.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
profile="$work/cover.out"

echo "── Coverage gate ──────────────────────────────────────────────"
go test -short=false -count=1 -cover -coverprofile="$profile" -timeout 300s ./... >"$work/test.log" 2>&1 || {
  status=$?
  cat "$work/test.log" >&2
  exit "$status"
}
if [[ ! -f "$profile" || ! -s "$profile" ]]; then
  echo "❌ Missing or empty coverage profile" >&2
  exit 1
fi
go tool cover -func="$profile" >"$work/functions"
if [[ -n "${COVERPROFILE:-}" ]]; then
  cp -- "$profile" "$COVERPROFILE"
fi

# A registered package needs both a test result and functions in the profile.
# Test-only packages can legitimately report coverage: [no statements].
statistic=0
if [[ -d engine/statistic ]]; then statistic=1; fi
awk -v statistic="$statistic" '
  BEGIN {
    prefix = "github.com/CoreC-Dev/CoreC/"
    overall = 75
    minimum["core"] = 95
    minimum["config"] = 80
    minimum["engine"] = 75
    minimum["engine/statistic"] = 95
    minimum["hub"] = 90
    minimum["hub/executor"] = 75
    minimum["hub/route"] = 85
    minimum["log"] = 75
    minimum["rule"] = 80
    minimum["common/metrics"] = 90
    minimum["common/observable"] = 90
    minimum["common/trace"] = 90
    minimum["common/util"] = 90
    minimum["transport/parser"] = 85
    minimum["transport/mqtt"] = 70
    minimum["transport/httppush"] = 85
    minimum["driver/modbus"] = 70
    minimum["driver/opcua"] = 45
    minimum["driver/s7"] = 80
    minimum["cmd/corec"] = 85
    minimum["cmd/corec-mcp"] = 65
  }
  function fail(msg) { print "❌ " msg; failed = 1 }
  function check(name, pct, min) {
    if (pct !~ /^[0-9]+([.][0-9]+)?%$/ || pct + 0 > 100)
      fail(name ": missing or invalid coverage: " pct)
    else if (pct + 0 < min)
      fail(name ": " pct " < " min "%")
    else
      print "✅ " name ": " pct " (min " min "%)"
  }
  FILENAME == ARGV[1] {
    if ($1 == "total:") {
      totals++
      if (NF == 3 && $2 == "(statements)") total = $3
    } else if (index($1, prefix) == 1) {
      pkg = substr($1, length(prefix) + 1)
      sub(/\/[^/]+$/, "", pkg)
      profiled[pkg] = 1
    }
    next
  }
  $1 == "ok" && index($2, prefix) == 1 {
    pkg = substr($2, length(prefix) + 1)
    if (!(pkg in minimum)) next
    if (pkg in results) fail(pkg ": duplicate test result")
    results[pkg] = ($4 == "coverage:" && $6 == "of" && $7 == "statements") ? $5 : ""
  }
  END {
    check("Overall coverage", totals == 1 ? total : "", overall)
    for (pkg in minimum) {
      if (pkg == "engine/statistic" && !statistic && !(pkg in profiled) && !(pkg in results)) continue
      if (!(pkg in profiled)) fail(pkg ": missing from coverage profile")
      else check(pkg, results[pkg], minimum[pkg])
    }
    if (failed) exit 1
  }
' "$work/functions" "$work/test.log"
echo "✅ All coverage thresholds met"
