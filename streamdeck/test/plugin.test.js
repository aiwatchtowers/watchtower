// plugin.js itself, run with a fake socket, fake timers and fake data: which action a press takes,
// how often it polls, and that it ends the Keychain read when it stops.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const { BIN, FIXTURE, fakeSpawn, settle, ask, review, request, snapshot } = require('./support.js');

async function start(first) {
  const { spawn, children } = fakeSpawn(), clock = { ms: 1700000000000 };
  const p = { children, clock, sent: [], shown: [], posted: [], watches: [], requests: [], timers: [], exits: [], data: first, postError: null, showError: null, launchError: null, launched: 0, replies: [], limits: { claude: 22, codex: 11 } };
  const { KeyReader } = require(path.join(BIN, 'key.js')), { Answerer } = require(path.join(BIN, 'answer.js')), { Screen } = require(path.join(BIN, 'screen.js'));
  const fakes = {
    './screen.js': { Screen: class extends Screen { constructor(a) { super(a, { now: () => clock.ms }); p.screen = this; } } },
    './key.js': { KeyReader: class extends KeyReader { constructor(o) { super({ ...o, spawn }); } } },
    './answer.js': { Answerer: class extends Answerer { constructor(o) { super({ ...o, now: () => clock.ms }); p.answers = this; } } },
    './data.js': {
      snapshot: async (watch, _run, requests, reply) => { p.watches.push(watch); p.requests.push(requests); p.replies.push(reply); if (p.data instanceof Error) throw p.data; return p.data; },
      limits: async () => { if (p.limits instanceof Error) throw p.limits; return p.limits; },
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
  p.alerts = () => p.sent.filter((m) => m.event === 'showAlert').map((m) => m.context);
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
  assert.match(p.image(25), />Benches</);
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
  await q.press(0); await q.press(24);
  q.children[0].exit(0, FIXTURE.key + '\n'); await settle();
  q.frame();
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
