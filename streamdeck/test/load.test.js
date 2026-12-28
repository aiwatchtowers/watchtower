// load.js over a fake socket and, once, over a real one; then the three keys on the screen.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), { EventEmitter } = require('node:events');
const fs = require('node:fs'), net = require('node:net'), os = require('node:os'), path = require('node:path');
const { BIN, settle, screen, said, EMPTY } = require('./support.js');
const { readLoad } = require(path.join(BIN, 'load.js')), D = require(path.join(BIN, 'draw.js')), data = require(path.join(BIN, 'data.js'));
const STATE = require('../../internal/tower/api/testdata/MacLoadState.json');
const GREEN = '#30d158', ORANGE = '#ff9f0a', RED = '#ff453a', GREY = '#9aa1ae';

const ok = (result) => () => ({ status: 'ok', result });
const refused = (code) => () => ({ status: 'refused', refusal: { code, sentence: 'acme' } });
// A daemon: `answer` gives the response to a request, or nothing. Each connection is kept, with its requests.
function daemon(answer) {
  const d = { answer, connections: [], folders: 0, logs: [], ms: 0, folder: async () => '/nowhere/acme' };
  const connect = (sock) => {
    const c = Object.assign(new EventEmitter(), { sock, asked: [], destroyed: false, setEncoding() {}, destroy() { c.destroyed = true; } });
    c.write = (text) => {
      const request = JSON.parse(text);
      assert.equal(text, JSON.stringify(request) + '\n', 'one line');
      c.asked.push(request);
      const response = d.answer?.(request);
      if (response) queueMicrotask(() => c.emit('data', typeof response === 'string' ? response : JSON.stringify({ id: request.id, ...response }) + '\n'));
    };
    d.connections.push(c);
    return c;
  };
  const workspace = async () => { d.folders++; return d.folder(); };
  d.read = () => readLoad(connect, workspace, (line) => d.logs.push(line), () => d.ms);
  return d;
}

test('the answer in whole percent, from the shape the daemon sends', async () => {
  const d = daemon(ok(STATE));
  assert.deepEqual(await d.read(), { cpu: 34, ram: 64, ssd: 79, pressure: 'normal' });
  const [c] = d.connections, [request] = c.asked;
  assert.equal(c.sock, '/nowhere/acme/tower.sock');
  assert.deepEqual(request, { v: 1, id: request.id, command: 'mac_load.get' });
  assert.equal(typeof request.id, 'string');
  assert.deepEqual(d.logs, []);
});

test('an absent number is null, never 0', async () => {
  const none = { cpu: null, ram: null, ssd: null, pressure: undefined };
  for (const [result, want] of [
    [{ enabled: true }, none],
    [{ enabled: true, cpu_percent: 0 }, { ...none, cpu: 0 }],
    [{ enabled: true, mem_used: 5, disk_free: 5 }, none],
    [{ enabled: true, mem_used: 5, mem_total: 0, disk_free: 0, disk_total: 0 }, none],
    [{ enabled: true, cpu_percent: '34', disk_free: 0, disk_total: 10 }, { ...none, ssd: 100 }],
    [{ enabled: true, cpu_percent: 100.4, mem_used: 11, mem_total: 10, disk_free: 11, disk_total: 10 }, { ...none, cpu: 100, ram: 100, ssd: 0 }]
  ]) assert.deepEqual(await daemon(ok(result)).read(), want, JSON.stringify(result));
});

test('switched off, and an older daemon: off, and one line for the older one', async () => {
  const off = daemon(ok({ enabled: false }));
  assert.equal(await off.read(), 'off');
  assert.deepEqual(off.logs, []);
  const old = daemon(refused('unsupported'));
  for (let i = 0; i < 3; i++) assert.equal(await old.read(), 'off');
  assert.deepEqual(old.logs, ['load not read: unsupported']);
  assert.equal(old.connections.length, 1);
});

test('100 reads: one connection, one look for the folder, and no process', async (t) => {
  const started = ['execFile', 'spawn', 'exec', 'fork'].map((name) => t.mock.method(require('node:child_process'), name, () => assert.fail('a process')));
  const d = daemon(ok(STATE));
  for (let i = 0; i < 100; i++) assert.equal((await d.read()).cpu, 34);
  assert.deepEqual([d.connections.length, d.folders, d.connections[0].asked.length], [1, 1, 100]);
  assert.equal(new Set(d.connections[0].asked.map((r) => r.id)).size, 100);
  for (const f of started) assert.equal(f.mock.callCount(), 0);
});

test('a socket that never answers: null after 1 s, and the next read starts anew', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const d = daemon();
  let got = 'none';
  d.read().then((x) => { got = x; });
  while (!d.connections[0]?.asked.length) await settle();
  t.mock.timers.tick(999); await settle();
  assert.equal(got, 'none');
  t.mock.timers.tick(1); await settle();
  assert.equal(got, null);
  assert.equal(d.connections[0].destroyed, true);
  d.answer = ok(STATE);
  assert.equal((await d.read()).cpu, 34);
  assert.deepEqual([d.connections.length, d.folders, d.logs], [2, 1, ['load not read: no answer']]);
});

test('a folder that comes after the second is over opens no connection', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  let give;
  const connect = t.mock.fn(), read = readLoad(connect, () => new Promise((yes) => { give = yes; }));
  await settle();
  t.mock.timers.tick(1000);
  assert.equal(await read, null);
  give('/nowhere/acme');
  for (let i = 0; i < 20; i++) await settle();
  assert.equal(connect.mock.callCount(), 0);
});

test('the daemon restarts: the next read connects again', async () => {
  const d = daemon(ok(STATE));
  await d.read();
  d.connections[0].emit('close');
  assert.equal((await d.read()).cpu, 34);
  assert.deepEqual([d.connections.length, d.folders, d.logs], [2, 1, []]);
});

test('the connection breaks during a read: null, and one line with the code', async () => {
  const d = daemon(), broken = () => { queueMicrotask(() => d.connections.at(-1).emit('error', Object.assign(new Error('connect ENOENT /nowhere/acme/tower.sock'), { code: 'ENOENT' }))); };
  d.answer = broken;
  assert.equal(await d.read(), null);
  assert.equal(await d.read(), null);
  assert.deepEqual(d.logs, ['load not read: socket: ENOENT']);
  d.answer = ok(STATE);
  assert.equal((await d.read()).cpu, 34);
  d.answer = broken; // it worked in between, so this is news
  assert.equal(await d.read(), null);
  assert.equal(d.logs.length, 2);
});

const BROKEN = () => 'broken\n';
test('failed reads look for the folder at most once a minute, and the new one is used', async () => {
  const d = daemon(ok(STATE));
  await d.read();
  d.answer = BROKEN;
  for (let i = 0; i < 29; i++) { d.ms += 2000; assert.equal(await d.read(), null); }
  assert.deepEqual([d.folders, d.connections.length], [1, 29], 'a new connection each time, to the known folder');
  d.folder = async () => '/nowhere/other';
  for (let i = 0; i < 29; i++) { d.ms += 2000; await d.read(); await settle(); }
  assert.equal(d.folders, 2);
  assert.equal(d.connections.at(-1).sock, '/nowhere/other/tower.sock');
});

test('a daemon restarted long after the lookup is found on the next read, without another one', async () => {
  const d = daemon(ok(STATE));
  await d.read();
  d.ms += 30000; d.answer = BROKEN;
  assert.equal(await d.read(), null);
  d.ms += 3600e3; d.answer = ok(STATE);
  assert.equal((await d.read()).cpu, 34);
  assert.deepEqual([d.folders, d.connections.length], [1, 2]);
});

test('a lookup that fails is not repeated within a minute either', async () => {
  const d = daemon(ok(STATE));
  d.folder = async () => { throw new Error('acme'); };
  for (let i = 0; i < 30; i++) { assert.equal(await d.read(), null); d.ms += 1999; }
  assert.deepEqual([d.folders, d.logs], [1, ['load not read: socket: failed']]);
  d.folder = async () => '/nowhere/acme'; d.ms = 60000;
  assert.equal((await d.read()).cpu, 34);
  assert.equal(d.folders, 2);
});

test('a lookup that hangs stays the only one, and a known folder is used meanwhile', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const d = daemon(ok(STATE));
  let give;
  d.folder = () => new Promise((yes) => { give = yes; });
  for (let i = 0; i < 3; i++) {
    const read = d.read();
    await settle(); t.mock.timers.tick(1000);
    assert.equal(await read, null);
    d.ms += 61000;
  }
  assert.equal(d.folders, 1);
  give('/nowhere/acme'); await settle();
  assert.equal((await d.read()).cpu, 34);
  d.answer = BROKEN;
  await d.read(); // starts the second lookup, which hangs
  d.answer = ok(STATE);
  assert.equal((await d.read()).cpu, 34);
  assert.equal(d.folders, 2);
});

test('an answer that never ends: closed past 64 KB, during a read and between two', async () => {
  const d = daemon(() => 'x'.repeat(65536)), more = () => d.connections.at(-1).emit('data', 'x');
  const read = d.read();
  while (!d.connections[0]?.asked.length) await settle();
  await settle();
  assert.equal(d.connections[0].destroyed, false, '64 KB are allowed');
  more();
  assert.equal(await read, null);
  assert.equal(d.connections[0].destroyed, true);
  assert.deepEqual(d.logs, ['load not read: answer too long']);
  d.answer = ok(STATE);
  assert.equal((await d.read()).cpu, 34);
  d.connections[1].emit('data', 'x'.repeat(65536)); more();
  assert.equal(d.connections[1].destroyed, true);
  assert.equal((await d.read()).cpu, 34);
  assert.deepEqual([d.connections.length, d.logs.length], [3, 1]);
});

test('nothing of an answer or an error is logged', async () => {
  for (const answer of [() => 'acme secret\n', ok('acme secret'), ok(null), ok({ enabled: 'acme secret' }), refused('acme secret'), () => 'null\n']) {
    const d = daemon(answer);
    assert.equal(await d.read(), null);
    assert.equal(d.logs.length, 1);
    assert.doesNotMatch(d.logs[0], /acme|secret/);
  }
  const d = daemon();
  d.folder = async () => { throw new Error('/home/acme'); };
  assert.equal(await d.read(), null);
  assert.deepEqual([d.logs, d.connections.length], [['load not read: socket: failed'], 0]);
});

test('over a real socket at the path in tower.sock.path, in two pieces', async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'wt-')), sock = path.join(dir, 'x.sock'), sockets = [];
  const server = net.createServer((c) => {
    sockets.push(c);
    c.on('data', (d) => { const line = JSON.stringify({ id: JSON.parse(d).id, status: 'ok', result: STATE }) + '\n'; c.write(line.slice(0, 40)); setImmediate(() => c.write(line.slice(40))); });
  });
  const connect = (p) => { const c = net.connect(p); t.after(() => c.destroy()); return c; };
  t.after(() => { sockets.forEach((c) => c.destroy()); server.close(); fs.rmSync(dir, { recursive: true }); });
  await new Promise((up) => server.listen(sock, up));
  fs.writeFileSync(path.join(dir, 'tower.sock.path'), sock);
  for (let i = 0; i < 2; i++) assert.equal((await readLoad(connect, async () => dir)).ram, 64);
  assert.equal(sockets.length, 1);
});

test('the workspace is the folder of the database the app opened', async () => {
  const calls = [], run = (out) => async (cmd, args) => { calls.push([cmd, ...args]); if (out instanceof Error) throw out; return out; };
  assert.equal(await data.workspace(run('/nowhere/acme/watchtower.db\n')), '/nowhere/acme');
  assert.deepEqual(calls, [['/usr/bin/defaults', 'read', 'com.watchtower.desktop', 'streamDeck.workbenchDatabase']]);
  await assert.rejects(data.workspace(run(Object.assign(new Error('acme'), { code: 1 }))), { message: 'no workspace' });
});

const LOAD = { cpu: 34, ram: 64, ssd: 78, pressure: 'normal' };
const keys = (load) => { const s = screen(); s.load = load; return s.keys().slice(27, 30); };

test('three rings with their names; a press opens the load on the Mac', () => {
  const [cpu, ram, ssd] = keys(LOAD);
  assert.deepEqual([cpu, ram, ssd].map(said), ['34% CPU', '64% RAM', '78% SSD']);
  for (const k of [cpu, ram, ssd]) assert.deepEqual(k, { image: k.image, go: { type: 'mac_load' } });
});

test('the colours: CPU and SSD by the number, RAM by the memory pressure', () => {
  const colour = (load, i) => keys({ ...LOAD, ...load })[i].image.match(/<path[^>]* stroke="(#\w+)"/)?.[1];
  for (const [at, name] of [[0, 'cpu'], [2, 'ssd']]) for (const [n, want] of [[69, GREEN], [78, ORANGE], [90, RED]]) assert.equal(colour({ [name]: n }, at), want, `${name} ${n}`);
  for (const [ram, pressure, want] of [
    [92, 'normal', GREEN], [92, 'critical', RED], [30, 'warning', ORANGE], [30, 'critical', RED], [92, undefined, GREY], [92, 'acme', GREY], [92, 'constructor', GREY]
  ]) assert.equal(colour({ ram, pressure }, 1), want, `${ram} ${pressure}`);
  assert.match(keys({ ...LOAD, ram: 100, pressure: 'normal' })[1].image, new RegExp(`<circle[^>]*stroke="${GREEN}"`), 'a full ring too');
  assert.equal(said(keys({ ...LOAD, pressure: undefined })[1]), '64% RAM', 'the number stays');
});

test('off: dark keys without a press; no answer: dashes, and a press still works', () => {
  assert.deepEqual(screen().keys().slice(27, 30), [EMPTY, EMPTY, EMPTY], 'before the first read');
  assert.deepEqual(keys('off'), [EMPTY, EMPTY, EMPTY]);
  for (const none of [null, { cpu: null, ram: null, ssd: null, pressure: undefined }]) {
    const [cpu, ram, ssd] = keys(none);
    assert.deepEqual([cpu, ram, ssd].map(said), ['– CPU', '– RAM', '– SSD']);
    assert.deepEqual(cpu.go, { type: 'mac_load' });
  }
  assert.deepEqual(keys({ ...LOAD, ram: null }).map(said), ['34% CPU', '– RAM', '78% SSD'], 'one number alone');
  assert.equal(keys(LOAD)[0].image, D.plan('CPU', 34));
});
