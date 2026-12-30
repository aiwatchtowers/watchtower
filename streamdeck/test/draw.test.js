// The keys of the workbench screen, the picker and the bottom row, each drawn on its own.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path'), fs = require('node:fs');
const { BIN, matches, wellFormed } = require('./support.js');
const D = require(path.join(BIN, 'draw.js'));

const AMBER = '#ff8f0a', RUN_LIGHT = 'y="139"';
const LOOKS = ['ready', 'running', 'waits', 'runAgain', 'sending', 'seeMac', 'done', 'failed', 'notSent', 'off'];
const lines = (image) => [...image.matchAll(/<text x="([\d.]+)"[^>]*font-size="([\d.]+)" text-anchor="(\w+)"[^>]*>([^<]*)<\/text>/g)]
  .map(([, x, size, anchor, s]) => ({ x: +x, size: +size, anchor, s: s.replaceAll('&lt;', '<').replaceAll('&gt;', '>').replaceAll('&quot;', '"').replaceAll('&amp;', '&') }));
const said = (image) => lines(image).map((l) => l.s).join(' ');
const auto = (look, where = null, t = 0, label = 'Nightly check') => D.auto({ label, where, look }, t);
const sheet = (images) => images.map((image) => ({ image }));

test('no key says Allow on Mac', () => {
  const drawn = [...LOOKS.map((look) => auto(look)), ...['approve', 'open', 'sending', 'sent', 'closed', 'failed', 'seeMac'].map(D.state)].map(said);
  assert.ok(drawn.includes('See Mac'));
  for (const words of drawn) assert.doesNotMatch(words, /Allow on/);
  for (const file of fs.readdirSync(BIN).filter((f) => f.endsWith('.js'))) assert.doesNotMatch(fs.readFileSync(path.join(BIN, file), 'utf8'), /Allow on Mac/, file);
});

test('every look of an automation', () => {
  const images = LOOKS.map((look) => auto(look));
  assert.equal(new Set(images).size, LOOKS.length);
  const words = Object.fromEntries(LOOKS.map((look, i) => [look, said(images[i])]));
  assert.match(words.runAgain, /Run\?/);
  assert.match(words.runAgain, /Press again/);
  assert.equal(words.seeMac, 'See Mac');
  for (const look of ['ready', 'running', 'waits']) assert.match(words[look], /Nightly check/, look);
  assert.match(words.waits, /^Waits /);
  assert.deepEqual([words.sending, words.done, words.failed, words.notSent], ['Sending', 'Done', 'Failed', 'Not sent']);
  assert.equal(images[LOOKS.indexOf('off')], D.state('off'));
});

test('the workbench of an automation', () => {
  for (const look of ['ready', 'running']) assert.equal(said(auto(look, 'acme')), 'acme Nightly check');
  assert.equal(said(auto('ready')), 'Nightly check');
  for (const look of LOOKS.slice(3)) assert.equal(auto(look, 'acme'), auto(look), look);
});

test('a waiting automation without a workbench has its name on two lines', () => {
  assert.deepEqual(lines(auto('waits')).map((l) => l.s), ['Waits', 'Nightly', 'check']);
});

test('a waiting automation with a workbench has its name on one line and the workbench below', () => {
  const [waits, name, where, ...rest] = lines(auto('waits', 'Personal'));
  assert.deepEqual(rest, []);
  assert.equal(waits.s, 'Waits');
  assert.match(name.s, /^Nightly .*…$/);
  assert.equal(where.s, 'Personal');
  assert.equal(where.size, lines(auto('ready', 'Personal'))[0].size);
  assert.deepEqual(lines(auto('waits', 'acme', 0, 'Release')).map((l) => l.s), ['Waits', 'Release', 'acme']);
});

test('the light runs only on a key where something works', () => {
  assert.ok(auto('running').includes(RUN_LIGHT));
  assert.notEqual(auto('running', null, 3), auto('running', null, 4));
  assert.equal(auto('ready', null, 3), auto('ready', null, 4));
  const bench = (work, t) => D.bench({ name: 'acme', live: 2, waits: 0, work }, t);
  assert.ok(bench(true, 3).includes(RUN_LIGHT));
  assert.notEqual(bench(true, 3), bench(true, 4));
  assert.equal(bench(undefined, 3), bench(false, 4));
  assert.ok(!bench(undefined, 3).includes(RUN_LIGHT));
});

test('a workbench: its name, its live sessions and what waits', () => {
  assert.equal(said(D.bench({ name: 'acme', live: 2, waits: 3 }, 0)), '2 live 3 acme');
  assert.equal(said(D.bench({ name: 'acme', live: 0, waits: 0 }, 0)), '0 live acme');
});

test('names that are hard to draw', () => {
  const names = ['Nightly check of the '.repeat(4).slice(0, 80), 'Donaudampfschifffahrtsgesellschaft', 'W'.repeat(80), 'abcdefghijk '.repeat(7), '\u{1F680}', '\u{1F680}'.repeat(40), '<b>&"', '<b>&"'.repeat(16), '\0\ud83d', ''];
  for (const name of names) {
    const images = [D.bench({ name, live: 12, waits: 3, work: true }, 0)];
    for (const look of LOOKS) images.push(D.auto({ label: name, where: null, look }, 0), D.auto({ label: name, where: name, look }, 0));
    for (const image of images) {
      wellFormed(image);
      assert.doesNotThrow(() => encodeURIComponent(image));
      for (const l of lines(image)) {
        const wide = D.letters(l.s).reduce((sum, c) => sum + D.advance(c), 0) * l.size / 1000;
        assert.ok(wide <= (l.anchor === 'middle' ? D.ROOM : D.ROOM - (l.x - 12)), `"${l.s}" at ${l.size} from ${l.x}: ${wide}`);
      }
    }
  }
});

test('a name or a workbench that is cut ends in an ellipsis', () => {
  const long = 'Nightly check of every page and every link of the site';
  for (const image of [D.bench({ name: long, live: 0, waits: 0 }, 0), auto('ready', null, 0, long), auto('waits', null, 0, long)]) assert.match(lines(image).at(-1).s, /…$/);
  assert.match(lines(auto('waits', 'acme', 0, long))[1].s, /^Nightly .*…$/);
  assert.match(lines(auto('ready', long))[0].s, /^Nightly.*…$/);
  assert.match(lines(auto('waits', long))[2].s, /^Nightly.*…$/);
  assert.match(lines(auto('ready', null, 0, 'Donaudampfschifffahrtsgesellschaftskapitaenspatentpruefung')).at(-1).s, /[a-z]…$/);
  // Only a hyphen that the wrap added goes when the text runs on.
  assert.match(lines(D.bench({ name: 'Weekly report - customer overview', live: 0, waits: 0 }, 0)).at(-1).s, /^report - c.*…$/);
  assert.match(lines(auto('waits', 'acme', 0, 'Run- verification'))[1].s, /^Run- v.*…$/);
  for (const image of [auto('ready', 'Mobile app'), auto('waits'), D.bench({ name: 'acme-app', live: 0, waits: 0 }, 0)]) assert.ok(!said(image).includes('…'));
});

test('East Asian letters are one em wide', () => {
  const wide = '\u672c\u756a\u914d\u4fe1\u30c6\u30b9\u30c8'; // a name of seven letters: Han and katakana
  for (const c of [...wide, '\u3072', '\u30fc', '\ud55c', '\uff21', '\uff01', '\u3001', '\u300c', '\u{20000}']) assert.equal(D.advance(c), 1000, c);
  const fits = (l) => assert.ok([...l.s].reduce((em, c) => em + (wide.includes(c) ? 1 : c === '-' ? 0.238 : c === '\u2026' ? 0.9 : NaN), 0) * l.size <= 124 - (l.x - 12), `${l.s} at ${l.size}`);
  const whole = lines(D.bench({ name: wide, live: 0, waits: 0 }, 0)).slice(1), cut = lines(auto('waits', wide, 0, wide)).slice(1);
  assert.ok(whole.length === 2 && cut.length === 2);
  [...whole, ...cut].forEach(fits);
  assert.equal(whole.map((l) => l.s.replace(/-$/, '')).join(''), wide);
  for (const l of cut) assert.match(l.s, /…$/);
});

test('the number of what waits stays inside its circle', () => {
  const badge = (waits) => lines(D.bench({ name: 'acme', live: 0, waits }, 0))[1];
  for (const waits of [1, 99]) assert.equal(badge(waits).size, 30);
  for (const waits of [100, 999, 1000]) {
    const { s, size } = badge(waits); // a digit is half an em wide and 0.72 em high
    assert.equal(s, String(waits));
    assert.ok(Math.hypot(s.length * size / 4, 0.36 * size) <= 20, `${s} at ${size}`);
  }
});

test('Others', () => {
  assert.ok(!D.others(0, 0, false).includes(AMBER));
  assert.equal(said(D.others(0, 0, true)), '0 others');
  assert.equal(D.others(0, 0, true), D.others(0, 3, true));
  for (const count of [1, 120]) {
    assert.ok(D.others(count, 0, false).includes(AMBER));
    assert.equal(said(D.others(count, 0, false)), count + ' others');
  }
  const frames = (blink) => new Set(Array.from({ length: 12 }, (_, t) => D.others(1, t, blink))).size;
  assert.equal(frames(true), 2);
  assert.equal(frames(false), 1);
});

test('a ring takes the colour it is given, else the one of its level', () => {
  assert.match(D.plan('RAM', 92, D.TONE.green.c), /<path[^>]*stroke="#30d158"/);
  assert.match(D.plan('RAM', 92), /<path[^>]*stroke="#ff453a"/);
});

test('a limit without a number', () => {
  const words = said(D.plan('Codex', null));
  assert.match(words, /Codex/);
  assert.doesNotMatch(words, /\d/);
  assert.equal(said(D.plan('Codex', 0)), '0% Codex');
  assert.equal(said(D.plan('Claude', 100)), '100% Claude');
});

// The keys of docs/design/mockups/stream-deck-bench-screens/, in its order; `Nightly check` stands for its sample name.
test('the pictures of the new keys', () => {
  matches('bench-keys.svg', sheet([
    ...[['acme-app', 10, 3, true], ['website', 2, 1, true], ['infra', 1, 1], ['mobile', 1, 0, true], ['notes', 0, 0], ['Nightly check of every page', 12, 24]]
      .map(([name, live, waits, work]) => D.bench({ name, live, waits, work }, 4)),
    D.all(13), D.svg('')
  ]));
  matches('automation-looks.svg', sheet([
    auto('waits', null, 4), auto('ready', null, 4), auto('running', null, 4), auto('ready', 'Personal', 4), auto('ready', 'Mobile app', 4), D.more(3), auto('waits', 'Personal', 4), auto('waits', 'acme', 4, 'Release'),
    ...['off', 'runAgain', 'sending', 'seeMac', 'done', 'failed', 'notSent'].map((look) => auto(look))
  ]));
  matches('bottom-row.svg', sheet([
    D.logo(), D.benches(true), D.others(5, 0, false), D.plan('CPU', 34), D.plan('RAM', 64, D.TONE.green.c), D.plan('SSD', 78), D.plan('Claude', 22), D.plan('Codex', 11),
    D.logo(), D.benches(false), D.others(0, 0, false), D.others(120, 0, false), D.others(2, 0, true), D.svg(''), D.plan('Claude', 95), D.plan('Codex', null),
    D.logo(), D.benches(false), D.others(2, 0, false), D.plan('CPU', null), D.plan('RAM', null), D.plan('SSD', null), D.plan('Claude', 41), D.plan('Codex', 18),
    D.logo(), D.benches(false), D.others(2, 0, false), D.svg(''), D.svg(''), D.svg(''), D.plan('Claude', 41), D.plan('Codex', 18)
  ]));
});
