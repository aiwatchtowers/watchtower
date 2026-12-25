// What the 32 keys show for a fixed snapshot. The committed pictures are sheets of 8 x 4 keys;
// after a deliberate change of the look, rewrite them with UPDATE_SNAPSHOTS=1 make deck-test.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path');
const BIN = path.join(__dirname, '../com.watchtower.deck.sdPlugin/bin');
const { Screen } = require(path.join(BIN, 'screen.js')), D = require(path.join(BIN, 'draw.js'));

// The sample texts of docs/design/mockups/stream-deck-answers/boards.png.
const session = (id, tone, face, title) => ({ id, bench: 1, title, tone, face, live: true });
const SNAPSHOT = {
  locked: false,
  sessions: [
    session(1, 'green', 'work', 'Mail drafts are lost after a restart'), session(2, 'orange', 'wait', 'Flaky API tests'),
    session(3, 'purple', 'check', 'Search spec'), session(4, 'blue', 'finished', 'Export to CSV'),
    session(5, 'red', 'failed', 'Relay reconnect'), session(6, 'grey', 'stopped', 'Guide pages')
  ],
  wait: [
    { key: 'a1', ask: 1, kind: 'question', title: 'Where do we keep mail drafts', question: 'Where do we keep the draft text before it is sent?',
      options: ['In the database', 'In a file', 'Do not keep it'], bench: 1, session: 1 },
    { key: 'a2', ask: 2, kind: 'review', title: 'Search spec review', bench: 1, session: 3 }
  ]
};
const screen = (data = SNAPSHOT) => { const s = new Screen(); s.level = 62; s.update(data); return s; };

// One picture of the whole deck. Every key names its gradient "g", so each gets its own id here.
function sheet(keys) {
  const cells = keys.map(({ image }, i) => `<svg x="${(i % 8) * 168}" y="${(i >> 3) * 168}"` +
    image.slice('<svg'.length).replace('id="g"', `id="g${i}"`).replace('url(#g)', `url(#g${i})`));
  return `<svg xmlns="http://www.w3.org/2000/svg" width="1320" height="648" viewBox="0 0 1320 648">\n${cells.join('\n')}\n</svg>\n`;
}
function matches(name, keys) {
  const file = path.join(__dirname, '../testdata', name), got = sheet(keys);
  if (process.env.UPDATE_SNAPSHOTS) fs.writeFileSync(file, got);
  assert.equal(got, fs.readFileSync(file, 'utf8'), name);
}

test('the main screen', () => {
  matches('main.svg', screen().keys());
});

test('the screen of an ask with options', () => {
  const s = screen();
  s.keys()[0].act();
  matches('ask.svg', s.keys());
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
    wait: [{ key: 'a1', ask: 1, kind: 'question', title: ROCKETS, question: ROCKETS, options: [ROCKETS], bench: 1, session: 1 }]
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
  assert.match(keys[15].image, /…<\/text>/);
  encodable(keys);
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
  const image = new Screen();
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
