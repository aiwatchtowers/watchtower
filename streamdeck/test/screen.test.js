// What the 32 keys show for a fixed snapshot. The committed pictures are sheets of 8 x 4 keys;
// after a deliberate change of the look, rewrite them with UPDATE_SNAPSHOTS=1 make deck-test.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const path = require('node:path');
const { BIN, OTHER_KEY_ID, option, ask, review, request, snapshot, rig, settle, matches, session, SNAPSHOT, LOCKED, screen, card, words, said, blank, EMPTY, ACME, drawn, auto, approval, opens } = require('./support.js');
const { Screen } = require(path.join(BIN, 'screen.js')), D = require(path.join(BIN, 'draw.js'));

test('the screen of an ask with three options', () => {
  matches('ask.svg', card(ask()).keys());
});

test('the screen of an ask with two options', () => {
  const keys = card(ask(1, { options: ask().options.slice(0, 2) })).keys();
  matches('ask-two.svg', keys);
  assert.deepEqual(keys[24], { image: D.svg('') });
});

test('a long question ends in an ellipsis', () => {
  const question = 'Where do we keep the draft text before it is sent, ' + 'and who may read it there, '.repeat(9) + 'if at all?';
  const keys = card(ask(1, { question })).keys();
  assert.match(said(keys[7]), /…$/);
  assert.equal(said(keys[8]), 'In the database');
  matches('ask-long.svg', keys);
});

test('a recommended option is first, and without a description it says Best pick. alone', () => {
  const keys = card(ask(1, { options: [option(0, 'In a file', 'Simple to read by hand.'), option(1, 'In the database', '', true)] })).keys();
  assert.equal(said(keys[8]), 'In the database');
  assert.equal(said(keys[9]), 'Best pick.');
  assert.equal(said(keys[10]), '');
  assert.equal(said(keys[16]), 'In a file');
  matches('ask-best-pick.svg', keys);
});

test('the switch is off: Turn on in Settings opens the ask on the Mac', () => {
  const keys = card(ask(), undefined, { keyID: null }).keys();
  matches('ask-off.svg', keys);
  assert.equal(said(keys[8]), 'Turn on in Settings');
  assert.deepEqual(keys[8].go, keys[31].go);
  assert.equal(keys[8].act, undefined);
  for (const i of [16, 24]) assert.deepEqual(keys[i], { image: D.svg('') });
});

test('an ask the deck cannot answer: Open on Mac', () => {
  const full = card(ask(1, { quick: false })).keys(), chat = card(ask(1, { quick: false, options: [] })).keys();
  matches('ask-open.svg', full);
  matches('ask-open.svg', chat);
  assert.equal(said(full[8]), 'Open on Mac');
  assert.deepEqual(full[8].go, { type: 'project', projectId: '1', pane: 'terminal', subjectId: '1', askId: '1' });
  // With the switch off too: turning it on would not help.
  assert.equal(said(card(ask(1, { quick: false }), undefined, { keyID: null }).keys()[8]), 'Open on Mac');
});

// The keys of a review that the deck cannot approve.
const OPEN_ROWS = [['questions', 'It has questions to answer.'], ['open', 'The review has open points.'], ['other', 'Look at this review on your Mac.']];
const beside = (keys) => [9, 10, 11, 12, 13, 14].map((i) => said(keys[i])).join(' ').trim();
const ROUTE = { type: 'project', projectId: '1', pane: 'terminal', subjectId: '3', askId: '1' };
// Title on top, Back on 23, On Mac on 31, and nothing on the rows between.
function frameOf(s, title = 'Search spec: results on every keystroke') {
  const keys = s.keys();
  assert.equal(keys.slice(0, 8).map(said).join(' ').trim(), title);
  for (let i = 15; i < 31; i++) if (i !== 23) assert.deepEqual(keys[i], { image: D.svg('') }, `key ${i}`);
  assert.equal(said(keys[23]), 'Back');
  assert.equal(said(keys[31]), 'On Mac');
  assert.deepEqual(keys[31].go, ROUTE);
  return keys;
}

test('a finished review: Approve, with its document type beside it', () => {
  for (const [docType, word] of [['spec', 'Spec'], ['design', 'Design'], ['plan', 'Plan'], ['other', 'Document'], ['', 'Document']]) {
    const keys = frameOf(card(review(1, { docType })));
    assert.equal(said(keys[8]), 'Approve');
    assert.equal(keys[8].image, D.state('approve'));
    assert.equal(typeof keys[8].act, 'function');
    assert.equal(keys[8].go, undefined);
    assert.equal(beside(keys), `${word}. Read it on your Mac, then press.`);
  }
  matches('review-ready.svg', card(review()).keys());
});

test('pressing a review opens it on the Mac and on the deck; Back closes it', () => {
  const s = screen({ ...SNAPSHOT, wait: [review()] }), key = s.keys()[0];
  assert.deepEqual(key.go, ROUTE);
  key.act();
  frameOf(s)[23].act();
  assert.equal(s.open, null);
});

test('a review the deck cannot approve: Open on Mac and one reason, with the switch on or off', () => {
  for (const [value, reason] of OPEN_ROWS) for (const extra of [{}, { keyID: null }]) {
    const keys = frameOf(card(review(1, { review: value, question: 'Which one?' }), undefined, extra));
    assert.equal(said(keys[8]), 'Open on Mac', value);
    assert.deepEqual([keys[8].go, keys[8].act], [ROUTE, undefined]);
    assert.equal(beside(keys), reason);
  }
  matches('review-open.svg', card(review(1, { review: 'open' })).keys());
});

test('a finished review with the switch off: Turn on in Settings', () => {
  const keys = frameOf(card(review(), undefined, { keyID: null }));
  assert.equal(said(keys[8]), 'Turn on in Settings');
  assert.deepEqual([keys[8].go, keys[8].act], [ROUTE, undefined]);
  assert.equal(beside(keys), '');
});

// A review on the screen after a press on Approve, by the state its key then has.
const judged = (status, verdict) => ({ watched: new Map([[1, { status, labels: [], verdict }]]) });
const READ_IT = 'Spec. Read it on your Mac, then press.', LOOK = 'Look at this review on your Mac.';
const APPROVALS = [
  ['sending', 'Sending', READ_IT, async () => approving()],
  ['approved', 'Approved', READ_IT, async () => { const o = await approving(); o.read(judged('answered', 'approved')); return o; }],
  ['closed', 'Already closed', READ_IT, async () => { const o = await approving(); o.read(judged('answered', 'changes')); return o; }],
  ['failed', 'Not sent', LOOK, async () => { const o = await approving(); o.pass(8000); return o; }],
  ['seeMac', 'See Mac', READ_IT, async () => refused(8, review())]
];
async function approving(post) {
  const o = await opened(post, review());
  await o.press(8);
  return o;
}

for (const [name, label, text, reach] of APPROVALS) {
  test(`after Approve: ${label}`, async () => {
    const { s } = await reach(), keys = frameOf(s);
    assert.equal(keys[8].image, D.state(name));
    assert.equal(said(keys[8]), label);
    assert.deepEqual(Object.keys(keys[8]), ['image'], 'no press');
    assert.equal(beside(keys), text);
    if (name === 'approved' || name === 'failed') matches(`review-${name}.svg`, keys);
  });
}

test('Approved and Already closed stay 2 s, then the main screen', async () => {
  for (const verdict of ['approved', 'changes']) {
    const o = await approving();
    o.read({}); // left the list; this read did not know of the press
    assert.equal(said(o.s.keys()[8]), 'Sending');
    o.read(judged('answered', verdict));
    for (let i = 0; i < 9; i++) { assert.equal(o.s.keys()[8].image, D.state(verdict === 'approved' ? 'approved' : 'closed'), 'no wave'); o.s.tick(); }
    o.pass(1999);
    assert.equal(o.s.open, 'a1');
    o.pass(1);
    assert.equal(o.s.open, null);
  }
});

test('Not sent, then Approve is live again on the same screen', async () => {
  const o = await approving();
  o.pass(8000);
  o.pass(1999);
  assert.equal(said(o.s.keys()[8]), 'Not sent');
  o.pass(1);
  assert.equal(said(o.s.keys()[8]), 'Approve');
  assert.equal(beside(o.s.keys()), READ_IT);
  await o.press(8);
  assert.equal(o.r.posted.length, 2);
});

test('a write that lands during Not sent shows Approved on its screen', async () => {
  const o = await approving();
  o.pass(8000);
  o.read(judged('answered', 'approved'));
  assert.equal(o.s.open, 'a1');
  assert.equal(said(o.s.keys()[8]), 'Approved');
});

test('a review that stops being ready changes its key at the next update', async () => {
  for (const [value, reason] of OPEN_ROWS) {
    const stopped = { wait: [review(1, { review: value })] };
    const live = await opened(undefined, review());
    live.read(stopped);
    assert.equal(said(live.s.keys()[8]), 'Open on Mac');
    assert.equal(beside(live.s.keys()), reason);
    const o = await approving();
    o.read(stopped);
    assert.equal(said(o.s.keys()[8]), 'Sending');
    assert.equal(beside(o.s.keys()), READ_IT);
    o.pass(8000);
    assert.equal(said(o.s.keys()[8]), 'Not sent');
    o.pass(2000);
    assert.equal(said(o.s.keys()[8]), 'Open on Mac');
  }
});

test('closed while the key is read', async () => {
  const r = rig(), s = card(review(), r.answers);
  r.answers.update({ ...SNAPSHOT, wait: [review()] });
  s.keys()[8].act();
  assert.equal(said(s.keys()[8]), 'Sending');
  s.update({ ...SNAPSHOT, wait: [] });
  assert.equal(s.open, null);
  await r.give();
  s.tick();
  assert.equal(s.open, null);
  assert.deepEqual(r.posted, []);
  assert.equal(r.answers.state(1), null);
});

test('the switch turned off while the key of an approval is read: Turn on in Settings', async () => {
  const r = rig(), s = card(review(), r.answers);
  s.keys()[8].act();
  s.update({ ...SNAPSHOT, wait: [review()], keyID: null });
  assert.equal(said(s.keys()[8]), 'Turn on in Settings');
  await r.give();
  assert.deepEqual([said(s.keys()[8]), r.posted], ['Turn on in Settings', []]);
});

// The item is open and the app gives its key; press(i) presses key i and lets the read of the key end.
async function opened(post, item = ask()) {
  const r = rig({ post });
  await r.ready();
  const s = card(item, r.answers), press = async (i) => { const go = s.keys()[i].act(); await settle(); return go; };
  return { r, s, press, read: (extra) => s.update({ ...SNAPSHOT, wait: [], ...extra }), pass: (ms) => { r.clock.ms += ms; s.tick(); s.fx = null; } };
}
// The same, but the app refuses the key of a press on key i.
async function refused(i, item = ask()) {
  const o = await opened(undefined, item);
  o.r.trusted = false;
  o.s.keys()[i].act();
  await o.r.refuse();
  return o;
}
const result = (status, ...labels) => ({ watched: new Map([[1, { status, labels }]]) });

test('the option keys in every state', async () => {
  const rows = [], add = (s) => { const k = s.keys(); rows.push(k[8], k[16], k[24]); };
  add(card(ask()));
  let o = await refused(8); add(o.s);
  assert.equal(said(o.s.keys()[8]), 'See Mac');
  o = await opened();
  await o.press(8); add(o.s);
  o.read(result('answered', 'In the database')); add(o.s);
  o = await opened();
  await o.press(8); o.read(result('withdrawn')); add(o.s);
  o = await opened();
  await o.press(8); o.pass(8000); add(o.s);
  add(card(ask(), undefined, { keyID: null })); add(card(ask(1, { quick: false })));
  matches('states.svg', rows, 3);
});

// One screen in each state an option can be in after a press on the first one.
const STATES = {
  seeMac: async () => (await refused(8)).s,
  sending: async () => { const o = await opened(); await o.press(8); return o.s; },
  sent: async () => { const o = await opened(); await o.press(8); o.read(result('answered', 'In the database')); return o.s; },
  closed: async () => { const o = await opened(); await o.press(8); o.read(result('withdrawn')); return o.s; },
  failed: async () => { const o = await opened(); await o.press(8); o.pass(8000); return o.s; }
};

test('descriptions, Back and On Mac stay in every state', async () => {
  const before = card(ask()).keys();
  for (const [name, reach] of Object.entries(STATES)) {
    const s = await reach(), keys = s.keys();
    assert.equal(keys[8].image, D.state(name));
    for (let i = 0; i < 32; i++) if (![8, 16, 24].includes(i)) assert.equal(keys[i].image, before[i].image, `${name}, key ${i}`);
    assert.deepEqual(keys[31].go, before[31].go, name);
    keys[23].act();
    assert.equal(s.open, null, name);
    assert.equal(s.answers.state(1).name, name, 'Back does not take the answer back');
  }
});

test('only an option drawn live has a press', async () => {
  const live = card(ask()).keys();
  for (const i of [8, 16, 24]) assert.equal(typeof live[i].act, 'function');
  for (const [name, reach] of Object.entries(STATES)) {
    const keys = (await reach()).keys();
    for (const i of [8, 16, 24]) assert.deepEqual(Object.keys(keys[i]), ['image'], `${name}, key ${i}`);
  }
});

test('no wave runs over a result', async () => {
  for (const [extra, name] of [[result('withdrawn'), 'closed'], [result('answered', 'In the database'), 'sent'], [{ wait: [ask(1), ask(2)] }, 'sending']]) {
    const o = await opened();
    await o.press(8);
    const plain = o.s.keys().map((k) => k.image);
    o.read(extra);
    for (let i = 0; i < 9; i++) {
      const keys = o.s.keys();
      assert.equal(keys[8].image, D.state(name), `${name}, frame ${i}`);
      assert.equal(keys[0].image, plain[0]);
      o.s.tick();
    }
    keysAfterBack(o.s);
  }
  // A wave that already runs ends at the press.
  const o = await opened();
  o.s.update({ ...SNAPSHOT, wait: [ask(1), ask(2)] });
  await o.press(8);
  o.s.tick();
  assert.equal(o.s.keys()[8].image, D.state('sending'));
});
// The main screen after a result starts without the rest of a wave.
function keysAfterBack(s) {
  s.keys()[23].act();
  assert.doesNotMatch(s.keys().map((k) => k.image).join(''), /fill="#(ffb340|30d158)" fill-opacity/);
}

test('the answer is shown on its own screen after the ask left the list, then the main screen', async () => {
  for (const [labels, word] of [[['In the database'], 'Sent'], [['In a file'], 'Already closed']]) {
    const o = await opened();
    await o.press(8);
    o.read({}); // left the open list; this read did not know of the press
    assert.equal(said(o.s.keys()[8]), 'Sending');
    o.read(result('answered', ...labels));
    assert.equal(said(o.s.keys()[8]), word);
    o.pass(1999);
    assert.equal(o.s.open, 'a1');
    o.pass(1);
    assert.equal(o.s.open, null);
    assert.equal(said(o.s.keys()[25]), 'Benches');
  }
});

test('the open ask follows the newest read of it', async () => {
  const o = await opened();
  o.read({ wait: [ask(1, { options: [option(0, 'In a table'), option(1, 'B')] })] });
  assert.equal(said(o.s.keys()[8]), 'In a table');
});

test('a result does not close the screen of another ask', async () => {
  const o = await opened(), both = [ask(1), ask(2, { title: 'Another one' })];
  await o.press(8);
  await o.press(23);
  o.read({ wait: both });
  o.s.fx = null;
  await o.press(1);
  o.read({ wait: [both[1]], ...result('answered', 'In the database') });
  o.pass(2000);
  assert.equal(o.s.open, 'a2');
});

test('an ask closed elsewhere before a press goes back to the main screen', async () => {
  const o = await opened();
  o.read({});
  assert.equal(o.s.open, null);
});

test('Not sent, then the options are live again on the same screen', async () => {
  const o = await opened();
  await o.press(8);
  o.pass(8000);
  assert.equal(said(o.s.keys()[8]), 'Not sent');
  o.pass(2000);
  assert.equal(o.s.open, 'a1');
  assert.equal(said(o.s.keys()[8]), 'In the database');
  await o.press(16);
  assert.equal(o.r.posted.at(-1).option, 1);
});

test('Not sent stays on its screen after the ask left the list, then the main screen', async () => {
  for (const item of [ask(), review()]) {
    for (const [late, word] of [[null], [{ status: 'answered', labels: ['In the database'], verdict: 'approved' }, item.kind === 'review' ? 'Approved' : 'Sent']]) {
      const o = await opened(undefined, item);
      await o.press(8);
      o.pass(8000);
      o.read({ watched: new Map([[1, { status: 'open', labels: [], verdict: null }]]) }); // its row was read a moment earlier than the list
      assert.equal(o.s.open, 'a1');
      const keys = o.s.keys();
      assert.equal(said(keys[8]), 'Not sent');
      assert.deepEqual(keys.flatMap((k, i) => (k.act ? [i] : [])), [23], 'only Back acts');
      if (late) {
        o.read({ watched: new Map([[1, late]]) });
        assert.equal(said(o.s.keys()[8]), word);
      }
      o.pass(1999);
      assert.equal(o.s.open, 'a1');
      o.pass(1);
      assert.equal(o.s.open, null, 'no live key for an ask that is gone');
      assert.equal(said(o.s.keys()[25]), 'Benches');
    }
  }
});

test('the Mac locks during sending', async () => {
  // Unlocked in time: the read that unlocks the deck also brings the result.
  let o = await opened();
  await o.press(8);
  o.s.update(LOCKED);
  blank(o.s.keys());
  o.pass(9000);
  o.read(result('answered', 'In the database'));
  assert.equal(said(o.s.keys()[8]), 'Sent');
  // Unlocked later: an answered ask is gone, an open one can be pressed again.
  for (const [wait, open] of [[[], null], [[ask()], 'a1']]) {
    o = await opened();
    await o.press(8);
    o.s.update(LOCKED);
    o.pass(8000); o.pass(2000); o.pass(60000);
    blank(o.s.keys());
    o.read({ wait });
    assert.equal(o.s.open, open);
  }
  o.s.fx = null;
  assert.equal(said(o.s.keys()[8]), 'In the database');
});

test('the switch turned off while the key is read shows Turn on in Settings', async () => {
  const r = rig(), s = card(ask(), r.answers);
  s.keys()[8].act();
  s.update({ ...SNAPSHOT, wait: [ask()], keyID: null });
  assert.equal(said(s.keys()[8]), 'Turn on in Settings');
  s.update({ ...SNAPSHOT, wait: [ask()], keyID: OTHER_KEY_ID });
  assert.equal(said(s.keys()[8]), 'In the database', 'the old press is over');
  await r.give();
  assert.deepEqual([said(s.keys()[8]), r.posted], ['In the database', []]);
});

test('ask texts are escaped, and what XML forbids is replaced', () => {
  const bad = '<b>&"\u0007\ud83d';
  const keys = card(ask(1, { question: bad, options: [option(0, bad, bad), option(1, 'B')] })).keys();
  for (const i of [0, 8, 9]) assert.equal(said(keys[i]), '&lt;b&gt;&amp;&quot;\ufffd\ufffd', `key ${i}`);
  encodable(keys);
});

test('a locked Mac draws 32 empty keys that do nothing', () => {
  const keys = screen({ ...SNAPSHOT, locked: true }).keys();
  assert.equal(keys.length, 32);
  for (const k of keys) assert.deepEqual(k, { image: D.svg('') });
});

test('a failed read: No data, the logo and the limits, and the workbench is kept', () => {
  const s = screen(ACME), before = s.keys();
  before[15].act();
  s.error = 'x'; // what plugin.js sets when a read throws
  const keys = s.keys();
  assert.deepEqual(keys[11], { image: D.button('No') });
  assert.deepEqual(keys[12], { image: D.button('data') });
  for (const i of [24, 30, 31]) assert.deepEqual(keys[i], before[i], `key ${i}`);
  keys.forEach((k, i) => { if (![11, 12, 24, 30, 31].includes(i)) assert.deepEqual(k, { image: D.svg('') }, `key ${i}`); });
  s.update(ACME);
  assert.deepEqual([s.bench, s.view], [1, 'sessions']);
  // The first read fails: the same, and a failed read after a locked one draws no limit.
  const first = new Screen(rig().answers);
  first.error = 'x';
  assert.deepEqual(drawn(first.keys()), [11, 12, 24, 30, 31]);
  s.update(LOCKED);
  s.error = 'x';
  assert.deepEqual(drawn(s.keys()), [11, 12]);
});

// Every picture goes through encodeURIComponent in the frame timer: half a surrogate pair throws there.
const encodable = (keys) => keys.forEach((k, i) => assert.doesNotThrow(() => encodeURIComponent(k.image), `key ${i}`));
const ROCKETS = '\u{1F680}'.repeat(8);

test('a title of emoji is wrapped by code point', () => {
  const s = screen({
    ...SNAPSHOT, sessions: [session(1, 'green', 'work', ROCKETS)],
    wait: [ask(1, { title: ROCKETS, question: ROCKETS, options: [option(0, ROCKETS, ROCKETS), option(1, 'B')] })]
  });
  encodable(s.keys());
  s.keys()[0].act();
  encodable(s.keys());
});

test('a question cut with an ellipsis keeps its last emoji whole', () => {
  const question = '\u{1F680} '.repeat(600);
  const s = screen({ ...SNAPSHOT, wait: [{ ...SNAPSHOT.wait[0], question }] });
  s.keys()[0].act();
  const keys = s.keys();
  assert.match(keys[7].image, /…<\/text>/);
  encodable(keys);
});

const FLAG = '\u{1F1FA}\u{1F1E6}', FAMILY = '\u{1F468}\u200D\u{1F469}\u200D\u{1F467}', ACCENT = 'e\u0301';

test('flags, joined emoji and accents are cut whole', () => {
  for (const one of [FLAG, FAMILY, ACCENT]) {
    const lines = D.tape(one.repeat(40), 8).flatMap((image) => words({ image }));
    assert.ok(lines.length > 2);
    for (const line of lines) assert.equal(line.replaceAll(one, '').replace(/-$/, ''), '', JSON.stringify(line));
    assert.equal(lines.join('').replaceAll('-', ''), one.repeat(40));
  }
  const cut = D.tape((FLAG + ' ').repeat(900), 2).map((image) => said({ image })).join(' ');
  assert.equal(cut.replaceAll(FLAG, '').trim(), '…');
});

test('a line of emoji stays inside the key', () => {
  // Apple Color Emoji is one em wide from 27 px up, the sizes the deck draws.
  for (const one of [FLAG, FAMILY, '\u{1F680}', '\u2764\ufe0f', '1\ufe0f\u20e3']) {
    for (const image of [...D.tape(one.repeat(40), 8), D.option(one.repeat(8), 0)]) {
      const size = +image.match(/font-size="([\d.]+)"/)[1];
      for (const line of words({ image })) assert.ok(line.split(one).length - 1 <= 124 / size, `${line} at ${size}`);
    }
  }
});

test('a line that ends in an ellipsis stays inside the key', () => {
  const last = words({ image: D.tape(('i'.repeat(15) + ' ').repeat(200), 1)[0] }).at(-1), W = require(path.join(BIN, 'widths.json'));
  assert.match(last, /…$/);
  assert.ok([...last].reduce((sum, c) => sum + W[c], 0) * 33 / 1000 <= 124, last);
});

test('the work of wrapping a long word grows with its length, not with its square', () => {
  // draw.js reads a letter's width from this table once for each time it measures the letter.
  const W = require(path.join(BIN, 'widths.json')), q = W.q;
  const reads = (length) => {
    let count = 0;
    Object.defineProperty(W, 'q', { configurable: true, enumerable: true, get() { count++; return q; } });
    try { D.tape('q'.repeat(length), 8); } finally { Object.defineProperty(W, 'q', { configurable: true, enumerable: true, writable: true, value: q }); }
    return count;
  };
  const once = reads(900);
  assert.ok(once >= 900 && once <= 900 * 6, `${once} reads`);
  assert.ok(reads(1800) <= once * 2.1);
});

test('a locked first snapshot blanks the deck, and unlocking draws it', () => {
  const s = screen(LOCKED);
  assert.equal(s.keys().length, 32);
  blank(s.keys());
  s.update(SNAPSHOT);
  assert.deepEqual(s.keys().map((k) => k.image), screen().keys().map((k) => k.image));
});

test('locking and unlocking keeps the open ask and starts no wave', () => {
  const s = screen();
  s.keys()[0].act();
  const before = s.keys().map((k) => k.image);
  s.update(LOCKED);
  blank(s.keys());
  s.update(SNAPSHOT);
  assert.equal(s.fx, null);
  assert.equal(s.open, 'a1');
  assert.deepEqual(s.keys().map((k) => k.image), before);
});

const ring = (level) => D.plan('Claude', level);

test('a full week is a full circle', () => {
  for (const level of [100, 99.99, 104]) {
    assert.match(ring(level), /<circle cx="72" cy="72" r="58" fill="none" stroke="#ff453a"/, String(level));
    assert.doesNotMatch(ring(level), /<path/);
  }
  assert.match(ring(99), /<path d="M72 14A58 58 0 1 1 68\.4 14\.1"/);
});

test('an unknown week is the grey ring with a dash', () => {
  const s = new Screen(rig().answers);
  s.update(SNAPSHOT);
  const key = s.keys()[30].image;
  assert.equal(key, ring(null));
  assert.match(key, /stroke="#2a2e38"/);
  assert.match(key, />–<\/text>/);
  assert.match(key, />Claude<\/text>/);
  assert.doesNotMatch(key, /<path|%|#30d158/);
});

test('both limits, one missing, none after a failure', () => {
  const s = screen(), limits = () => [30, 31].map((i) => said(s.keys()[i]));
  assert.deepEqual(limits(), ['22% Claude', '11% Codex']);
  for (const i of [30, 31]) assert.deepEqual(s.keys()[i].go, { type: 'plan_usage' });
  s.limits({ claude: null, codex: 0 });
  assert.deepEqual(limits(), ['– Claude', '0% Codex']);
  s.limits({ claude: null, codex: null });
  assert.deepEqual(limits(), ['– Claude', '– Codex']);
});

// An agent's request on the screen.
const AGENT_ROUTE = { type: 'project', projectId: '1', pane: 'terminal', subjectId: '1' };
const bare = (session = 1) => ({ key: 'p' + session, kind: 'hand', title: 'Export to CSV', bench: 1, session });
const good = (wait, requests = [], answered = []) => ({ ...SNAPSHOT, wait, requests: new Map(requests), requestError: '', answered: new Set(answered) });
const broken = (wait) => ({ ...SNAPSHOT, wait, requests: null, requestError: 'database is locked', answered: new Set() });
const SETTINGS = request(5, { tool: 'Edit', summary: '/Users/me/acme/.claude/settings.json' });
const below = (keys) => [27, 28, 29, 30].map((i) => said(keys[i])).join(' ').trim();
const live = (keys) => keys.flatMap((k, i) => (k.act ? [i] : []));
// The request is open and the app gives its key.
async function asked(item = request(), post) {
  const o = await opened(post, item);
  return { ...o, read: (data) => o.s.update(data) };
}

test("an agent's request: every key", () => {
  const s = card(request()), keys = s.keys();
  assert.equal(said(keys[0]), 'Bash');
  assert.equal(said(keys[1]), 'Export to CSV');
  for (const i of [2, 3, 4, 5, 6, 7]) assert.deepEqual(keys[i], EMPTY);
  assert.deepEqual(keys.slice(8, 11).map((k) => k.image), D.request(request().summary));
  for (let i = 11; i < 23; i++) assert.deepEqual(keys[i], EMPTY, `key ${i}`);
  assert.equal(said(keys[23]), 'Back');
  assert.equal(keys[24].image, D.state('allowOnce'));
  assert.equal(said(keys[24]), 'Allow');
  assert.deepEqual(keys[25], EMPTY);
  assert.equal(keys[26].image, D.state('deny'));
  assert.equal(said(keys[26]), 'Deny');
  for (const i of [27, 28, 29, 30]) assert.deepEqual(keys[i], EMPTY);
  assert.equal(said(keys[31]), 'On Mac');
  assert.deepEqual(keys[31].go, AGENT_ROUTE);
  assert.deepEqual(live(keys), [23, 24, 26]);
  assert.deepEqual([keys[24].go, keys[26].go], [undefined, undefined]);
  matches('permission-allow.svg', keys);
  keys[23].act();
  assert.equal(s.open, null);
});

test('a title of any length stays on keys 1 to 7, and a request on 8 to 22', () => {
  const s = card(request(5, { title: 'word '.repeat(200), summary: 'npm run build '.repeat(100), tool: 'mcp__example__'.repeat(20) })), keys = s.keys();
  assert.match(said(keys[7]), /…$/);
  assert.match(said(keys[22]), /…$/);
  assert.equal(said(keys[23]), 'Back');
  assert.notDeepEqual(keys[1].image, keys[0].image);
});

const BLOCKED = [
  ['shortened', request(5, { clipped: true }), 'Too long to read here.'],
  ['a settings file', SETTINGS, 'It changes agent or shell settings.'],
  ['a character without a width', request(5, { summary: 'echo \t1' }), 'Read it on your Mac.'],
  ['too long', request(5, { summary: 'npm run build '.repeat(100) }), 'Too long to read here.']
];
for (const [what, item, words] of BLOCKED) {
  test(`no Allow, but Deny: ${what}`, async () => {
    const o = await asked(item), keys = o.s.keys();
    assert.equal(keys[24].image, D.state('open'));
    assert.equal(said(keys[24]), 'Open on Mac');
    assert.deepEqual([keys[24].go, keys[24].act], [AGENT_ROUTE, undefined]);
    assert.equal(below(keys), words);
    assert.deepEqual(live(keys), [23, 26]);
    assert.deepEqual(keys[8].image, D.request(item.summary)[0]);
    if (item === SETTINGS) matches('permission-blocked.svg', keys);
    await o.press(26);
    assert.deepEqual(o.r.posted.map((m) => [m.request, m.behavior]), [[5, 'deny']]);
    assert.equal(said(o.s.keys()[26]), 'Sending');
    assert.deepEqual(o.s.keys()[24], EMPTY);
  });
}

test('the switch is off: Turn on in Settings, no Deny, and the request can be read', () => {
  for (const [item, words] of [[request(), ''], [SETTINGS, 'It changes agent or shell settings.']]) {
    const keys = card(item, undefined, { keyID: null }).keys();
    assert.equal(said(keys[24]), 'Turn on in Settings');
    assert.deepEqual([keys[24].go, keys[24].act], [AGENT_ROUTE, undefined]);
    assert.deepEqual(keys[26], EMPTY);
    assert.deepEqual(D.request(item.summary), keys.slice(8, 23).map((k) => k.image).filter((x) => x !== EMPTY.image));
    assert.equal(below(keys), words);
  }
});

test('the pressed key shows the state, and the other one is dark and dead', async () => {
  for (const [behavior, at, other] of [['allow', 24, 26], ['deny', 26, 24]]) {
    const shows = (s, name) => {
      const keys = s.keys();
      assert.equal(keys[at].image, D.state(name), name);
      assert.deepEqual(keys[other], EMPTY, name);
      assert.deepEqual(live(keys), [23], name);
      assert.equal(keys[8].image, D.request(request().summary)[0]);
    };
    shows((await refused(at, request())).s, 'seeMac');
    let o = await asked();
    await o.press(at);
    assert.equal(o.r.posted[0].behavior, behavior);
    shows(o.s, 'sending');
    o.pass(8000);
    shows(o.s, 'failed');
    o.pass(2000);
    assert.deepEqual(live(o.s.keys()), [23, 24, 26], 'both live again');
    for (const name of ['allowed', 'denied']) {
      o = await asked();
      await o.press(at);
      o.read(good([], [[5, name]]));
      shows(o.s, name);
      if (name === 'allowed' && at === 24) matches('permission-allowed.svg', o.s.keys());
      o.pass(1999);
      shows(o.s, name);
      o.pass(1);
      assert.equal(o.s.open, null);
    }
  }
  assert.deepEqual(['allowed', 'denied'].map((x) => said({ image: D.state(x) })), ['Allowed', 'Denied']);
});

// Already closed stands on the pressed key, and on Allow's when none was pressed.
const over = (keys, at = 24) => {
  assert.equal(said(keys[at]), 'Already closed');
  assert.deepEqual([keys[25], keys[50 - at]], [EMPTY, EMPTY]);
  assert.deepEqual(live(keys), [23]);
};

test('a newer request does not take the key', async () => {
  const next = request(6, { summary: 'rm -r build' });
  for (const pressed of [null, 24, 26]) for (const status of ['answered_on_mac', ...(pressed ? [] : ['pending'])]) {
    const o = await asked(), drawn = o.s.keys(); // the owner's finger is on these
    if (pressed) await o.press(pressed);
    const posted = o.r.posted.length;
    o.read(good([next], [[5, status]]));
    drawn[24].act(); drawn[26].act();
    assert.equal(o.r.posted.length, posted, 'both keys are dead');
    over(o.s.keys(), pressed || 24);
    if (!pressed && status !== 'pending') matches('permission-closed.svg', o.s.keys());
    assert.deepEqual(o.s.keys()[8].image, D.request(request().summary)[0], 'the old text');
    o.pass(1999);
    o.read(good([next], [[5, status]]));
    over(o.s.keys(), pressed || 24);
    o.pass(1);
    assert.equal(o.s.open, null);
    assert.equal(said(o.s.keys()[25]), 'Benches');
    await o.press(0);
    assert.deepEqual(o.s.keys()[8].image, D.request('rm -r build')[0]);
    await o.press(26);
    assert.equal(o.r.posted.at(-1).request, 6);
  }
});

test('a request decided elsewhere before any press: Already closed', async () => {
  for (const status of ['allowed', 'denied', 'answered_on_mac', 'expired', null]) {
    const o = await asked();
    o.read(good([], [[5, status]]));
    over(o.s.keys());
    o.pass(2000);
    assert.equal(o.s.open, null);
  }
  // Also while the key is read: nothing was sent yet.
  const r = rig(), s = card(request(), r.answers);
  s.keys()[24].act();
  s.update(good([], [[5, 'allowed']]));
  over(s.keys());
  await r.give();
  over(s.keys());
  assert.deepEqual(r.posted, []);
});

test('an agent that stops waiting while its request is still pending: the main screen', async () => {
  const o = await asked();
  o.read(good([], [[5, 'pending']]));
  assert.equal(o.s.open, null);
});

test('a decision stored after Not sent is over is shown as it is stored', async () => {
  const o = await asked();
  await o.press(24); o.pass(8000); o.pass(2000);
  o.read(good([], [[5, 'allowed']]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
  o.pass(2000);
  assert.equal(o.s.open, null);
});

test('two agents wait: a press answers the one on the screen', async () => {
  const two = [request(6, { session: 2, title: 'Search spec' }), request(5)], o = await asked();
  await o.press(23);
  o.read(good(two));
  o.s.fx = null;
  await o.press(1);
  assert.deepEqual(o.s.requests, [5]);
  await o.press(26);
  assert.deepEqual(o.r.posted.map((m) => [m.request, m.session]), [[5, 1]]);
  o.read(good([two[0]], [[5, 'denied']], [1]));
  assert.equal(said(o.s.keys()[26]), 'Denied');
  o.pass(2000);
  await o.press(0);
  assert.deepEqual(live(o.s.keys()), [23, 24, 26], 'the other one is untouched');
});

test('the open request is asked for, with those whose result is unknown, each once', async () => {
  const o = await asked();
  assert.deepEqual(o.s.requests, [5]);
  await o.press(24);
  assert.deepEqual(o.s.requests, [5]);
  await o.press(23);
  assert.deepEqual(o.s.requests, [5], 'Back does not take the press back');
  o.read(good([request(5), request(6, { session: 2 })], [[5, 'pending']]));
  o.s.fx = null;
  await o.press(1);
  assert.deepEqual(o.s.requests, [6, 5]);
  await o.press(23);
  o.pass(8000); o.pass(2000);
  assert.deepEqual(o.s.requests, []);
  assert.deepEqual(card(ask()).requests, []);
  assert.deepEqual(card(bare()).requests, []);
});

test('a failed read of the requests leaves the open screen as it is', async () => {
  const same = (o, before) => assert.deepEqual(o.s.keys().map((k) => k.image), before);
  // Not pressed, with an agent that is or is not in the list.
  let o = await asked(), before = o.s.keys().map((k) => k.image);
  for (const wait of [[bare()], [], [bare()]]) { o.read(broken(wait)); o.pass(2000); same(o, before); o.pass(5000); same(o, before); }
  o.read(good([request()], [[5, 'pending']]));
  same(o, before);
  o.read(broken([bare()]));
  o.read(good([], [[5, 'allowed']], [1]));
  over(o.s.keys());
  // During Sending: the clock goes on, and the next good read brings the result.
  o = await asked();
  await o.press(24);
  before = o.s.keys().map((k) => k.image);
  for (let i = 0; i < 3; i++) { o.read(broken([bare()])); o.pass(1000); same(o, before); }
  o.read(good([], [[5, 'allowed']], [1]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
  // Not sent over while the query still fails: the keys are live again, and the result is still found.
  o = await asked();
  await o.press(26);
  o.pass(8000); o.read(broken([bare()])); o.pass(2000); o.read(broken([])); o.pass(250);
  assert.deepEqual(live(o.s.keys()), [23, 24, 26]);
  o.read(good([], [[5, 'denied']], [1]));
  assert.equal(said(o.s.keys()[26]), 'Denied');
});

test('a read that began before the request was opened does not close it', async () => {
  const o = await asked();
  for (const data of [good([]), good([bare()]), { ...good([]), requests: null }]) {
    o.read(data);
    o.pass(250);
    assert.equal(o.s.open, 'r5');
    assert.equal(said(o.s.keys()[24]), 'Allow');
  }
  o.read(good([request(6)], [[5, 'answered_on_mac']]));
  over(o.s.keys());
});

test('an open agent without a request takes it when it arrives', async () => {
  const o = await asked(bare());
  assert.equal(said(o.s.keys()[8]), 'Open on Mac');
  o.read(good([bare(2), bare()]));
  assert.equal(o.s.open, 'p1');
  o.read(good([request(6, { session: 2 }), request()]));
  assert.equal(o.s.open, 'r5');
  assert.deepEqual(live(o.s.keys()), [23, 24, 26]);
  assert.deepEqual(o.s.requests, [5]);
  const gone = await asked(bare());
  gone.read(good([], [], [1]));
  assert.equal(gone.s.open, null);
});

// The main screen on its second page, with nine asks and an agent; wave(data) gives the wave that a read starts.
const NINE = Array.from({ length: 9 }, (_, i) => ask(10 + i));
function paged(first) {
  const s = screen(first);
  s.keys()[7].act();
  assert.equal(s.page, 1);
  return { s, wave(data) { s.fx = null; s.update(data); return s.fx && s.fx.kind; } };
}

test('one agent under two keys: no wave, and the page stays', () => {
  const { s, wave } = paged(good([bare(), ...NINE]));
  for (const wait of [[request()], [bare()], [request()]]) assert.equal(wave(good([...wait, ...NINE])), null);
  assert.equal(wave(broken([bare(), ...NINE])), null);
  assert.equal(wave(good([request(), ...NINE])), null);
  assert.equal(s.page, 1);
});

test('one request to another is a new item, also with a bare agent between them', () => {
  for (const between of [[], [good([bare(), ...NINE])], [broken([bare(), ...NINE])]]) {
    const { s, wave } = paged(good([request(5), ...NINE]));
    for (const data of between) assert.equal(wave(data), null);
    assert.equal(wave(good([request(6), ...NINE])), 'ripple');
    assert.equal(s.page, 0);
  }
});

test('an answered agent through one failed read: on the row, no wave, and the page stays', () => {
  const { s, wave } = paged(good([request(), ...NINE]));
  assert.equal(wave(good(NINE, [], [1])), 'boom');
  assert.equal(wave(broken([bare(), ...NINE])), null);
  assert.ok(s.data.wait.some((w) => w.key === 'p1'));
  s.page = 0;
  assert.equal(said(s.keys()[0]), 'Export to CSV');
  s.page = 1;
  assert.equal(wave(broken([bare(), ...NINE])), null);
  assert.equal(wave(good(NINE, [], [1])), null);
  assert.equal(s.page, 1);
});

test('an answered agent with a new request after the failure: a wave', () => {
  for (const back of [request(6), bare()]) {
    const { s, wave } = paged(good(NINE, [], [1]));
    assert.equal(wave(broken([bare(), ...NINE])), null);
    assert.equal(wave(good([back, ...NINE])), 'ripple');
    assert.equal(s.page, 0);
  }
});

test('an agent that first waits during a failed read: a wave', () => {
  const { wave } = paged(good(NINE, [], [1]));
  assert.equal(wave(broken([bare(), bare(2), ...NINE])), 'ripple');
  assert.equal(wave(broken(NINE)), 'boom', 'the new one left');
  assert.equal(wave(broken([bare(), ...NINE])), 'ripple', 'an answered agent that worked in between waits anew');
});

test('a newer request closes the card also when the read began before it was opened', async () => {
  const early = good([request(6)]);
  let o = await asked();
  const drawn = o.s.keys();
  o.read(early);
  over(o.s.keys());
  drawn[24].act(); drawn[26].act();
  assert.deepEqual(o.r.posted, []);
  // Sent: the stored result is still to come.
  o = await asked();
  await o.press(24);
  o.read(early);
  assert.equal(said(o.s.keys()[24]), 'Sending');
  o.read(good([request(6)], [[5, 'allowed']]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
  // Sent, and Not sent is over: also then.
  o = await asked();
  await o.press(24); o.pass(8000); o.pass(2000);
  o.read(early);
  assert.notEqual(said(o.s.keys()[24]), 'Already closed');
  o.read(good([request(6)], [[5, 'allowed']]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
});

test('a long tool name: whole in smaller letters, or no Allow', () => {
  const keys = card(request(5, { tool: 'mcp__github__delete_repository', summary: '{}' })).keys();
  assert.equal(keys[0].image, D.tool('mcp__github__delete_repository'));
  assert.equal(said(keys[24]), 'Allow');
  const cut = card(request(5, { tool: 'mcp__example__' + 'a'.repeat(60), summary: '{}' })).keys();
  assert.match(said(cut[0]), /…$/);
  assert.equal(said(cut[24]), 'Open on Mac');
  assert.equal(below(cut), 'Too long to read here.');
  assert.deepEqual(live(cut), [23, 26]);
});

// Names with no word to draw.
const SPACES = [' '.repeat(200), '\n'.repeat(80), '\t'.repeat(80)];

test('a tool name of only whitespace is a blank key', () => {
  for (const tool of SPACES) assert.equal(D.tool(tool), D.svg(''), JSON.stringify(tool));
});

test('a wave runs over the blank key of such a name, and there is no Allow', () => {
  for (const tool of SPACES) {
    const item = request(5, { tool, summary: '{}' }), s = card(item);
    s.update({ ...SNAPSHOT, wait: [item, ask(9)] });
    const keys = s.keys();
    assert.match(keys[0].image, /fill="#ffb340" fill-opacity/);
    assert.equal(said(keys[24]), 'Open on Mac');
    assert.equal(below(keys), 'Read it on your Mac.');
  }
});

// The automations of the bench are on keys 16 to 23, and on the picker too, after the personal approvals.
const RECIPE = auto(7, 1, 'Nightly check'), CAREFUL = { ...auto(8, 1, 'Release'), asksFirst: true };
const recipes = (...automations) => ({ ...ACME, automations });
// A press as plugin.js takes it from the key drawn last; returns what the Mac is shown.
function tap(s, i, k = s.keys()[i]) { let { go } = k; if (k.act) go = k.act() || go; return go; }
// The screen while the app gives its key; press(i) lets the read of the key end.
async function armed(data, options) {
  const r = rig(options), s = screen(data, r.answers);
  r.trusted = true;
  return { r, s, press: async (i) => { const go = tap(s, i); await settle(); return go; }, says: (i) => said(s.keys()[i]), pass: (ms) => { r.clock.ms += ms; s.tick(); } };
}

test('a press on the bench and on the picker gives the same message', async () => {
  const messages = [];
  for (const view of ['bench', 'picker']) {
    const o = await armed(recipes(RECIPE));
    if (view === 'picker') await o.press(25);
    assert.equal(o.s.view, view);
    assert.equal(await o.press(16), undefined, 'nothing to show on the Mac');
    assert.equal(o.says(16), 'Sending');
    assert.deepEqual([o.s.keys()[16].act, o.s.keys()[16].go], [undefined, undefined]);
    messages.push(...o.r.posted);
  }
  assert.equal(messages.length, 2);
  assert.deepEqual(messages[0], messages[1]);
  assert.deepEqual([messages[0].v, messages[0].automation, messages[0].confirmed], [4, 7, 0]);
});

test('a press on an automation with the switch off: Turn on in Settings, and the app comes to the front', () => {
  const s = screen({ ...recipes(RECIPE), keyID: null });
  assert.deepEqual(s.keys()[16].act(), {});
  assert.equal(said(s.keys()[16]), 'Turn on in Settings');
});

test('unsettled while an automation is sending, and only then its answer is read', async () => {
  const o = await armed(recipes(RECIPE));
  const now = () => [o.s.unsettled, o.s.wants().reply];
  assert.deepEqual(now(), [false, false]);
  await o.press(16);
  assert.deepEqual(now(), [true, true]);
  o.s.update({ ...recipes(RECIPE), reply: { nonce: o.r.posted[0].nonce, result: 'refused' } });
  assert.deepEqual([o.says(16), ...now()], ['Not sent', false, false]);
  o.pass(2000);
  assert.equal(o.says(16), 'Nightly check');
});

// A session, a blank key, the logo, a limit, Benches, Others, All sessions, an ask of the first row.
for (const other of [8, 5, 24, 30, 25, 26, 15, 0]) test(`any other press forgets the second press: key ${other}`, async () => {
  const data = recipes(CAREFUL, RECIPE), o = await armed(data), calm = screen(data);
  await o.press(16);
  assert.equal(o.says(16), 'Run? Press again');
  const did = (s, go) => [go, s.view, s.bench, s.open];
  assert.deepEqual(did(o.s, await o.press(other)), did(calm, tap(calm, other)), 'it still does its own work');
  assert.equal(o.s.launches.asked, null, 'at once, not by the way back');
  if (o.s.open) await o.press(23);
  if (o.s.view !== 'bench' || o.s.bench !== 1) o.s.enter(1);
  assert.equal(o.says(16), 'Release');
  await o.press(16);
  assert.deepEqual(o.r.posted, []);
});

test('a new view the Mac or a failed read brings forgets the second press', async () => {
  // The same automation is on key 16 of both views, so the key says at once whether the question is over.
  const back = recipes(CAREFUL), ways = [
    ['picker', (s) => s.update({ ...back, published: null })],
    ['picker', (s) => s.update({ ...back, benches: ACME.benches.slice(1) })],
    ['bench', (s) => { s.error = 'x'; s.keys(); s.update(back); }]
  ];
  for (const [view, change] of ways) {
    const o = await armed(back);
    await o.press(16);
    assert.equal(o.says(16), 'Run? Press again');
    change(o.s);
    assert.equal(o.s.view, view);
    assert.match(o.says(16), /Release$/);
    await o.press(16);
    assert.deepEqual([o.says(16), o.r.posted.length], ['Run? Press again', 0]);
  }
});

// The question belongs to the key that was pressed. PUT comes to that key, 16, while the finger is on its way to it.
const PUT = auto(9, 1, 'Clean builds'), sentBy = (o) => o.r.posted.map((m) => [m.automation, m.confirmed]);
async function asking(...rest) {
  const o = await armed(recipes(CAREFUL, ...rest));
  await o.press(16);
  assert.equal(o.says(16), 'Run? Press again');
  return o;
}
async function onlyAsks(o, text = 'Clean builds') {
  assert.equal(o.says(16), text);
  await o.press(16);
  assert.deepEqual([o.says(16), o.r.posted.length], ['Run? Press again', 0]);
}

test('the row moves: the moved key is an ordinary one, and a press there asks anew', async () => {
  const o = await asking();
  o.s.update(recipes(PUT, CAREFUL));
  assert.deepEqual([o.says(16), o.says(17)], ['Clean builds', 'Release']);
  await o.press(17);
  assert.deepEqual([o.says(16), o.says(17), o.r.posted.length], ['Clean builds', 'Run? Press again', 0]);
  await o.press(16);
  assert.deepEqual(sentBy(o), [[9, 0]], 'the press on key 17 ended the question of key 16');
});

test('the row moves: the key that asked only asks', async () => {
  const o = await asking();
  o.s.update(recipes(PUT, CAREFUL));
  o.s.keys();
  await onlyAsks(o);
  assert.equal(o.says(17), 'Release');
});

test('the row moves away and back: the key shows its question again', async () => {
  const o = await asking();
  o.s.update(recipes(PUT, CAREFUL)); o.s.keys();
  o.s.update(recipes(CAREFUL));
  assert.equal(o.says(16), 'Run? Press again');
  await o.press(16);
  assert.deepEqual(sentBy(o), [[8, 1]]);
});

const failedRead = (o) => { o.s.error = 'x'; assert.equal(o.says(11), 'No'); };
for (const [what, there] of [['another automation', PUT], ['the same recipe, edited so that it no longer asks', { ...CAREFUL, hash: 'i', asksFirst: false }]]) {
  test('a failed read, then on the key that asked: ' + what, async () => {
    const o = await asking();
    failedRead(o);
    o.s.update(recipes(there));
    await onlyAsks(o, there.label);
  });
}

for (const [key, name] of [[24, 'the logo'], [30, 'a limit'], [5, 'a blank key']]) test('No data: a press on another key ends the question: ' + name, async () => {
  const o = await asking(), calm = screen(recipes(CAREFUL));
  failedRead(o); calm.error = 'x';
  assert.deepEqual(await o.press(key), tap(calm, key), 'it still does its own work');
  o.s.update(recipes(PUT));
  await o.press(16);
  assert.deepEqual(sentBy(o), [[9, 0]]);
});

test('No data: a press on the key that asked, blank now, does not end it', async () => {
  const o = await asking();
  failedRead(o);
  await o.press(16);
  o.s.update(recipes(PUT));
  await onlyAsks(o);
});

// A press on the key that asked, which starts nothing.
const NOTHING = {
  'a blank key': async (o) => { o.s.update(recipes()); assert.equal(await o.press(16), undefined); },
  'a running one': async (o) => { o.s.update(recipes(auto(10, 1, 'Deploy site', [12, 'running']))); assert.equal((await o.press(16)).runId, '12'); },
  'Not sent': async (o) => { o.s.update({ ...recipes(PUT), appUp: false }); await o.press(16); assert.equal(o.says(16), 'Not sent'); o.pass(2000); },
  'a press while it shows Not sent': async (o) => { await NOTHING['Not sent'](o); o.s.update({ ...recipes(PUT), appUp: false }); o.s.launches.show(9, 'notSent'); assert.equal(await o.press(16), undefined); o.pass(2000); }
};
for (const [name, press] of Object.entries(NOTHING)) test('a press on the key that asked which starts nothing does not end it: ' + name, async () => {
  const o = await asking();
  await press(o);
  o.s.update(recipes(PUT));
  await onlyAsks(o);
});

test('a press that asks again starts new 5 s', async () => {
  const o = await asking();
  o.pass(4000);
  o.s.update(recipes(PUT));
  await onlyAsks(o);
  o.pass(4999);
  assert.equal(o.says(16), 'Run? Press again');
  o.pass(1);
  assert.equal(o.says(16), 'Clean builds');
});

test('a view the Mac opens under the finger: what is on that key now is only asked', async () => {
  for (const extra of [{}, { form: 'readable' }]) {
    const there = { ...auto(9, 2, 'Deploy site'), ...extra }, data = recipes(CAREFUL, there), o = await armed(data);
    await o.press(16);
    o.s.update(opens(2, 6, data));
    assert.deepEqual([o.s.bench, o.says(16)], [2, 'Deploy site']);
    await o.press(16);
    assert.deepEqual([o.says(16), o.r.posted.length], ['Run? Press again', 0]);
    await o.press(16);
    assert.deepEqual(o.r.posted.map((m) => [m.automation, m.confirmed]), [[9, 1]]);
  }
  // After its 5 s, or on another key, or in a view the owner chose, a press is an ordinary one.
  const there = [auto(9, 2, 'Deploy site'), auto(10, 2, 'Check links')], data = recipes(CAREFUL, ...there);
  for (const [key, go] of [[16, (o) => { o.s.update(opens(2, 6, data)); o.pass(5000); }], [17, (o) => o.s.update(opens(2, 6, data))], [16, (o) => o.s.enter(2)]]) {
    const o = await armed(data);
    await o.press(16);
    go(o);
    await o.press(key);
    assert.deepEqual(o.r.posted.map((m) => [m.automation, m.confirmed]), [[key - 7, 0]]);
  }
});

test('a recipe edited under the finger, so that it no longer asks, is only asked', async () => {
  for (const form of ['none', 'readable']) {
    const o = await armed(recipes(CAREFUL)), edited = { ...CAREFUL, hash: 'i', asksFirst: false, form };
    await o.press(16);
    o.s.update(recipes(edited));
    assert.equal(o.says(16), 'Release');
    await o.press(16);
    assert.deepEqual([o.says(16), o.r.posted.length], ['Run? Press again', 0]);
    await o.press(16);
    assert.deepEqual(o.r.posted.map((m) => m.confirmed), [1]);
  }
});

test('the question is over but still on the key: a press only asks again', async () => {
  const plain = auto(9, 1, 'Clean builds'), o = await armed(recipes(CAREFUL));
  await o.press(16);
  o.s.update(recipes(plain));
  await o.press(16);
  const drawn = o.s.keys()[16];
  assert.equal(said(drawn), 'Run? Press again');
  o.r.clock.ms += 5000; // no frame yet
  tap(o.s, 16, drawn);
  assert.deepEqual([o.says(16), o.r.posted.length], ['Run? Press again', 0]);
  o.pass(5000);
  assert.equal(o.says(16), 'Clean builds');
  await o.press(16);
  assert.deepEqual(o.r.posted.map((m) => m.confirmed), [0], 'redrawn without the question: an ordinary press');
});

test('the row moves under the finger: the automation that came there is only asked', async () => {
  const other = { ...auto(9, 1, 'Clean builds'), asksFirst: true }, plain = auto(9, 1, 'Clean builds');
  // One is added before it, or it goes away itself.
  for (const row of [[other, CAREFUL], [plain, CAREFUL], [other], [plain]]) {
    const o = await armed(recipes(CAREFUL, row[0]));
    await o.press(16);
    o.s.update(recipes(...row));
    assert.equal(o.says(16), 'Clean builds');
    await o.press(16);
    assert.deepEqual(o.r.posted, [], 'neither one is sent');
    assert.equal(o.says(16), 'Run? Press again');
    await o.press(16);
    assert.deepEqual(o.r.posted.map((m) => [m.automation, m.confirmed]), [[9, 1]]);
  }
  // On its own key a plain one runs at once.
  const o = await armed(recipes(CAREFUL, plain));
  await o.press(16); await o.press(17);
  assert.deepEqual(o.r.posted.map((m) => [m.automation, m.confirmed]), [[9, 0]]);
});

test('another page takes back an automation whose key is still read, and not one that was sent', async () => {
  const many = recipes(...Array.from({ length: 9 }, (_, i) => ({ ...RECIPE, id: 100 + i, label: 'Check ' + i })));
  for (const [where, open, label] of [['the workbench', () => {}, 'Check 7'], ['the picker', (s) => tap(s, 25), 'acme-app Check 7']]) for (const how of ['give', 'refuse']) {
    const r = rig(), s = screen(many, r.answers);
    open(s); tap(s, 16);
    assert.equal(said(s.keys()[16]), 'Sending', where);
    tap(s, 23);
    assert.equal(said(s.keys()[16]), label, where);
    await r[how]();
    assert.deepEqual([r.posted, r.refusals, s.unsettled], [[], 0, false], where + ', ' + how);
    tap(s, 23); tap(s, 16); await r.give(); tap(s, 23); tap(s, 23);
    assert.deepEqual([r.posted.length, said(s.keys()[16])], [1, 'Sending'], where);
  }
});

test('a newer request of the agent takes back a press whose key is still read: Already closed', async () => {
  // The first read began before the request was opened, so it does not have the request's status.
  for (const statuses of [[], [[5, 'pending']]]) for (const how of ['give', 'refuse']) {
    const r = rig(), s = card(request(), r.answers);
    tap(s, 24);
    s.update(good([request(6)], statuses));
    assert.ok(s.keys().some((k) => said(k) === 'Already closed'));
    await r[how]();
    assert.deepEqual([r.posted, r.refusals], [[], 0]);
    assert.ok(s.keys().some((k) => said(k) === 'Already closed'));
  }
});

test('a new screen takes back a press whose key is still read', async () => {
  const data = recipes(RECIPE), bench = (s) => s.enter(2);
  // An automation: an item opened, another view or workbench, on the deck or from the Mac.
  for (const [what, leave] of [['an ask', (s) => tap(s, 0)], ['Benches', (s) => tap(s, 25)], ['All sessions', (s) => tap(s, 15)], ['another workbench', bench], ['the Mac', (s) => s.update(opens(2, 6, data))], ['the workbench is gone', (s) => s.update({ ...data, benches: ACME.benches.slice(1) })]]) {
    const r = rig(), s = screen(data, r.answers);
    tap(s, 16);
    assert.equal(said(s.keys()[16]), 'Sending', what);
    leave(s);
    await r.give();
    assert.deepEqual([r.posted, s.unsettled], [[], false], what);
  }
  // An option, Approve, and Allow: Back.
  for (const [item, at] of [[ask(), 8], [review(), 8], [request(), 24]]) for (const how of ['give', 'refuse']) {
    const r = rig(), s = card(item, r.answers);
    s.keys()[at].act();
    assert.equal(said(s.keys()[at]), 'Sending');
    s.keys()[23].act();
    await r[how]();
    assert.deepEqual([r.posted, r.refusals, s.unsettled], [[], 0, false]);
  }
});

test('a read of the same screen does not take back a press', async () => {
  const data = recipes(RECIPE), r = rig(), s = screen(data, r.answers);
  tap(s, 16);
  s.update(data); s.tick();
  await r.give();
  assert.equal(r.posted.length, 1);
});

test('an automation the app refuses the key for shows See Mac, and the app is asked for once', async () => {
  const o = await armed(recipes(RECIPE));
  o.r.trusted = false;
  tap(o.s, 16);
  await o.r.refuse();
  assert.deepEqual([o.says(16), o.r.refusals], ['See Mac', 1]);
  o.pass(2000);
  assert.equal(o.says(16), 'Nightly check');
});

test('the Mac locks while an automation is asked or sent', async () => {
  for (const [a, words] of [[CAREFUL, 'Run? Press again'], [RECIPE, 'Sending']]) {
    const o = await armed(recipes(a));
    await o.press(16);
    assert.equal(o.says(16), words);
    o.s.update(LOCKED);
    assert.equal(o.s.unsettled, false);
    blank(o.s.keys());
    o.s.update(recipes(a));
    assert.equal(o.says(16), a.label);
  }
});

test('a run that waits for an approval is on the first row and Waits on its own key', () => {
  const s = screen({ ...ACME, wait: [], approvals: [approval(70, 1, 'Nightly check', 7)], automations: [auto(7, 1, 'Nightly check', [70, 'waiting', 'approval'])] });
  for (const i of [0, 16]) assert.deepEqual([said(s.keys()[i]), s.keys()[i].go], ['Waits Nightly check', { type: 'automation_run', automationId: '7', runId: '70' }]);
});
