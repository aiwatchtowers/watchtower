// An agent's request on the keys. The owner allows what they read, so every character of it must be there.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const path = require('node:path');
const { BIN, matches } = require('./support.js');
const { layout, allowBlock, noAllow } = require(path.join(BIN, 'request.js'));
const D = require(path.join(BIN, 'draw.js')), W = require(path.join(BIN, 'widths.json'));
const SHARED = require('../../WatchtowerKit/Tests/Fixtures/permissions/allow_block_cases.json');

const LONG = 'Too long to read here.', ON_MAC = 'Read it on your Mac.', SETTINGS = 'It changes agent or shell settings.';
const ROOM = 124, KEYS = 15;
const wide = (s, size) => [...s].reduce((sum, c) => sum + W[c], 0) * size / 1000;
const why = (summary, extra = {}) => noAllow({ tool: 'Bash', summary, clipped: false, ...extra });
// The request again, from its lines and their marks alone.
const joined = (lines) => lines.map(({ text, starts }, i) => (i === 0 ? '' : starts ? '\n' : lines[i - 1].cut ? '' : ' ') + text).join('');

// One word that fills every line of every key.
const full = (size, rows) => 'a'.repeat(Math.floor(ROOM / wide('a', size)) * rows * KEYS);
const LARGE = full(34, 3), SMALL = full(27, 4);
// The sample requests of docs/design/mockups/stream-deck-permissions.
const CURL = 'curl -s "https://example.com/api/v1/export?format=csv&from=2026-01-01" -o build/export.csv\nwc -l build/export.csv\n# Download the sample export and count its lines';
const NPM = 'npm run build -- \\\n  --out dist/app \\\n  --mode production\n# Build the app';
const TOO_LONG = Array.from({ length: 9 }, (_, i) => `python3 scripts/export.py --table mail_${i + 1} --format csv --out build/mail_${i + 1}.csv`).join('\n');
const WORD = 'averylongwordthatnevereverfitsononelineofakey';
// Indented lines whose first word does not fit beside the indent: it starts there and is cut.
const INDENTED = {
  'a quoted header': 'curl -s \\\n  -H "Accept: application/json" \\\n  https://example.com',
  'a long option': 'npm test -- \\\n  --reporter=verbose',
  'a line of a script': 'python3 - <<E\nfor x in y:\n    print(json.dumps(x))\nE',
  'an address longer than a key': 'curl \\\n    https://example.com/api/v1/export/reports/2026/january/mail-drafts.csv'
};
const FITTING = {
  ...INDENTED,
  'one line': 'git push origin main',
  'several lines': 'cd build\nls -la\n# List the build',
  'the sample with cut words': CURL,
  'the sample with spaces': NPM,
  'blank lines in the middle': 'a\n\n\nb',
  'blank lines at both ends': '\n\na\n\n',
  'runs of spaces': 'a  b   c' + ' '.repeat(9) + 'd     efghijklmnopq    r',
  'a run of spaces longer than a line': 'a' + ' '.repeat(100) + 'b',
  'spaces at both ends': '   a b   ',
  'lines of spaces': 'a\n   \n  b  \n ',
  'a word longer than a key': WORD.repeat(4),
  'a cut word, then more words': WORD + ' --flag ' + WORD + ' end',
  'a cut word after runs of spaces': '     ' + WORD + '    ' + WORD + '  x',
  'a hyphen at a cut': 'a-'.repeat(60),
  'signs of XML': `echo "<a> && b" '&amp;' > out`,
  'Cyrillic': 'echo "Собрать приложение и посчитать строки" # Проверка',
  'the longest in large letters': LARGE, 'one more than large letters hold': LARGE + 'a',
  'the longest in small letters': SMALL
};

test('every shared case', () => {
  assert.ok(SHARED.cases.length > 0);
  for (const { name, tool, summary, clipped, block } of SHARED.cases) assert.equal(allowBlock(tool, summary, clipped), block, `${name}: ${tool} ${summary}`);
});

test('the lines give the request back', () => {
  for (const [name, summary] of Object.entries(FITTING)) {
    const { fits, lines } = layout(summary);
    assert.equal(fits, true, name);
    assert.equal(joined(lines), summary, name);
  }
});

test('the marks: a new stored line, and a word that goes on', () => {
  assert.deepEqual(layout('ls\n\n  -la').lines, [
    { text: 'ls', starts: false, cut: false }, { text: '', starts: true, cut: false }, { text: '  -la', starts: true, cut: false }
  ]);
  const { lines } = layout('x\n' + WORD + ' end');
  assert.deepEqual(lines.map((l) => l.starts), lines.map((_, i) => i === 1));
  assert.deepEqual(lines.map((l) => l.cut), lines.map((_, i) => i > 0 && i < lines.length - 1));
});

test('a long word starts beside its indent and is cut there', () => {
  for (const [name, indent, before] of [['one space', 1, ''], ['two', 2, ''], ['four on a later line', 4, 'b\n'], ['after a wrap', 3, 'a'.repeat(Math.floor(ROOM / wide('a', 34))) + ' ']]) {
    const { size, lines } = layout(before + ' '.repeat(indent) + WORD), at = before ? 1 : 0, { text, starts, cut } = lines[at];
    assert.match(text, new RegExp(`^ {${indent}}av`), name);
    assert.deepEqual([starts, cut], [before === 'b\n', true], name);
    assert.ok(wide(text + lines[at + 1].text[0], size) > ROOM, name + ': as much of the word as fits');
  }
  // The amber mark is for a word: an indent that leaves no room for a letter is not cut.
  for (const count of [14, 15, 16, 17, 18, 19, 20, 100]) for (const { text, cut } of layout(' '.repeat(count) + WORD).lines) assert.ok(!cut || !text.endsWith(' '), count + ' spaces');
});

test('sizes', () => {
  const shape = (summary) => { const { size, rows, fits, lines } = layout(summary); return { size, rows, fits, lines: lines.length }; };
  assert.deepEqual(shape(LARGE), { size: 34, rows: 3, fits: true, lines: 45 });
  assert.deepEqual(shape(LARGE + 'a'), { size: 27, rows: 4, fits: true, lines: Math.ceil((LARGE.length + 1) / (SMALL.length / 60)) });
  assert.deepEqual(shape(SMALL), { size: 27, rows: 4, fits: true, lines: 60 });
  assert.deepEqual(shape(SMALL + 'a'), { size: 27, rows: 4, fits: false, lines: 60 });
  assert.deepEqual(layout(SMALL + 'a').lines.at(-1), { text: '…', starts: false, cut: false });
  assert.deepEqual([LARGE, LARGE + 'a', SMALL, SMALL + 'a'].map((s) => why(s)), [null, null, null, LONG]);
  assert.deepEqual([LARGE, SMALL, SMALL + 'a'].map((s) => D.request(s).length), [KEYS, KEYS, KEYS]);
});

test('short lines count too: 45 in large letters, 60 in small ones', () => {
  const rows = (count) => Array(count).fill('a').join('\n');
  assert.deepEqual([45, 46, 60, 61].map((c) => [layout(rows(c)).size, why(rows(c))]), [[34, null], [27, null], [27, null], [27, LONG]]);
});

test('no line is wider than the key', () => {
  for (const [name, summary] of Object.entries({ ...FITTING, 'one too many': SMALL + 'a', 'the sample that is too long': TOO_LONG })) {
    const { size, lines } = layout(summary);
    for (const { text } of lines) assert.ok(wide(text, size) <= ROOM, `${name}: ${JSON.stringify(text)}`);
  }
});

test('characters without a width', () => {
  const strange = { tab: '\t', 'carriage return': '\r', 'no-break space': '\u00a0', 'zero-width space': '\u200b', 'direction override': '\u202e',
    emoji: '\u{1f680}', Greek: '\u03b1', 'combining accent': 'e\u0301', 'half of a pair': '\ud83d', 'null': '\0' };
  for (const [name, c] of Object.entries(strange)) {
    assert.equal(why(`ls ${c} x`), ON_MAC, name);
    assert.equal(why('ls\n' + c), ON_MAC, name + ' at the end');
  }
  assert.equal(why('ls\r\nx'), ON_MAC);
  assert.equal(why('ls\nx'), null);
  for (const c of Object.keys(W)) assert.equal(why('x' + c + 'x'), null, JSON.stringify(c));
});

test('an empty request has no Allow', () => {
  for (const summary of ['', ' ', '     ', '\n', '\n\n', ' \n  \n']) assert.equal(why(summary), ON_MAC, JSON.stringify(summary));
  assert.equal(D.request('').length, 1);
});

test('a space that cannot be seen has no Allow', () => {
  const line = 'a'.repeat(Math.floor(ROOM / wide('a', 34))); // no room for a space after it
  const hidden = {
    'before a new line': 'a \\ \nb', 'at the end': 'ls ', 'a line of spaces': 'a\n  \nb', 'two at a wrap': 'aaa  ' + line,
    'at the end of a full line': line + ' ', 'after a full line, before a new line': line + ' \nb', 'an indent with no room for a letter': ' '.repeat(Math.floor(ROOM / wide(' ', 34))) + WORD,
    'an indent wider than the key': ' '.repeat(100) + 'ls', 'the same on a later line': 'b\n' + ' '.repeat(100) + WORD
  };
  for (const [name, summary] of Object.entries(hidden)) assert.equal(why(summary), ON_MAC, name);
  const seen = {
    'a sign at the end': 'a \\', 'a new line after it': 'a \\\nb', 'two inside a line': 'a  b', 'two at the start of a line': 'a\n  b',
    'one at each wrap': [line, line, line].join(' '), 'a long command': CURL, 'indented lines': NPM,
    'blank stored lines': '\na\n\n\nb\n', 'a blank line before a full one': '\n' + line,
    'two after a full line': line + '  ' + line, 'one before a word that fills a line': ' ' + line,
    'one before it on a later line': 'b\n ' + line, 'one before a cut word': ' ' + WORD, ...INDENTED
  };
  for (const [name, summary] of Object.entries(seen)) assert.equal(why(summary), null, name);
});

test('the first reason wins', () => {
  const file = '/tmp/acme/.claude/settings.json', rocket = '\u{1f680}';
  assert.equal(why(file, { tool: 'Edit', clipped: true }), LONG);
  assert.equal(why(rocket, { clipped: true }), LONG);
  assert.equal(why(file, { tool: 'Edit' }), SETTINGS);
  assert.equal(why(file + '/' + rocket, { tool: 'Write' }), SETTINGS);
  assert.equal(why(file), null);
  assert.equal(why(SMALL + rocket), ON_MAC);
  assert.equal(why(file + ' ', { tool: 'Edit' }), SETTINGS);
  assert.equal(why('ls \n' + SMALL), ON_MAC);
  assert.equal(why('a' + '\n'.repeat(80)), LONG); // the blank line above the ellipsis hides nothing
});

test('the keys draw every line and mark, and no more than 15 keys', () => {
  const plain = { '&amp;': '&', '&lt;': '<', '&gt;': '>', '&quot;': '"', '\u00a0': ' ' };
  for (const [name, summary] of Object.entries({ ...FITTING, 'the sample that is too long': TOO_LONG })) {
    const { size, rows, lines } = layout(summary), images = D.request(summary), drawn = [];
    assert.ok(images.length <= KEYS, name);
    const first = 72 - (rows - 1) * size * 1.13 / 2 + size * 0.34;
    for (const image of images) {
      const bars = [...image.matchAll(/<rect x="(\d+)" y="([\d.]+)" width="4" height="24" rx="2" fill="(#\w+)"\/>/g)].map(([, x, y, fill]) => ({ x: +x, y: +y, fill }));
      const texts = [...image.matchAll(/<text[^>]* x="12" y="([\d.]+)"[^>]*font-size="(\d+)"[^>]*>([^<]*)<\/text>/g)];
      texts.forEach(([tag, y, drawnSize, words], i) => {
        assert.equal(+drawnSize, size, name);
        assert.ok(Math.abs(+y - (first + i * size * 1.13)) <= 0.051, `${name}: line ${i} at ${y}`);
        assert.ok(!words.includes(' '), 'a plain space would be collapsed');
        assert.match(tag, / xml:space="preserve"/, 'the Stream Deck app would collapse the spaces');
        const beside = bars.filter((b) => Math.abs(b.y - (+y - 20)) <= 0.11);
        drawn.push({ text: words.replace(/&\w+;|\u00a0/g, (s) => plain[s]), starts: beside.some((b) => b.x === 4 && b.fill === '#4da3ff'), cut: beside.some((b) => b.x === 138 && b.fill === '#ffbe4d') });
      });
    }
    assert.deepEqual(drawn, lines, name);
  }
});

test('the samples of the mockup', () => {
  const sheet = (...requests) => requests.flatMap(D.request).map((image) => ({ image }));
  matches('request-lines.svg', sheet(NPM));
  matches('request-cut.svg', sheet(CURL, TOO_LONG)); // large letters on the first row, small ones on the next two
});

// The tool's name on key 0.
const named = (tool, extra) => why('{}', { tool, ...extra });
const LONGEST = 'a'.repeat(Math.floor(ROOM / wide('a', 27)) * 4);

test('a tool whose name is not shown whole has no Allow', () => {
  const two = ['mcp__watchtower-workbench__send_slack_message', 'mcp__watchtower-workbench__get_target'];
  assert.deepEqual(two.map((tool) => named(tool)), [LONG, null]);
  assert.match(D.tool(two[0]), /…/);
  assert.doesNotMatch(D.tool(two[1]), /…/);
  const prefix = 'mcp__watchtower-workbench__' + 'a'.repeat(40);
  assert.deepEqual([named(prefix + '_send'), named(prefix + '_read')], [LONG, LONG]);
  assert.equal(named(LONGEST), null);
  assert.equal(named(LONGEST + 'a'), LONG);
  assert.match(D.tool(LONGEST + 'a'), /…/);
  for (const tool of ['', ' ', 'Ba\u202esh', 'Bash\u200b', 'Ba\nsh', 'Bash ']) assert.equal(named(tool), ON_MAC, JSON.stringify(tool));
  assert.equal(why('ls', { tool: LONGEST + '\u202e' }), ON_MAC);
  assert.equal(noAllow({ tool: '\u202e', summary: 'ls', clipped: true }), LONG);
});

test('the name in the largest letters that show it whole', () => {
  for (const tool of ['Bash', 'Edit', 'Write', 'WebFetch', 'WebSearch']) assert.equal(D.tool(tool), D.tape(tool, 1)[0], tool);
  const sizes = (tool) => [...new Set([...D.tool(tool).matchAll(/font-size="(\d+)"/g)].map((m) => +m[1]))];
  assert.deepEqual(sizes('Bash'), [33]);
  for (const [tool, size, lines] of [['NotebookEdit', 28, 2], ['mcp__github__delete_repository', 28, 3], ['mcp__watchtower-workbench__get_target', 27, 4]]) {
    const image = D.tool(tool), texts = [...image.matchAll(/<text[^>]*>([^<]*)</g)].map((m) => m[1]);
    assert.deepEqual([named(tool), sizes(tool), texts.length, texts.join('')], [null, [size], lines, tool]);
    assert.equal(image.split('fill="#ffbe4d"').length, lines, 'a mark, not a hyphen, at each cut');
  }
});

test('two names with Allow never draw the same', () => {
  const names = new Set(), half = 'a'.repeat(Math.floor(ROOM / wide('a', 28)) - 1);
  for (const base of ['Bash', half, half + half, LONGEST.slice(1)]) {
    for (let i = 0; i <= base.length; i++) for (const mark of ['', ' ', '  ', '-', '- ', ' -', '_']) names.add(base.slice(0, i) + mark + base.slice(i));
  }
  const drawn = new Map();
  for (const tool of names) {
    if (named(tool) !== null) continue;
    const image = D.tool(tool);
    assert.ok(!/<text(?![^>]*xml:space)[^>]*>[^<]* /.test(image), 'a plain space would be collapsed');
    assert.equal(drawn.get(image), undefined, JSON.stringify([tool, drawn.get(image)]));
    drawn.set(image, tool);
  }
  assert.ok(drawn.size > 100);
});
