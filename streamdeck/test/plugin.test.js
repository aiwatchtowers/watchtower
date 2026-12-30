// plugin.js itself, run with a fake socket, fake timers and fake data: which action a press takes,
// how often it polls, and that it ends a read of the key when it stops.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const { BIN, fakeConnect, keyLine, settle, ask, review, request, snapshot, auto } = require('./support.js');

const bare = (image) => image.replace('data:image/svg+xml;charset=utf8,', '');
async function start(first, load = 'off') {
  const { connect, sockets } = fakeConnect(), clock = { ms: 1700000000000 };
  const p = { sockets, trusted: false, clock, sent: [], shown: [], posted: [], watches: [], requests: [], timers: [], exits: [], limitReads: 0, helper: null, data: first, postError: null, showError: null, launchError: null, launched: 0, replies: [], load, loadReads: 0, limits: { claude: 22, codex: 11 }, lock: false, lockReads: 0 };
  const { KeyReader } = require(path.join(BIN, 'key.js')), { Answerer } = require(path.join(BIN, 'answer.js')), { Screen } = require(path.join(BIN, 'screen.js')), { Sleeper } = require(path.join(BIN, 'sleep.js'));
  const fakes = {
    './screen.js': { Screen: class extends Screen { constructor(a) { super(a, { now: () => clock.ms }); p.screen = this; } } },
    './key.js': { KeyReader: class extends KeyReader { constructor(o) { super({ ...o, path: '/fake/deck.sock', connect: (where) => {
      const s = connect(where);
      if (p.trusted) queueMicrotask(() => s.say(keyLine()));
      return s;
    } }); } } },
    './answer.js': { Answerer: class extends Answerer { constructor(o) { super({ ...o, now: () => clock.ms }); p.answers = this; } } },
    './sleep.js': {
      Sleeper: class extends Sleeper { constructor() { super({ now: () => clock.ms }); } },
      watch: ({ onLine, log }) => { p.helper = { onLine, log, stopped: false }; return { stop() { p.helper.stopped = true; } }; }
    },
    'node:net': {},
    './load.js': { readLoad: async (_connect, _workspace, log) => { p.loadReads++; return typeof p.load === 'function' ? p.load(log) : p.load; } },
    // `data`, `limits` and `lock`: the answer, the error, or a function that gives one.
    './data.js': {
      snapshot: async (watch, _run, requests, reply) => { p.watches.push(watch); p.requests.push(requests); p.replies.push(reply); if (typeof p.data === 'function') return p.data(watch, requests, reply); if (p.data instanceof Error) throw p.data; return p.data; },
      limits: async () => { p.limitReads++; if (typeof p.limits === 'function') return p.limits(); if (p.limits instanceof Error) throw p.limits; return p.limits; },
      isLocked: async () => { p.lockReads++; if (typeof p.lock === 'function') return p.lock(); if (p.lock instanceof Error) throw p.lock; return p.lock; },
      show: async (go) => { p.shown.push(go); await p.hold?.(go); if (p.showError) throw p.showError; },
      launch: async () => { p.launched++; if (p.launchError) throw p.launchError; },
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
  p.keyEvent = async (event, key) => { ws.onmessage({ data: JSON.stringify({ event, context: 'c' + key }) }); await settle(); };
  // What the helper printed, and a message of the Stream Deck app.
  p.line = async (line) => { p.helper?.onLine(line); await settle(); };
  p.event = async (event) => { ws.onmessage({ data: JSON.stringify({ event }) }); await settle(); };
  // The pictures the keys have now, and how many were sent.
  p.images = () => Array.from({ length: 32 }, (_, i) => bare(p.image(i)));
  p.count = () => p.sent.filter((m) => m.event === 'setImage').length;
  p.pollTimer = () => p.timers.find((t) => t.ms !== 60000);
  p.poll = async () => { const t = p.pollTimer(); clearTimeout(t); t.f(); await settle(); };
  // Time passes: a frame every 250 ms, and every timer the plugin set when it is due.
  p.pass = async (ms) => {
    for (let end = clock.ms + ms; clock.ms < end;) {
      clock.ms += p.frameMs; p.frame();
      for (const t of p.timers.filter((x) => x.at <= clock.ms)) { clearTimeout(t); t.f(); await settle(); }
    }
  };
  // The app's answer to the last read of the key: the whole line, nothing at all, or a part of the line.
  p.give = async () => { sockets.at(-1).say(keyLine()); await settle(); };
  p.refuse = async () => { sockets.at(-1).emit('end'); await settle(); };
  p.cut = async () => { sockets.at(-1).say(keyLine().slice(0, 60)); sockets.at(-1).emit('end'); await settle(); };
  p.image = (key) => decodeURIComponent(p.sent.findLast((m) => m.event === 'setImage' && m.context === 'c' + key).payload.image);
  p.logs = () => p.sent.filter((m) => m.event === 'logMessage').map((m) => m.payload.message);
  p.alerts = () => p.sent.filter((m) => m.event === 'showAlert').map((m) => m.context);
  p.close = () => ws.onclose(); p.signal = () => handlers.SIGTERM();
  ws.onopen();
  await settle();
  for (let i = 0; i < 32; i++) p.appear(i);
  p.frame();
  return p;
}
const TWO = [ask(1, { title: 'First' }), ask(2, { title: 'Second', session: 2 })];
// The ask is open on the deck, and the app gives its key at each press.
async function ready() {
  const p = await start(snapshot());
  p.trusted = true;
  await p.press(0);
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

test('after See Mac, no option answers before it is drawn live', async () => {
  const p = await start(snapshot());
  await p.press(0); await p.press(8);
  await p.refuse(); p.frame();
  assert.match(p.image(8), />See Mac</);
  p.trusted = true;
  p.clock.ms += 2000;
  p.answers.tick(); // the next frame has not come yet
  await p.press(8); await p.press(16);
  assert.deepEqual([p.posted, p.sockets.length], [[], 1]);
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
  assert.equal(cold.sockets.length, 0, 'no read of the key on a locked Mac');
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
    p.trusted = true;
    await p.press(0); await p.press(8);
    await p.pass(8000);
    assert.match(p.image(8), />Not</);
    await p.pass(1000);
    p.data = snapshot({ wait: [], watched: new Map([[1, { status: 'answered', labels: ['In the database'], verdict: 'approved' }]]) });
    await p.pass(750);
    assert.match(p.image(8), new RegExp(`>${word}<`));
    await p.pass(2000);
    assert.match(p.image(25), />Benches</);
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

test('the plugin stops during a key read: its socket is closed', async () => {
  for (const how of ['close', 'signal']) {
    const p = await start(snapshot());
    await p.press(0); await p.press(8);
    assert.equal(p.sockets.length, 1);
    assert.equal(p.sockets[0].destroyed, false);
    p[how]();
    assert.equal(p.sockets[0].destroyed, true, how);
    assert.deepEqual(p.exits, [0]);
  }
});

// What a press on an option, Approve, Allow and an automation does when the app does not give the key.
const KEYLESS = [['an option', () => snapshot(), 0, 8], ['Approve', () => snapshot({ wait: [review()] }), 0, 8], ['Allow', () => pending(), 0, 24], ['an automation', () => snapshot({ automations: [auto(7, 1, 'Nightly check')] }), null, 16]];
async function keyless([, data, item, key]) {
  const p = await start(data());
  if (item !== null) await p.press(item);
  p.shown.length = 0;
  await p.press(key);
  assert.equal(p.sockets.length, 1);
  return p;
}

test('the app refuses the key: See Mac, and the app comes forward without being started', async () => {
  for (const row of KEYLESS) {
    const p = await keyless(row), key = row[3];
    await p.refuse(); p.frame();
    assert.match(p.image(key), />See Mac</, row[0]);
    assert.deepEqual([p.shown, p.launched, p.posted, p.logs()], [[{}], 0, [], ['key refused']], row[0]);
    await p.pass(2000);
    assert.doesNotMatch(p.image(key), />See Mac</, row[0]);
    assert.equal(p.shown.length, 1, row[0]);
  }
});

test('the app refuses the key and quits: it is not started', async () => {
  const p = await keyless(KEYLESS[0]);
  p.showError = CLOSED;
  await p.refuse();
  assert.deepEqual([p.shown, p.launched, p.alerts()], [[{}], 0, []]);
  assert.deepEqual(p.logs(), ['key refused', 'show failed: Watchtower is not running']);
});

test('a cut line of the key: Not sent, and nothing is started or brought forward', async () => {
  for (const row of KEYLESS) {
    const p = await keyless(row), key = row[3];
    await p.cut(); p.frame();
    assert.match(p.image(key), />Not</, row[0]);
    assert.deepEqual([p.shown, p.launched, p.posted, p.logs()], [[], 0, [], ['key not read: cut off']], row[0]);
  }
});

test('the Mac falls asleep or No data comes up while the key is read: nothing is sent, started or brought forward', async () => {
  const ways = { sleep: (p) => p.line('sleep'), 'No data': (p) => { p.data = new Error('no CLI'); return p.poll(); } };
  for (const [way, leave] of Object.entries(ways)) for (const row of KEYLESS) for (const how of ['give', 'refuse']) {
    const p = await keyless(row), what = [way, row[0], how].join(', ');
    await leave(p);
    const images = p.images();
    await p[how](); p.frame();
    assert.deepEqual([p.posted, p.shown, p.launched, p.images()], [[], [], 0, images], what);
  }
});

test('No data comes up after the message was sent: its result is still shown', async () => {
  const p = await keyless(KEYLESS[1]);
  await p.give();
  assert.equal(p.posted.length, 1);
  p.data = new Error('no CLI'); await p.poll();
  p.data = snapshot({ wait: [review()] }); await p.poll();
  p.frame();
  assert.match(p.image(8), />Sending</);
});

test('Approve from the press to Approved', async () => {
  const p = await start(snapshot({ wait: [review()] }));
  await p.press(0);
  assert.equal(p.shown[0].askId, '1');
  await p.press(8);
  assert.match(p.image(8), />Sending</);
  assert.deepEqual(p.posted, [], 'not before the key came');
  await p.press(8);
  assert.equal(p.sockets.length, 1, 'a second press meanwhile does nothing');
  await p.give();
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
  assert.match(p.image(25), />Benches</);
});

test('an approval that could not be posted is logged without the title', async () => {
  const p = await start(snapshot({ wait: [review()] }));
  p.trusted = true;
  p.postError = new Error('Watchtower is not running');
  await p.press(0); await p.press(8);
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
  assert.match(p.image(24), />Sending</);
  assert.deepEqual(p.posted, [], 'not before the key came');
  await p.press(24);
  assert.equal(p.sockets.length, 1, 'a second press meanwhile does nothing');
  await p.give();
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
  p.trusted = true;
  p.postError = new Error('Watchtower is not running');
  await p.press(0); await p.press(26);
  p.frame();
  assert.match(p.image(26), />Not</);
  p.data = pending(5, { wait: [], requests: null, requestError: 'database is locked' });
  await p.poll();
  assert.deepEqual(p.logs(), ['request 5 not sent: Watchtower is not running', 'requests not read: database is locked']);
  assert.doesNotMatch(p.logs().join(), /Bash|git|export/i);
});

const CLOSED = new Error('Watchtower is not running');
const TWO_BENCHES = (extra) => snapshot({ benches: [{ id: 1, name: 'acme' }, { id: 2, name: 'website' }], ...extra });

test('the logo brings the app to the front, and starts it when it does not run', async () => {
  const p = await start(snapshot());
  await p.press(24);
  assert.deepEqual([p.shown, p.launched], [[{}], 0]);
  p.showError = CLOSED;
  await p.press(24);
  assert.deepEqual([p.launched, p.alerts(), p.logs()], [1, [], []]);
  p.launchError = new Error('open failed');
  await p.press(24);
  assert.deepEqual([p.launched, p.alerts(), p.logs()], [2, ['c24'], ['launch failed: open failed']]);
  p.showError = new Error('osascript failed'); // the app runs
  await p.press(24);
  assert.deepEqual([p.launched, p.alerts(), p.logs().at(-1)], [2, ['c24', 'c24'], 'show failed: osascript failed']);
});

test('no other key starts the app', async () => {
  const p = await start(snapshot());
  p.showError = CLOSED;
  await p.press(31);
  assert.deepEqual([p.launched, p.alerts()], [0, ['c31']]);
});

test('a chosen workbench without the app: the deck switches alone and the key shows the alert', async () => {
  const p = await start(TWO_BENCHES({ wait: [ask(1), ask(2, { bench: 2, title: 'There' })] }));
  await p.press(25);
  assert.deepEqual(p.shown, [], 'the picker does not change the Mac');
  p.showError = CLOSED;
  await p.press(1);
  assert.deepEqual(p.shown, [{ type: 'project', projectId: '2', pane: 'board' }]);
  assert.match(p.image(0), />There</);
  assert.deepEqual([p.alerts(), p.logs(), p.launched], [['c1'], ['show failed: Watchtower is not running'], 0]);
  await p.poll();
  p.frame();
  assert.match(p.image(0), />There</, 'the next poll does not undo it');
});

test('a plugin restart: the published workbench, and no open screen', async () => {
  const data = TWO_BENCHES({ published: '2:9' }), p = await start(data);
  await p.press(25); await p.press(0);
  assert.equal(p.screen.bench, 1);
  const again = await start(data);
  assert.deepEqual([again.screen.bench, again.screen.view, again.screen.open], [2, 'bench', null]);
});

test('only changed keys are sent', async () => {
  const p = await start(TWO_BENCHES()), count = () => p.sent.filter((m) => m.event === 'setImage').length;
  const before = count();
  p.frame();
  await p.poll();
  p.frame();
  assert.equal(count(), before);
  await p.press(25);
  // The first two keys (an ask and nothing) become workbenches, Benches is lit, and Others counts everywhere.
  assert.deepEqual(p.sent.filter((m) => m.event === 'setImage').slice(before).map((m) => m.context), ['c0', 'c1', 'c25', 'c26']);
});

test('the poll is fast while the screen is unsettled, also after a press', async () => {
  const p = await start(snapshot());
  let unsettled = false;
  Object.defineProperty(p.screen, 'unsettled', { get: () => unsettled });
  await p.poll();
  assert.equal(p.pollTimer().ms, 2000);
  unsettled = true;
  await p.press(25);
  assert.equal(p.pollTimer().ms, 500);
  await p.poll();
  assert.equal(p.pollTimer().ms, 500);
  unsettled = false;
  await p.poll();
  assert.equal(p.pollTimer().ms, 2000);
});

test('what the screen wants reaches the read', async () => {
  const p = await start(snapshot());
  assert.deepEqual(p.replies, [false]);
  p.screen.wants = () => ({ watch: [3], requests: [4], reply: true });
  await p.poll();
  assert.deepEqual([p.watches.at(-1), p.requests.at(-1), p.replies.at(-1)], [[3], [4], true]);
});

test('what a press returns is shown on the Mac', async () => {
  const p = await start(snapshot());
  let go = { type: 'project', projectId: '1', pane: 'board' };
  p.screen.keys = () => Array.from({ length: 32 }, () => ({ image: '<svg></svg>', act: () => go }));
  p.frame();
  await p.press(5);
  assert.deepEqual(p.shown, [go]);
  go = undefined;
  await p.press(5);
  assert.equal(p.shown.length, 1);
});

test('a failed post is named by its id', async () => {
  const p = await start(snapshot());
  p.postError = CLOSED;
  for (const id of [1, 'r7', 'm7']) await assert.rejects(p.answers.post('{}', id));
  assert.deepEqual(p.logs(), ['ask 1', 'request 7', 'automation 7'].map((x) => x + ' not sent: Watchtower is not running'));
});

test('a failed read of the automations is logged once until it changes', async () => {
  const failed = (automationError) => snapshot({ automations: null, automationError });
  const p = await start(failed('database is locked'));
  await p.poll();
  p.data = { locked: true };
  await p.poll();
  p.data = failed('database is locked');
  await p.poll();
  assert.deepEqual(p.logs(), ['automations not read: database is locked']);
  p.data = snapshot();
  await p.poll();
  p.data = failed('database is locked');
  await p.poll();
  assert.equal(p.logs().length, 2);
});

test('the limits are read every minute; a failure drops both numbers and is logged', async () => {
  const p = await start(snapshot());
  assert.match(p.image(30), />22%</); assert.match(p.image(31), />11%</);
  p.limits = new Error('no CLI');
  await p.pass(60250);
  assert.match(p.image(30), />–</); assert.match(p.image(31), />–</);
  assert.deepEqual(p.logs(), ['limits failed: no CLI']);
  p.limits = { claude: 7, codex: null };
  await p.pass(60250);
  assert.match(p.image(30), />7%</); assert.match(p.image(31), />–</);
});

test('a failed read keeps the logo and the limits alive', async () => {
  const p = await start(snapshot());
  p.data = new Error('no CLI');
  await p.poll();
  p.frame();
  await p.press(24); await p.press(30); await p.press(25);
  assert.deepEqual(p.shown, [{}, { type: 'plan_usage' }]);
  assert.match(p.image(11), />No</);
});

test('two fast picks: the Mac gets the second one last, also when the first is slow or fails', async () => {
  for (const fails of [false, true]) {
    const p = await start(TWO_BENCHES()), done = [];
    let release;
    p.hold = (go) => new Promise((ok, no) => { release = () => { if (fails && !done.length) no(new Error('osascript failed')); else ok(); done.push(go.projectId); }; });
    await p.press(25); await p.press(0);
    await p.press(25); await p.press(1);
    assert.deepEqual(p.shown.map((g) => g.projectId), ['1'], 'the second waits for the first');
    release(); await settle();
    assert.deepEqual(p.shown.map((g) => g.projectId), ['1', '2']);
    release(); await settle();
    assert.deepEqual(done, ['1', '2']);
    assert.equal(p.screen.bench, 2);
    assert.deepEqual([p.alerts(), p.logs()], fails ? [['c0'], ['show failed: osascript failed']] : [[], []]);
  }
});

test('the Mac opened a workbench, and the owner chose another before the poll: the choice stays', async () => {
  const p = await start(TWO_BENCHES());
  p.data = TWO_BENCHES({ published: `2:${p.clock.ms + 10}` });
  p.clock.ms += 20;
  await p.press(25); await p.press(0);
  await p.poll();
  assert.equal(p.screen.bench, 1);
});

// The three below press right after a poll, before the next frame.
test('a workbench deleted by a read cannot be chosen', async () => {
  const p = await start(TWO_BENCHES());
  await p.press(25);
  p.data = snapshot();
  await p.poll();
  const t = p.screen.t;
  await p.press(1);
  assert.deepEqual([p.shown, p.screen.bench, p.screen.view], [[], 1, 'picker']);
  assert.equal(p.screen.t, t, 'the animations did not move');
});

test('a card that a read closes is redrawn at once, and its keys are dead', async () => {
  const p = await ready();
  p.data = snapshot({ wait: [] });
  await p.poll();
  assert.doesNotMatch(p.image(8), />In the</);
  await p.press(8);
  assert.deepEqual(p.posted, []);
  // An agent that no longer waits, with its request still stored as pending.
  const q = await start(pending());
  q.trusted = true;
  await q.press(0);
  q.frame();
  assert.match(q.image(24), />Allow</);
  q.data = pending(5, { wait: [] });
  await q.poll();
  assert.doesNotMatch(q.image(24), />Allow</);
  await q.press(24);
  assert.deepEqual(q.posted, []);
});

test('keys of the workbench the Mac left do nothing in the new one', async () => {
  const sessions = Array.from({ length: 30 }, (_, i) => ({ id: i + 1, bench: 1, title: 's' + i, tone: 'grey', face: 'stopped', live: true }));
  const wait = [1, 2].flatMap((bench) => Array.from({ length: 17 }, (_, i) => ask(bench * 100 + i, { bench })));
  const opened = async (...keys) => {
    const p = await start(TWO_BENCHES({ sessions, wait }));
    for (const k of keys) await p.press(k);
    p.data = TWO_BENCHES({ sessions, wait, published: `2:${p.clock.ms + 1}` });
    await p.poll();
    return p;
  };
  // Both rows have three pages. The old More, on the second page, led to the third.
  const row = await opened(7);
  await row.press(7);
  assert.deepEqual([row.screen.bench, row.screen.page], [2, 1], 'the new More leads to the second page');
  const all = await opened(15);
  await all.press(22); await all.press(23);
  assert.deepEqual([all.screen.bench, all.screen.view, all.screen.sessionPage], [2, 'bench', 0]);
  assert.doesNotMatch(all.image(23), />Back</);
  assert.doesNotMatch((await opened()).image(15), />all</);
});

test('after a failed read no key of the last screen works', async () => {
  const p = await start(TWO_BENCHES());
  await p.press(25);
  p.data = new Error('no CLI');
  await p.poll();
  await p.press(1);
  assert.deepEqual([p.shown, p.screen.bench], [[], 1]);
  assert.match(p.image(11), />No</);
});

// The locked and the sleeping Mac.
const { frame, STILL, BLACK } = require(path.join(BIN, 'saver.js')), data = require(path.join(BIN, 'data.js')), { execError } = require('./support.js');
const LOCKED = { locked: true }, ALL_BLACK = Array(32).fill(BLACK), MINUTE = 60e3;
// A read the test ends itself: `ok(snapshot)` or `no(error)`.
const held = () => { const h = {}; h.promise = new Promise((ok, no) => Object.assign(h, { ok, no })); return h; };
// Every picture the plugin sent, as text.
const sentImages = (p, from = 0) => p.sent.filter((m) => m.event === 'setImage').slice(from).map((m) => bare(decodeURIComponent(m.payload.image)));
const IOREG = '/usr/sbin/ioreg';
const lockError = () => execError(IOREG, [], 1, 'no registry');

test('locked from the first poll: the animation from frame 0, no text, no press, and only ioreg runs', async () => {
  const commands = [], run = async (cmd) => { commands.push(cmd); return '"IOConsoleLocked" = Yes'; };
  const p = await start((watch, requests, reply) => data.snapshot(watch, run, requests, reply));
  assert.deepEqual(p.images(), frame(0));
  for (let i = 1; i < 90; i++) { p.frame(); assert.deepEqual(p.images(), frame(i), `frame ${i}`); }
  const count = p.count();
  for (let i = 0; i < 32; i++) await p.press(i);
  await p.pass(5000);
  assert.deepEqual([p.shown, p.posted, p.sockets, p.launched, p.limitReads], [[], [], [], 0, 0]);
  assert.ok(p.count() > count, 'the animation goes on');
  for (const image of sentImages(p)) assert.ok(!image.includes('<text'));
  assert.deepEqual([...new Set(commands)], [IOREG]);
});

test('a second lock starts the animation at frame 0', async () => {
  const p = await start(LOCKED);
  await p.pass(5000);
  p.data = snapshot();
  await p.poll(); p.frame();
  assert.match(p.image(25), />Benches</);
  p.data = LOCKED;
  await p.poll();
  assert.deepEqual(p.images(), frame(0), 'at once, not at the next frame');
  p.frame(); p.frame();
  assert.deepEqual(p.images(), frame(1));
});

test('black after 30 minutes: one send, and the unlock gives the workbench back', async () => {
  const p = await start(snapshot());
  const before = p.images();
  p.data = LOCKED;
  await p.poll();
  await p.pass(30 * MINUTE - 1000);
  assert.notDeepEqual(p.images(), ALL_BLACK);
  await p.pass(1000);
  assert.deepEqual(p.images(), ALL_BLACK);
  const count = p.count();
  await p.pass(10 * MINUTE);
  assert.equal(p.count(), count);
  p.data = snapshot();
  await p.poll(); p.frame();
  assert.deepEqual(p.images(), before);
  p.data = LOCKED;
  await p.poll();
  assert.deepEqual(p.images(), frame(0));
});

test('limits: none while locked, one read at the unlock, and the old numbers until it ends', async () => {
  const p = await start(snapshot());
  assert.equal(p.limitReads, 1);
  p.data = LOCKED;
  await p.poll();
  await p.pass(5 * MINUTE);
  assert.equal(p.limitReads, 1);
  const read = held();
  p.limits = () => read.promise;
  p.data = snapshot();
  await p.poll(); p.frame();
  assert.equal(p.limitReads, 2);
  assert.match(p.image(30), />22%</);
  read.ok({ claude: 7, codex: 8 }); await settle();
  p.frame();
  assert.match(p.image(30), />7%</);
  await p.pass(MINUTE - 250);
  assert.equal(p.limitReads, 2);
  await p.pass(250);
  assert.equal(p.limitReads, 3, 'one chain: a minute after the last');
});

test('a read of the limits that a lock or a sleep cut off changes no number', async () => {
  for (const cut of ['lock', 'sleep']) {
    const p = await start(snapshot()), read = held();
    p.limits = () => read.promise;
    await p.pass(MINUTE);
    assert.equal(p.limitReads, 2);
    if (cut === 'lock') { p.data = LOCKED; await p.poll(); } else await p.line('sleep');
    read.no(new Error('timed out')); await settle();
    const next = held();
    p.limits = () => next.promise;
    p.data = snapshot();
    if (cut === 'lock') await p.poll(); else await p.line('wake');
    p.frame();
    assert.match(p.image(30), />22%</, cut);
    assert.deepEqual([p.limitReads, p.logs()], [3, []]);
  }
});

test('a lock line only polls', async () => {
  const p = await start(snapshot()), before = p.images(), reads = () => p.watches.length;
  for (const line of ['lock', 'unlock']) {
    const n = reads();
    await p.line(line);
    p.frame();
    assert.equal(reads(), n + 1, line);
    assert.deepEqual(p.images(), before, 'the Mac is not locked');
  }
  assert.equal(p.timers.filter((t) => t.ms !== MINUTE).length, 1, 'one poll loop');
  const n = reads();
  for (const line of ['ready', '', 'locked', 'sleep now']) await p.line(line);
  assert.equal(reads(), n);
  assert.deepEqual(p.images(), before);
  p.data = LOCKED;
  await p.line('lock');
  assert.deepEqual(p.images(), frame(0));
});

test('a lock line during a slow poll reads the lock now, and the old answer is dropped', async () => {
  const p = await start(snapshot()), slow = held();
  p.data = () => slow.promise;
  await p.poll();
  p.data = LOCKED;
  await p.line('lock');
  assert.deepEqual(p.images(), frame(0));
  slow.ok(snapshot()); await settle();
  p.frame(); p.frame();
  assert.deepEqual(p.images(), frame(1));
  assert.equal(p.timers.filter((t) => t.ms !== MINUTE).length, 1, 'one poll loop');
});

test('any number of lock lines: one more read at a time, and the last line is answered', async () => {
  const p = await start(snapshot()), reads = [], n = p.watches.length;
  p.data = () => { const h = held(); reads.push(h); return h.promise; };
  for (let i = 0; i < 50; i++) await p.line('lock');
  assert.equal(p.watches.length, n + 1);
  reads[0].ok(snapshot()); await settle();
  assert.equal(p.watches.length, n + 2, 'the lines that came during the read');
  reads[1].ok(LOCKED); await settle();
  assert.equal(p.watches.length, n + 2);
  assert.deepEqual(p.images(), frame(0));
});

test('sleep: the still logo goes to all 32 keys, from the workbench, the animation and black', async () => {
  for (const from of ['workbench', 'animation', 'black']) {
    const p = await start(from === 'workbench' ? snapshot() : LOCKED);
    if (from === 'black') await p.pass(31 * MINUTE);
    const count = p.count();
    await p.line('sleep');
    assert.deepEqual(sentImages(p, count), STILL, from);
    await p.pass(10000);
    assert.equal(p.count(), count + 32, 'and nothing after it');
    p.appear(3); p.frame();
    assert.equal(bare(p.image(3)), STILL[3]);
  }
});

test('asleep, no poll starts and none ends on the keys', async () => {
  for (const answer of [snapshot(), LOCKED, new Error('no CLI'), Object.assign(new Error('no CLI'), { locked: false })]) {
    const p = await start(snapshot()), flight = held();
    p.data = () => flight.promise;
    await p.poll();
    const reads = p.watches.length, count = p.count();
    await p.line('sleep');
    if (answer instanceof Error) flight.no(answer); else flight.ok(answer);
    await settle();
    await p.line('lock'); await p.line('unlock');
    await p.pass(59000);
    assert.equal(p.watches.length, reads);
    assert.equal(p.limitReads, 1);
    assert.equal(p.count(), count + 32);
    assert.deepEqual([p.images(), p.logs()], [STILL, []]);
  }
  // A poll that is due.
  const p = await start(snapshot()), reads = p.watches.length;
  await p.line('sleep');
  await p.pass(4000);
  assert.equal(p.watches.length, reads);
});

const WAYS = {
  systemDidWakeUp: (p) => p.event('systemDidWakeUp'), 'the wake line': (p) => p.line('wake'),
  'a press': (p) => { for (let i = 0; i < 8; i++) p.frame(); return p.press(24); }, '240 ticks': async (p) => { for (let i = 0; i < 240; i++) p.frame(); await settle(); }
};
test('four ways to wake: one poll at once, and the logo until the answer', async () => {
  for (const [way, wake] of Object.entries(WAYS)) for (const locked of [true, false]) {
    const p = await start(snapshot()), before = p.images(), answer = held();
    await p.line('sleep');
    const reads = p.watches.length;
    p.data = () => answer.promise;
    await wake(p);
    assert.equal(p.watches.length, reads + 1, way);
    for (let i = 0; i < 5; i++) p.frame();
    for (let i = 0; i < 32; i++) await p.press(i);
    assert.deepEqual(p.images(), STILL, way);
    p.data = locked ? LOCKED : snapshot();
    answer.ok(p.data); await settle();
    p.frame();
    assert.deepEqual(p.images(), locked ? frame(0) : before, way);
    assert.deepEqual([p.shown, p.posted, p.launched], [[], [], 0], 'a press did nothing else');
    assert.equal(p.watches.length, reads + 1);
    assert.equal(p.limitReads, locked ? 1 : 2);
    assert.equal(p.timers.filter((t) => t.ms !== MINUTE).length, 1, 'one poll loop');
  }
});

test('the 240th tick wakes the deck, not one before it', async () => {
  const p = await start(snapshot());
  await p.line('sleep');
  const reads = p.watches.length;
  for (let i = 0; i < 239; i++) p.frame();
  await settle();
  assert.equal(p.watches.length, reads);
  p.frame(); await settle();
  assert.equal(p.watches.length, reads + 1);
});

test('systemDidWakeUp without a sleep line polls at once', async () => {
  const p = await start(snapshot()), reads = p.watches.length;
  p.data = LOCKED;
  await p.event('systemDidWakeUp');
  assert.equal(p.watches.length, reads + 1);
  assert.deepEqual(p.images(), frame(0));
});

test('waking after more than 30 minutes locked gives black', async () => {
  const p = await start(LOCKED);
  await p.line('sleep');
  assert.deepEqual(p.images(), STILL);
  p.clock.ms += 31 * MINUTE; // the plugin did not run
  await p.line('wake');
  assert.deepEqual(p.images(), ALL_BLACK);
});

test('the helper is told to stop with the plugin, and its log reaches the deck', async () => {
  for (const how of ['close', 'signal']) {
    const p = await start(snapshot());
    p.helper.log('watch.jxa did not start');
    assert.deepEqual(p.logs(), ['watch.jxa did not start']);
    p[how]();
    assert.equal(p.helper.stopped, true, how);
  }
});

test('until the lock is read once, nothing of the workspace is drawn', async () => {
  const p = await start(lockError());
  const quiet = () => {
    p.images().forEach((image, i) => { if (![11, 12].includes(i)) assert.equal(image, BLACK, `key ${i}`); });
    assert.match(p.image(11), />No</); assert.match(p.image(12), />data</);
  };
  quiet();
  for (const k of [24, 25, 30]) await p.press(k);
  await p.pass(2 * MINUTE);
  quiet();
  assert.deepEqual([p.shown, p.launched, p.limitReads], [[], 0, 0]);
  p.data = LOCKED;
  await p.poll();
  assert.deepEqual(p.images(), frame(0));
  // The first read is slow: the same without the words.
  const slow = held(), q = await start(() => slow.promise);
  assert.deepEqual(q.images(), ALL_BLACK);
  assert.equal(q.limitReads, 0);
});

test('an unlocked Mac whose database fails from the first poll has the logo and the limits', async () => {
  const run = async (cmd, args) => { if (cmd === IOREG) return ''; throw execError(cmd, args, 1, 'database is locked'); };
  const p = await start((watch, requests, reply) => data.snapshot(watch, run, requests, reply));
  p.frame();
  assert.match(p.image(11), />No</);
  assert.match(p.image(30), />22%</);
  await p.press(24);
  assert.deepEqual(p.shown, [{}]);
  // The same at an unlock: the lock's answer ends the animation.
  const q = await start(LOCKED);
  q.data = (watch, requests, reply) => data.snapshot(watch, run, requests, reply);
  await q.poll(); q.frame();
  assert.match(q.image(11), />No</);
  assert.match(q.image(30), />22%</);
});

test('a failed read of the lock keeps the animation, black and the logo of a sleep', async () => {
  const p = await start(LOCKED);
  p.data = lockError();
  await p.poll();
  assert.deepEqual(p.images(), frame(0));
  p.frame();
  assert.deepEqual(p.images(), frame(1));
  assert.equal(p.logs().length, 1);
  await p.pass(31 * MINUTE);
  assert.deepEqual(p.images(), ALL_BLACK);
  const q = await start(snapshot());
  await q.line('sleep');
  q.data = lockError();
  await q.line('wake');
  await q.pass(10000);
  assert.deepEqual(q.images(), STILL, 'nobody knows if the Mac locked while it slept');
  assert.ok(!sentImages(q, 64).some((image) => image.includes('<text')));
});

test('a failed read of the lock on an unlocked Mac: No data, and the limits stop until the lock is known', async () => {
  for (const flight of [false, true]) {
    const p = await start(snapshot()), read = held();
    if (flight) { p.limits = () => read.promise; await p.pass(MINUTE); }
    const reads = p.limitReads;
    p.data = lockError();
    await p.poll();
    read.ok({ claude: 22, codex: 11 }); await settle();
    p.frame();
    const quiet = () => {
      assert.match(p.image(11), />No</); assert.match(p.image(24), /<svg/);
      for (const [key, name] of [[30, 'Claude'], [31, 'Codex']]) { assert.match(p.image(key), new RegExp(`>${name}<`)); assert.doesNotMatch(p.image(key), /%</); }
    };
    quiet();
    await p.pass(3 * MINUTE);
    quiet();
    assert.equal(p.limitReads, reads);
    p.limits = { claude: 7, codex: 8 };
    p.data = snapshot();
    await p.poll(); p.frame();
    assert.equal(p.limitReads, reads + 1, 'at once');
    assert.match(p.image(30), />7%</);
  }
});

// The deck shows the animation or the logo, and a poll of a line or a press is under way.
const CAUGHT = {
  'locked, an unlock line': async () => { const p = await start(LOCKED); return [p, () => p.line('unlock')]; },
  'asleep, a wake line': async () => { const p = await start(snapshot()); await p.line('sleep'); return [p, () => p.line('wake')]; },
  'asleep, a press': async () => { const p = await start(snapshot()); await p.line('sleep'); await p.pass(2000); return [p, () => p.press(0)]; }
};
const notLocked = { 'a good read': (h) => h.ok(snapshot()), 'a failed one': (h) => h.no(Object.assign(new Error('no CLI'), { locked: false })) };
test('an unlocked answer older than a lock line is not applied', async () => {
  for (const [from, caught] of Object.entries(CAUGHT)) for (const [kind, end] of Object.entries(notLocked)) {
    const [p, go] = await caught(), before = p.images(), reads = [], limits = p.limitReads, polls = p.watches.length;
    p.data = () => { const h = held(); reads.push(h); return h.promise; };
    await go();
    await p.line('lock');
    const count = p.count();
    end(reads[0]); await settle();
    assert.equal(p.watches.length, polls + 2, 'the next read starts at once');
    assert.deepEqual([p.images(), p.limitReads, p.count()], [before, limits, count], `${from}, ${kind}`);
    reads[1].ok(LOCKED); await settle();
    assert.deepEqual([p.images(), p.limitReads, p.logs()], [frame(0), limits, []], `${from}, ${kind}`);
    assert.equal(p.timers.filter((t) => t.ms !== MINUTE).length, 1, 'one poll loop');
  }
});

test('a flood of lock lines does not hold an unlocked deck on the logo', async () => {
  const p = await start(snapshot()), before = p.images(), reads = [];
  await p.line('sleep');
  p.data = () => { const h = held(); reads.push(h); return h.promise; };
  await p.line('wake');
  const answer = async (data) => { for (let i = 0; i < 5; i++) await p.line('lock'); reads.at(-1).ok(data); await settle(); p.frame(); };
  await answer(snapshot());
  assert.deepEqual(p.images(), STILL);
  await answer(snapshot());
  assert.deepEqual(p.images(), before, 'every second answer counts');
  await answer(snapshot({ wait: TWO }));
  assert.deepEqual(p.images(), before);
  await answer(snapshot({ wait: TWO }));
  assert.notDeepEqual(p.images(), before);
  // A locked answer is never skipped.
  await answer(LOCKED);
  assert.deepEqual(p.images()[0], frame(0)[0]);
});

test('a press while macOS still waits to sleep does nothing; the wake line works at once', async () => {
  const p = await start(snapshot());
  await p.line('sleep');
  const reads = p.watches.length;
  for (let i = 0; i < 7; i++) p.frame();
  await p.press(24);
  assert.deepEqual([p.images(), p.watches.length, p.shown], [STILL, reads, []]);
  p.frame();
  await p.press(24);
  assert.deepEqual([p.watches.length, p.shown], [reads + 1, []]);
  for (const wake of [(q) => q.line('wake'), (q) => q.event('systemDidWakeUp')]) {
    const q = await start(snapshot()), n = q.watches.length;
    await q.line('sleep'); await wake(q);
    assert.equal(q.watches.length, n + 1);
  }
});

test('a choice that waits its turn is dropped when the Mac locks or falls asleep', async () => {
  for (const how of ['lock', 'sleep']) {
    const p = await start(TWO_BENCHES()), first = held();
    p.hold = () => first.promise;
    await p.press(25); await p.press(0);
    await p.press(25); await p.press(1);
    assert.equal(p.shown.length, 1);
    if (how === 'lock') { p.data = LOCKED; await p.line('lock'); } else await p.line('sleep');
    p.data = TWO_BENCHES();
    await p.line(how === 'lock' ? 'unlock' : 'wake');
    first.no(CLOSED); await settle();
    p.frame();
    assert.deepEqual(p.shown.map((g) => g.projectId), ['1'], how);
    assert.deepEqual(p.alerts(), [], 'the mark would lie over the logo');
    p.hold = null;
    await p.press(24);
    assert.equal(p.shown.length, 2, 'a new press works');
  }
});

test('the logo pressed just before a lock does not start the app after it', async () => {
  const p = await start(snapshot()), first = held();
  p.hold = () => first.promise;
  await p.press(24);
  p.data = LOCKED;
  await p.line('lock');
  first.no(CLOSED); await settle();
  assert.deepEqual([p.launched, p.alerts()], [0, []]);
});

test('no way of drawing goes past the animation', async () => {
  const p = await start(TWO_BENCHES());
  p.data = LOCKED;
  await p.poll();
  // A read that changes the workbenches or fails draws at once.
  p.data = new Error('no CLI');
  await p.poll();
  assert.deepEqual(p.images(), frame(0));
  const mark = p.count();
  p.appear(0); p.appear(31); p.frame();
  assert.equal(bare(p.image(0)), frame(0)[0]);
  await p.pass(3000);
  assert.ok(!sentImages(p, mark).some((image) => image.includes('<text')));
});

// The doubt about one dropped answer must not outlive the sleep: the answer after it can be older than the lock as well.
test('a retry that a sleep cut off does not let the next old answer through', async () => {
  const p = await start(snapshot()), reads = [];
  p.data = () => { const h = held(); reads.push(h); return h.promise; };
  await p.line('lock'); await p.line('lock');
  reads[0].ok(snapshot()); await settle();
  assert.equal(reads.length, 2, 'dropped, and read again');
  await p.line('sleep'); await p.line('wake');
  assert.equal(reads.length, 3);
  await p.line('lock');
  reads[2].ok(snapshot()); await settle();
  p.frame();
  assert.deepEqual(p.images(), STILL);
  assert.equal(reads.length, 4);
  reads[3].ok(LOCKED); await settle();
  assert.deepEqual(p.images(), frame(0));
});

test('no limits are read while a dropped answer is read again; they are at the next unlocked one', async () => {
  for (const [kind, end] of Object.entries(notLocked)) {
    const p = await start(snapshot()), reads = [];
    p.data = () => { const h = held(); reads.push(h); return h.promise; };
    await p.line('unlock'); await p.line('lock');
    end(reads[0]); await settle();
    await p.pass(3 * MINUTE);
    assert.equal(p.limitReads, 1, kind);
    reads[1].ok(snapshot()); await settle();
    assert.equal(p.limitReads, 2, kind);
  }
});

// A poll that read an open lock and now waits for the session host or the database.
async function hanging() {
  const p = await start(snapshot({ automations: [auto(7, 1, 'Nightly check')] })), slow = held();
  p.data = () => slow.promise;
  await p.line('unlock');
  return [p, slow];
}
test('a lock line while a hurried poll hangs: the logo before the poll ends', async () => {
  const [p, slow] = await hanging();
  p.lock = true;
  await p.line('lock');
  assert.deepEqual(p.images(), frame(0));
  assert.equal(p.lockReads, 1);
  p.data = LOCKED;
  slow.ok(snapshot()); await settle();
  p.frame(); p.frame();
  assert.deepEqual(p.images(), frame(1), 'the old answer is dropped');
  assert.equal(p.timers.filter((t) => t.ms !== MINUTE).length, 1, 'one poll loop');
  await p.pass(2 * MINUTE);
  assert.equal(p.limitReads, 1);
  // The same from the logo of a sleep, and with a retry under way: the old answer still does not count.
  const q = await start(snapshot()), reads = [];
  await q.line('sleep');
  q.data = () => { const h = held(); reads.push(h); return h.promise; };
  await q.line('wake'); await q.line('lock');
  reads[0].ok(snapshot()); await settle();
  q.lock = true;
  await q.line('lock');
  assert.deepEqual(q.images(), frame(0));
  reads[1].ok(snapshot()); await settle();
  q.frame();
  assert.ok(!sentImages(q, 32).some((image) => image.includes('Benches')));
});

test('many lock lines: one read of the lock at a time, and the last line is answered', async () => {
  const [p] = await hanging(), before = p.images(), reads = [];
  p.lock = () => { const h = held(); reads.push(h); return h.promise; };
  for (let i = 0; i < 50; i++) await p.line('lock');
  assert.equal(reads.length, 1);
  reads[0].ok(false); await settle();
  assert.equal(reads.length, 2, 'the lines that came during the read');
  assert.deepEqual(p.images(), before);
  reads[1].ok(true); await settle();
  assert.equal(reads.length, 2);
  assert.deepEqual(p.images(), frame(0));
});

test('a read of the lock that says unlocked, or fails, changes nothing', async () => {
  for (const lock of [false, new Error('ioreg: timed out')]) {
    const [p, slow] = await hanging(), before = p.images(), reads = p.watches.length;
    p.lock = lock;
    await p.line('lock');
    p.frame();
    assert.deepEqual([p.images(), p.watches.length, p.lockReads, p.limitReads, p.logs()], [before, reads, 1, 1, []]);
    slow.ok(LOCKED); await settle();
    assert.deepEqual(p.images(), frame(0), 'the poll still counts');
  }
});

test('a sleep or a newer poll drops the read of the lock', async () => {
  const [p] = await hanging(), read = held();
  p.lock = () => read.promise;
  await p.line('lock'); await p.line('sleep');
  read.ok(true); await settle();
  assert.deepEqual(p.images(), STILL);
  assert.equal(p.timers.filter((t) => t.ms !== MINUTE).length, 0, 'no poll while asleep');
  const [q, slow] = await hanging(), before = q.images(), late = held();
  q.lock = () => late.promise;
  await q.line('lock');
  q.data = snapshot({ automations: [auto(7, 1, 'Nightly check')] });
  slow.ok(LOCKED); await settle(); // the poll ends, and the one that the line asked for says unlocked
  late.ok(true); await settle();
  q.frame();
  assert.deepEqual(q.images(), before);
});

test('an automation from the press to See Mac', async () => {
  const automations = [auto(7, 1, 'Nightly check')], p = await start(snapshot({ automations }));
  assert.equal(p.pollTimer().ms, 2000);
  await p.press(16);
  assert.match(p.image(16), />Sending</);
  assert.deepEqual(p.posted, [], 'not before the key came');
  await p.give();
  assert.deepEqual(p.posted.map((m) => [m.v, m.automation, m.confirmed]), [[4, 7, 0]]);
  assert.match(p.image(16), />Sending</);
  assert.equal(p.pollTimer().ms, 500);
  p.data = snapshot({ automations, reply: { nonce: p.posted[0].nonce, result: 'opened' } });
  await p.poll();
  assert.equal(p.replies.at(-1), true);
  p.frame();
  assert.match(p.image(16), />See Mac</);
  assert.equal(p.pollTimer().ms, 2000);
  await p.pass(2000);
  assert.match(p.image(16), />Nightly</);
  assert.equal(p.replies.at(-1), false);
  assert.deepEqual([p.shown, p.logs()], [[], []]);
});

test('an automation pressed just before a lock: nothing is drawn, and nothing is sent again', async () => {
  const automations = [auto(7, 1, 'Nightly check')], p = await start(snapshot({ automations }));
  p.trusted = true;
  await p.press(16);
  assert.equal(p.posted.length, 1);
  p.data = LOCKED;
  await p.line('lock');
  const count = p.count();
  assert.deepEqual(p.images(), frame(0));
  await p.press(16);
  await p.pass(10000);
  assert.ok(!sentImages(p, count).some((image) => image.includes('<text')));
  p.data = snapshot({ automations });
  await p.poll(); p.frame();
  assert.match(p.image(16), />Nightly</, 'the press is forgotten');
  assert.equal(p.posted.length, 1);
});

// The engine's own message can quote a value.
test('an error of the code itself is logged by its name only', async () => {
  const p = await start(snapshot());
  p.screen.update = () => { throw new TypeError("Cannot use 'in' operator to search for 'x' in Nightly check"); };
  await p.poll();
  assert.deepEqual(p.logs(), ['read failed: TypeError']);
});

const LOAD = { cpu: 34, ram: 64, ssd: 78, pressure: 'normal' };
test('the load is read every 2 s while its keys are drawn, and a press opens it on the Mac', async () => {
  const p = await start(snapshot(), LOAD);
  await p.pass(20000);
  assert.ok(p.loadReads >= 9 && p.loadReads <= 11, String(p.loadReads));
  assert.match(p.image(27), />34%</); assert.match(p.image(28), />64%</); assert.match(p.image(29), />78%</);
  for (const k of [27, 28, 29]) await p.press(k);
  assert.deepEqual(p.shown, Array(3).fill({ type: 'mac_load' }));
  p.load = null;
  await p.pass(2500);
  assert.match(p.image(27), />–</);
  p.load = 'off';
  await p.pass(2500);
  assert.doesNotMatch(p.image(27), /<text/);
  await p.press(27);
  assert.equal(p.shown.length, 3);
});

test('until the load is on it is read every 30 s, at once when its keys appear; a daemon that stops later is asked every 2 s', async () => {
  for (const load of ['off', null]) {
    const p = await start(snapshot(), load), reads = async (ms) => { const n = p.loadReads; await p.pass(ms); return p.loadReads - n; };
    assert.equal(p.loadReads, 1, 'at once');
    assert.equal(await reads(28000), 0, String(load));
    assert.equal(await reads(5000), 1, String(load));
    for (const k of [27, 28, 29]) await p.keyEvent('willDisappear', k);
    await p.pass(500);
    p.appear(27);
    assert.equal(await reads(500), 1, 'its key is back');
    p.load = LOAD;
    await p.pass(33000);
    assert.match(p.image(27), />34%</);
    for (const answer of [LOAD, null]) { p.load = answer; const n = await reads(20000); assert.ok(n >= 9 && n <= 11, `on, then ${answer}: ${n}`); }
    p.load = 'off';
    await p.pass(4000);
    assert.equal(await reads(26000), 0, 'off again');
  }
});

test('no answer: dashes only after the load was on, else the keys stay dark', async () => {
  const p = await start(snapshot()), NONE = { cpu: null, ram: null, ssd: null, pressure: undefined };
  const dark = /^(?!.*<text)/, dashes = />–</;
  for (const [load, want, why] of [
    [null, dark, 'from the start'], ['off', dark, 'off'], [null, dark, 'off, then no answer'], [NONE, dashes, 'on, without numbers'], ['off', dark, 'dashes, then off'],
    [null, dark, 'no answer again'], [LOAD, />34%</, 'numbers'], [null, dashes, 'numbers, then no answer'], ['off', dark, 'and off'], [null, dark, 'the last answer counts']
  ]) {
    p.load = load;
    await p.pass(33000); // while the keys are dark, a read comes every 30 s
    assert.match(p.image(27), want, why);
  }
});

test('a load that does not come holds nothing up: the poll keeps its times, and there is one read', async () => {
  const p = await start(snapshot(), LOAD), slow = held(), usual = await start(snapshot(), LOAD);
  await p.pass(2500); await usual.pass(2500);
  p.load = () => slow.promise;
  const reads = p.loadReads;
  await p.pass(20000); await usual.pass(20000);
  assert.equal(p.watches.length, usual.watches.length);
  assert.equal(p.loadReads, reads + 1);
  slow.ok({ ...LOAD, cpu: 35 }); await settle(); p.frame();
  assert.match(p.image(27), />35%</);
});

test('no read of the load while locked, asleep, on an open ask, or without its keys on the deck', async () => {
  const quiet = async (p, why) => { const n = p.loadReads; await p.pass(10000); assert.equal(p.loadReads, n, why); };
  const again = async (p, why) => { const n = p.loadReads; await p.pass(500); assert.equal(p.loadReads, n + 1, why + ': at once'); };
  const p = await start(snapshot(), LOAD);
  await p.pass(1000);
  p.data = LOCKED; await p.poll();
  await quiet(p, 'locked');
  p.data = snapshot(); await p.poll();
  await again(p, 'unlocked');
  await p.line('sleep');
  await quiet(p, 'asleep');
  await p.line('wake');
  await again(p, 'awake');
  await p.press(0);
  assert.match(p.image(23), />Back</);
  await quiet(p, 'an open ask');
  await p.press(23);
  await again(p, 'back');
  for (const k of [27, 28, 29]) await p.keyEvent('willDisappear', k);
  await quiet(p, 'no keys');
  p.appear(28);
  await again(p, 'one key');
});

test('nobody knows the lock: the load is not read, and its keys show dashes, or stay dark when it is off', async () => {
  for (const [load, want] of [[LOAD, />–</], ['off', /^(?!.*<text)/]]) {
    const p = await start(snapshot(), load);
    await p.pass(2500);
    p.data = new Error('ioreg');
    await p.poll();
    p.frame();
    const reads = p.loadReads;
    await p.pass(33000);
    assert.equal(p.loadReads, reads);
    assert.match(p.image(27), want);
    assert.match(p.image(11), />No</);
  }
});

test('the load is read while the database fails, and its log line reaches the deck', async () => {
  const p = await start(snapshot(), LOAD);
  p.data = Object.assign(new Error('no CLI'), { locked: false });
  await p.poll();
  // Set only now, so that neither the number nor the line can come from a read before the failure.
  p.load = (log) => { log('load not read: ENOENT'); return { ...LOAD, cpu: 56 }; };
  await p.pass(2250);
  assert.match(p.image(27), />56%</); assert.match(p.image(11), />No</);
  assert.ok(p.logs().includes('load not read: ENOENT'));
});
