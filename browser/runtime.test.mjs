import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import test from 'node:test';
import { BrowserCell, BrowserProduct, BrowserWorkerCell } from './runtime.mjs';
import { decode, encode } from './msgpack.mjs';

const fixture = new URL('../../bananadoro-pulp-composition/timer-engine/bananadoro-timer-engine.wasm', import.meta.url);

test('browser host initializes and reaches a capability-free Pulp provider', async () => {
  const cell = await BrowserCell.instantiate(await fs.readFile(fixture));
  // Empty bytes are invalid MessagePack for this provider. Reaching its bounded
  // provider error proves WASI initialization and pulp_on_call dispatch ran.
  assert.throws(() => cell.call('bananadoro.timer.apply.v1'), /failed \(11\)/);
  assert.equal(cell.shutdown(), 0);
});

test('browser host executes an existing Pulp timer cell without a server', async () => {
  const cell = await BrowserCell.instantiate(await fs.readFile(fixture));
  const state = {
    mode: 'work', running: false, ends_at: 0, remaining: 1500, round: 0,
    work_secs: 1500, break_secs: 300, long_break_secs: 900,
    long_break_every: 4, auto_start: true,
  };
  const result = decode(cell.call('bananadoro.timer.apply.v1', encode({ state, command: 'start', now: 100, settings: {} })));
  assert.equal(result.state.running, true);
  assert.equal(result.state.ends_at, 1600);
  assert.equal(result.state.remaining, 1500);
  cell.shutdown();
});

test('browser product verifies and instantiates declared cells', async () => {
  const artifact = await fs.readFile(new URL('../testdata/heartbeat/heartbeat.wasm', import.meta.url));
  const digest = crypto.createHash('sha256').update(artifact).digest('hex');
  const manifest = { schema: 'pulp.browser-product/v1', cells: [{ id: 'heartbeat', asset: 'pulp/heartbeat.wasm', sha256: digest }] };
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async input => String(input).endsWith('pulp.browser.json')
    ? new Response(JSON.stringify(manifest), { status: 200 })
    : new Response(artifact, { status: 200 });
  try {
    const product = await BrowserProduct.fetch('https://example.test/pulp/pulp.browser.json');
    assert.ok(product.cell('heartbeat'));
    assert.throws(() => product.cell('missing'), /no cell missing/);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('worker cell returns calls without blocking the surface', async () => {
  const worker = {
    postMessage(message) {
      queueMicrotask(() => this.onmessage({ data: { id: message.id, ok: true, result: Uint8Array.of(1, 2, 3).buffer } }));
    },
    terminate() {},
  };
  const cell = new BrowserWorkerCell(worker, 100);
  assert.deepEqual(await cell.callCell('cell', 'fixture'), Uint8Array.of(1, 2, 3));
});

test('worker cell terminates a runaway call at its deadline', async () => {
  let terminated = false;
  const worker = { postMessage() {}, terminate() { terminated = true; } };
  const cell = new BrowserWorkerCell(worker, 10);
  await assert.rejects(cell.callCell('cell', 'runaway'), /timed out after 10ms/);
  assert.equal(terminated, true);
});
