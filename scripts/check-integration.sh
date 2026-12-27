#!/usr/bin/env bash
# Either checkout can drive the same drill against a pinned peer or local sibling.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
if [[ -f "$root/go.mod" ]]; then
  core=$root
  dashboard=$(cd "${COREC_DASHBOARD_DIR:-$root/../CoreC-Dashboard}" && pwd -P)
else
  dashboard=$root
  core=$(cd "${COREC_DIR:-$root/../CoreC}" && pwd -P)
fi
export COREC_DIR="$core" COREC_DASHBOARD_DIR="$dashboard"
unset TOOLS_CONTRACT_PATH COREC_DATA_FIXTURES
core_sha=$(git -C "$core" rev-parse HEAD)
dashboard_sha=$(git -C "$dashboard" rev-parse HEAD)
echo "CoreC $core_sha / CoreC-Dashboard $dashboard_sha" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export COREC_DELIVERY_FIXTURES="$tmp/receipts"
# go test can return zero when the canonical generation test is absent or skipped.
go -C "$core" test -json ./cmd/corec-mcp -run '^(TestToolsManifest|TestToolBehavior)$' -count=1 >"$tmp/manifest.jsonl" || {
  cat "$tmp/manifest.jsonl" >&2
  exit 1
}
node --input-type=module - "$tmp/manifest.jsonl" <<'JS'
import { readFileSync } from 'node:fs'
const events = readFileSync(process.argv[2], 'utf8').trim().split('\n').map(line => JSON.parse(line))
for (const name of ['TestToolsManifest', 'TestToolBehavior']) {
  if (!events.some(e => e.Test === name && e.Action === 'pass')) {
    throw new Error(`${name} must run and pass`)
  }
}
JS
node "$core/scripts/check-tools-parity.mjs"
core_behavior="$core/cmd/corec-mcp/testdata/tool_behavior.json"
dashboard_behavior="$dashboard/src/test/tool_behavior.json"
cmp "$core_behavior" "$dashboard_behavior"
go -C "$core" test -race ./e2e -run '^TestE2E_OutageReplay$' -count=1 -timeout=90s
for phase in '' replay/; do
  for name in stats transports diagnostics diagnostics-instance; do
    file="$COREC_DELIVERY_FIXTURES/$phase$name.json"
    [[ -s "$file" ]] || { echo "Missing drill response: $file" >&2; exit 1; }
  done
done

suites=(src/delivery.integration.test.tsx src/toolBehavior.test.ts)
# Only the two immutable delivery-only peers lack the mixed audit and point contracts.
if [[ $core_sha == 1fa1096e6bbe2bf5a3edfd8a496243a394d1b3b4 || $dashboard_sha == 7812848deae59ac2f61353d5a2be0b37a1651c35 ]]; then
  echo 'Pinned peer: delivery only; write history and point snapshots not verified' | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
else
  go -C "$core" test -race ./e2e -run '^(TestWriteHistoryContract|TestE2E_PointSnapshot)$' -count=1 -timeout=90s
  for name in write-history points point-update points-removed; do
    file="$COREC_DELIVERY_FIXTURES/$name.json"
    [[ -s "$file" ]] || { echo "Missing data response: $file" >&2; exit 1; }
  done
  export COREC_DATA_FIXTURES="$COREC_DELIVERY_FIXTURES"
  suites+=(src/writeHistory.integration.test.tsx src/pointSnapshot.integration.test.tsx)
fi

cd "$dashboard"
report="$tmp/vitest.json"
reporters=(--reporter=default --reporter=json "--outputFile.json=$report")
case "${1:-}" in
  --gates) npm run gates -- "${reporters[@]}" ;;
  '')
    node scripts/check-tools-contract.mjs
    node_modules/.bin/vitest run "${suites[@]}" "${reporters[@]}"
    ;;
  *) echo 'Usage: check-integration.sh [--gates]' >&2; exit 2 ;;
esac
# Vitest can succeed even when the entire fixture suite was skipped.
node --input-type=module - "$report" <<'JS'
import { readFileSync } from 'node:fs'
const { testResults } = JSON.parse(readFileSync(process.argv[2], 'utf8'))
const shared = testResults.find(t => t.name.endsWith('/src/toolBehavior.test.ts'))
const { cases } = JSON.parse(readFileSync('src/test/tool_behavior.json', 'utf8'))
for (const { name } of cases) {
  if (!shared?.assertionResults.some(t => t.fullName === `shared tool behavior: ${name}` && t.status === 'passed')) {
    throw new Error(`Required behavior case did not pass: ${name}`)
  }
}
function requirePass(file, name) {
  const suite = testResults.find(t => t.name.endsWith(`/src/${file}.integration.test.tsx`))
  if (!suite?.assertionResults.some(t => t.fullName === name && t.status === 'passed')) {
    throw new Error(`Required integration case did not pass: ${name}`)
  }
}
for (const phase of ['outage', 'replay']) {
  requirePass('delivery', `renders and diagnoses CoreC ${phase} receipts`)
}
if (process.env.COREC_DATA_FIXTURES) {
  requirePass('writeHistory', 'renders CoreC write history and preserves source evidence')
  requirePass('pointSnapshot', 'reconciles CoreC same-name points across REST and WebSocket')
}
JS
