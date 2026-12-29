// Run from a checkout, not a directory selected by the caller's current shell.
import { execFileSync, spawn } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { normalize, resolve } from 'node:path'
import { createInterface } from 'node:readline'

const root = resolve(import.meta.dirname, '..')
const version = '0.2.6'
const command = process.env.AOCI_BIN || 'aoci'
const args = ['--repo', root, 'mcp']
const exec = (bin, ...flags) => execFileSync(bin, flags, { cwd: root, encoding: 'utf8' }).trim()

async function probe() {
  const child = spawn(command, args, { cwd: root, stdio: ['pipe', 'pipe', 'inherit'] })
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]()
  const timer = setTimeout(() => child.kill('SIGKILL'), 10000)
  async function rpc(id, method, params) {
    child.stdin.write(`${JSON.stringify({ jsonrpc: '2.0', id, method, params })}\n`)
    if (!id) return
    while (true) {
      const { value: line, done } = await lines.next()
      if (done) throw new Error(`MCP closed before ${method} completed`)
      const response = JSON.parse(line)
      if (response.id !== id) continue
      if (!response.result) throw new Error(`MCP ${method} failed`)
      return response.result
    }
  }
  try {
    const info = await rpc(1, 'initialize', {
      protocolVersion: '2025-06-18',
      capabilities: {},
      clientInfo: { name: 'agent-doctor', version: '1' },
    })
    if (info.serverInfo.name !== 'aoci-code' || info.serverInfo.version !== version) {
      throw new Error(`Expected AOCI MCP ${version}`)
    }
    await rpc(undefined, 'notifications/initialized', {})
    const { tools } = await rpc(2, 'tools/list', {})
    for (const name of ['aoci_rules', 'aoci_overview', 'aoci_maintain', 'aoci_update_entry']) {
      if (!tools.some((t) => t.name === name)) throw new Error(`Missing MCP tool: ${name}`)
    }
    console.log(`AOCI ${version}: stdio handshake and tool discovery OK (${root})`)
  } finally {
    clearTimeout(timer)
    child.stdin.end()
    child.kill()
  }
}

const gitRoot = exec('git', 'rev-parse', '--show-toplevel')
if (normalize(gitRoot) !== root) throw new Error('Wrong Git root')
function printUxReview() {
  const guide = readFileSync(resolve(root, 'AGENTS.md'), 'utf8')
  const section =
    guide
      .split(/^## 用户体验约束\s*$/m)[1]
      ?.split(/^## /m)[0]
      .trim() ?? ''
  const items = [...section.matchAll(/^(\d+)\. \*\*([^*\n]+)\*\*。.+？$/gm)]
  if (
    items.length !== 8 ||
    items.some(([_, number], i) => Number(number) !== i + 1) ||
    new Set(items.map(([, , title]) => title)).size !== items.length
  ) {
    throw new Error('AGENTS.md 必须提供八条有序且不重复的用户体验约束及复核问题')
  }
  console.log(section)
}

if (
  process.argv[2] !== 'ux' &&
  !exec(command, '--version').startsWith(`aoci version ${version} `)
) {
  throw new Error(`Set AOCI_BIN to the AOCI ${version} executable`)
}
switch (process.argv[2]) {
  case 'ux':
    printUxReview()
    break
  case 'config':
    console.log(JSON.stringify({ mcpServers: { aoci: { command, args } } }, null, 2))
    break
  case 'doctor':
    execFileSync(command, ['--repo', root, 'doctor'], { stdio: 'inherit' })
    await probe()
    break
  case 'check':
    execFileSync(command, ['--repo', root, 'check'], { stdio: 'inherit' })
    break
  default:
    throw new Error('Usage: node scripts/agent.mjs doctor|check|config|ux')
}
