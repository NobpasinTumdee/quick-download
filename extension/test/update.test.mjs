import { test } from 'node:test';
import assert from 'node:assert/strict';

import { isNewerVersion, shouldReload } from '../dist/js/update.js';
import { HostClient } from '../dist/js/hostClient.js';
import { DEFAULT_SETTINGS } from '../dist/js/types.js';

test('isNewerVersion compares dotted numbers', () => {
  assert.equal(isNewerVersion('2.0.1', '2.0.0'), true);
  assert.equal(isNewerVersion('2.10.0', '2.9.9'), true);
  assert.equal(isNewerVersion('2.0.0', '2.0.0'), false);
  assert.equal(isNewerVersion('2.0.0', '2.0.1'), false);
  assert.equal(isNewerVersion('v2.0.1', '2.0.0+abc'), true);
  assert.equal(isNewerVersion(undefined, '2.0.0'), false);
});

test('reload once into newer installed files, never in a loop', () => {
  assert.equal(shouldReload('2.0.1', '2.0.0', undefined), true);
  assert.equal(shouldReload('2.0.1', '2.0.0', '2.0.1'), false, 'already reloaded for 2.0.1 (a dev copy that cannot change)');
  assert.equal(shouldReload('2.0.0', '2.0.0', undefined), false);
  assert.equal(shouldReload('', '2.0.0', undefined), false, 'a development host reports no installed extension');
  assert.equal(shouldReload('1.9.0', '2.0.0', undefined), false, 'never downgrade by reloading');
});

test('automatic updates are on by default', () => {
  assert.equal(DEFAULT_SETTINGS.autoUpdate, true);
});

test('host events other than snapshot/fatal/bye reach onEvent', async () => {
  const listeners = [];
  const port = {
    postMessage() {},
    disconnect() {},
    onMessage: { addListener: (fn) => listeners.push(fn) },
    onDisconnect: { addListener() {} },
  };
  const seen = [];
  const client = new HostClient({
    connect: () => port,
    onSnapshot: () => {},
    onEvent: (name, data) => seen.push([name, data]),
    setTimer: () => 0,
    clearTimer: () => {},
  });
  client.hold('ui');
  for (const fn of listeners) fn({ v: 1, type: 'event', event: 'updated', data: { host: '2.0.1', extension: true } });
  assert.deepEqual(seen, [['updated', { host: '2.0.1', extension: true }]]);
});
