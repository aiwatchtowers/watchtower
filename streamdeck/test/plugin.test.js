// plugin.js itself, run with a fake socket, fake timers and fake data: which action a press takes,
// how often it polls, and that it ends the Keychain read when it stops.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const { BIN, FIXTURE, fakeSpawn, settle, ask, review, request, snapshot } = require('./support.js');

async function start(first) {
  const { spawn, children } = fakeSpawn(), clock = { ms: 1700000000000 };
  const p = { children, clock, sent: [], shown: [], posted: [], watches: [], requests: [], timers: [], exits: [], data: first, postError: null };
  const { KeyReader } = require(path.join(BIN, 'key.js')), { Answerer } = require(path.join(BIN, 'answer.js'));
  const fakes = {
    './screen.js': require(path.join(BIN, 'screen.js')),
    './key.js': { KeyReader: class extends KeyReader { constructor(o) { super({ ...o, spawn }); } } },
    './answer.js': { Answerer: class extends Answerer { constructor(o) { super({ ...o, now: () => clock.ms }); p.answers = this; } } },
    './data.js': {
      snapshot: async (watch, _run, requests) => { p.watches.push(watch); p.requests.push(requests); if (p.data instanceof Error) throw p.data; return p.data; },
      week: async () => 62, show: async (go) => { p.shown.push(go); },
      post: async (json) => { p.posted.push(JSON.parse(json)); if (p.postError) throw p.postError; }
    }
  };
  const handlers = {};
  const process = {
    argv: ['node', 'plugin.js', '-port', '1', '-pluginUUID', 'u', '-registerEvent', 'register'],
    on: (event, f) => { handlers[event] = f; },
    exit: (code) => { p.exits.push(code); handlers.exit?.(code); }
  };
  let ws;
  class WebSocket { constructor() { ws = this; this.readyState = 1; } send(m) { p.sent.push(JSON.parse(m)); } }
  const setTimeout = (f, ms) => { const t = { f, ms, at: clock.ms + ms }; p.timers.push(t); return t; };
  const clearTimeout = (t) => { p.timers = p.timers.filter((x) => x !== t); };
  const setInterval = (f, ms) => { p.frame = f; p.frameMs = ms; };
  new Function('require', 'process', 'WebSocket', 'setTimeout', 'clearTimeout', 'setInterval', fs.readFileSync(path.join(BIN, 'plugin.js'), 'utf8'))(
    (name) => fakes[name], process, WebSocket, setTimeout, clearTimeout, setInterval);
  p.press = async (key) => { ws.onmessage({ data: JSON.stringify({ event: 'keyDown', context: 'c' + key }) }); await settle(); };
  p.appear = (key) => ws.onmessage({ data: JSON.stringify({ event: 'willAppear', context: 'c' + key, payload: { coordinates: { row: key >> 3, column: key % 8 } } }) });
  p.pollTimer = () => p.timers.find((t) => t.ms !== 60000);
  p.poll = async () => { const t = p.pollTimer(); clearTimeout(t); t.f(); await settle(); };
  // Time passes: a frame every 250 ms, and every timer the plugin set when it is due.
  p.pass = async (ms) => {
    for (let end = clock.ms + ms; clock.ms < end;) {
      clock.ms += p.frameMs; p.frame();
      for (const t of p.timers.filter((x) => x.at <= clock.ms)) { clearTimeout(t); t.f(); await settle(); }
    }
  };
  p.image = (key) => decodeURIComponent(p.sent.findLast((m) => m.event === 'setImage' && m.context === 'c' + key).payload.image);
  p.logs = () => p.sent.filter((m) => m.event === 'logMessage').map((m) => m.payload.message);
  p.close = () => ws.onclose(); p.signal = () => handlers.SIGTERM();
  ws.onopen();
  await settle();
  for (let i = 0; i < 32; i++) p.appear(i);
  p.frame();
  return p;
}
const TWO = [ask(1, { title: 'First' }), ask(2, { title: 'Second', session: 2 })];
// The ask is open on the deck and the key is in memory.
async function ready() {
  const p = await start(snapshot());
  await p.press(0); await p.press(8);
  p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  p.frame();
  return p;
}

test('a press acts on the item the key shows, not on a newer order', async () => {
  const p = await start(snapshot({ wait: TWO }));
  assert.match(p.image(0), />First</);
  p.data = snapshot({ wait: [...TWO].reverse() });
  await p.poll(); // read, but not drawn yet
  await p.press(0);
  assert.equal(p.shown[0].askId, '1');
  assert.match(p.image(23), />Back</);
});

test('once the new order is drawn, a press acts on it', async () => {
  const p = await start(snapshot({ wait: TWO }));
  p.data = snapshot({ wait: [...TWO].reverse() });
  await p.poll();
  p.frame();
  assert.match(p.image(0), />Second</);
  await p.press(0);
  assert.equal(p.shown[0].askId, '2');
});

test('two asks with the same picture: the press acts on the one drawn last', async () => {
  const same = [ask(1), ask(2)], p = await start(snapshot({ wait: same }));
  const pictures = () => p.sent.filter((m) => m.event === 'setImage').length, before = pictures();
  p.data = snapshot({ wait: [...same].reverse() });
  await p.poll();
  p.frame();
  assert.equal(pictures(), before, 'the keys look the same, so nothing was sent');
  await p.press(0);
  assert.equal(p.shown[0].askId, '2');
});

test('after the dialog closes, no option answers before it is drawn live', async () => {
  const p = await start(snapshot());
  await p.press(0); await p.press(8);
  p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  assert.match(p.image(8), />Allow</);
  await p.press(8); await p.press(16);
  assert.deepEqual(p.posted, []);
  p.frame();
  await p.press(16);
  assert.deepEqual(p.posted.map((m) => m.option), [1]);
});

test('after Not sent, no option answers before it is drawn live', async () => {
  const p = await ready();
  await p.press(8);
  p.clock.ms += 8000; p.frame();
  assert.match(p.image(8), />Not</);
  p.clock.ms += 2000;
  // The state may end without a frame: here the next one has not come yet.
  p.answers.tick();
  await p.press(8); await p.press(16);
  assert.equal(p.posted.length, 1);
  p.frame();
  await p.press(16);
  assert.deepEqual(p.posted.map((m) => m.option), [0, 1]);
});

test('a press between the lock and the next frame does nothing', async () => {
  const p = await ready();
  p.data = { locked: true };
  await p.poll();
  const shown = p.shown.length;
  await p.press(8); await p.press(31);
  assert.deepEqual(p.posted, []);
  assert.equal(p.shown.length, shown, 'nor does it open the Mac');
  const cold = await start(snapshot());
  await cold.press(0);
  cold.data = { locked: true };
  await cold.poll();
  await cold.press(8);
  assert.equal(cold.children.length, 0, 'no dialog on a locked Mac');
});

test('a key with no picture yet does nothing', async () => {
  const p = await start(snapshot());
  p.appear(0);
  await p.press(0);
  assert.deepEqual(p.shown, []);
});

test('sending polls every 500 ms at once, and watches the ask', async () => {
  const p = await ready();
  assert.equal(p.pollTimer().ms, 2000);
  await p.press(8);
  assert.equal(p.posted.length, 1);
  assert.match(p.image(8), />Sending</);
  const fast = p.pollTimer();
  assert.equal(fast.ms, 500);
  await p.press(16); // a dimmed option: no second message, and the poll is not put off
  assert.equal(p.posted.length, 1);
  assert.equal(p.pollTimer(), fast);
  await p.poll();
  assert.deepEqual(p.watches.at(-1), [1]);
  assert.equal(p.pollTimer().ms, 500);
  p.data = snapshot({ wait: [], watched: new Map([[1, { status: 'answered', labels: ['In the database'] }]]) });
  await p.poll();
  assert.equal(p.pollTimer().ms, 2000);
  p.frame();
  assert.match(p.image(8), />Sent</);
  assert.equal(p.timers.filter((t) => t.ms !== 60000).length, 1, 'one poll loop');
});

test('a write that lands during Not sent is shown, by the polls of the plugin itself', async () => {
  for (const [item, word] of [[ask(), 'Sent'], [review(), 'Approved']]) {
    const p = await start(snapshot({ wait: [item] }));
    await p.press(0); await p.press(8);
    p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
    p.frame();
    await p.press(8);
    await p.pass(8000);
    assert.match(p.image(8), />Not</);
    await p.pass(1000);
    p.data = snapshot({ wait: [], watched: new Map([[1, { status: 'answered', labels: ['In the database'], verdict: 'approved' }]]) });
    await p.pass(750);
    assert.match(p.image(8), new RegExp(`>${word}<`));
    await p.pass(2000);
    assert.match(p.image(24), />Mac</);
    assert.equal(p.pollTimer().ms, 2000);
  }
});

test('after Not sent is over the poll is slow again', async () => {
  const p = await ready();
  await p.press(8);
  await p.pass(8000);
  assert.equal(p.pollTimer().ms, 500);
  await p.pass(2500);
  assert.equal(p.pollTimer().ms, 2000);
  assert.equal(p.timers.filter((t) => t.ms !== 60000).length, 1, 'one poll loop');
});

test('a failed read during sending is not a closed ask', async () => {
  const p = await ready();
  await p.press(8);
  p.data = new Error('no CLI');
  await p.poll();
  assert.equal(p.pollTimer().ms, 500);
  p.data = snapshot();
  await p.poll();
  p.frame();
  assert.match(p.image(8), />Sending</);
});

test('a message that could not be posted is logged with the reason and the ask id only', async () => {
  const p = await ready();
  p.postError = new Error('Watchtower is not running');
  await p.press(8);
  p.frame();
  assert.match(p.image(8), />Not</);
  assert.deepEqual(p.logs(), ['ask 1 not sent: Watchtower is not running']);
});

test('the plugin stops during a key read: security is ended', async () => {
  for (const how of ['close', 'signal']) {
    const p = await start(snapshot());
    await p.press(0); await p.press(8);
    assert.equal(p.children.length, 1);
    assert.equal(p.children[0].killed, false);
    p[how]();
    assert.equal(p.children[0].killed, true, how);
    assert.deepEqual(p.exits, [0]);
  }
});

test('Approve from the press to Approved', async () => {
  const p = await start(snapshot({ wait: [review()] }));
  await p.press(0);
  assert.equal(p.shown[0].askId, '1');
  await p.press(8);
  assert.match(p.image(8), />Allow</);
  p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  await p.press(8);
  assert.deepEqual(p.posted, [], 'not before it is drawn live');
  p.frame();
  await p.press(8);
  assert.deepEqual(p.posted.map((m) => [m.v, m.ask, m.verdict]), [[2, 1, 'approved']]);
  assert.match(p.image(8), />Sending</);
  assert.equal(p.pollTimer().ms, 500);
  await p.poll();
  assert.deepEqual(p.watches.at(-1), [1]);
  p.data = snapshot({ wait: [], watched: new Map([[1, { status: 'answered', labels: [], verdict: 'approved' }]]) });
  await p.poll();
  p.frame();
  assert.match(p.image(8), />Approved</);
  assert.equal(p.pollTimer().ms, 2000);
  p.clock.ms += 2000; p.frame();
  assert.match(p.image(24), />Mac</);
});

test('an approval that could not be posted is logged without the title', async () => {
  const p = await start(snapshot({ wait: [review()] }));
  await p.press(0); await p.press(8);
  p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  p.frame();
  p.postError = new Error('Watchtower is not running');
  await p.press(8);
  p.frame();
  assert.match(p.image(8), />Not</);
  assert.deepEqual(p.logs(), ['ask 1 not sent: Watchtower is not running']);
});

const pending = (id = 5, extra = {}) => snapshot({ wait: [request(id)], requests: new Map([[id, 'pending']]), requestError: '', answered: new Set(), ...extra });

test('Allow from the press to Allowed', async () => {
  const p = await start(pending());
  assert.deepEqual(p.requests, [[]]);
  await p.press(0);
  assert.deepEqual(p.shown, [{ type: 'project', projectId: '1', pane: 'terminal', subjectId: '1' }]);
  await p.poll();
  assert.deepEqual([p.watches.at(-1), p.requests.at(-1)], [[], [5]], 'the request on the screen is read');
  await p.press(24);
  assert.match(p.image(24), />Allow</);
  p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  await p.press(24);
  assert.deepEqual(p.posted, [], 'not before it is drawn live');
  p.frame();
  assert.equal(p.pollTimer().ms, 2000);
  await p.press(24);
  assert.deepEqual(p.posted.map((m) => [m.v, m.request, m.session, m.behavior]), [[3, 5, 1, 'allow']]);
  assert.match(p.image(24), />Sending</);
  assert.equal(p.pollTimer().ms, 500);
  assert.equal(p.pollTimer().at, p.clock.ms + 500, 'the next read is 500 ms away');
  const reads = p.requests.length;
  await p.pass(500);
  assert.equal(p.requests.length, reads + 1);
  await p.press(23); // Back: a press on its way is still read
  await p.poll();
  assert.deepEqual(p.requests.at(-1), [5]);
  p.data = snapshot({ wait: [], requests: new Map([[5, 'allowed']]) });
  await p.poll();
  assert.equal(p.pollTimer().ms, 2000);
  await p.poll();
  assert.deepEqual(p.requests.at(-1), []);
});

test('a failed read of the requests is logged once until it changes, and the rest goes on', async () => {
  const failed = (requestError) => snapshot({ wait: [{ key: 'p1', kind: 'hand', title: 'Export to CSV', bench: 1, session: 1 }], requests: null, requestError, answered: new Set() });
  const p = await start(failed('database is locked'));
  await p.poll();
  p.data = { locked: true };
  await p.poll();
  p.data = failed('database is locked');
  await p.poll();
  assert.deepEqual(p.logs(), ['requests not read: database is locked']);
  p.frame();
  assert.match(p.image(0), />Export</);
  p.data = failed('timed out');
  await p.poll(); await p.poll();
  p.data = pending();
  await p.poll();
  p.data = failed('timed out');
  await p.poll();
  assert.deepEqual(p.logs().slice(1), ['requests not read: timed out', 'requests not read: timed out']);
});

test('a decision that could not be posted is logged with the number of the request only', async () => {
  const p = await start(pending());
  await p.press(0); await p.press(26);
  p.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  p.frame();
  p.postError = new Error('Watchtower is not running');
  await p.press(26);
  p.frame();
  assert.match(p.image(26), />Not</);
  p.data = pending(5, { wait: [], requests: null, requestError: 'database is locked' });
  await p.poll();
  assert.deepEqual(p.logs(), ['request 5 not sent: Watchtower is not running', 'requests not read: database is locked']);
  assert.doesNotMatch(p.logs().join(), /Bash|git|export/i);
});
