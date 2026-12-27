// The Others key: what it counts, the order in which its presses visit, and when it blinks.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, ask, review, request, rig, LOCKED, screen, said, approval, ACME, opens } = require('./support.js');
const { Others } = require(path.join(BIN, 'others.js')), { Screen } = require(path.join(BIN, 'screen.js')), D = require(path.join(BIN, 'draw.js'));

const day = (n) => `2026-01-${String(n).padStart(2, '0')}T10:00:00Z`;
const question = (id, bench, n) => ask(id, { id, bench, at: day(n) });
const agent = (session, bench, n) => ({ key: 'p' + session, kind: 'hand', id: session, session, bench, title: 'Agent', at: day(n) });
const run = (id, bench, n) => ({ ...approval(id, bench, 'Nightly check'), at: day(n) });
const made = (all, bench = 1, news) => { const o = new Others(); o.update(all, bench, news); return o; };
// The keys of what each press opens. `follow`: the deck switches to the item's workbench, as the screen does.
const presses = (o, n, follow = false) => Array.from({ length: n }, () => {
  const w = o.next();
  if (follow && w && w.bench !== null) o.look(w.bench);
  return w && w.key;
});

test('counts what the other first rows show', () => {
  const all = [question(1, 1, 1), question(2, 2, 1), review(3, { bench: 2 }), agent(7, 3, 1), agent(8, 1, 1), run(50, 2, 1), run(51, 1, 1), run(60, null, 1)];
  const o = made(all);
  assert.equal(o.count, 5, 'the asks, the agent and the approval elsewhere, and the personal one');
  o.look(2);
  assert.equal(o.count, 5);
  o.look(null);
  assert.equal(o.count, 8, 'everything on the picker');
  o.look(4);
  assert.equal(o.count, 8);
  o.update([question(1, 1, 1)], 1);
  assert.deepEqual([o.count, o.next()], [0, null]);
});

test('newest first, and ties', () => {
  const o = made([
    question(1, 2, 2), { ...question(9, 2, 1), at: null }, run(80, 2, 5), run(90, 3, 5), agent(3, 2, 5), agent(4, 2, 5), question(2, 2, 5), question(3, 3, 5),
    { ...run(70, null, 4), at: '2026-01-05T10:00:00.250Z' }
  ]);
  assert.deepEqual(presses(o, 9), ['m70', 'a3', 'a2', 'p4', 'p3', 'm90', 'm80', 'a1', 'a9']);
});

test('repeated presses reach every item', () => {
  const o = made([question(1, 1, 9), question(2, 2, 8), question(3, 3, 7), run(60, null, 6)]);
  assert.deepEqual(presses(o, 8, true), ['a2', 'a1', 'a3', 'm60', 'a1', 'a2', 'a3', 'm60'], 'then again from the newest');
  // The second item of a workbench is on screen when the first round ends, and it still gets its turn.
  const two = made([question(1, 2, 9), question(2, 2, 8), question(3, 3, 7)]);
  assert.deepEqual(new Set(presses(two, 5, true)), new Set(['a1', 'a2', 'a3']));
});

test('a new item between two presses comes next', () => {
  const all = [question(1, 2, 3), question(2, 3, 2), question(3, 3, 1)], o = made(all);
  assert.deepEqual(presses(o, 1), ['a1']);
  o.update([question(4, 2, 4), ...all], 1);
  assert.deepEqual(presses(o, 4), ['a4', 'a2', 'a3', 'a4']);
});

test('an item that went away and came back', () => {
  const all = [question(1, 2, 3), question(2, 3, 2), question(3, 3, 1)], o = made(all);
  assert.deepEqual(presses(o, 1), ['a1']);
  o.update(all, 1);
  assert.deepEqual(presses(o, 1), ['a2'], 'one that stayed is remembered');
  o.update(all.slice(1), 1);
  o.update(all, 1);
  assert.deepEqual(presses(o, 2), ['a1', 'a3']);
});

// The deck in the first workbench, with a clock; blinks(): what the key shows now.
function deck(data = ACME) {
  const clock = { ms: 1000 }, s = new Screen(rig().answers, { now: () => clock.ms });
  s.update(data);
  const blinks = () => {
    const image = s.keys()[26].image, count = parseInt(said(s.keys()[26]), 10);
    assert.ok([true, false].some((blink) => image === D.others(count, 0, blink)));
    return image === D.others(count, 0, true);
  };
  return { s, clock, blinks, with: (...more) => ({ ...ACME, wait: [...ACME.wait, ...more] }) };
}

test('it blinks for 30 seconds', () => {
  const there = question(9, 2, 1), { s, clock, blinks, with: plus } = deck();
  assert.equal(blinks(), false, 'not after the first read');
  s.enter(2); assert.equal(blinks(), false, 'not after a switch on the deck');
  s.update(opens(3, 1001)); assert.equal(blinks(), false, 'or by the Mac');
  s.keys()[25].act(); assert.equal(blinks(), false, 'or to the picker');
  s.enter(1);
  s.update(plus(question(8, 1, 1))); assert.equal(blinks(), false, 'not for what is new on screen');
  s.enter(2); assert.equal(blinks(), false, 'and not when the deck leaves it');
  s.enter(1);
  s.update(plus(there)); assert.equal(blinks(), true);
  clock.ms += 29999; s.update(plus(there)); assert.equal(blinks(), true);
  clock.ms += 1; assert.equal(blinks(), false);
  s.update(plus(there)); assert.equal(blinks(), false);
  s.keys()[25].act();
  s.update(plus(there, question(10, 1, 1))); assert.equal(blinks(), true, 'on the picker everything is elsewhere');
});

test('it blinks for a personal approval, and after a lock only for what came meanwhile', () => {
  const { s, blinks } = deck(), mine = { ...ACME, approvals: [run(60, null, 1)] };
  s.update(LOCKED); s.update(ACME);
  assert.equal(blinks(), false);
  s.update(LOCKED); s.update(mine);
  assert.equal(blinks(), true);
});

// What Screen.compare says of a read counts here too: a failed part of a read is neither an end nor news.
test('a read that fails in part makes nothing blink and forgets nothing', () => {
  const approvals = [run(60, null, 9), run(61, null, 1)], waits = { ...ACME, wait: [], approvals }, { s, blinks } = deck(waits);
  const press = () => s.keys()[26].act().runId;
  assert.equal(press(), '60');
  s.update({ ...waits, automations: null, approvals: [], automationError: 'database is locked' });
  assert.equal(said(s.keys()[26]), '0 others');
  s.update(waits);
  assert.deepEqual([blinks(), press()], [false, '61']);
  // An agent loses its request while the requests cannot be read, and has it again after.
  const own = { ...request(5, { id: 1, bench: 2, at: day(9) }) }, without = agent(1, 2, 9), other = question(2, 3, 1);
  const wait = (...w) => ({ ...ACME, wait: w }), a = deck(wait(own, other));
  assert.equal(a.s.keys()[26].act().subjectId, '1');
  a.s.keys()[23].act(); a.s.enter(1);
  for (const data of [{ ...wait(without, other), requestError: 'database is locked' }, wait(own, other)]) { a.s.update(data); assert.equal(a.blinks(), false); }
  assert.equal(a.s.keys()[26].act().askId, '2');
  a.s.keys()[23].act(); a.s.enter(1);
  a.s.update(wait(request(6, { id: 1, bench: 2, at: day(9) }), other));
  assert.deepEqual([a.blinks(), a.s.keys()[26].act().subjectId], [true, '1'], 'its next request is a new item');
});

// While the requests cannot be read, an agent the owner has answered is back on the row.
test('an answered agent does not hold the key', () => {
  const answered = agent(1, 2, 9), other = question(2, 3, 1), wait = (...w) => ({ ...ACME, wait: w });
  const { s, blinks } = deck({ ...wait(other), answered: new Set([1]) }), failed = { ...wait(answered, other), requestError: 'database is locked' };
  s.update(failed);
  assert.deepEqual([blinks(), said(s.keys()[26])], [false, '2 others']);
  assert.equal(s.keys()[26].act().subjectId, '1');
  s.keys()[23].act(); s.enter(1);
  s.update(failed);
  assert.equal(s.keys()[26].act().askId, '2');
});
