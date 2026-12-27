// What a locked or sleeping Mac shows, and the helper that hears macOS's notifications. The plugin's part is in plugin.test.js.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, fakeSpawn } = require('./support.js');
const { Sleeper, watch } = require(path.join(BIN, 'sleep.js')), { frame, STILL, BLACK } = require(path.join(BIN, 'saver.js'));

const MINUTE = 60e3;
function sleeper() {
  const clock = { ms: 1700000000000 }, s = new Sleeper({ now: () => clock.ms });
  return { s, clock, ticks(n) { for (let i = 0; i < n; i++) s.tick(); } };
}

test('an unlocked Mac leaves the keys to the screens', () => {
  const { s } = sleeper();
  assert.deepEqual([s.state, s.picture()], ['awake', null]);
  s.lock(false); s.tick();
  assert.deepEqual([s.state, s.picture()], ['awake', null]);
});

test('the loop starts at frame 0 with each lock, and frame 88 is frame 0', () => {
  const { s, ticks } = sleeper();
  s.lock(true);
  assert.equal(s.state, 'saver');
  assert.equal(s.picture(), frame(0), 'before a tick');
  for (let i = 0; i < 90; i++) { s.tick(); assert.equal(s.picture(), frame(i % 88), `tick ${i}`); }
  s.lock(true); // the next poll of the same lock
  s.tick();
  assert.equal(s.picture(), frame(2), 'the animation runs on');
  s.lock(false);
  assert.equal(s.picture(), null);
  s.lock(true); ticks(1);
  assert.equal(s.picture(), frame(0));
});

test('black 30 minutes after the lock was seen, and not before', () => {
  const { s, clock } = sleeper();
  s.lock(true);
  clock.ms += 30 * MINUTE - 1; s.lock(true);
  assert.equal(s.state, 'saver');
  clock.ms += 1;
  assert.equal(s.state, 'black');
  assert.deepEqual(s.picture(), Array(32).fill(BLACK));
  s.lock(false);
  assert.equal(s.picture(), null);
  s.lock(true);
  assert.equal(s.state, 'saver', 'a new lock counts from its own start');
});

test('the still logo from the sleep to the first answer after waking', () => {
  for (const before of ['awake', 'saver', 'black']) {
    const { s, clock, ticks } = sleeper();
    if (before !== 'awake') s.lock(true);
    if (before === 'black') clock.ms += 30 * MINUTE;
    assert.equal(s.state, before);
    s.asleep();
    assert.deepEqual([s.state, s.picture()], ['asleep', STILL], before);
    ticks(10);
    assert.equal(s.picture(), STILL);
    s.awake();
    assert.notEqual(s.state, 'asleep');
    ticks(10);
    assert.equal(s.picture(), STILL, `${before}: until the lock is read`);
    s.lock(true);
    assert.deepEqual(s.picture(), before === 'black' ? Array(32).fill(BLACK) : frame(0));
    s.lock(false);
    assert.equal(s.picture(), null);
  }
});

test('240 ticks end a sleep; a new sleep line counts again', () => {
  const { s, ticks } = sleeper();
  s.asleep(); ticks(239);
  assert.equal(s.state, 'asleep');
  s.asleep(); ticks(239);
  assert.equal(s.state, 'asleep');
  ticks(1);
  assert.deepEqual([s.state, s.picture()], ['awake', STILL]);
});

test('awake() without a sleep changes nothing', () => {
  const { s } = sleeper();
  s.awake();
  assert.equal(s.picture(), null);
  s.lock(true); s.awake();
  assert.equal(s.picture(), frame(0));
});

// The helper process: `lines` and `logs` are what it gave the plugin.
function helper(t, extra) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { spawn, children } = fakeSpawn(), h = { children, lines: [], logs: [] };
  h.print = (text) => children.at(-1).stdout.emit('data', Buffer.from(text));
  Object.assign(h, watch({ spawn, onLine: (l) => h.lines.push(l), log: (m) => h.logs.push(m), ...extra }));
  return h;
}

test('the helper is watch.jxa, and only its whole lines count', (t) => {
  const h = helper(t);
  const [{ cmd, args }] = h.children;
  assert.deepEqual([cmd, args], ['/usr/bin/osascript', ['-l', 'JavaScript', path.join(BIN, 'watch.jxa')]]);
  h.print('ready\nlo');
  assert.deepEqual(h.lines, ['ready']);
  h.print('ck\nsleep\nwa');
  assert.deepEqual(h.lines, ['ready', 'lock', 'sleep']);
  h.children[0].exit(1);
  t.mock.timers.tick(MINUTE);
  h.print('unlock\n');
  assert.deepEqual(h.lines.at(-1), 'unlock', 'the half line of the ended helper is gone');
});

test('a helper that ended starts again after 60 s and not before', (t) => {
  const h = helper(t);
  h.print('ready\n');
  h.children[0].exit(1);
  t.mock.timers.tick(MINUTE - 1);
  assert.equal(h.children.length, 1);
  t.mock.timers.tick(1);
  assert.equal(h.children.length, 2);
  assert.deepEqual(h.logs, ['watch.jxa ended: exit 1']);
  // Again and again without a ready line: one log line until it runs.
  for (let i = 0; i < 3; i++) { h.children.at(-1).exit(1); t.mock.timers.tick(MINUTE); }
  assert.deepEqual([h.children.length, h.logs.length], [5, 1]);
  h.print('ready\n');
  h.children.at(-1).exit(1);
  assert.equal(h.logs.length, 2);
});

test('a helper that does not start is logged once and tried once a minute', (t) => {
  // spawn throws, and spawn gives a child that only reports an error.
  let tries = 0;
  const h = helper(t, { spawn: () => { tries++; throw new Error('EAGAIN'); } });
  t.mock.timers.tick(MINUTE); t.mock.timers.tick(MINUTE);
  assert.deepEqual([tries, h.logs], [3, ['watch.jxa did not start']]);
  h.stop();
  t.mock.timers.reset();
  const g = helper(t);
  g.children[0].emit('error', new Error('ENOENT')); g.children[0].exit(-2);
  assert.deepEqual(g.logs, ['watch.jxa did not start']);
  t.mock.timers.tick(MINUTE);
  assert.equal(g.children.length, 2, 'one new try, not two');
});

test('stop() ends the helper for good', (t) => {
  const h = helper(t);
  h.stop();
  assert.equal(h.children[0].killed, true);
  h.children[0].exit(null);
  t.mock.timers.tick(10 * MINUTE);
  assert.deepEqual([h.children.length, h.logs], [1, []]);
  t.mock.timers.reset();
  const waiting = helper(t);
  waiting.children[0].exit(1); waiting.stop();
  t.mock.timers.tick(10 * MINUTE);
  assert.equal(waiting.children.length, 1, 'also while it waits for the next try');
});

test('a failed read says whether the lock was read', async () => {
  const { snapshot } = require(path.join(BIN, 'data.js'));
  const broken = async (file) => { if (file === '/usr/sbin/ioreg') return '"IOConsoleLocked" = No'; throw new Error('no database'); };
  await assert.rejects(snapshot([], broken), (e) => e.locked === false);
  await assert.rejects(snapshot([], async () => { throw new Error('no ioreg'); }), (e) => !('locked' in e));
});
