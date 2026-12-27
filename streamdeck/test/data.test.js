'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const fs = require('node:fs'), os = require('node:os'), vm = require('node:vm');
const { DatabaseSync } = require('node:sqlite');
const { BIN, FIXTURE, KEY_ID } = require('./support.js');
const data = require(path.join(BIN, 'data.js')), READY = require('../testdata/review-ready.json');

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
    [1, { status: 'answered', labels: ['A'], verdict: null }], [2, { status: 'withdrawn', labels: [], verdict: null }],
    [3, { status: 'delivered', labels: [], verdict: null }], [4, null], [5, { status: 'open', labels: [], verdict: null }]
  ]));
  assert.deepEqual(got.wait.map((w) => w.ask), [5], 'an ask read as closed does not wait any more');
  assert.match(calls.map(([, args]) => args.at(-1)).find((q) => /a?\.?answer/.test(q)), /IN \(1,2,3,4,5\)/);
});

test('a stored answer of the wrong shape keeps its verdict and does not fail the read', async (t) => {
  const bad = ['{"answers":{},"verdict":"approved"}', '{"answers":[null],"verdict":"approved"}', '{"answers":[{"labels":{}}],"verdict":"approved"}'];
  const { run } = commands(t, { watched: [...bad, 'null', '7'].map((answer, i) => ({ id: i + 1, status: 'answered', answer })) });
  const { watched } = await data.snapshot([1, 2, 3, 4, 5], run);
  const got = (verdict) => ({ status: 'answered', labels: [], verdict });
  assert.deepEqual([...watched.values()], [got('approved'), got('approved'), got('approved'), got(null), got(null)]);
});

// The plugin's own queries on a database that has the columns they read.
function database(t, asks) {
  const db = new DatabaseSync(':memory:'), { run } = commands(t);
  t.after(() => db.close());
  db.exec(`CREATE TABLE terminal_sessions (id INTEGER, project_id, title, kind, agent_state, agent_state_at, finished_at, agent_failed_at, agent_background,
      agent_background_at, agent_background_shells, parent_session_id, last_active_at, delete_requested_at);
    CREATE TABLE owner_asks (id INTEGER PRIMARY KEY, project_id INTEGER, session_id INTEGER, kind TEXT, level TEXT, title TEXT, payload TEXT, doc_type TEXT, status TEXT, answer TEXT);
    CREATE TABLE spec_reviews (ask_id INTEGER PRIMARY KEY, status TEXT, loop TEXT, loop_end TEXT, ledger TEXT, open_items TEXT);`);
  const ask = db.prepare('INSERT INTO owner_asks VALUES (?, 3, NULL, ?, ?, ?, ?, ?, ?, ?)');
  const row = db.prepare('INSERT INTO spec_reviews VALUES (?, ?, ?, ?, ?, ?)');
  asks.forEach((a, i) => {
    const { kind = 'review', level = 'full', title = 'T', payload = '{}', doc_type = '', status = 'open', answer = '', row: r = null } = a;
    ask.run(i + 1, kind, level, title, payload, doc_type, status, answer);
    if (r) row.run(i + 1, r.status, r.loop, r.loop_end, r.ledger, r.open_items);
  });
  return async (cmd, args) => (args.includes('shell') ? JSON.stringify(db.prepare(args.at(-1)).all()) : run(cmd, args));
}
const QUICK = { kind: 'question', level: 'quick', payload: JSON.stringify({ questions: [QUESTION] }) };

test('the shared cases, in SQL', async (t) => {
  assert.equal(READY.cases.length, 33);
  const { wait } = await data.snapshot([], database(t, [...READY.cases, QUICK]));
  const byID = new Map(wait.map((w) => [w.ask, w]));
  assert.equal(byID.size, 34, 'no case empties the list');
  READY.cases.forEach((c, i) => assert.deepEqual([byID.get(i + 1).review, byID.get(i + 1).docType], [c.deck, c.doc_type], c.name));
  const quick = byID.get(34);
  assert.deepEqual([quick.quick, quick.review, quick.docType], [true, undefined, undefined]);
});

test('what cannot be read is told before a dispute, and an entry that is not an object is never read', async (t) => {
  const settled = (ledger, open_items = '') => ({ doc_type: 'spec', row: { status: 'done', loop: 'owner', loop_end: 'settled', ledger, open_items } });
  const { wait } = await data.snapshot([], database(t, [
    settled('[{"verdict":"disputed"}]', 'not json'), settled('[{"verdict":"disputed"},"x"]'), settled('[null]'), settled('[["x"]]'), settled('null'), settled(' '),
    settled('[{"verdict":null}]')
  ]));
  assert.deepEqual(wait.sort((a, b) => a.ask - b.ask).map((w) => w.review), ['other', 'other', 'other', 'other', 'other', 'other', 'open']);
});

test('a review keeps its title and document type as stored, for the MAC', async (t) => {
  const { wait: [w] } = await data.snapshot([], database(t, [{ title: ' Ship "it" \u{1F680} ', doc_type: 'design' }]));
  assert.deepEqual([w.title, w.docType, w.ask, w.project], [' Ship "it" \u{1F680} ', 'design', 1, 3]);
});

test('questions win over every rule 3 value', async (t) => {
  for (const value of ['ready', 'open', 'other']) {
    const c = READY.cases.find((x) => x.deck === value), payload = JSON.stringify({ questions: [QUESTION] });
    assert.equal((await data.snapshot([], database(t, [{ ...c, payload }]))).wait[0].review, 'questions', value);
  }
});

test('a review with an unreadable payload is other', async (t) => {
  const bad = [
    'broken', '', 'null', '[]', '5', '{"questions":{}}', '{"questions":"x"}', '{"questions":[null]}', '{"questions":[{"question":5}]}',
    '{"questions":[{"question":"Which?","options":[null]}]}', JSON.stringify({ questions: [QUESTION, null] }),
    '{"focus":{}}', '{"focus":[{"heading":"H"}]}', '{"checklist":["x"]}', '{"checklist":[null]}'
  ];
  const { wait } = await data.snapshot([], database(t, bad.map((payload) => ({ doc_type: 'design', payload }))));
  assert.equal(wait.length, bad.length);
  for (const w of wait) assert.equal(w.review, 'other', bad[w.ask - 1]);
  const good = ['{}', '{"focus":null,"questions":null}', '{"focus":[{"text":"The limits"}],"questions":[],"checklist":[]}'];
  for (const w of (await data.snapshot([], database(t, good.map((payload) => ({ doc_type: 'design', payload }))))).wait) assert.equal(w.review, 'ready', good[w.ask - 1]);
});

test('the result query returns the verdict', async (t) => {
  const answer = (verdict) => JSON.stringify({ answers: [], checklist: [], comments: [], note: '', verdict });
  const got = await data.snapshot([1, 2, 3], database(t, [
    { status: 'answered', answer: answer('approved') }, { status: 'delivered', answer: answer('changes') }, { status: 'answered', answer: answer('') }
  ]));
  assert.deepEqual(got.watched, new Map([
    [1, { status: 'answered', labels: [], verdict: 'approved' }], [2, { status: 'delivered', labels: [], verdict: 'changes' }], [3, { status: 'answered', labels: [], verdict: null }]
  ]));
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

// Agents that wait for a permission, read by the plugin's own queries. `host` stands for the session host: every session given is live.
const ASKED_AT = '2030-01-01T12:00:00.500Z';
// `old`: a database from before permission_requests.terminal_call_id.
function agents(t, sessions, requests, old = false) {
  const db = new DatabaseSync(':memory:'), { run, calls } = commands(t, { asks: [row([QUESTION])] });
  t.after(() => db.close());
  db.exec(`CREATE TABLE permission_requests (id INTEGER PRIMARY KEY, terminal_session_id INTEGER, tool_name TEXT, summary TEXT, summary_clipped INTEGER, status TEXT, created_at TEXT${old ? '' : ", terminal_call_id TEXT NOT NULL DEFAULT ''"})`);
  const put = db.prepare(`INSERT INTO permission_requests VALUES (?, ?, ?, ?, ?, ?, ?${old ? '' : ', ?'})`);
  for (const r of requests) put.run(r.id, r.session ?? 4, r.tool ?? 'Bash', r.summary ?? ' ls  -la\n', r.clipped ?? 0, r.status ?? 'pending', r.at ?? ASKED_AT, ...(old ? [] : [r.call ?? '']));
  const queries = [], rows = sessions.map((s) => ({ bench: 3, title: 'Mail drafts', st: 'approval', at: ASKED_AT, seen: ASKED_AT, ...s }));
  const fake = async (cmd, args) => {
    const q = args.at(-1);
    if (args.includes('shell') && /FROM permission_requests/.test(q)) { queries.push(q); return JSON.stringify(db.prepare(q).all()); }
    if (args.includes('shell') && /FROM terminal_sessions/.test(q)) return JSON.stringify(rows);
    return run(cmd, args);
  };
  // The host's list is the one read that does not go through `run`.
  const net = require('node:net'), { EventEmitter } = require('node:events');
  t.mock.method(fs, 'readdirSync', () => ['watchtower-sh-1.sock']);
  t.mock.method(net, 'connect', () => {
    const c = Object.assign(new EventEmitter(), { destroy() {}, write() {} });
    const body = Buffer.from(JSON.stringify({ sessions: rows.map((r) => ({ row: r.id, started_at_ms: Date.parse(ASKED_AT) - 60e3 })) })), head = Buffer.alloc(5);
    head[0] = 0x86; head.writeUInt32BE(body.length, 1);
    queueMicrotask(() => c.emit('data', Buffer.concat([head, body])));
    return c;
  });
  return { run: fake, queries, calls };
}
const hands = (got) => got.wait.filter((w) => w.kind === 'hand');
const BARE = { key: 'p4', kind: 'hand', title: 'Mail drafts', bench: 3, session: 4 };
const WITH = (id, extra = {}) => ({ key: 'r' + id, kind: 'hand', request: id, tool: 'Bash', summary: ' ls  -la\n', clipped: false, title: 'Mail drafts', bench: 3, session: 4, ...extra });
const BEFORE = '2030-01-01T11:59:59.500Z', AFTER = '2030-01-01T12:00:01.500Z';

const NEWEST = [
  // what, the session's requests, the waiting agent (null: not in the list)
  ['pending', [{ id: 5 }], WITH(5)],
  ['pending, stored before the state', [{ id: 5, at: BEFORE }], WITH(5)],
  ['allowed one second before the state', [{ id: 5, status: 'allowed', at: BEFORE }], BARE],
  ['allowed in the same moment', [{ id: 5, status: 'allowed' }], null],
  ['the same moment, written another way', [{ id: 5, status: 'allowed', at: '2030-01-01T14:00:00.5+02:00' }], null],
  ['allowed after the state', [{ id: 5, status: 'allowed', at: AFTER }], null],
  ['denied one second before the state', [{ id: 5, status: 'denied', at: BEFORE }], BARE],
  ['denied in the same moment', [{ id: 5, status: 'denied' }], null],
  ['denied after the state', [{ id: 5, status: 'denied', at: AFTER }], null],
  ['no request', [], BARE],
  ['answered on the Mac', [{ id: 5, status: 'answered_on_mac', at: AFTER }], BARE],
  ['expired', [{ id: 5, status: 'expired', at: AFTER }], BARE],
  ['an unreadable time', [{ id: 5, status: 'allowed', at: 'soon' }], BARE],
  ['an older allowed one under a newer pending one', [{ id: 5, status: 'allowed', at: AFTER }, { id: 6, at: BEFORE }], WITH(6)],
  ['an older pending one under a newer allowed one', [{ id: 5 }, { id: 6, status: 'allowed' }], null],
  ['shortened, of another tool', [{ id: 5, clipped: 1, tool: 'WebFetch', summary: 'https://example.com' }], WITH(5, { clipped: true, tool: 'WebFetch', summary: 'https://example.com' })]
];
for (const [what, requests, want] of NEWEST) for (const old of [false, true]) {
  test(`the newest request${old ? ', before terminal_call_id' : ''}: ${what}`, async (t) => {
    const got = await data.snapshot([], agents(t, [{ id: 4 }], requests, old).run);
    assert.deepEqual(hands(got), want ? [want] : []);
    assert.deepEqual(got.answered, new Set(want ? [] : [4]));
    assert.deepEqual([got.requests, got.requestError], [new Map(), '']);
    assert.deepEqual(got.sessions.map((s) => [s.id, s.name]), [[4, 'approval']], "the session's own key stays orange");
  });
}

// #3700: a computer-use dialog, which only the terminal answers.
const DIALOG = (extra) => ({ id: 6, call: 'toolu_D', tool: 'mcp__computer-use__request_access', at: BEFORE, ...extra });
for (const [what, requests, want] of [
  ['alone', [DIALOG()], BARE],
  ['over an older ordinary prompt', [{ id: 5 }, DIALOG()], WITH(5)],
  ['under a newer ordinary prompt', [DIALOG(), { id: 7 }], WITH(7)],
  ['still open when the ordinary prompt was allowed', [{ id: 5, status: 'allowed' }, DIALOG()], BARE],
  ['still open when the ordinary prompt was denied', [DIALOG(), { id: 7, status: 'denied', at: AFTER }], BARE],
  ['too young to show, the ordinary prompt allowed', [{ id: 5, status: 'allowed' }, DIALOG({ at: AFTER })], null],
  ['over, the ordinary prompt allowed', [{ id: 5, status: 'allowed' }, DIALOG({ status: 'answered_on_mac' })], null],
  ["another session's", [{ id: 5, status: 'allowed' }, DIALOG({ session: 9 })], null]
]) {
  test(`a terminal dialog: ${what}`, async (t) => {
    const { run, queries } = agents(t, [{ id: 4 }], requests);
    t.mock.timers.enable({ apis: ['Date'], now: Date.parse(BEFORE) + 3000 });
    const got = await data.snapshot([], run);
    assert.deepEqual(hands(got), want ? [want] : []);
    assert.deepEqual(got.answered, new Set(want ? [] : [4]));
    assert.deepEqual([got.requestError, queries.length], ['', 1]);
  });
}

test('two agents wait', async (t) => {
  const { run, queries } = agents(t, [{ id: 4 }, { id: 9, title: 'Search spec' }, { id: 10, st: 'working' }], [{ id: 5, session: 9 }, { id: 6 }, { id: 7, session: 10 }]);
  const got = await data.snapshot([], run);
  assert.deepEqual(hands(got), [WITH(6), WITH(5, { session: 9, title: 'Search spec' })]);
  assert.equal(queries.length, 1);
});

test('requests asked for come with their status', async (t) => {
  const stored = [{ id: 1, status: 'allowed' }, { id: 2, status: 'expired', session: 9 }, { id: 3 }];
  const { run } = agents(t, [{ id: 4, st: 'working' }], stored);
  const got = await data.snapshot([], run, [1, 2, 3, 8]);
  assert.deepEqual(got.requests, new Map([[1, 'allowed'], [2, 'expired'], [3, 'pending'], [8, null]]));
  assert.deepEqual([hands(got), got.answered], [[], new Set()], 'an agent that works does not wait');
});

test('a request asked for is not taken for the newest one of its session', async (t) => {
  const { run } = agents(t, [{ id: 4 }], [{ id: 5 }, { id: 6, status: 'answered_on_mac' }]);
  const got = await data.snapshot([], run, [5]);
  assert.deepEqual([hands(got), got.requests], [[BARE], new Map([[5, 'pending']])]);
});

test('requests are not read when nobody waits and none is asked for', async (t) => {
  const { run, queries } = agents(t, [{ id: 4, st: 'working' }], [{ id: 5 }]);
  const got = await data.snapshot([], run);
  assert.deepEqual(queries, []);
  assert.deepEqual([got.requests, got.requestError, got.answered], [null, '', new Set()]);
});

test('a failed read of the requests keeps the rest', async (t) => {
  const { run } = agents(t, [{ id: 4 }], []);
  for (const [what, message] of [[() => { throw new Error('database is locked'); }, 'database is locked'], [() => '[{"summary":"rm -', 'db shell printed no JSON']]) {
    const got = await data.snapshot([], async (cmd, args) => (/FROM permission_requests/.test(args.at(-1)) ? what() : run(cmd, args)), [5]);
    assert.deepEqual([got.requests, got.requestError], [null, message]);
    assert.deepEqual(hands(got), [BARE]);
    assert.deepEqual(got.wait.filter((w) => w.ask).map((w) => w.ask), [7]);
    assert.deepEqual(got.sessions.map((s) => s.id), [4]);
  }
});

test('a locked Mac reads no request either', async () => {
  const calls = [];
  assert.deepEqual(await data.snapshot([], async (cmd) => { calls.push(cmd); return '"IOConsoleLocked" = Yes'; }, [5]), { locked: true });
  assert.deepEqual(calls, [IOREG]);
});

test('a failed read of the requests says why, without the command', async (t) => {
  const { run } = agents(t, [{ id: 4 }], []);
  // As Node's execFile makes it: "Command failed: ", the command line, a new line, stderr.
  const failed = (stderr, extra) => async (cmd, args) => {
    if (!/FROM permission_requests/.test(args.at(-1))) return run(cmd, args);
    const line = [cmd, ...args].join(' ');
    throw Object.assign(new Error('Command failed: ' + line + '\n' + stderr), { code: 1, killed: false, signal: null, cmd: line, ...extra });
  };
  const error = async (fake, ids) => (await data.snapshot([], fake, ids)).requestError;
  for (const ids of [[], [5], [5, 77]]) {
    assert.equal(await error(failed('Error: database is locked\n'), ids), 'Error: database is locked');
    assert.equal(await error(failed(''), ids), 'exit code 1');
    assert.equal(await error(failed('', { code: null, killed: true, signal: 'SIGTERM' }), ids), 'timed out');
  }
});
