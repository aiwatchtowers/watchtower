// What the 32 keys show for a fixed snapshot. The committed pictures are sheets of 8 x 4 keys;
// after a deliberate change of the look, rewrite them with UPDATE_SNAPSHOTS=1 make deck-test.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path');
const { BIN, OTHER_KEY_ID, option, ask, snapshot, rig } = require('./support.js');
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
    { key: 'a2', ask: 2, kind: 'review', title: 'Search spec review', bench: 1, session: 3 }
  ]
};
const screen = (data = SNAPSHOT, answers = rig().answers) => { const s = new Screen(answers); s.level = 62; s.update(data); return s; };

// One picture of the whole deck. Every key names its gradient "g", so each gets its own id here.
function sheet(keys, columns = 8) {
  const w = columns * 168 - 24, h = Math.ceil(keys.length / columns) * 168 - 24;
  const cells = keys.map(({ image }, i) => `<svg x="${(i % columns) * 168}" y="${Math.floor(i / columns) * 168}"` +
    image.slice('<svg'.length).replace('id="g"', `id="g${i}"`).replace('url(#g)', `url(#g${i})`));
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}">\n${cells.join('\n')}\n</svg>\n`;
}
function matches(name, keys, columns) {
  const file = path.join(__dirname, '../testdata', name), got = sheet(keys, columns);
  if (process.env.UPDATE_SNAPSHOTS) fs.writeFileSync(file, got);
  assert.equal(got, fs.readFileSync(file, 'utf8'), name);
}

test('the main screen', () => {
  matches('main.svg', screen().keys());
});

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

// The ask is open, the key is in memory; press(i) presses key i.
async function opened(post) {
  const r = rig({ post });
  await r.ready();
  const s = card(ask(), r.answers), press = (i) => s.keys()[i].act();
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
    assert.equal(said(o.s.keys()[24]), 'Mac');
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

test('a failed read draws No data and nothing else', () => {
  const s = screen();
  s.error = 'x'; // what plugin.js sets when a read throws
  const keys = s.keys();
  assert.deepEqual(keys[11], { image: D.button('No') });
  assert.deepEqual(keys[12], { image: D.button('data') });
  keys.forEach((k, i) => { if (i !== 11 && i !== 12) assert.deepEqual(k, { image: D.svg('') }, `key ${i}`); });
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
const LOCKED = { locked: true };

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

const ring = (level) => D.limit(level);

test('a full week is a full circle', () => {
  for (const level of [100, 99.99, 104]) {
    assert.match(ring(level), /<circle cx="72" cy="72" r="58" fill="none" stroke="#ff453a"/, String(level));
    assert.doesNotMatch(ring(level), /<path/);
  }
  assert.match(ring(99), /<path d="M72 14A58 58 0 1 1 68\.4 14\.1"/);
});

test('an unknown week is the grey ring with a dash', () => {
  const image = new Screen(rig().answers);
  image.update(SNAPSHOT);
  const key = image.keys()[31].image;
  assert.equal(key, ring(null));
  assert.match(key, /stroke="#2a2e38"/);
  assert.match(key, />–<\/text>/);
  assert.match(key, />week<\/text>/);
  assert.doesNotMatch(key, /<path|%|#30d158/);
});

test('a failed limit read drops the old number and is logged', async () => {
  const s = screen(), logged = [];
  await s.readLimit(async () => { throw new Error('no CLI'); }, (m) => logged.push(m));
  assert.equal(s.level, null);
  assert.deepEqual(logged, ['limits failed: no CLI']);
  await s.readLimit(async () => 7, () => {});
  assert.equal(s.level, 7);
});
