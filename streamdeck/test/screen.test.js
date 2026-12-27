// What the 32 keys show for a fixed snapshot. The committed pictures are sheets of 8 x 4 keys;
// after a deliberate change of the look, rewrite them with UPDATE_SNAPSHOTS=1 make deck-test.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const path = require('node:path');
const { BIN, OTHER_KEY_ID, option, ask, review, request, snapshot, rig, matches } = require('./support.js');
const { Screen } = require(path.join(BIN, 'screen.js')), D = require(path.join(BIN, 'draw.js'));

// The sample texts of docs/design/mockups/stream-deck-answers/boards.png.
const session = (id, tone, face, title) => ({ id, bench: 1, title, tone, face, live: true });
const SNAPSHOT = {
  ...snapshot(),
  sessions: [
    session(1, 'green', 'work', 'Mail drafts are lost after a restart'), session(2, 'orange', 'wait', 'Flaky API tests'),
    session(3, 'purple', 'check', 'Search spec'), session(4, 'blue', 'finished', 'Export to CSV'),
    session(5, 'red', 'failed', 'Relay reconnect'), session(6, 'grey', 'stopped', 'Guide pages')
  ],
  wait: [
    ask(1),
    review(2, { title: 'Search spec review', review: 'open' })
  ]
};
const LOCKED = { locked: true };
const screen = (data = SNAPSHOT, answers = rig().answers) => { const s = new Screen(answers, { now: () => 5 }); s.limits({ claude: 22, codex: 11 }); s.update(data); return s; };

// The screen of one ask, opened by its key.
function card(item, answers, extra = {}) {
  const s = screen({ ...SNAPSHOT, wait: [item], ...extra }, answers);
  s.keys()[0].act();
  return s;
}
const words = (key) => [...key.image.matchAll(/<text[^>]*>([^<]*)<\/text>/g)].map((m) => m[1]);
const said = (key) => words(key).join(' ');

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
  ['allow', 'Allow on Mac', READ_IT, async () => { const s = card(review()); s.keys()[8].act(); return { s }; }],
  ['sending', 'Sending', READ_IT, async () => approving()],
  ['approved', 'Approved', READ_IT, async () => { const o = await approving(); o.read(judged('answered', 'approved')); return o; }],
  ['closed', 'Already closed', READ_IT, async () => { const o = await approving(); o.read(judged('answered', 'changes')); return o; }],
  ['failed', 'Not sent', LOOK, async () => { const o = await approving(); o.pass(8000); return o; }]
];
async function approving(post) {
  const o = await opened(post, review());
  o.press(8);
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
  o.press(8);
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
    const allow = card(review()); allow.keys()[8].act();
    assert.equal(said(allow.keys()[8]), 'Allow on Mac');
    live.read(stopped);
    allow.update({ ...SNAPSHOT, ...stopped });
    for (const s of [live.s, allow]) {
      assert.equal(said(s.keys()[8]), 'Open on Mac');
      assert.equal(beside(s.keys()), reason);
    }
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

test('closed while the Keychain dialog is open', async () => {
  const r = rig(), s = card(review(), r.answers);
  r.answers.update({ ...SNAPSHOT, wait: [review()] });
  s.keys()[8].act();
  assert.equal(said(s.keys()[8]), 'Allow on Mac');
  s.update({ ...SNAPSHOT, wait: [] });
  assert.equal(s.open, null);
  await r.allow();
  s.tick();
  assert.equal(s.open, null);
  assert.deepEqual(r.posted, []);
  assert.equal(r.answers.state(1), null);
});

test('the switch turned off while the dialog of an approval is open: Turn on in Settings', () => {
  const s = card(review());
  s.keys()[8].act();
  s.update({ ...SNAPSHOT, wait: [review()], keyID: null });
  assert.equal(said(s.keys()[8]), 'Turn on in Settings');
});

// The ask is open, the key is in memory; press(i) presses key i.
async function opened(post, item = ask()) {
  const r = rig({ post });
  await r.ready();
  const s = card(item, r.answers), press = (i) => s.keys()[i].act();
  return { r, s, press, read: (extra) => s.update({ ...SNAPSHOT, wait: [], ...extra }), pass: (ms) => { r.clock.ms += ms; s.tick(); s.fx = null; } };
}
const result = (status, ...labels) => ({ watched: new Map([[1, { status, labels }]]) });

test('the option keys in every state', async () => {
  const rows = [], add = (s) => { const k = s.keys(); rows.push(k[8], k[16], k[24]); };
  const cold = card(ask());
  add(cold);
  cold.keys()[8].act();
  add(cold);
  assert.equal(said(cold.keys()[8]), 'Allow on Mac');
  let o = await opened();
  o.press(8); add(o.s);
  o.read(result('answered', 'In the database')); add(o.s);
  o = await opened();
  o.press(8); o.read(result('withdrawn')); add(o.s);
  o = await opened();
  o.press(8); o.pass(8000); add(o.s);
  add(card(ask(), undefined, { keyID: null })); add(card(ask(1, { quick: false })));
  matches('states.svg', rows, 3);
});

// One screen in each state an option can be in after a press on the first one.
const STATES = {
  allow: async () => { const s = card(ask()); s.keys()[8].act(); return s; },
  sending: async () => { const o = await opened(); o.press(8); return o.s; },
  sent: async () => { const o = await opened(); o.press(8); o.read(result('answered', 'In the database')); return o.s; },
  closed: async () => { const o = await opened(); o.press(8); o.read(result('withdrawn')); return o.s; },
  failed: async () => { const o = await opened(); o.press(8); o.pass(8000); return o.s; }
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
    o.press(8);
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
  o.press(8);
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
    o.press(8);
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
  o.press(8);
  o.press(23);
  o.read({ wait: both });
  o.s.fx = null;
  o.press(1);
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
  o.press(8);
  o.pass(8000);
  assert.equal(said(o.s.keys()[8]), 'Not sent');
  o.pass(2000);
  assert.equal(o.s.open, 'a1');
  assert.equal(said(o.s.keys()[8]), 'In the database');
  o.press(16);
  assert.equal(o.r.posted.at(-1).option, 1);
});

test('Not sent stays on its screen after the ask left the list, then the main screen', async () => {
  for (const item of [ask(), review()]) {
    for (const [late, word] of [[null], [{ status: 'answered', labels: ['In the database'], verdict: 'approved' }, item.kind === 'review' ? 'Approved' : 'Sent']]) {
      const o = await opened(undefined, item);
      o.press(8);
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
  o.press(8);
  o.s.update(LOCKED);
  blank(o.s.keys());
  o.pass(9000);
  o.read(result('answered', 'In the database'));
  assert.equal(said(o.s.keys()[8]), 'Sent');
  // Unlocked later: an answered ask is gone, an open one can be pressed again.
  for (const [wait, open] of [[[], null], [[ask()], 'a1']]) {
    o = await opened();
    o.press(8);
    o.s.update(LOCKED);
    o.pass(8000); o.pass(2000); o.pass(60000);
    blank(o.s.keys());
    o.read({ wait });
    assert.equal(o.s.open, open);
  }
  o.s.fx = null;
  assert.equal(said(o.s.keys()[8]), 'In the database');
});

test('the switch turned off while the dialog is open shows Turn on in Settings', () => {
  const s = card(ask());
  s.keys()[8].act();
  s.update({ ...SNAPSHOT, wait: [ask()], keyID: null });
  assert.equal(said(s.keys()[8]), 'Turn on in Settings');
  s.update({ ...SNAPSHOT, wait: [ask()], keyID: OTHER_KEY_ID });
  assert.equal(said(s.keys()[8]), 'Allow on Mac', 'the old dialog is still there');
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

const blank = (keys) => keys.forEach((k, i) => assert.deepEqual(k, { image: D.svg('') }, `key ${i}`));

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
const EMPTY = { image: D.svg('') };
const AGENT_ROUTE = { type: 'project', projectId: '1', pane: 'terminal', subjectId: '1' };
const bare = (session = 1) => ({ key: 'p' + session, kind: 'hand', title: 'Export to CSV', bench: 1, session });
const good = (wait, requests = [], answered = []) => ({ ...SNAPSHOT, wait, requests: new Map(requests), requestError: '', answered: new Set(answered) });
const broken = (wait) => ({ ...SNAPSHOT, wait, requests: null, requestError: 'database is locked', answered: new Set() });
const SETTINGS = request(5, { tool: 'Edit', summary: '/Users/me/acme/.claude/settings.json' });
const below = (keys) => [27, 28, 29, 30].map((i) => said(keys[i])).join(' ').trim();
const live = (keys) => keys.flatMap((k, i) => (k.act ? [i] : []));
// The request is open and the key is in memory.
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
    o.press(26);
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
    const cold = card(request());
    cold.keys()[at].act();
    const shows = (s, name) => {
      const keys = s.keys();
      assert.equal(keys[at].image, D.state(name), name);
      assert.deepEqual(keys[other], EMPTY, name);
      assert.deepEqual(live(keys), [23], name);
      assert.equal(keys[8].image, D.request(request().summary)[0]);
    };
    shows(cold, 'allow');
    let o = await asked();
    o.press(at);
    assert.equal(o.r.posted[0].behavior, behavior);
    shows(o.s, 'sending');
    o.pass(8000);
    shows(o.s, 'failed');
    o.pass(2000);
    assert.deepEqual(live(o.s.keys()), [23, 24, 26], 'both live again');
    for (const name of ['allowed', 'denied']) {
      o = await asked();
      o.press(at);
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
    if (pressed) o.press(pressed);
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
    o.press(0);
    assert.deepEqual(o.s.keys()[8].image, D.request('rm -r build')[0]);
    o.press(26);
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
  // Also while macOS asks for the key: nothing was sent yet.
  const s = card(request());
  s.keys()[24].act();
  s.update(good([], [[5, 'allowed']]));
  over(s.keys());
});

test('an agent that stops waiting while its request is still pending: the main screen', async () => {
  const o = await asked();
  o.read(good([], [[5, 'pending']]));
  assert.equal(o.s.open, null);
});

test('a decision stored after Not sent is over is shown as it is stored', async () => {
  const o = await asked();
  o.press(24); o.pass(8000); o.pass(2000);
  o.read(good([], [[5, 'allowed']]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
  o.pass(2000);
  assert.equal(o.s.open, null);
});

test('two agents wait: a press answers the one on the screen', async () => {
  const two = [request(6, { session: 2, title: 'Search spec' }), request(5)], o = await asked();
  o.press(23);
  o.read(good(two));
  o.s.fx = null;
  o.press(1);
  assert.deepEqual(o.s.requests, [5]);
  o.press(26);
  assert.deepEqual(o.r.posted.map((m) => [m.request, m.session]), [[5, 1]]);
  o.read(good([two[0]], [[5, 'denied']], [1]));
  assert.equal(said(o.s.keys()[26]), 'Denied');
  o.pass(2000);
  o.press(0);
  assert.deepEqual(live(o.s.keys()), [23, 24, 26], 'the other one is untouched');
});

test('the open request is asked for, with those whose result is unknown, each once', async () => {
  const o = await asked();
  assert.deepEqual(o.s.requests, [5]);
  o.press(24);
  assert.deepEqual(o.s.requests, [5]);
  o.press(23);
  assert.deepEqual(o.s.requests, [5], 'Back does not take the press back');
  o.read(good([request(5), request(6, { session: 2 })], [[5, 'pending']]));
  o.s.fx = null;
  o.press(1);
  assert.deepEqual(o.s.requests, [6, 5]);
  o.press(23);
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
  o.press(24);
  before = o.s.keys().map((k) => k.image);
  for (let i = 0; i < 3; i++) { o.read(broken([bare()])); o.pass(1000); same(o, before); }
  o.read(good([], [[5, 'allowed']], [1]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
  // Not sent over while the query still fails: the keys are live again, and the result is still found.
  o = await asked();
  o.press(26);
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
  o.press(24);
  o.read(early);
  assert.equal(said(o.s.keys()[24]), 'Sending');
  o.read(good([request(6)], [[5, 'allowed']]));
  assert.equal(said(o.s.keys()[24]), 'Allowed');
  // Sent, and Not sent is over: also then.
  o = await asked();
  o.press(24); o.pass(8000); o.pass(2000);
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

// The five workbenches of docs/design/mockups/stream-deck-bench-screens, with the limits of its bottom row.
const PLACES = ['acme-app', 'website', 'infra', 'mobile', 'notes'];
const at = (bench, id, title, face = 'work', tone = 'green', live = true) => ({ ...session(id, tone, face, title), bench, live });
const auto = (id, bench, label, ...runs) => ({
  id, bench, where: bench === null ? 'Personal' : PLACES[bench - 1], label, hash: 'h', form: 'none', asksFirst: false,
  runs: runs.map(([run, status, reason = '']) => ({ id: run, status, reason, dry: false }))
});
const approval = (id, bench, title, automation = 90) => ({ key: 'm' + id, kind: 'run', id, automation, bench, title, at: null });
const ACME = {
  ...snapshot(),
  benches: PLACES.map((name, i) => ({ id: i + 1, name })),
  sessions: [
    at(1, 1, 'Search is slow'), at(1, 2, 'Cache design', 'wait', 'orange'), at(1, 3, 'Release notes', 'finished', 'blue'), at(1, 4, 'Login screen'),
    at(1, 5, 'macOS 13 support', 'wait', 'orange'), at(1, 6, 'Library tab', 'wait', 'orange'), at(1, 7, 'Flaky tests'), at(1, 8, 'Export to PDF', 'check', 'purple'),
    at(1, 9, 'Crash on launch'), at(1, 10, 'Dark theme', 'stopped', 'grey', false), at(1, 11, 'Update packages', 'finished', 'blue', false),
    at(1, 12, 'Old import', 'failed', 'red', false), at(1, 13, 'Guide pages', 'stopped', 'grey', false),
    at(2, 21, 'Pricing page', 'wait', 'orange'), at(2, 22, 'Blog import'), at(3, 31, 'CI token', 'wait', 'orange'), at(4, 41, 'Push alerts')
  ],
  wait: [
    ask(1, { title: 'Which cache do we use?', session: 2 }), ask(2, { title: 'Drop support for macOS 13?', session: 5 }), ask(3, { title: 'Where does the new tab go?', session: 6 }),
    ask(4, { title: 'Publish the pricing page?', bench: 2, session: 21 }), ask(5, { title: 'Rotate the CI token now?', bench: 3, session: 31 })
  ],
  automations: [
    auto(1, 1, 'Release'), auto(2, 1, 'New GitHub issues'), auto(3, 1, 'New Linear issues'), auto(4, 1, 'Week plan'), auto(5, 1, 'Clean builds'),
    auto(6, 3, 'Cost report'), auto(7, 2, 'Deploy site'), auto(8, 2, 'Check links')
  ]
};
const DRAWN = (k) => k.image !== D.svg('');
const drawn = (keys, from = 0, to = 32) => keys.flatMap((k, i) => (i >= from && i < to && DRAWN(k) ? [i] : []));
const range = (from, to) => Array.from({ length: to - from }, (_, i) => from + i);
const list = (length, make) => Array.from({ length }, (_, i) => make(i + 1));
const picker = (data) => { const s = screen(data); if (s.view !== 'picker') s.keys()[25].act(); return s; };
const opens = (bench, stamp = 5, data = ACME) => ({ ...data, published: `${bench}:${stamp}` });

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

test('an automation shows and opens its active run, or does nothing', () => {
  const s = screen({ ...ACME, automations: [
    auto(1, 1, 'Queued', [11, 'queued'], [10, 'succeeded']), auto(2, 1, 'Running', [21, 'running']), auto(3, 1, 'Waiting', [31, 'waiting', 'session']), auto(4, 1, 'Ended', [41, 'failed']), auto(5, 1, 'Never')
  ] }), keys = s.keys();
  const run = (automationId, runId) => ({ type: 'automation_run', automationId, runId });
  assert.deepEqual(range(16, 21).map((i) => keys[i].go), [run('1', '11'), run('2', '21'), run('3', '31'), undefined, undefined]);
  assert.deepEqual(range(16, 21).map((i) => keys[i].image), [['Queued', 'running'], ['Running', 'running'], ['Waiting', 'waits'], ['Ended'], ['Never']].map(([label, look]) => D.auto({ label, where: null, look }, 0)));
  for (const i of range(16, 21)) assert.equal(keys[i].act, undefined);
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
  const s = screen(ACME), keys = s.keys();
  assert.deepEqual(keys[24], { image: D.logo(), go: {}, launch: true });
  assert.equal(keys[26].image, D.others(2, 0, false));
  assert.deepEqual(Object.keys(keys[26]), ['image']);
  for (const i of [27, 28, 29]) assert.deepEqual(keys[i], EMPTY);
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
