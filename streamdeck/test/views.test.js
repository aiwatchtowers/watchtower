// The views of the deck: one workbench, all its sessions and the picker, with the bottom row.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const path = require('node:path');
const { BIN, ask, review, request, rig, matches, LOCKED, screen, card, said, blank, EMPTY, at, auto, approval, ACME, drawn, range, list, picker, opens } = require('./support.js');
const D = require(path.join(BIN, 'draw.js'));

test('one workbench, the picker and all its sessions, as drawn in the mockup', () => {
  const s = screen(ACME);
  matches('main.svg', s.keys());
  s.keys()[25].act();
  matches('picker.svg', s.keys());
  s.keys()[25].act();
  s.keys()[15].act();
  matches('all-sessions.svg', s.keys());
});

test('the plugin starts: the published workbench, or the picker', () => {
  assert.deepEqual([screen(ACME).view, screen(ACME).bench], ['bench', 1]);
  for (const published of [null, undefined, 'broken', '9:1']) assert.deepEqual([screen({ ...ACME, published }).view, screen({ ...ACME, published }).bench], ['picker', null]);
});

test('the open workbench is deleted: the picker', () => {
  const s = screen(ACME);
  s.keys()[15].act();
  s.update({ ...ACME, benches: ACME.benches.slice(1) });
  assert.deepEqual([s.view, s.bench, s.fx], ['picker', null, null]);
});

test('the Mac opens another workbench: from each view', () => {
  for (const key of [null, 15, 25]) {
    const s = screen(ACME);
    if (key) s.keys()[key].act();
    s.update(opens(2));
    assert.deepEqual([s.view, s.bench], ['bench', 2]);
    assert.equal(said(s.keys()[0]), 'Publish the pricing page?');
  }
});

test('an unread string and an unchanged one keep the workbench', () => {
  const s = screen(ACME);
  s.enter(2);
  for (const published of [ACME.published, undefined]) { s.update({ ...ACME, published }); assert.equal(s.bench, 2); }
});

test("the Mac's echo of a choice", () => {
  const s = screen(ACME);
  s.enter(2); s.enter(3);
  s.update(opens(2, 6));
  s.update(opens(3, 7));
  assert.deepEqual([s.view, s.bench], ['bench', 3]);
  // An echo of the workbench on screen changes nothing on the deck.
  const many = { ...ACME, sessions: list(30, (i) => at(1, i, 'S' + i)), wait: list(9, (i) => ask(i)), automations: list(9, (i) => auto(i, 1, 'A' + i)) };
  const same = (go) => {
    const o = screen(many);
    go(o);
    const before = o.keys();
    o.update(opens(1, 9, many));
    assert.deepEqual(o.keys().map((k) => k.image), before.map((k) => k.image));
  };
  same((o) => { o.keys()[7].act(); o.keys()[23].act(); });
  same((o) => { o.keys()[15].act(); o.keys()[22].act(); });
  same((o) => o.keys()[0].act());
  same((o) => o.keys()[25].act());
});

test('a switch while an ask is open: it stays, and Back goes to the new workbench', () => {
  const s = screen(ACME);
  s.keys()[1].act();
  const before = s.keys().map((k) => k.image);
  s.update(opens(3));
  assert.equal(s.open, 'a2');
  assert.deepEqual(s.keys().map((k) => k.image), before);
  s.keys()[23].act();
  assert.deepEqual([s.open, s.view, s.bench], [null, 'bench', 3]);
  assert.equal(said(s.keys()[0]), 'Rotate the CI token now?');
});

test('the four rows', () => {
  const of = (waits, sessions, automations) => screen({
    ...ACME, wait: [...list(waits, (i) => ask(i, { title: 'W' + i })), ask(99, { bench: 2, title: 'Elsewhere' })],
    sessions: [...list(sessions, (i) => at(1, i, 'S' + i)), at(2, 99, 'Elsewhere')], automations: [...list(automations, (i) => auto(i, 1, 'A' + i)), auto(99, 2, 'Elsewhere')]
  });
  const row = (s, from) => s.keys().slice(from, from + 8).map(said);
  const empty = Array(8).fill('');
  let s = of(0, 0, 0);
  for (const from of [0, 8, 16]) assert.deepEqual(row(s, from), empty);
  s = of(8, 8, 8);
  assert.deepEqual([row(s, 0), row(s, 8), row(s, 16)], [list(8, (i) => 'W' + i), list(8, (i) => 'S' + i), list(8, (i) => 'A' + i)]);
  s = of(9, 9, 9);
  assert.deepEqual([row(s, 0), row(s, 8), row(s, 16)], [[...list(7, (i) => 'W' + i), '+2'], [...list(7, (i) => 'S' + i), '9 all'], [...list(7, (i) => 'A' + i), '+2']]);
  s.keys()[23].act();
  assert.deepEqual([row(s, 0)[0], row(s, 16)], ['W1', ['A8', 'A9', '', '', '', '', '', '+7']], 'only its own row turns');
  s.keys()[7].act();
  assert.deepEqual([row(s, 0), row(s, 16)[0]], [['W8', 'W9', '', '', '', '', '', '+7'], 'A8']);
  s.keys()[7].act(); s.keys()[23].act();
  assert.deepEqual([row(s, 0)[0], row(s, 16)[0]], ['W1', 'A1'], 'and back to the first page');
  for (const n of [23, 24]) assert.equal(row(of(0, n, 0), 8)[7], n + ' all');
});

test('a press on a session opens it on the Mac', () => {
  assert.deepEqual(screen(ACME).keys()[9].go, { type: 'project', projectId: '1', pane: 'terminal', subjectId: '2' });
});

test('an approval on the first row: after the asks, Waits and the name', () => {
  // Its automation is not among those that can be run: it was disabled meanwhile.
  const s = screen({ ...ACME, approvals: [approval(70, 1, 'Nightly check'), approval(60, null, 'Mine'), approval(50, 2, 'Other')] }), key = s.keys()[3];
  assert.equal(said(key), 'Waits Nightly check');
  assert.deepEqual(key.go, { type: 'automation_run', automationId: '90', runId: '70' });
  assert.equal(key.act, undefined);
  assert.deepEqual(drawn(s.keys(), 0, 8), [0, 1, 2, 3]);
  assert.deepEqual([1, 2, 3, null].map((id) => s.waits(id).map((w) => w.key)), [['a1', 'a2', 'a3', 'm70'], ['a4', 'm50'], ['a5'], ['m60']]);
});

test('an automation shows and opens its active run; without one a press starts it', () => {
  const s = screen({ ...ACME, automations: [
    auto(1, 1, 'Queued', [11, 'queued'], [10, 'succeeded']), auto(2, 1, 'Running', [21, 'running']), auto(3, 1, 'Waiting', [31, 'waiting', 'session']), auto(4, 1, 'Ended', [41, 'failed']), auto(5, 1, 'Never')
  ] }), keys = s.keys();
  const run = (automationId, runId) => ({ type: 'automation_run', automationId, runId });
  assert.deepEqual(range(16, 21).map((i) => keys[i].go), [run('1', '11'), run('2', '21'), run('3', '31'), undefined, undefined]);
  assert.deepEqual(range(16, 21).map((i) => keys[i].image), [['Queued', 'running'], ['Running', 'running'], ['Waiting', 'waits'], ['Ended'], ['Never']].map(([label, look]) => D.auto({ label, where: null, look }, 0)));
  assert.deepEqual(range(16, 21).map((i) => typeof keys[i].act), ['undefined', 'undefined', 'undefined', 'function', 'function']);
});

test('all sessions: opens, turns its page, Back', () => {
  const of = (n) => ({ ...ACME, sessions: list(n, (i) => at(1, i, 'S' + i)) });
  let s = screen(of(23));
  const bottom = s.keys().slice(24);
  assert.equal(s.keys()[15].go, undefined, 'the Mac does not change');
  s.keys()[15].act();
  assert.equal(s.view, 'sessions');
  assert.deepEqual(s.keys().slice(0, 24).map(said), [...list(23, (i) => 'S' + i), 'Back']);
  assert.deepEqual(s.keys().slice(24).map((k) => k.image), bottom.map((k) => k.image));
  assert.deepEqual(s.keys()[22].go, { type: 'project', projectId: '1', pane: 'terminal', subjectId: '23' });
  s.keys()[23].act();
  assert.equal(s.view, 'bench');
  s = screen(of(24));
  s.keys()[15].act();
  assert.deepEqual([said(s.keys()[21]), said(s.keys()[22])], ['S22', '+2']);
  s.keys()[22].act();
  assert.deepEqual(s.keys().slice(0, 24).map(said), ['S23', 'S24', ...Array(20).fill(''), '+22', 'Back']);
  s.keys()[23].act(); s.keys()[15].act();
  assert.equal(said(s.keys()[0]), 'S1', 'it opens on its first page');
});

test('all sessions closes on a switch and when fewer than nine are left', () => {
  const of = (n) => ({ ...ACME, sessions: [...list(n, (i) => at(1, i, 'S' + i)), ...list(9, (i) => at(2, 50 + i, 'T' + i))] });
  const s = screen(of(10));
  s.keys()[15].act();
  s.update(of(9));
  assert.equal(s.view, 'sessions');
  s.update(of(8));
  assert.equal(s.view, 'bench');
  s.update(of(9));
  s.keys()[15].act();
  s.update(opens(2, 5, of(9)));
  assert.deepEqual([s.view, s.bench], ['bench', 2]);
});

test('the picker: every workbench with its counts', () => {
  const benches = list(17, (id) => ({ id, name: 'B' + id })), key = (o) => D.bench({ live: 0, waits: 0, work: false, ...o }, 0);
  const s = picker({ ...ACME, benches, approvals: [approval(70, 1, 'Nightly check')] }), keys = s.keys();
  assert.equal(keys[0].image, key({ name: 'B1', live: 9, waits: 4, work: true }), 'live sessions only, and the approval counts');
  assert.equal(keys[2].image, key({ name: 'B3', live: 1, waits: 1 }));
  assert.equal(keys[4].image, key({ name: 'B5' }));
  assert.deepEqual([said(keys[14]), said(keys[15])], ['0 live B15', '+2']);
  keys[15].act();
  assert.deepEqual(drawn(s.keys(), 0, 16), [0, 1, 15]);
  assert.match(said(s.keys()[1]), /B17$/);
  assert.match(said(picker({ ...ACME, benches: benches.slice(0, 16) }).keys()[15]), /B16$/);
});

test('the picker: a workbench whose working session ended has no light', () => {
  const s = picker({ ...ACME, sessions: [at(1, 1, 'Ended', 'work', 'green', false)] });
  assert.equal(s.keys()[0].image, D.bench({ name: 'acme-app', live: 0, waits: 3, work: false }, 0));
});

test('the picker: personal approvals first, then the automations with their workbench', () => {
  const data = { ...ACME, approvals: [approval(80, null, 'Second'), approval(75, 1, 'In a workbench'), approval(70, null, 'First')], automations: [auto(1, 1, 'Release', [11, 'running']), auto(9, null, 'Mine')] };
  const s = picker(data), keys = s.keys();
  assert.deepEqual(range(16, 21).map((i) => said(keys[i])), ['Waits Second Personal', 'Waits First Personal', 'acme-app Release', 'Personal Mine', '']);
  assert.deepEqual([keys[16].go, keys[18].go], [{ type: 'automation_run', automationId: '90', runId: '80' }, { type: 'automation_run', automationId: '1', runId: '11' }]);
  const nine = picker({ ...data, automations: list(7, (i) => auto(i, 2, 'A' + i)) });
  assert.equal(said(nine.keys()[23]), '+2');
  nine.keys()[23].act();
  assert.deepEqual(range(16, 24).map((i) => said(nine.keys()[i])), ['website A6', 'website A7', '', '', '', '', '', '+7']);
});

test('the picker: a press chooses the workbench on the deck and on the Mac', () => {
  const s = picker(ACME), key = s.keys()[1];
  assert.deepEqual(key.go, { type: 'project', projectId: '2', pane: 'board' });
  key.act();
  assert.deepEqual([s.view, s.bench, s.fx], ['bench', 2, null]);
  s.update(ACME);
  assert.equal(s.bench, 2, 'the old string does not undo it');
});

test('Benches opens the picker and returns, and does nothing without a workbench', () => {
  const s = screen(ACME);
  assert.equal(s.keys()[25].image, D.benches(false));
  s.keys()[25].act();
  assert.equal(s.view, 'picker');
  assert.deepEqual([s.keys()[25].image, s.keys()[25].go], [D.benches(true), undefined]);
  s.keys()[25].act();
  assert.deepEqual([s.view, s.bench], ['bench', 1]);
  assert.deepEqual(screen({ ...ACME, published: null }).keys()[25], { image: D.benches(true) });
});

test('a page that is gone', () => {
  const of = (n, benches = n) => ({ ...ACME, wait: list(n, (i) => ask(i)), sessions: list(24, (i) => at(1, i, 'S' + i)), automations: list(n, (i) => auto(i, 1, 'A' + i)), benches: list(benches, (id) => ({ id, name: 'B' + id })) });
  const s = screen(of(9));
  s.keys()[7].act(); s.keys()[23].act();
  s.update(of(8));
  assert.deepEqual([drawn(s.keys(), 0, 8), said(s.keys()[16])], [range(0, 8), 'A1']);
  s.update(of(9));
  s.fx = null;
  assert.equal(said(s.keys()[16]), 'A1', 'and it does not come back');
  s.keys()[15].act(); s.keys()[22].act();
  s.update({ ...of(9), sessions: list(23, (i) => at(1, i, 'S' + i)) });
  assert.equal(said(s.keys()[0]), 'S1');
  const p = picker(of(9, 17));
  p.keys()[15].act(); p.keys()[23].act();
  p.update(of(8, 16));
  assert.match(said(p.keys()[0]), /B1$/);
  assert.equal(said(p.keys()[16]), 'acme-app A1');
  // From the third page to the second.
  const three = screen(of(15));
  three.keys()[7].act(); three.keys()[7].act();
  three.update(of(14));
  assert.deepEqual(drawn(three.keys(), 0, 8), range(0, 8));
  three.keys()[7].act();
  assert.equal(three.page, 0);
});

test('the bottom row: the same on the three views, absent on an open ask', () => {
  const s = screen(ACME);
  for (const k of s.keys().slice(27, 30)) assert.deepEqual(k, EMPTY); // the load is off
  s.load = { cpu: 34, ram: 64, ssd: 78, pressure: 'normal' };
  const keys = s.keys();
  assert.deepEqual(keys[24], { image: D.logo(), go: {}, launch: true });
  assert.equal(keys[26].image, D.others(2, 0, false));
  assert.deepEqual(Object.keys(keys[26]), ['image', 'act']);
  assert.deepEqual(keys.slice(27, 30).map(said), ['34% CPU', '64% RAM', '78% SSD']);
  assert.deepEqual([keys[30].image, keys[31].image], [D.plan('Claude', 22), D.plan('Codex', 11)]);
  s.keys()[15].act();
  assert.deepEqual(s.keys().slice(24).map((k) => k.image), keys.slice(24).map((k) => k.image));
  s.keys()[25].act();
  for (const i of [24, 27, 28, 29, 30, 31]) assert.deepEqual(s.keys()[i], keys[i]);
  s.update({ ...ACME, wait: [review()] });
  s.keys()[25].act(); s.keys()[0].act();
  assert.deepEqual(drawn(s.keys(), 24), [31]);
  assert.equal(said(s.keys()[31]), 'On Mac');
});

test('Others counts what waits outside the workbench on screen, and everywhere on the picker', () => {
  const data = { ...ACME, approvals: [approval(70, 1, 'Here'), approval(60, null, 'Mine'), approval(50, 2, 'Other')] };
  const s = screen(data), count = () => said(s.keys()[26]);
  assert.equal(count(), '4 others');
  s.enter(2);
  assert.equal(count(), '6 others');
  s.keys()[25].act();
  assert.equal(count(), '8 others');
  assert.equal(said(screen({ ...ACME, wait: [ask()] }).keys()[26]), '0 others');
});

test('Others: a press switches the deck, opens the item and goes to its session', () => {
  const at = (n) => `2026-01-0${n}T10:00:00Z`, data = { ...ACME, wait: [
    ask(1, { at: at(9) }), ask(4, { title: 'Publish the pricing page?', bench: 2, session: 21, at: at(5) }), ask(5, { title: 'Rotate the token?', bench: 3, session: null, at: at(4) })
  ] };
  const s = screen(data), press = () => s.keys()[26].act();
  assert.equal(s.keys()[26].go, undefined, 'the press says where to go');
  assert.deepEqual(press(), { type: 'project', projectId: '2', pane: 'terminal', subjectId: '21', askId: '4' });
  assert.deepEqual([s.bench, s.view, s.open], [2, 'bench', 'a4']);
  assert.match(s.keys().slice(0, 8).map(said).join(' '), /^Where do we keep/);
  assert.equal(waves(s), false);
  s.keys()[23].act();
  assert.deepEqual([s.bench, s.view, s.open, said(s.keys()[0])], [2, 'bench', null, 'Publish the pricing page?'], 'Back leads to the new workbench');
  s.update(data);
  assert.equal(s.bench, 2, 'the old string of the Mac does not undo it');
  // The newest is the first workbench's ask now; the one after it has no session.
  assert.equal(press().askId, '1');
  s.keys()[23].act();
  assert.deepEqual(press(), { type: 'project', projectId: '3', pane: 'board', askId: '5' });
  assert.deepEqual([s.bench, s.open], [3, 'a5']);
});

test('Others: an approval opens its run, and a personal one keeps the screen', () => {
  const s = screen({ ...ACME, wait: [], approvals: [{ ...approval(60, null, 'Mine'), at: '2026-01-02T10:00:00Z' }, { ...approval(50, 2, 'Other'), at: '2026-01-01T10:00:00Z' }] });
  s.keys()[15].act();
  assert.deepEqual(s.keys()[26].act(), { type: 'automation_run', automationId: '90', runId: '60' });
  assert.deepEqual([s.bench, s.view, s.open], [1, 'sessions', null]);
  assert.deepEqual(s.keys()[26].act(), { type: 'automation_run', automationId: '90', runId: '50' });
  assert.deepEqual([s.bench, s.view, s.open], [2, 'bench', null]);
  assert.equal(said(s.keys()[0]), 'Waits Other');
});

test('Others: from the picker, at zero, and without the app', () => {
  // On the picker the workbench it came from is elsewhere too; before a first choice there is none.
  for (const published of [ACME.published, null]) {
    const s = picker({ ...ACME, published, appUp: false, wait: [ask(1)] });
    assert.equal(s.keys()[26].act().askId, '1');
    assert.deepEqual([s.bench, s.view, s.open], [1, 'bench', 'a1'], 'the deck switches also when the app does not run');
  }
  assert.deepEqual(screen({ ...ACME, wait: [ask(1)] }).keys()[26], { image: D.others(0, 0, false) });
  // The last item left before the key was drawn again.
  const s = screen(ACME), key = s.keys()[26];
  s.update({ ...ACME, wait: [] });
  assert.equal(key.act(), undefined);
  assert.deepEqual([s.bench, s.open], [1, null]);
});

test('only the automations fail: the third row is empty and the rest works', () => {
  const failed = { ...ACME, automations: null, approvals: [], automationError: 'database is locked' }, s = screen(failed);
  assert.deepEqual(drawn(s.keys(), 16, 24), []);
  assert.deepEqual(drawn(s.keys(), 0, 16), [0, 1, 2, ...range(8, 16)]);
  s.keys()[25].act();
  assert.deepEqual(drawn(s.keys(), 0, 24), range(0, 5));
  // An approval that this read did not have is neither finished nor new.
  const waits = { ...ACME, approvals: [approval(70, 1, 'Nightly check')] }, o = screen(waits);
  for (const data of [failed, waits]) { o.update(data); assert.equal(o.fx, null); }
  o.update(ACME);
  assert.equal(o.fx.kind, 'boom');
  // Nor is it new after a start whose first reads did not have the automations.
  const late = screen(failed);
  for (const data of [failed, waits]) { late.update(data); assert.equal(late.fx, null); }
  late.update({ ...ACME, approvals: [approval(71, 1, 'Nightly check'), ...waits.approvals] });
  assert.deepEqual([late.fx.kind, late.fx.from], ['ripple', 3]);
});

const WAVE = /fill="#(ffb340|30d158)" fill-opacity/;
const waves = (s) => s.keys().some((k) => WAVE.test(k.image));
test('switching starts no wave', () => {
  const s = screen(ACME);
  s.update(opens(2)); assert.equal(waves(s), false, 'by the Mac');
  s.update(opens(1, 6, { ...ACME, wait: [...ACME.wait, ask(8, { bench: 1 })] })); assert.equal(waves(s), false, 'with a new item in the same read');
  s.update(opens(1, 6)); assert.equal(waves(s), true);
  s.enter(2); assert.equal(waves(s), false, 'by the deck, and the wave of the last one ends');
  s.update(opens(1, 6)); assert.equal(waves(s), false);
  s.keys()[25].act(); assert.equal(waves(s), false);
  s.keys()[25].act(); assert.equal(waves(s), false);
  s.enter(1); s.keys()[15].act();
  s.update({ ...ACME, sessions: ACME.sessions.slice(0, 8), wait: [...ACME.wait, ask(9)] });
  assert.deepEqual([s.view, waves(s)], ['bench', false], 'by the read that closes all sessions');
});

test('a new item starts the ripple from its key, only in the workbench on screen', () => {
  const s = screen(ACME), here = ask(8, { title: 'New here' }), there = ask(9, { bench: 2, title: 'New there' });
  s.update({ ...ACME, wait: [...ACME.wait, there] });
  assert.equal(s.fx, null);
  // The item of another workbench stands before it in the list: the place on the row counts.
  s.update({ ...ACME, wait: [there, ...ACME.wait.slice(0, 3), here, ...ACME.wait.slice(3)] });
  assert.deepEqual([s.fx.kind, s.fx.from], ['ripple', 3]);
  s.fx = null;
  s.update({ ...ACME, wait: [...ACME.wait.slice(0, 3), here] });
  assert.equal(s.fx, null, 'those that left are elsewhere');
  s.update({ ...ACME, approvals: [approval(70, 1, 'Nightly check')], wait: [...ACME.wait.slice(0, 3), here] });
  assert.deepEqual([s.fx.kind, s.fx.from], ['ripple', 4], 'an approval too');
  // What arrives while another screen is on the deck is not news when the workbench is back.
  for (const key of [15, 25]) {
    const o = screen(ACME);
    o.keys()[key].act();
    o.update({ ...ACME, wait: [...ACME.wait, here] });
    assert.equal(waves(o), false);
  }
});

test('wants(): the asks and the requests to read next', async () => {
  const r = rig(), s = card(request(), r.answers);
  assert.deepEqual([s.wants(), s.unsettled], [{ watch: [], requests: [5], reply: false }, false]);
  await r.ready();
  s.answers.press(ask(), 0);
  assert.deepEqual([s.wants(), s.unsettled], [{ watch: [1], requests: [5], reply: false }, true]);
});

test('a locked Mac draws nothing on any view, and the unlock brings the view back', () => {
  for (const key of [15, 25]) {
    const s = screen(ACME);
    s.keys()[key].act();
    const before = s.keys().map((k) => k.image);
    s.update(LOCKED);
    blank(s.keys());
    s.update(ACME);
    assert.deepEqual(s.keys().map((k) => k.image), before);
  }
});
