// Fakes the tests share. Nothing here starts a process or waits on real time.
'use strict';
const assert = require('node:assert/strict'), { EventEmitter } = require('node:events'), fs = require('node:fs'), net = require('node:net'), path = require('node:path');
const { DatabaseSync } = require('node:sqlite');
const BIN = path.join(__dirname, '../com.watchtower.deck.sdPlugin/bin');
const FIXTURE = require('../testdata/answer-mac.json');

// `security`: records how it was started; the test ends it with exit().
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

// An Answerer over fakes: a clock that moves by hand, posts that are kept, a Keychain read the test ends.
function rig({ post } = {}) {
  const { Answerer } = require(path.join(BIN, 'answer.js')), { KeyReader } = require(path.join(BIN, 'key.js'));
  const { spawn, children } = fakeSpawn(), clock = { ms: 1700000000999 }, posted = [];
  const keys = new KeyReader({ spawn });
  const answers = new Answerer({
    keys, now: () => clock.ms, random: () => '00000000-0000-4000-8000-00000000000' + (posted.length + 1),
    post: async (json, id) => { posted.push(JSON.parse(json)); if (post) await post(json, id); }
  });
  return {
    answers, keys, children, clock, posted,
    pass(ms) { clock.ms += ms; return answers.tick(); },
    async allow() { children.at(-1).exit(0, FIXTURE.key + '\n'); await settle(); },
    async deny() { children.at(-1).exit(128); await settle(); },
    // The key is in memory, as after one Allow.
    async ready() { answers.update(snapshot()); answers.press(ask(), 0); await this.allow(); }
  };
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
module.exports = { fakeHost, execError, workspace, BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, fakeSpawn, settle, option, ask, review, request, snapshot, rig, matches, wellFormed };
