// Fakes the tests share. Nothing here starts a process or waits on real time.
'use strict';
const assert = require('node:assert/strict'), { EventEmitter } = require('node:events'), fs = require('node:fs'), net = require('node:net'), path = require('node:path');
const { DatabaseSync } = require('node:sqlite');
const BIN = path.join(__dirname, '../com.watchtower.deck.sdPlugin/bin');
const FIXTURE = require('../testdata/answer-mac.json');

// A helper process: records how it was started; the test ends it with exit().
function fakeSpawn() {
  const children = [];
  const spawn = (cmd, args, options) => {
    const child = Object.assign(new EventEmitter(), { cmd, args, options, stdout: new EventEmitter(), killed: false });
    child.kill = () => { child.killed = true; };
    child.exit = (code, out = '') => { if (out) child.stdout.emit('data', Buffer.from(out)); child.emit('close', code); };
    children.push(child);
    return child;
  };
  return { spawn, children };
}
// The app's key socket. Each connection waits for what the test makes it say or end with.
function fakeConnect() {
  const sockets = [];
  const connect = (where) => {
    const s = Object.assign(new EventEmitter(), { path: where, destroyed: false });
    s.destroy = () => { s.destroyed = true; };
    s.say = (text) => s.emit('data', Buffer.from(text));
    sockets.push(s);
    return s;
  };
  return { connect, sockets };
}
// What the app says to a plugin it trusts.
const keyLine = (id = KEY_ID) => JSON.stringify({ id, key: FIXTURE.key }) + '\n';
// The session host is the one read of data.js that takes no `run`: one socket that answers with these sessions.
function fakeHost(t, sessions) {
  t.mock.method(fs, 'readdirSync', () => ['watchtower-sh-1.sock']);
  t.mock.method(net, 'connect', () => {
    const c = Object.assign(new EventEmitter(), { destroy() {}, write() {} });
    const body = Buffer.from(JSON.stringify({ sessions })), head = Buffer.alloc(5);
    head[0] = 0x86; head.writeUInt32BE(body.length, 1);
    queueMicrotask(() => c.emit('data', Buffer.concat([head, body])));
    return c;
  });
}
// An error as Node's execFile makes it: "Command failed: ", the command line, a new line, stderr.
function execError(cmd, args, code, stderr = '') {
  const line = [cmd, ...args].join(' ');
  return Object.assign(new Error('Command failed: ' + line + '\n' + stderr), { code, killed: false, signal: null, cmd: line });
}
let shared; // building the schema takes half a second, so a test file builds it once and each test rolls back
// A database with Watchtower's own schema and every command of a snapshot: the queries run on it, the rest is answered from
// `commands`: a command's name or a preference's key, with its output or the error it fails with.
function workspace(t, { sessions = [], commands = {} } = {}) {
  if (!shared) { shared = new DatabaseSync(':memory:'); shared.exec(fs.readFileSync(path.join(__dirname, '../../internal/db/schema.sql'), 'utf8')); }
  const db = shared, calls = [];
  db.exec('BEGIN');
  t.after(() => db.exec('ROLLBACK'));
  fakeHost(t, sessions);
  const known = { ioreg: '', getconf: '/acme\n', pgrep: '1\n', 'streamDeck.keyID': KEY_ID + '\n', ...commands };
  const run = async (cmd, args) => {
    calls.push([cmd, args]);
    if (args.includes('shell')) return JSON.stringify(db.prepare(args.at(-1)).all());
    const name = path.basename(cmd) === 'defaults' ? args.at(-1) : path.basename(cmd), got = known[name];
    if (got === undefined) throw execError(cmd, args, 1); // `defaults` without such a key
    if (got instanceof Error) throw got;
    return got;
  };
  const insert = (table, row) => Number(db.prepare(`INSERT INTO ${table} (${Object.keys(row)}) VALUES (${Object.keys(row).map(() => '?')})`).run(...Object.values(row)).lastInsertRowid);
  return { db, run, calls, insert };
}
// Lets every settled promise run its handlers.
const settle = () => new Promise((ok) => setImmediate(ok));

const KEY_ID = '11111111-1111-4111-8111-111111111111', OTHER_KEY_ID = '22222222-2222-4222-8222-222222222222';
const option = (index, label, description = '', recommended = false) => ({ label, description, recommended, index });
// The sample texts of docs/design/mockups/stream-deck-answers/boards.png.
const ask = (id = 1, extra = {}) => ({
  key: 'a' + id, ask: id, kind: 'question', title: 'Where do we keep mail drafts', question: 'Where do we keep the draft text before it is sent?',
  bench: 1, project: 1, session: 1, live: true, quick: true, questionID: 'q1',
  options: [
    option(0, 'In the database', 'Survives a restart, and the draft is encrypted with the rest.', true),
    option(1, 'In a file', 'Simple to read by hand, but a second place to clean up.'),
    option(2, 'Do not keep it', 'Nothing to store. A restart loses the text.')
  ],
  ...extra
});
// A finished review, with the sample title of docs/design/mockups/stream-deck-reviews/boards.png.
const review = (id = 1, extra = {}) => ({
  key: 'a' + id, ask: id, kind: 'review', title: 'Search spec: results on every keystroke', question: '', questionID: '1', options: [], quick: false,
  bench: 1, project: 1, session: 3, live: true, docType: 'spec', review: 'ready', ...extra
});
// An agent that waits with a stored request, with the sample texts of docs/design/mockups/stream-deck-permissions/boards.png.
const request = (id = 5, extra = {}) => ({
  key: 'r' + id, kind: 'hand', request: id, tool: 'Bash', summary: 'git push origin feature/export-csv\n# Push the export branch', clipped: false,
  title: 'Export to CSV', bench: 1, session: 1, ...extra
});
const snapshot = (extra = {}) => ({
  locked: false, hostUp: true, sessions: [], wait: [ask()], keyID: KEY_ID, watched: new Map(),
  benches: [{ id: 1, name: 'acme' }], published: '1:1700000000000', appUp: true, reply: null, automations: [], approvals: [], automationError: '', ...extra
});

// An Answerer over fakes: a clock that moves by hand, posts that are kept, a key socket the test answers.
function rig({ post } = {}) {
  const { Answerer } = require(path.join(BIN, 'answer.js')), { KeyReader } = require(path.join(BIN, 'key.js'));
  const { connect, sockets } = fakeConnect(), clock = { ms: 1700000000999 }, posted = [];
  const last = () => sockets.findLast((s) => !s.destroyed);
  const r = {
    sockets, clock, posted, refusals: 0, trusted: false,
    keys: new KeyReader({ path: '/fake/deck.sock', connect: (where) => {
      const s = connect(where);
      if (r.trusted) queueMicrotask(() => s.say(keyLine()));
      return s;
    } }),
    pass(ms) { clock.ms += ms; return r.answers.tick(); },
    // The pending read, or that of one socket: answered with the key, closed with no byte, or cut in the middle of the line.
    async give(line = keyLine(), socket = last()) { socket.say(line); await settle(); },
    async refuse() { last().emit('end'); await settle(); },
    async cut() { const s = last(); s.say(keyLine().slice(0, 60)); s.emit('end'); await settle(); },
    // The switch is on, and from now on the app answers every read by itself.
    async ready() { r.answers.update(snapshot()); r.trusted = true; }
  };
  r.answers = new Answerer({
    keys: r.keys, now: () => clock.ms, random: () => '00000000-0000-4000-8000-00000000000' + (posted.length + 1), onRefused: () => { r.refusals++; },
    post: async (json, id) => { posted.push(JSON.parse(json)); if (post) await post(json, id); }
  });
  return r;
}
// A Launcher over the same fakes. `read` is a poll that found these automations; `look` is what the key of one shows.
function starter({ post } = {}) {
  const { Launcher } = require(path.join(BIN, 'launch.js')), r = rig({ post }), { keys, post: send, now, random, onRefused } = r.answers;
  const launches = new Launcher({ keys, post: send, now, random, onRefused });
  return Object.assign(r, {
    launches,
    read(automations, extra) { launches.update(snapshot({ automations, ...extra })); },
    look: (a) => launches.look(a),
    pass(ms) { r.clock.ms += ms; launches.tick(); }
  });
}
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
// Every tag is closed in order, and nothing outside a tag or in an attribute is a raw < or &.
function wellFormed(xml) {
  const open = [];
  let at = 0;
  for (const m of xml.matchAll(/<(\/?)([\w]+)((?: [\w:-]+="[^"<]*")*)(\/?)>|[^<]+/g)) {
    assert.equal(m.index, at, 'a raw < in ' + xml);
    at += m[0].length;
    assert.doesNotMatch(m[0], /&(?!(amp|lt|gt|quot);)/);
    if (!m[2]) assert.ok(open.length, 'text outside the root');
    else if (m[1]) assert.equal(open.pop(), m[2]);
    else if (!m[4]) open.push(m[2]);
  }
  assert.equal(at, xml.length, 'a raw < in ' + xml);
  assert.deepEqual(open, []);
}
// The screen over these samples, for the tests of what the keys show.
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
const blank = (keys) => keys.forEach((k, i) => assert.deepEqual(k, { image: D.svg('') }, `key ${i}`));
const EMPTY = { image: D.svg('') };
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
module.exports = {
  fakeHost, execError, workspace, BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, fakeSpawn, fakeConnect, keyLine, settle, option, ask, review, request, snapshot, rig, starter, matches, wellFormed,
  session, SNAPSHOT, LOCKED, screen, card, words, said, blank, EMPTY, at, auto, approval, ACME, drawn, range, list, picker, opens
};
