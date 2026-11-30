#!/usr/bin/env node
// check-tools-parity.mjs — the one place that compares the two tool surfaces.
//
// corec-mcp (Go) publishes cmd/corec-mcp/tools_manifest.json, generated from
// toolDefs(). The dashboard's AI assistant (TypeScript) vendors that file at
// src/features/assistant/tools.contract.json and builds its tool list from it.
// Each repository can only see its own checkout, so this script is what notices
// a stale vendored copy.
//
// Usage:
//   node scripts/check-tools-parity.mjs                       # sibling checkout
//   COREC_DASHBOARD_DIR=/path/to/CoreC-Dashboard node scripts/check-tools-parity.mjs
//   node scripts/check-tools-parity.mjs --skip-if-missing      # for CI without the sibling
//
// Exit: 0 in step, 1 drifted, 2 could not evaluate (missing input and --skip-if-missing
// not given).

import { existsSync, readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const corecRoot = resolve(here, '..')
const skipIfMissing = process.argv.includes('--skip-if-missing')

const manifestPath = join(corecRoot, 'cmd/corec-mcp/tools_manifest.json')
const dashboardRoot = process.env.COREC_DASHBOARD_DIR
  ? resolve(process.env.COREC_DASHBOARD_DIR)
  : resolve(corecRoot, '../CoreC-Dashboard')
const dashboardContract = join(dashboardRoot, 'src/features/assistant/tools.contract.json')

// explicitlyAsked is true when the caller named a directory via COREC_DASHBOARD_DIR
// rather than relying on the sibling checkout being present. With it set, a
// missing file fails (exit 2) instead of skipping.
const explicitlyAsked = Boolean(process.env.COREC_DASHBOARD_DIR)

function unavailable(why) {
  if (explicitlyAsked) {
    console.error(`  ❌ tools parity: ${why}`)
    console.error('     COREC_DASHBOARD_DIR was set, so a skip would mean the comparison')
    console.error('     silently did not happen. Failing instead.')
    process.exit(2)
  }
  if (skipIfMissing) {
    console.log(`  ⏭️  tools parity skipped: ${why}`)
    process.exit(0)
  }
  console.error(`  ⚠️  tools parity could not run: ${why}`)
  console.error('     (pass --skip-if-missing to treat this as a skip instead of a failure)')
  process.exit(2)
}

// The manifest lives in THIS repo; its absence is exit 2. --skip-if-missing
// covers the sibling checkout only, never this file.
if (!existsSync(manifestPath)) {
  console.error(`  ❌ tools parity: ${manifestPath} is missing from this checkout`)
  console.error('     generate it with: go test ./cmd/corec-mcp -run TestToolsManifest -update')
  process.exit(2)
}
if (!existsSync(dashboardContract)) {
  unavailable(
    `${dashboardContract} missing — run the dashboard's scripts/sync-tools-contract.mjs (or its CoreC checkout is absent)`,
  )
}

const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'))
const contract = JSON.parse(readFileSync(dashboardContract, 'utf8'))

// canonical() makes structural equality independent of key order, so a
// re-serialised copy is not reported as drift.
function canonical(value) {
  if (Array.isArray(value)) return value.map(canonical)
  if (value && typeof value === 'object') {
    const out = {}
    for (const k of Object.keys(value).sort()) out[k] = canonical(value[k])
    return out
  }
  return value
}

const problems = []

if (manifest.contract_version !== contract.contract_version) {
  problems.push(
    `contract_version: CoreC ${manifest.contract_version}, dashboard ${contract.contract_version}`,
  )
}
if (manifest.contract_sha256 !== contract.contract_sha256) {
  problems.push(
    `contract_sha256: CoreC ${manifest.contract_sha256}, dashboard ${contract.contract_sha256}`,
  )
}

const mcp = new Map(manifest.tools.map((t) => [t.name, t]))
const ui = new Map(contract.tools.map((t) => [t.name, t]))

for (const name of mcp.keys()) {
  if (!ui.has(name)) problems.push(`${name}: in corec-mcp but absent from the dashboard contract`)
}
for (const name of ui.keys()) {
  if (!mcp.has(name)) problems.push(`${name}: in the dashboard contract but absent from corec-mcp`)
}

for (const [name, m] of mcp) {
  const u = ui.get(name)
  if (!u) continue
  for (const key of ['title', 'class', 'write', 'danger', 'description']) {
    if (m[key] !== u[key]) {
      problems.push(`${name}: ${key} differs (corec-mcp ${JSON.stringify(m[key])}, dashboard ${JSON.stringify(u[key])})`)
    }
  }
  if (m.class !== (m.write ? 'write' : 'read')) {
    problems.push(`${name}: CoreC class ${m.class} disagrees with legacy write=${m.write}`)
  }
  if (u.class !== (u.write ? 'write' : 'read')) {
    problems.push(`${name}: dashboard class ${u.class} disagrees with legacy write=${u.write}`)
  }
  if (JSON.stringify(canonical(m.input_schema)) !== JSON.stringify(canonical(u.input_schema))) {
    problems.push(`${name}: input_schema differs — re-vendor the CoreC contract`)
  }
  if (JSON.stringify(canonical(m.rest)) !== JSON.stringify(canonical(u.rest))) {
    problems.push(`${name}: REST mapping differs (corec-mcp ${JSON.stringify(m.rest)}, dashboard ${JSON.stringify(u.rest)})`)
  }
}

if (problems.length > 0) {
  console.error(`  ❌ tools parity: ${problems.length} difference(s)`)
  for (const p of problems) console.error(`     - ${p}`)
  console.error('     Fix both sides (and cmd/corec-mcp/tools_manifest.json) in the same change.')
  process.exit(1)
}

console.log(
  `  ✅ tools parity: ${mcp.size} tools, contract ${manifest.contract_sha256.slice(0, 19)}…`,
)