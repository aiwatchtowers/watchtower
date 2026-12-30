// What a press on an automation sends, and what its key shows after it: the tables of the spec, section 5.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, keyLine, LOCKED, auto, starter, settle } = require('./support.js');
const { automationMessage } = require(path.join(BIN, 'sign.js'));

const PLAIN = auto(7, 1, 'Nightly check', [10, 'succeeded']), CAREFUL = { ...PLAIN, asksFirst: true }, FORM = { ...PLAIN, form: 'readable' };
const having = (a, ...runs) => ({ ...a, runs: auto(a.id, 1, '', ...runs).runs });
const closed = async () => { throw new Error('Watchtower is not running'); };
// The automations are read, and the app answers every read of the key.
async function ready(automations = [PLAIN], options) {
  const r = starter(options);
  r.trusted = true;
  r.read(automations);
  return r;
}
async function sending(a = PLAIN, options) {
  const r = await ready([a], options);
  assert.equal(r.launches.press(a), undefined);
  assert.equal(r.look(a), 'sending');
  await settle();
  return r;
}
// The app's answer to the n-th message.
const answered = (r, result, n = 0) => ({ reply: { nonce: r.posted[n].nonce, result } });

// The press table. In each row the later ones are true as well: the switch is off, the app is closed, a form, asks first.
const ALL = { ...FORM, asksFirst: true };
test('row 1: an active run opens on the Mac', () => {
  for (const status of ['queued', 'running', 'waiting']) {
    const r = starter(), a = having(ALL, [12, status], [10, 'succeeded']);
    r.read([a], { keyID: null, appUp: false });
    assert.deepEqual(r.launches.press(a), { type: 'automation_run', automationId: '7', runId: '12' });
    assert.deepEqual([r.sockets.length, r.posted.length], [0, 0]);
  }
  // It started after the key was drawn, or ended after that: a key that showed a run never starts another one.
  for (const [drawn, read] of [[ALL, having(ALL, [12, 'running'])], [having(ALL, [12, 'running']), having(ALL, [12, 'succeeded'])]]) {
    const r = starter();
    r.read([read]);
    assert.equal(r.launches.press(drawn).runId, '12');
  }
});

test('row 2: the switch is off', () => {
  const r = starter();
  r.read([ALL], { keyID: null, appUp: false });
  assert.deepEqual(r.launches.press(ALL), {}, 'the app comes to the front');
  assert.equal(r.look(ALL), 'off');
  assert.deepEqual([r.sockets.length, r.posted.length], [0, 0]);
  r.pass(1999);
  assert.equal(r.look(ALL), 'off');
  r.pass(1);
  assert.equal(r.look(ALL), 'ready');
});

test('row 3: the app is not running', async () => {
  for (const a of [PLAIN, FORM, CAREFUL]) {
    const r = await ready([a]);
    r.read([a], { appUp: false });
    assert.equal(r.launches.press(a), undefined); await settle();
    assert.equal(r.look(a), 'notSent');
    assert.deepEqual([r.posted, r.sockets], [[], []], 'no connection either');
    r.pass(2000);
    assert.equal(r.look(a), 'ready');
  }
});

test('row 4: a start form is its own confirmation', async () => {
  for (const form of ['readable', 'unreadable']) {
    const r = await sending({ ...ALL, form });
    assert.deepEqual(r.posted.map((m) => m.confirmed), [0]);
  }
});

test('row 5: it asks first', async () => {
  const r = await ready([CAREFUL]);
  assert.equal(r.launches.press(CAREFUL), undefined); await settle();
  assert.equal(r.look(CAREFUL), 'runAgain');
  assert.deepEqual([r.posted, r.sockets], [[], []], 'the key is read for the second press');
  assert.equal(r.launches.unsettled, false);
  r.launches.press(CAREFUL); await settle();
  assert.deepEqual([r.posted.length, r.sockets.length], [1, 1]);
});

test('row 6: the signed message', async () => {
  const ids = [], r = await sending(PLAIN, { post: async (_json, id) => { ids.push(id); } }), nonce = '00000000-0000-4000-8000-000000000001';
  const expected = automationMessage({ key: Buffer.from(FIXTURE.key, 'base64url'), keyID: KEY_ID, automation: 7, label: 'Nightly check', hash: 'h', confirmed: 0, nonce, at: 1700000000 });
  assert.deepEqual(r.posted, [JSON.parse(expected)]);
  assert.deepEqual(ids, ['m7']);
});

test('the second press in time sends confirmed 1', async () => {
  const r = await ready([CAREFUL]);
  r.launches.press(CAREFUL); await settle();
  r.pass(4999);
  assert.equal(r.look(CAREFUL), 'runAgain');
  r.read([CAREFUL]); // a read between the presses changes nothing
  r.launches.press(CAREFUL); await settle();
  assert.equal(r.look(CAREFUL), 'sending');
  assert.deepEqual(r.posted.map((m) => m.confirmed), [1]);
});

test('the second press at 5 s is a first one', async () => {
  for (const ticks of [true, false]) { // the clock counts, not the frame
    const r = await ready([CAREFUL]);
    r.launches.press(CAREFUL); await settle();
    if (ticks) { r.pass(5000); assert.equal(r.look(CAREFUL), 'ready'); } else r.clock.ms += 5000;
    r.launches.press(CAREFUL); await settle();
    assert.deepEqual([r.look(CAREFUL), r.posted.length], ['runAgain', 0]);
  }
});

test('what cancels the second press', async () => {
  const other = { ...auto(8, 1, 'Release'), asksFirst: true }, running = having(CAREFUL, [12, 'running']);
  const ways = {
    'another automation': (r) => r.launches.press(other),
    'a new view': (r) => r.launches.cancel(),
    'a changed hash': (r) => r.read([{ ...CAREFUL, hash: 'i' }]),
    'a changed label': (r) => r.read([{ ...CAREFUL, label: 'Nightly' }]),
    'it cannot be started any more': (r) => r.read([]),
    'it runs': (r) => { r.read([running]); r.read([having(CAREFUL, [12, 'cancelled'])]); r.pass(2000); },
    'a lock': (r) => r.launches.update(LOCKED)
  };
  for (const [way, cancel] of Object.entries(ways)) {
    const r = await ready([CAREFUL, other]);
    r.launches.press(CAREFUL); await settle();
    cancel(r);
    r.read([CAREFUL, other]);
    assert.equal(r.look(CAREFUL), 'ready', way);
    r.launches.press(CAREFUL); await settle();
    assert.deepEqual([r.look(CAREFUL), r.posted.length], ['runAgain', 0], way);
  }
  // The key was drawn with the new recipe, or label, before a read could say so.
  for (const change of [{ hash: 'i' }, { label: 'Nightly' }]) {
    const r = await ready([CAREFUL]), changed = { ...CAREFUL, ...change };
    r.launches.press(CAREFUL); await settle();
    assert.equal(r.look(changed), 'ready');
    r.launches.press(changed); await settle();
    assert.deepEqual([r.look(changed), r.posted.length], ['runAgain', 0]);
  }
});

test('the row moves under the finger', async () => {
  // The automation that came there starts with one press, so only the question of the key holds it back.
  const other = auto(8, 1, 'Release'), r = await ready([CAREFUL, other]);
  r.launches.press(CAREFUL, 16); await settle();
  r.read([other, CAREFUL]);
  r.launches.press(other, 16); await settle();
  assert.deepEqual([r.launches.look(CAREFUL, 17), r.launches.look(other, 16), r.posted.length], ['ready', 'runAgain', 0]);
});

test('two presses at once: one answer value', async () => {
  const other = auto(8, 1, 'Release'), both = async () => {
    const r = await ready([PLAIN, other]);
    r.launches.press(PLAIN); await settle(); r.launches.press(other); await settle();
    assert.equal(new Set(r.posted.map((m) => m.nonce)).size, 2);
    r.read([PLAIN, other], answered(r, 'refused', 1));
    assert.deepEqual([r.look(PLAIN), r.look(other)], ['sending', 'notSent']);
    return r;
  };
  const run = await both(), started = having(PLAIN, [12, 'running']);
  run.read([started, other], answered(run, 'refused', 1));
  assert.equal(run.look(started), 'running');
  const late = await both();
  late.pass(7999);
  assert.equal(late.look(PLAIN), 'sending');
  late.pass(1);
  assert.equal(late.look(PLAIN), 'notSent');
});

test('sending: more presses post nothing', async () => {
  const r = await sending();
  assert.deepEqual([r.launches.unsettled, r.launches.wantsReply], [true, true]);
  assert.equal(r.launches.press(PLAIN), undefined); await settle();
  assert.equal(r.posted.length, 1);
});

test('sending: opened, refused, another nonce, nothing', async () => {
  for (const [result, look] of [['opened', 'seeMac'], ['refused', 'notSent']]) {
    const r = await sending(FORM);
    r.read([FORM], { reply: { nonce: 'another', result } });
    assert.equal(r.look(FORM), 'sending');
    r.read([FORM], answered(r, result));
    assert.equal(r.look(FORM), look);
    assert.deepEqual([r.launches.unsettled, r.launches.wantsReply], [false, false]);
    r.launches.press(FORM); await settle();
    assert.equal(r.posted.length, 1, 'a result is not a live key');
    r.pass(1999);
    r.read([FORM], answered(r, result));
    assert.equal(r.look(FORM), look);
    r.pass(1);
    assert.equal(r.look(FORM), 'ready');
  }
  for (const a of [PLAIN, FORM]) {
    const r = await sending(a);
    r.pass(7999);
    r.read([a]);
    assert.equal(r.look(a), 'sending');
    r.pass(1);
    assert.equal(r.look(a), 'notSent');
    r.pass(2000);
    assert.equal(r.look(a), 'ready');
  }
});

test('an active run wins over refused', async () => {
  const r = await sending(), a = having(PLAIN, [12, 'queued'], [10, 'succeeded']);
  r.read([a], answered(r, 'refused'));
  assert.equal(r.look(a), 'running');
  assert.equal(r.launches.unsettled, false);
});

test('refused wins over a run that ended in the same gap', async () => {
  for (const status of ['succeeded', 'failed']) {
    const r = await sending(), a = having(PLAIN, [12, status], [10, 'succeeded']);
    for (let i = 0; i < 2; i++) { r.read([a], answered(r, 'refused')); assert.equal(r.look(a), 'notSent'); }
    r.pass(2000);
    r.read([a]);
    assert.equal(r.look(a), 'ready');
  }
});

test('refused after the 8 s, with a run that ended: not the run of this press, and Not sent is not started again', async () => {
  const r = await sending(), a = having(PLAIN, [12, 'failed'], [10, 'succeeded']);
  r.pass(8000); r.pass(1000);
  r.read([a], answered(r, 'refused'));
  assert.equal(r.look(a), 'notSent');
  r.pass(1000);
  assert.equal(r.look(a), 'ready');
});

test('refused after Not sent is over, with a run that ended: nothing is shown', async () => {
  const r = await sending(), a = having(PLAIN, [12, 'failed'], [10, 'succeeded']);
  r.pass(8000); r.pass(2000);
  for (const extra of [answered(r, 'refused'), {}]) { r.read([a], extra); assert.equal(r.look(a), 'ready'); }
});

test('a second press while the app is closed starts nothing and keeps the question', async () => {
  const r = await ready([CAREFUL]);
  r.launches.press(CAREFUL, 16); await settle();
  r.read([CAREFUL], { appUp: false });
  r.launches.press(CAREFUL, 16); await settle();
  assert.equal(r.launches.look(CAREFUL, 16), 'notSent');
  r.read([CAREFUL]);
  r.pass(2000);
  assert.equal(r.launches.look(CAREFUL, 16), 'runAgain');
  r.launches.press(CAREFUL, 16); await settle();
  assert.deepEqual(r.posted.map((m) => m.confirmed), [1]);
});

test('runs: active ones, whoever started them', async () => {
  for (const [status, look] of [['queued', 'running'], ['running', 'running'], ['waiting', 'waits']]) {
    const r = await ready([having(PLAIN, [12, status])]);
    assert.equal(r.look(having(PLAIN, [12, status])), look);
  }
});

test('runs: how one ends', async () => {
  const ends = { succeeded: 'done', failed: 'failed', budget_exceeded: 'failed', timed_out: 'failed', cancelled: 'failed', expired: 'failed' };
  for (const [status, look] of Object.entries(ends)) {
    const over = having(PLAIN, [12, status], [10, 'succeeded']);
    // This deck saw it running, or it started and ended between two polls after the press.
    const seen = await ready([having(PLAIN, [12, 'running'])]), quick = await sending();
    for (const r of [seen, quick]) {
      r.read([over]);
      assert.equal(r.look(over), look, status);
      r.pass(1999);
      r.read([over]);
      assert.equal(r.look(over), look);
      r.pass(1);
      r.read([over]);
      assert.equal(r.look(over), 'ready', 'shown once');
    }
  }
});

test('runs: a form that is sent long after See Mac, and a run that comes after Not sent', async () => {
  const r = await sending(FORM), over = having(FORM, [12, 'succeeded'], [10, 'succeeded']);
  r.read([FORM], answered(r, 'opened'));
  r.pass(60e3);
  r.read([over]);
  assert.equal(r.look(over), 'done');
  const late = await sending();
  late.pass(8000);
  late.read([having(PLAIN, [12, 'failed'])]);
  assert.equal(late.look(PLAIN), 'failed');
});

test('runs: a press is forgotten 10 minutes after it was made', async () => {
  const over = having(FORM, [12, 'succeeded'], [10, 'succeeded']);
  for (const [ms, look] of [[599999, 'done'], [600000, 'ready']]) {
    const closedForm = await sending(FORM), unsent = await sending(FORM);
    closedForm.read([FORM], answered(closedForm, 'opened'));
    unsent.pass(8000);
    closedForm.pass(ms); unsent.pass(ms - 8000);
    for (const r of [closedForm, unsent]) { r.pass(0); r.read([over]); assert.equal(r.look(over), look); }
  }
});

test('runs: a press is forgotten after 10 minutes also when the read comes before the tick', async () => {
  const r = await sending(FORM), over = having(FORM, [12, 'succeeded'], [10, 'succeeded']);
  r.read([FORM], answered(r, 'opened'));
  r.pass(2000);
  r.clock.ms += 598000;
  r.read([over]);
  assert.equal(r.look(over), 'ready');
});

test('runs: the end of a dry run shows nothing', async () => {
  const dry = (status) => ({ ...PLAIN, runs: [{ id: 12, status, reason: '', dry: true }] }), r = await ready([dry('running')]);
  assert.equal(r.look(dry('running')), 'running');
  r.read([dry('succeeded')]);
  assert.equal(r.look(dry('succeeded')), 'ready');
  const mine = await sending();
  mine.read([dry('succeeded')]);
  assert.equal(mine.look(PLAIN), 'sending', 'nor is it the run of the press');
});

test('runs: those that ended before the plugin started, or before the press, show nothing', async () => {
  const r = await ready([PLAIN]);
  assert.equal(r.look(PLAIN), 'ready');
  // The key was drawn before the last read brought run 11.
  r.read([having(PLAIN, [11, 'failed'], [10, 'succeeded'])]);
  r.launches.press(PLAIN); await settle();
  r.read([having(PLAIN, [11, 'failed'], [10, 'succeeded'])]);
  assert.equal(r.look(PLAIN), 'sending');
});

test('runs: one that is in no later list ended unseen', async () => {
  const r = await ready([having(PLAIN, [12, 'running'])]);
  r.read([having(PLAIN, [18, 'succeeded'])]);
  assert.equal(r.look(PLAIN), 'ready');
  r.read([having(PLAIN, [12, 'succeeded'])]);
  assert.equal(r.look(PLAIN), 'ready');
});

test('a failed read of the automations keeps the state', async () => {
  const none = { automationError: 'database is locked' }, r = await ready([having(PLAIN, [12, 'running'])]);
  r.read(null, none);
  r.read([having(PLAIN, [12, 'succeeded'])]);
  assert.equal(r.look(PLAIN), 'done');
  const s = await sending();
  s.read(null, { ...none, ...answered(s, 'refused') });
  assert.equal(s.look(PLAIN), 'sending', 'whether a run is active is not known');
  s.pass(8000);
  assert.equal(s.look(PLAIN), 'notSent');
});

test('the app quits after the poll', async () => {
  const ids = [], post = async (_json, id) => { ids.push(id); await closed(); };
  const one = await sending(PLAIN, { post });
  await settle();
  assert.equal(one.look(PLAIN), 'notSent');
  const two = await ready([CAREFUL], { post });
  two.launches.press(CAREFUL); await settle(); two.launches.press(CAREFUL); await settle();
  await settle();
  assert.equal(two.look(CAREFUL), 'notSent');
  assert.deepEqual(ids, ['m7', 'm7']);
  // Nothing was sent, so a run that ends later is not the run of this press.
  two.pass(2000);
  two.read([having(CAREFUL, [12, 'succeeded'])]);
  assert.equal(two.look(CAREFUL), 'ready');
});

test('a post that fails late does not touch a newer press', async () => {
  const fails = [], r = await sending(PLAIN, { post: () => new Promise((_, no) => fails.push(no)) });
  r.pass(8000); r.pass(2000);
  r.launches.press(PLAIN); await settle();
  fails[0](new Error('osascript failed'));
  await settle();
  assert.equal(r.look(PLAIN), 'sending');
});

test('a lock while sending', async () => {
  const active = having(PLAIN, [12, 'running']);
  for (const [after, look] of [[PLAIN, 'ready'], [active, 'running'], [having(PLAIN, [12, 'succeeded']), 'ready']]) {
    const r = await sending();
    r.launches.update(LOCKED);
    assert.deepEqual([r.launches.unsettled, r.launches.wantsReply], [false, false]);
    r.read([after]);
    assert.equal(r.look(after), look);
  }
});

// The key is read for each start.
function pressed(a = PLAIN) {
  const r = starter();
  r.read([a]);
  assert.equal(r.launches.press(a), undefined);
  assert.deepEqual([r.look(a), r.sockets.length, r.posted.length], ['sending', 1, 0]);
  return r;
}

test('the first press is sent once the key came, with the time of the press', async () => {
  const r = pressed();
  r.clock.ms += 900;
  await r.give();
  assert.deepEqual([r.look(PLAIN), r.posted.length, r.posted[0].at], ['sending', 1, 1700000000]);
});

test('no key: Not sent, nothing is posted, and the app is not opened', async () => {
  const r = pressed();
  await r.cut();
  assert.equal(r.look(PLAIN), 'notSent');
  r.pass(1999);
  assert.equal(r.look(PLAIN), 'notSent');
  r.pass(1);
  assert.deepEqual([r.look(PLAIN), r.posted, r.refusals], ['ready', [], 0]);
});

test('the app refuses the key: See Mac for 2 s, and the app is asked for once', async () => {
  const r = pressed();
  await r.refuse();
  assert.deepEqual([r.look(PLAIN), r.launches.unsettled], ['seeMac', false]);
  r.pass(1999);
  assert.equal(r.look(PLAIN), 'seeMac');
  r.pass(1);
  assert.deepEqual([r.look(PLAIN), r.posted, r.refusals], ['ready', [], 1]);
});

test('a key that comes after the press is over is not used', async () => {
  const active = having(PLAIN, [12, 'running']), over = {
    'the Mac locked': [(r) => { r.launches.update(LOCKED); r.read([PLAIN]); }, 'ready'],
    'the screen changed': [(r) => r.launches.leave(), 'ready'],
    'the switch went off': [(r) => r.read([PLAIN], { keyID: null }), 'ready'],
    'it runs already': [(r) => r.read([active]), 'ready']
  };
  for (const [what, [end, look]] of Object.entries(over)) for (const how of ['give', 'refuse', 'cut']) {
    const r = pressed();
    end(r);
    await r[how]();
    assert.deepEqual([r.look(PLAIN), r.posted, r.refusals], [look, [], 0], what + ', ' + how);
  }
  // Nothing was sent, so a run that ends later is not the run of this press.
  const r = pressed();
  r.launches.leave();
  await r.give();
  r.read([having(PLAIN, [12, 'succeeded'])]);
  assert.equal(r.look(PLAIN), 'ready');
});

test('a newer press while an older one is still read: only the newer one is sent', async () => {
  const r = pressed(), edited = { ...PLAIN, hash: 'i' };
  r.launches.leave();
  r.launches.press(edited);
  await r.give(undefined, r.sockets[0]);
  assert.deepEqual([r.posted, r.look(PLAIN)], [[], 'sending']);
  await r.give(undefined, r.sockets[1]);
  const nonce = r.posted[0].nonce;
  assert.deepEqual(r.posted, [JSON.parse(automationMessage({ key: Buffer.from(FIXTURE.key, 'base64url'), keyID: KEY_ID, automation: 7, label: 'Nightly check', hash: 'i', confirmed: 0, nonce, at: 1700000000 }))]);
});

test('a new screen does not take back what was sent', async () => {
  const r = await sending();
  r.launches.leave();
  assert.equal(r.look(PLAIN), 'sending');
});

test('the message carries the id that came with the key, not the one read before the press', async () => {
  const r = pressed();
  await r.give(keyLine(OTHER_KEY_ID));
  assert.deepEqual(r.posted.map((m) => m.key), [OTHER_KEY_ID]);
});

test('the key is wiped once the message is signed', async () => {
  const r = starter(), read = r.keys.read.bind(r.keys);
  let key;
  r.keys.read = () => read().then((got) => { key = got.key; return got; });
  r.read([PLAIN]);
  r.launches.press(PLAIN);
  await r.give();
  assert.equal(r.posted.length, 1);
  assert.deepEqual(key, Buffer.alloc(32));
});
