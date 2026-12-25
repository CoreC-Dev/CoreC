// Run from scenario9 after `docker compose up -d --build` on a fresh project.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

const docker = (...args) => execFileSync('docker', args, { encoding: 'utf8', timeout: 45000 }).trim();
const compose = (...args) => docker('compose', ...args);

async function api(path) {
  const response = await fetch(`http://127.0.0.1:9090/${path}`, {
    headers: { Authorization: `Bearer ${process.env.COREC_API_SECRET || 'demo-token'}` },
    signal: AbortSignal.timeout(3000),
  });
  if (!response.ok) throw new Error(`${path}: HTTP ${response.status}`);
  return response.text();
}

async function waitFor(stage, ready) {
  const deadline = Date.now() + 75000;
  let last;
  while (Date.now() < deadline) {
    try {
      const { delivery } = JSON.parse(await api('transports/primary'));
      const pending = Number((await api('metrics')).match(/^corec_offline_buffer_pending (\d+)$/m)?.[1]);
      if (ready(delivery, pending)) return delivery;
      last = JSON.stringify({ delivery, pending });
    } catch (err) {
      last = err; // API unavailable during startup/recreation
    }
    await sleep(1000);
  }
  throw new Error(`Timed out waiting for ${stage}: ${last}`);
}

function pointKey({ driver, tag, value, timestamp }) {
  assert.equal(driver, 'plc');
  assert.equal(tag, 'id');
  assert.ok(Number.isInteger(value) && Number.isFinite(Date.parse(timestamp)));
  return `${value}@${timestamp}`;
}

function received(service) {
  const logs = compose('logs', '--no-color', '--no-log-prefix', service);
  return [...logs.matchAll(/POST \/points \| body=(.+)$/gm)].flatMap(([, body]) => JSON.parse(body).map(pointKey));
}

function snapshot(container) {
  const dir = mkdtempSync(join(tmpdir(), 'corec-replay-'));
  try {
    docker('cp', `${container}:/data/offline/.`, dir);
    const files = readdirSync(dir).filter(name => name.endsWith('.json'));
    return files.flatMap(name => {
      const entry = JSON.parse(readFileSync(join(dir, name), 'utf8'));
      assert.equal(entry.source, 'primary');
      return entry.points.map(pointKey);
    });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

await waitFor('primary delivery', d => d.primary > 0);
assert.ok(received('primary').length > 0);
compose('stop', 'primary');
await waitFor('fallback delivery', d => d.fallback_delivered > 0);
assert.ok(received('backup').length > 0);
compose('stop', 'backup');
const before = await waitFor('offline storage', (d, pending) => d.buffered >= 2 && pending >= 2);

const old = compose('ps', '-q', 'corec');
compose('stop', 'corec');
const expected = snapshot(old);
assert.ok(expected.length >= before.buffered, 'missing pre-restart points on disk');
compose('up', '-d', '--no-deps', '--force-recreate', 'corec');
assert.notEqual(compose('ps', '-q', 'corec'), old);
await waitFor('new CoreC with backlog', (d, pending) => d.since !== before.since && pending >= expected.length);

// A fresh sink's logs contain only deliveries after the restart.
compose('up', '-d', '--no-deps', '--force-recreate', 'primary');
await waitFor('replay', (d, pending) => d.replayed >= expected.length && pending === 0);
const actual = new Set(received('primary'));
assert.deepEqual(expected.filter(key => !actual.has(key)), [], 'missing pre-restart id@timestamp');
console.log('Replayed pre-restart id@timestamp:', expected.join(', '));
