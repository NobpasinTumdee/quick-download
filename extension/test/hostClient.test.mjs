/**
 * Tests for the service worker's host client: what keeps the native port
 * (and therefore the host and the worker) alive, what lets it go, and what
 * counts as news.
 *
 * Run with: npm test
 */

import test from 'node:test';
import assert from 'node:assert/strict';

import {
  HostClient,
  IDLE_LINGER_MS,
  REQUEST_TIMEOUT_MS,
  classifyHostError,
  hasActiveJobs,
  snapshotStates,
  terminalTransitions,
} from '../dist/js/hostClient.js';
import { toProgressMap } from '../dist/js/progress.js';

const job = (over = {}) => ({
  id: 'j1',
  url: 'https://example.com/a.mp4',
  filename: 'a.mp4',
  state: 'downloading',
  progress: 10,
  speed: 0,
  eta: 0,
  size: 0,
  downloaded: 0,
  engine: 'http',
  kind: 'direct',
  ...over,
});

// ---------------------------------------------------------------------------
// What counts as news
// ---------------------------------------------------------------------------

test('only the transition into a terminal state is announced', () => {
  const before = snapshotStates([job({ state: 'downloading' })]);
  const done = [job({ state: 'completed' })];

  assert.equal(terminalTransitions(before, done).length, 1);
  // The engine rebroadcasts a finished job several times a second; the second
  // look at the same state must produce nothing.
  assert.equal(terminalTransitions(snapshotStates(done), done).length, 0);
});

test('a job first seen already finished is history, not news', () => {
  // The worker was asleep, or the popup connected after the fact. Announcing
  // it now would fire a notification for a download from an hour ago.
  assert.deepEqual(terminalTransitions(new Map(), [job({ state: 'completed' })]), []);
});

test('failure is announced as well as completion', () => {
  const before = snapshotStates([job({ state: 'downloading' })]);
  const failed = terminalTransitions(before, [job({ state: 'failed', error: 'boom' })]);
  assert.equal(failed.length, 1);
  assert.equal(failed[0].error, 'boom');
});

test('hasActiveJobs decides whether the engine is still working', () => {
  assert.equal(hasActiveJobs([job({ state: 'completed' })]), false);
  assert.equal(hasActiveJobs([job({ state: 'completed' }), job({ id: 'j2', state: 'queued' })]), true);
  assert.equal(hasActiveJobs([]), false);
});

// ---------------------------------------------------------------------------
// The map the popup renders from
// ---------------------------------------------------------------------------

test('a job is findable by id and by URL', () => {
  const map = toProgressMap([job({ id: 'abc', url: 'https://example.com/clip.mp4' })]);
  assert.equal(map.get('abc').id, 'abc');
  assert.equal(map.get('https://example.com/clip.mp4').id, 'abc');
});

test('an active job wins over a finished one for the same URL', () => {
  // Re-downloading something already in the list must show the live bar, not
  // the stale "completed" from last time.
  const map = toProgressMap([
    job({ id: 'old', state: 'completed' }),
    job({ id: 'new', state: 'downloading' }),
  ]);
  assert.equal(map.get('https://example.com/a.mp4').id, 'new');
});


// ---------------------------------------------------------------------------
// The native port
// ---------------------------------------------------------------------------

/** A controllable clock: timers fire only when the test says so. */
function fakeTimers() {
  let next = 1;
  let now = 0;
  const pending = new Map();
  return {
    set: (fn, ms) => {
      const id = next++;
      pending.set(id, { fn, at: now + ms });
      return id;
    },
    clear: (id) => pending.delete(id),
    /** Moves the clock forward, firing what falls due, oldest first. */
    advance(ms) {
      now += ms;
      for (const [id, entry] of [...pending].sort((a, b) => a[1].at - b[1].at)) {
        if (entry.at <= now && pending.has(id)) {
          pending.delete(id);
          entry.fn();
        }
      }
    },
  };
}

/**
 * A fake Native Messaging port. By default it answers hello and any other
 * request with ok; a test can take over answering with `auto = false`.
 */
function fakePort(host, auto) {
  const messageFns = [];
  const disconnectFns = [];
  const port = {
    sent: [],
    disconnected: false,
    auto,
    postMessage(message) {
      port.sent.push(message);
      if (port.auto) queueMicrotask(() => port.reply(message.id, true, host.replyData(message)));
    },
    disconnect() {
      port.disconnected = true;
    },
    onMessage: { addListener: (fn) => messageFns.push(fn) },
    onDisconnect: { addListener: (fn) => disconnectFns.push(fn) },
    reply(id, ok, data, error) {
      for (const fn of messageFns) fn({ v: 1, id, type: 'result', ok, data, error });
    },
    event(name, data) {
      for (const fn of messageFns) fn({ v: 1, type: 'event', event: name, data });
    },
    /** The host exited, or Chrome could not start it. */
    drop() {
      for (const fn of disconnectFns) fn();
    },
  };
  return port;
}

function harness({ connectError, lastError, autoReply = true } = {}) {
  const timers = fakeTimers();
  const ports = [];
  const snapshots = [];
  const statuses = [];
  const host = {
    replyData: (m) => (m.type === 'hello' ? { hostVersion: '2.0.0', protocol: 1, toolsReady: true, roots: [], defaultRoot: 'D:\\QD' } : { echo: m.type }),
  };
  const client = new HostClient({
    connect: () => {
      if (connectError) throw new Error(connectError);
      const port = fakePort(host, autoReply);
      ports.push(port);
      return port;
    },
    lastError: () => lastError,
    helloFields: () => ({ cleanupDays: 7 }),
    onSnapshot: (jobs) => snapshots.push(jobs),
    onStatus: (s) => statuses.push(s),
    setTimer: timers.set,
    clearTimer: timers.clear,
  });
  return { client, timers, ports, snapshots, statuses, host };
}

const tick = () => new Promise((r) => setTimeout(r, 0));

test('a request says hello first, with the settings the host needs', async () => {
  const { client, ports } = harness();
  const reply = await client.request('list');
  assert.equal(reply.ok, true);
  assert.deepEqual(reply.data, { echo: 'list' });
  assert.equal(ports.length, 1);
  const [hello, list] = ports[0].sent;
  assert.equal(hello.type, 'hello');
  assert.equal(hello.v, 1);
  assert.equal(hello.cleanupDays, 7);
  assert.equal(list.type, 'list');
  assert.notEqual(hello.id, list.id, 'ids pair replies with requests');
  assert.equal(client.isConnected, true);
  assert.equal(client.currentStatus.hello.hostVersion, '2.0.0');
});

test('requests share one port, and it closes after the idle linger', async () => {
  const { client, ports, timers } = harness();
  await client.request('list');
  await client.request('list');
  assert.equal(ports.length, 1, 'a second request reuses the port');
  assert.deepEqual(client.reasons, [], 'a finished request holds nothing');

  timers.advance(IDLE_LINGER_MS - 1);
  assert.equal(ports[0].disconnected, false, 'the port lingers so bursts reuse it');
  timers.advance(1);
  assert.equal(ports[0].disconnected, true, 'idle: disconnect, so the host can exit');
  assert.equal(client.isConnected, false);
});

test('a hold keeps the port open; the last release starts the linger', async () => {
  const { client, ports, timers } = harness();
  client.hold('jobs');
  client.hold('ui');
  await tick();
  timers.advance(IDLE_LINGER_MS * 10);
  assert.equal(ports[0].disconnected, false, 'running jobs keep the host alive');

  client.release('jobs');
  timers.advance(IDLE_LINGER_MS * 10);
  assert.equal(ports[0].disconnected, false, 'an open UI still holds it');

  client.release('ui');
  timers.advance(IDLE_LINGER_MS);
  assert.equal(ports[0].disconnected, true);
});

test('a new hold during the linger keeps the same port', async () => {
  const { client, ports, timers } = harness();
  await client.request('list');
  timers.advance(IDLE_LINGER_MS / 2);
  client.hold('ui');
  timers.advance(IDLE_LINGER_MS * 2);
  assert.equal(ports.length, 1);
  assert.equal(ports[0].disconnected, false);
});

test('snapshots reach the caller', async () => {
  const { client, ports, snapshots } = harness();
  await client.request('list');
  ports[0].event('snapshot', { jobs: [job({ id: 'x' })] });
  assert.equal(snapshots.length, 1);
  assert.equal(snapshots[0][0].id, 'x');
});

test('a missing host becomes an instruction, not a rejection', async () => {
  const { client, ports, statuses } = harness({ lastError: 'Specified native messaging host not found.', autoReply: false });
  const pending = client.request('enqueue', { request: {} });
  // Chrome reports a missing host as a disconnect right after connecting.
  ports[0].drop();
  const reply = await pending;
  assert.equal(reply.ok, false);
  assert.equal(reply.errorCode, 'host_missing');
  assert.equal(statuses.at(-1).errorCode, 'host_missing');
});

test('connect throwing is reported the same way', async () => {
  const { client } = harness({ connectError: 'Access to the specified native messaging host is forbidden.' });
  const reply = await client.request('list');
  assert.equal(reply.ok, false);
  assert.equal(reply.errorCode, 'host_missing');
});

test('an unanswered request times out instead of hanging the UI', async () => {
  const { client, ports, timers } = harness();
  await client.request('list');
  ports[0].auto = false;
  const pending = client.request('enqueue');
  await tick();
  timers.advance(REQUEST_TIMEOUT_MS);
  const reply = await pending;
  assert.equal(reply.ok, false);
  assert.match(reply.error, /did not answer/);
});

test('a host that exits while jobs run is reconnected, with backoff', async () => {
  const { client, ports, timers } = harness();
  client.hold('jobs');
  await tick();
  assert.equal(client.isConnected, true);
  ports[0].drop();
  assert.equal(client.isConnected, false);
  assert.equal(ports.length, 1, 'no reconnect storm');
  timers.advance(1000);
  await tick();
  assert.equal(ports.length, 2, 'reconnected after the first backoff step');
  assert.equal(client.isConnected, true);
});

test('nobody holding the port: a drop is not reconnected', async () => {
  const { client, ports, timers } = harness();
  await client.request('list');
  ports[0].drop();
  timers.advance(60_000);
  assert.equal(ports.length, 1);
});

test('a host that never starts is retried a few times, then left alone', async () => {
  const { client, ports, timers } = harness({ lastError: 'Specified native messaging host not found.', autoReply: false });
  client.hold('jobs');
  for (let i = 0; i < 10; i++) {
    ports.at(-1).drop();
    timers.advance(20_000);
    await tick();
  }
  assert.ok(ports.length <= 5, `gave up after a few tries, not ${ports.length}`);
  // The next deliberate action tries again.
  const before = ports.length;
  void client.request('list');
  assert.equal(ports.length, before + 1);
});

test('the host being busy (a previous one still closing) is told apart', () => {
  assert.equal(classifyHostError('Native host has exited. already in use').errorCode, 'host_busy');
  assert.equal(classifyHostError('Native host has exited.').errorCode, undefined);
});
