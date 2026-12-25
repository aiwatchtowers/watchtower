'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const fs = require('node:fs'), os = require('node:os'), vm = require('node:vm');
const { BIN, FIXTURE, KEY_ID } = require('./support.js');
const data = require(path.join(BIN, 'data.js'));

const NOW = Date.parse('2030-01-01T12:00:00Z');
const ago = (minutes) => new Date(NOW - minutes * 60e3).toISOString();
const HOST = { started_at_ms: NOW - 24 * 3600e3 }; // a live process, started a day ago
const at = ago(1); // a hook event of that process
const hook = (st, extra = {}) => ({ st, at, ...extra });

const CASES = [
  // what, row, host, live children, tone, face, name
  ['approval hook', hook('approval'), HOST, 0, 'orange', 'wait', 'approval'],
  ['codex permission prompt', hook('working'), { ...HOST, codex_permission_prompt: true }, 0, 'orange', 'wait', 'approval'],
  ['failed turn', hook('waiting', { failed: at }), HOST, 0, 'red', 'failed', 'failed'],
  ['working', hook('working'), HOST, 0, 'green', 'work', 'work'],
  ['background task', hook('waiting', { bg: 1, bgat: ago(29) }), HOST, 0, 'green', 'work', 'work'],
  ['old background task', hook('waiting', { bg: 1, bgat: ago(31) }), HOST, 0, 'grey', 'stopped', 'stopped'],
  ['background shell', hook('waiting', { sh: 1, bgat: ago(119) }), HOST, 0, 'green', 'work', 'work'],
  ['old background shell', hook('waiting', { sh: 1, bgat: ago(121) }), HOST, 0, 'grey', 'stopped', 'stopped'],
  ['ask that is not a question', hook('waiting', { asks: 1, questions: 0 }), HOST, 0, 'purple', 'check', 'check'],
  ['open question', hook('waiting', { asks: 1, questions: 1 }), HOST, 0, 'orange', 'wait', 'wait'],
  ['waits for its sub-sessions', hook('waiting'), HOST, 2, 'green', 'work', 'work'],
  ['finished', hook('waiting', { fin: at }), HOST, 0, 'blue', 'finished', 'finished'],
  ['finished with a question', hook('waiting', { fin: at, asks: 1, questions: 1 }), HOST, 0, 'orange', 'wait', 'wait'],
  ['finished, process gone', { fin: at }, undefined, 0, 'blue', 'finished', 'finished'],
  ['spec under review by another agent', hook('waiting', { spec: 1 }), HOST, 0, 'green', 'work', 'work'],
  ['stopped at its prompt', hook('waiting'), HOST, 0, 'grey', 'stopped', 'stopped'],
  ['live, no hook event yet', {}, HOST, 0, 'green', 'work', 'work'],
  ['hook event of an earlier process', { st: 'approval', at: ago(48 * 60) }, HOST, 0, 'green', 'work', 'work'],
  ['no process', hook('working'), undefined, 0, 'grey', 'stopped', 'stopped']
];

for (const [what, row, host, children, tone, face, name] of CASES) {
  test(`state: ${what}`, () => {
    assert.deepEqual(data.state(row, host, children, NOW), { tone, face, name });
  });
}

const POST = path.join(BIN, 'post.jxa');

test('show passes the payload to the script as an argument, never inside it', async () => {
  const calls = [];
  const payload = { type: 'project', projectId: '1', pane: 'terminal', subjectId: `"'); run(` };
  await data.show(payload, async (cmd, args) => { calls.push([cmd, args]); return ''; });
  assert.deepEqual(calls.map(([cmd]) => cmd), ['/usr/bin/pgrep', '/usr/bin/osascript']);
  assert.deepEqual(calls[1][1], ['-l', 'JavaScript', POST, JSON.stringify({ actionID: 'deck', payload })]);
});

test('show posts nothing when the app is closed', async () => {
  const calls = [];
  await assert.rejects(data.show({}, async (cmd) => { calls.push(cmd); throw new Error('no such process'); }));
  assert.deepEqual(calls, ['/usr/bin/pgrep']);
});

for (const [what, prompt, name] of [['on screen', true, 'approval'], ['gone', false, 'work'], ['not reported', undefined, 'approval']]) {
  test(`state: approval with the codex permission prompt ${what}`, () => {
    assert.equal(data.state(hook('approval'), { ...HOST, codex_permission_prompt: prompt }, 0, NOW).name, name);
  });
}

const IOREG = '/usr/sbin/ioreg';

test('a locked Mac is read first and nothing else is read', async () => {
  const calls = [];
  const got = await data.snapshot([], async (cmd) => { calls.push(cmd); return '"IOConsoleLocked" = Yes'; });
  assert.deepEqual(got, { locked: true });
  assert.deepEqual(calls, [IOREG]);
});

test('a failed lock read is a failed snapshot', async () => {
  const calls = [];
  await assert.rejects(data.snapshot([], async (cmd) => { calls.push(cmd); throw new Error('no ioreg'); }), /no ioreg/);
  assert.deepEqual(calls, [IOREG]);
});

// Every command of a snapshot, answered from a table; the session host's folder is empty.
function commands(t, { rows = [], asks = [], watched = [], keyID = KEY_ID } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'deck-')), calls = [];
  t.after(() => fs.rmSync(dir, { recursive: true }));
  const run = async (cmd, args) => {
    calls.push([cmd, args]);
    if (cmd === IOREG) return '';
    if (cmd === '/usr/bin/getconf') return dir + '\n';
    if (cmd === '/usr/bin/defaults') { if (keyID instanceof Error) throw keyID; return keyID + '\n'; }
    const q = args.at(-1);
    return JSON.stringify(/FROM terminal_sessions/.test(q) ? rows : /a\.payload/.test(q) ? asks : watched);
  };
  return { run, calls };
}
const row = (question, extra = {}) => ({ id: 7, bench: 3, session: null, kind: 'question', level: 'quick', title: 'T', payload: JSON.stringify({ questions: question }), ...extra });
const QUESTION = { id: 'q1', question: 'Which?', options: [{ label: ' A ' }, { label: 'B', description: 'why', recommended: true }] };

test('a Quick ask carries what an answer needs', async (t) => {
  const { run, calls } = commands(t, { asks: [row([QUESTION])] });
  const got = await data.snapshot([], run), [w] = got.wait;
  assert.equal(got.keyID, KEY_ID);
  assert.deepEqual([w.ask, w.project, w.questionID, w.quick], [7, 3, 'q1', true]);
  assert.deepEqual(w.options, [
    { label: 'A', description: '', recommended: false, index: 0 }, { label: 'B', description: 'why', recommended: true, index: 1 }
  ]);
  assert.deepEqual(got.watched, new Map());
  assert.deepEqual(calls.find(([cmd]) => cmd === '/usr/bin/defaults')[1], ['read', 'com.watchtower.desktop', 'streamDeck.keyID']);
});

// ChatQuestionParser trims labels with .whitespacesAndNewlines, which is not the set of JavaScript's trim().
// A label that differs from the app's by one character gives another MAC, and the app refuses the answer.
test('labels are trimmed as the app trims them', async (t) => {
  const label = async (text) => (await data.snapshot([], commands(t, { asks: [row([{ ...QUESTION, options: [{ label: text }, { label: 'B' }] }])] }).run)).wait[0].options[0].label;
  assert.equal(await label('\ufeffA\ufeff'), '\ufeffA\ufeff', 'U+FEFF stays');
  assert.equal(await label('\u200bA\u200b'), 'A', 'U+200B goes');
  assert.equal(await label('\u0085A\u0085'), 'A', 'U+0085 goes');
  assert.equal(await label(' \t\r\n\u00a0\u3000A b\u2028\u2029'), 'A b');
});

test('the id of a question is signed as it is stored', async (t) => {
  assert.equal((await data.snapshot([], commands(t, { asks: [row([{ ...QUESTION, id: ' q ' }])] }).run)).wait[0].questionID, ' q ');
});

test('a question without an id has the id the app gives it', async (t) => {
  for (const id of [undefined, '']) {
    assert.equal((await data.snapshot([], commands(t, { asks: [row([{ ...QUESTION, id }])] }).run)).wait[0].questionID, '1');
  }
});

test('any other shape is not a Quick ask', async (t) => {
  const four = { ...QUESTION, options: ['A', 'B', 'C', 'D'].map((label) => ({ label })) };
  const other = [
    row([QUESTION], { level: 'full' }), row([QUESTION], { kind: 'check' }), row([QUESTION, QUESTION]), row([{ ...QUESTION, multi: true }]),
    row([{ ...QUESTION, options: [] }]), row([four]), row([]), row([], { payload: 'null' }), row([], { payload: 'broken' })
  ];
  const { wait } = await data.snapshot([], commands(t, { asks: other }).run);
  assert.deepEqual(wait.map((w) => w.quick), other.map(() => false));
});

test('a payload of the wrong shape reads as one that does not parse, and the rest is drawn', async (t) => {
  const bad = [
    { ...QUESTION, options: {} }, { ...QUESTION, options: 'AB' }, { ...QUESTION, options: [null] }, { ...QUESTION, options: [{ label: 'A' }, null] },
    { ...QUESTION, options: [{ label: 5 }] }, { ...QUESTION, question: { text: 'Which?' } }
  ].map((q, i) => row([q], { id: i + 10 }));
  const session = { id: 4, bench: 3, title: 'Mail drafts', st: null, seen: new Date().toISOString() };
  const { run } = commands(t, { rows: [session], asks: [row([], { id: 1, payload: 'broken' }), ...bad, row([QUESTION], { id: 2 })] });
  const got = await data.snapshot([], run), [broken, ...rest] = got.wait, healthy = rest.pop();
  const blank = ({ question, questionID, options, quick }) => ({ question, questionID, options, quick });
  assert.equal(rest.length, bad.length);
  for (const w of rest) assert.deepEqual(blank(w), blank(broken), `ask ${w.ask}`);
  assert.deepEqual([healthy.ask, healthy.quick, healthy.options.length], [2, true, 2]);
  assert.deepEqual(got.sessions.map((s) => s.id), [4]);
});

// The parser's message quotes what it could not read, and the plugin logs the message.
test('output that is not JSON fails with a fixed message', async (t) => {
  const { run } = commands(t);
  const cut = async (cmd, args) => (args.includes('shell') ? '[{"title":"Paint the fence' : run(cmd, args));
  await assert.rejects(data.snapshot([], cut), { message: 'db shell printed no JSON' });
});

test('no key id means the switch is off; a read that broke is a failed snapshot', async (t) => {
  const off = Object.assign(new Error('Command failed: defaults'), { code: 1 });
  assert.equal((await data.snapshot([], commands(t, { keyID: off }).run)).keyID, null);
  assert.equal((await data.snapshot([], commands(t, { keyID: '' }).run)).keyID, null);
  const killed = Object.assign(new Error('timed out'), { code: null, killed: true });
  await assert.rejects(data.snapshot([], commands(t, { keyID: killed }).run), /timed out/);
});

test('the watched asks come with their status and labels', async (t) => {
  const answer = (labels, other = '') => JSON.stringify({ answers: [{ id: 'q1', labels, other }], checklist: [], comments: [], note: '', verdict: '' });
  const { run, calls } = commands(t, {
    asks: [row([QUESTION], { id: 1 }), row([QUESTION], { id: 5 })], // read a moment earlier than the watched ones
    watched: [{ id: 1, status: 'answered', answer: answer(['A']) }, { id: 2, status: 'withdrawn', answer: '' }, { id: 3, status: 'delivered', answer: 'broken' },
      { id: 5, status: 'open', answer: '' }]
  });
  const got = await data.snapshot([1, 2, 3, 4, 5], run);
  assert.deepEqual(got.watched, new Map([
    [1, { status: 'answered', labels: ['A'] }], [2, { status: 'withdrawn', labels: [] }], [3, { status: 'delivered', labels: [] }], [4, null],
    [5, { status: 'open', labels: [] }]
  ]));
  assert.deepEqual(got.wait.map((w) => w.ask), [5], 'an ask read as closed does not wait any more');
  assert.match(calls.map(([, args]) => args.at(-1)).find((q) => /a?\.?answer/.test(q)), /IN \(1,2,3,4,5\)/);
});

test('an answer is posted under its own name, after the check that the app runs', async () => {
  const calls = [];
  await data.post('{"v":1}', async (cmd, args) => { calls.push([cmd, args]); return ''; });
  assert.deepEqual(calls.map(([cmd]) => cmd), ['/usr/bin/pgrep', '/usr/bin/osascript']);
  assert.deepEqual(calls[1][1], ['-l', 'JavaScript', POST, '{"v":1}', FIXTURE.notification]);
});

test('an answer that is not posted says why, without the command line', async () => {
  const fail = (at) => async (cmd, args) => { if (cmd === at) throw new Error('Command failed: ' + cmd + args.join(' ')); return ''; };
  await assert.rejects(data.post('{"v":1}', fail('/usr/bin/pgrep')), { message: 'Watchtower is not running' });
  await assert.rejects(data.post('{"v":1}', fail('/usr/bin/osascript')), { message: 'osascript failed' });
});

// Without deliverImmediately a press waits for as long as Watchtower is in the background.
test('the script posts its object under the given name, delivered at once', () => {
  const posted = [];
  const $ = Object.assign(() => 'nil', { NSDistributedNotificationCenter: { defaultCenter: {
    postNotificationNameObjectUserInfoDeliverImmediately: (...args) => posted.push(args)
  } } });
  const run = vm.runInNewContext(fs.readFileSync(POST, 'utf8') + '; run', { ObjC: { import() {} }, $ });
  run(['{"v":1}', FIXTURE.notification]);
  assert.deepEqual(posted, [[FIXTURE.notification, '{"v":1}', 'nil', true]]);
});

const plans = (claude) => async () => JSON.stringify({ providers: [{ provider: 'claude', ...claude }] });

test('the week limit is a rounded percent', async () => {
  assert.equal(await data.week(plans({ status: { limits: [{ key: 'weekly_all', percent: 61.6 }] } })), 62);
});

test('the week limit is asked for Claude only', async () => {
  const calls = [];
  await data.week(async (cmd, args) => { calls.push(args); return '{"providers":[]}'; });
  assert.deepEqual(calls, [['usage', 'plans', '--json', '--provider', 'claude']]);
});

test('a stale week limit is no value', async () => {
  const limits = [{ key: 'weekly_all', percent: 61.6 }];
  assert.equal(await data.week(plans({ status: { stale: true, limits } })), null);
  assert.equal(await data.week(plans({ status: { stale: false, limits } })), 62);
});

test('no reading of the week limit is null, not zero', async () => {
  assert.equal(await data.week(plans({ status: null })), null);
  assert.equal(await data.week(plans({ status: { limits: null } })), null);
  assert.equal(await data.week(plans({ status: { limits: [{ key: 'session', percent: 3 }] } })), null);
  assert.equal(await data.week(async () => '{"providers":[]}'), null);
});

test('a failed read of the week limit throws', async () => {
  await assert.rejects(data.week(async () => { throw new Error('no CLI'); }), /no CLI/);
});
