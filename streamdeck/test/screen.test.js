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
