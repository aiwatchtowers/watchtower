// Reads: the installed CLI's read-only shell, the session host's list, the lock state, the app's preferences, whether it runs.
// Writes nothing; show() and post() hand a notification to the app, launch() starts it.
'use strict';
const { execFile } = require('node:child_process');
const fs = require('node:fs'), net = require('node:net'), os = require('node:os'), path = require('node:path');
const { automations, trim } = require('./automations.js');
const { NOTIFICATION } = require('./sign.js');
const CLI = path.join(os.homedir(), 'Library/Application Support/Watchtower/bin/watchtower');
// Every outside command goes through a `run` parameter, so tests pass a fake one.
const exec = (cmd, args) => new Promise((ok, no) => execFile(cmd, args, { timeout: 8000, maxBuffer: 1 << 24 }, (e, out) => (e ? no(Object.assign(e, { stdout: out })) : ok(out))));
const HIDDEN = "NOT EXISTS (SELECT 1 FROM spec_reviews r WHERE r.ask_id=a.id AND r.loop='author')";
const RECENT = 12 * 3600e3;
// A session the deck needs: it is live, it was active a short time ago, it waits for a permission, or it has an open ask.
const sessionsSQL = (live) => `SELECT s.id, s.project_id AS bench, s.title, s.agent_state AS st, s.agent_state_at AS at, s.finished_at AS fin, s.agent_failed_at AS failed,
 s.agent_background AS bg, s.agent_background_at AS bgat, s.agent_background_shells AS sh, s.parent_session_id AS parent, s.last_active_at AS seen,
 (SELECT COUNT(*) FROM owner_asks a WHERE a.session_id=s.id AND a.status='open' AND ${HIDDEN}) AS asks,
 (SELECT COUNT(*) FROM owner_asks a WHERE a.session_id=s.id AND a.status='open' AND a.kind='question' AND ${HIDDEN}) AS questions,
 (SELECT COUNT(*) FROM spec_reviews r JOIN owner_asks a ON a.id=r.ask_id WHERE a.session_id=s.id AND a.status='open' AND r.loop='author') AS spec
 FROM terminal_sessions s WHERE s.kind<>'shell' AND s.project_id IS NOT NULL AND s.delete_requested_at IS NULL
 AND (s.id IN (${live.map(Number)}) OR julianday(s.last_active_at)>julianday('${new Date(Date.now() - RECENT).toISOString()}') OR s.agent_state='approval'
  OR s.id IN (SELECT a.session_id FROM owner_asks a WHERE a.status='open'))
 ORDER BY s.last_active_at DESC;`;
// Whether the stored text is '' or a JSON list of objects. Each CASE lets the next step see only what it can read:
// a JSON function given bad text is an error, and an error would empty the whole deck.
const readable = (column) => `CASE WHEN ${column}='' THEN 1 WHEN NOT json_valid(${column}) THEN 0 WHEN json_type(${column})<>'array' THEN 0
 ELSE NOT EXISTS (SELECT 1 FROM json_each(${column}) e WHERE e.type<>'object') END`;
// Which reviews the deck may approve, by their reviewer: the twin of SpecReviewLoop.readyForDeck in the Desktop.
// Both sides test streamdeck/testdata/review-ready.json, which says what each value means.
const REVIEW = `CASE WHEN a.kind<>'review' THEN NULL
 WHEN a.doc_type NOT IN ('spec','plan') THEN CASE WHEN EXISTS (SELECT 1 FROM spec_reviews r WHERE r.ask_id=a.id) THEN 'other' ELSE 'ready' END
 ELSE COALESCE((SELECT CASE WHEN r.status<>'done' OR r.loop<>'owner' OR r.loop_end='' THEN 'other' WHEN r.loop_end<>'settled' THEN 'open'
  WHEN NOT (${readable('r.ledger')}) OR NOT (${readable('r.open_items')}) THEN 'other' WHEN r.ledger='' THEN 'ready'
  WHEN EXISTS (SELECT 1 FROM json_each(r.ledger) e WHERE json_extract(e.value,'$.verdict') IS NOT 'resolved') THEN 'open' ELSE 'ready' END
  FROM spec_reviews r WHERE r.ask_id=a.id), 'other') END`;
const ASKS = `SELECT a.id, a.project_id AS bench, a.session_id AS session, a.kind, a.level, a.title, a.payload, a.doc_type, a.created_at AS at, ${REVIEW} AS review FROM owner_asks a WHERE a.status='open' AND ${HIDDEN} ORDER BY a.id DESC;`;
// The plugin logs these messages, so each is a fixed reason and at most an exit code, a signal or an error code. Node's own message
// has the command line and the home folder, and stderr can have names: neither gets out of here.
class Reason extends Error {}
function because(what, e) {
  if (e instanceof Reason) return e;
  const code = typeof e.code === 'number' ? 'exit code ' + e.code : /^E[A-Z0-9_]+$/.test(e.code) && e.code;
  return new Reason(`${what}: ${e.killed ? 'timed out' : code || e.signal || (e.name === 'Error' ? 'failed' : e.name)}`);
}
// The parser's message quotes its input, which holds ask text, and the message goes to the log.
async function sql(run, q) {
  const out = await run(CLI, ['db', 'shell', '--json', '-c', q]).catch((e) => { throw because('db shell', e); });
  try { return JSON.parse(out.trim() || '[]'); } catch { throw new Reason('db shell printed no JSON'); }
}

function hostList(sock) {
  return new Promise((ok, no) => {
    const c = net.connect(sock); let buf = Buffer.alloc(0);
    const send = (type, body) => { const p = Buffer.from(body); const h = Buffer.alloc(5); h[0] = type; h.writeUInt32BE(p.length, 1); c.write(Buffer.concat([h, p])); };
    const end = (f, v) => { clearTimeout(timer); c.destroy(); f(v); };
    const timer = setTimeout(() => end(no, new Error('session host: no answer')), 3000);
    c.on('error', (e) => end(no, e)); c.on('close', () => end(no, new Error('session host closed')));
    c.on('connect', () => send(0x01, '{"version":2}'));
    c.on('data', (d) => {
      buf = Buffer.concat([buf, d]);
      while (buf.length >= 5 && buf.length >= 5 + buf.readUInt32BE(1)) {
        const type = buf[0], len = buf.readUInt32BE(1), body = buf.subarray(5, 5 + len); buf = buf.subarray(5 + len);
        if (type === 0x81) send(0x06, '{}');
        else if (type === 0x86) return end(ok, JSON.parse(body.toString()).sessions || []);
        else if (type === 0x8f) return end(no, new Error('session host refused'));
      }
    });
  });
}
async function live(run) {
  const dir = (await run('/usr/bin/getconf', ['DARWIN_USER_TEMP_DIR']).catch((e) => { throw because('getconf', e); })).trim(), map = new Map(); // not TMPDIR: the parent may set its own
  const socks = fs.readdirSync(dir).filter((f) => /^watchtower-sh-.*\.sock$/.test(f));
  let answered = false;
  for (const f of socks) {
    try { for (const s of await hostList(path.join(dir, f))) if (!s.exited) map.set(s.row, s); answered = true; } catch { /* a dead host's socket file */ }
  }
  return { map, answered };
}
// The order of SessionAgentStatus.effective in the Desktop, for the states the deck shows.
function state(s, host, children, now = Date.now()) {
  let hook = host && s.at && Date.parse(s.at) >= host.started_at_ms ? s.st : null;
  // As SessionAgentStatus.showingCodexPrompt(false): the dialog is gone, the stored approval is over.
  if (hook === 'approval' && host.codex_permission_prompt === false) hook = 'working';
  const make = (tone, face, name) => ({ tone, face, name });
  const wait = make('orange', 'wait', 'wait'), work = make('green', 'work', 'work');
  if (hook === 'approval' || (host && host.codex_permission_prompt)) return make('orange', 'wait', 'approval');
  if (hook === 'waiting' && s.failed && s.failed === s.at) return make('red', 'failed', 'failed');
  if (hook === 'working') return work;
  const age = s.bgat ? now - Date.parse(s.bgat) : Infinity;
  if (hook === 'waiting' && ((s.bg > 0 && age < 30 * 60e3) || (s.sh > 0 && age < 2 * 3600e3))) return work;
  if (s.asks > 0 && !s.questions) return make('purple', 'check', 'check');
  if (host && children && !(s.asks > 0) && (s.fin || hook === 'waiting') && !s.spec) return work;
  if (s.fin) return s.asks > 0 ? wait : make('blue', 'finished', 'finished');
  if (s.asks > 0) return wait;
  if (s.spec) return work;
  if (hook === 'waiting') return make('grey', 'stopped', 'stopped');
  return host ? work : make('grey', 'stopped', 'stopped');
}
// A preference of the app without its new line, or null: there is no such key.
async function preference(run, key) {
  try { return (await run('/usr/bin/defaults', ['read', 'com.watchtower.desktop', key])).replace(/\n$/, ''); }
  catch (e) { if (e.code === 1) return null; throw because('defaults', e); } // 1: no such key. Anything else is a failed read, not "none".
}
// The key id Watchtower's switch wrote, or null: the switch is off.
const keyID = async (run) => (await preference(run, 'streamDeck.keyID'))?.trim() || null;
// "<nonce>:opened" or "<nonce>:refused": what the app did with the last press on an automation.
async function reply(run) {
  const [, nonce, result] = /^([^:]+):(opened|refused)$/.exec((await preference(run, 'streamDeck.automationReply').catch(() => null)) ?? '') || [];
  return nonce ? { nonce, result } : null;
}
// The workspace's folder: the one of the database the app opened last.
async function workspace(run = exec) {
  const file = await preference(run, 'streamDeck.workbenchDatabase');
  if (!file) throw new Reason('no workspace');
  return path.dirname(file);
}
const running = (run) => run('/usr/bin/pgrep', ['-f', '^/Applications/Watchtower.app/Contents/MacOS/WatchtowerDesktop']);
// Status, picked labels and verdict of the given asks; null for a row that is gone.
async function results(run, ids) {
  const found = new Map(ids.map((id) => [id, null]));
  if (!ids.length) return found;
  for (const r of await sql(run, `SELECT a.id, a.status, a.answer FROM owner_asks a WHERE a.id IN (${ids.map(Number)});`)) {
    let answer = {}; try { answer = JSON.parse(r.answer) || {}; } catch { /* open, or not readable: no label, no verdict */ }
    const list = (x) => (Array.isArray(x) ? x : []); // labels of the wrong shape must not lose the verdict
    found.set(r.id, { status: r.status, labels: list(answer.answers).flatMap((a) => list(a?.labels)), verdict: answer.verdict || null });
  }
  return found;
}
// What the deck needs of an ask's one question. `quick` as OwnerAskQuickRow in the Desktop: only those can be
// answered here. `index` is the place in the stored order; id and labels read as ChatQuestionParser does, for the MAC.
function question(a) {
  try { return parsed(a, JSON.parse(a.payload) || {}); }
  catch { return parsed(a, {}); } // not JSON, or not of this shape: shown without its question
}
// Throws on a payload of another shape.
function parsed(a, p) {
  const all = p.questions || [], q = all[0] || {}, text = q.question || '';
  if (typeof text !== 'string') throw new TypeError('not a question');
  const options = (q.options || []).map((o, index) => ({ label: trim(o.label || ''), description: o.description || '', recommended: !!o.recommended, index }));
  const quick = a.level === 'quick' && a.kind === 'question' && all.length === 1 && !q.multi && options.length > 0 && options.length <= 3;
  return { question: text, questionID: q.id || '1', options, quick };
}
// What the deck makes of a review: 'ready', or why it is not. Questions win over what SQL found. A payload that
// is no object, or has a focus or checklist entry without a text, is 'other': the app could not read it. Other fields of an entry are
// not checked, here or in the SQL: if one has a wrong type, the app refuses the approval and the key shows Not sent.
function review(a) {
  const texts = (list) => (list ?? []).every((x) => typeof x.text === 'string');
  try {
    const p = JSON.parse(a.payload), all = p.questions ?? [];
    if (Array.isArray(p) || typeof p !== 'object' || !texts(p.focus) || !texts(p.checklist)) return 'other';
    if (!all.every((q) => q && parsed(a, { questions: [q] }))) return 'other';
    return all.length ? 'questions' : a.review;
  } catch { return 'other'; }
}
// Such a call can return with no dialog at all, so the app shows one only after this time (terminalDialogDelay there).
const DIALOG_DELAY = 3000;
// The newest request of each waiting agent, and the status of each request in `ids`: null for a row that is gone.
// `statuses` is null when nothing was read. A failed read costs the rest of the deck nothing: `error` says what happened.
async function permissions(run, waiting, ids) {
  const newest = new Map(), list = (of) => of.map(Number).sort((a, b) => a - b);
  if (!waiting.length && !ids.length) return { newest, statuses: null, error: '' };
  // A row with a terminal_call_id is a dialog that only the session's terminal answers (computer use): it is never the
  // newest request, and `dialog` is when the oldest open one started. A database from before the column has only ordinary
  // requests: there the bare name in the inner queries falls through to `none`, so all of them count.
  const q = `SELECT p.id, p.terminal_session_id AS session, p.tool_name AS tool, p.summary, p.summary_clipped AS clipped, p.status, p.created_at AS at,
 (SELECT MIN(d.created_at) FROM permission_requests d WHERE d.terminal_session_id = p.terminal_session_id AND d.status = 'pending' AND terminal_call_id <> '') AS dialog
 FROM permission_requests p, (SELECT '' AS terminal_call_id) none
 WHERE p.id IN (${list(ids)}) OR p.id IN (SELECT MAX(m.id) FROM permission_requests m WHERE m.terminal_session_id IN (${list(waiting)}) AND terminal_call_id = '' GROUP BY m.terminal_session_id) ORDER BY p.id;`;
  try {
    const statuses = new Map(ids.map((id) => [id, null]));
    for (const r of await sql(run, q)) {
      if (statuses.has(r.id)) statuses.set(r.id, r.status);
      newest.set(r.session, r); // by id, so the last one stays; the query has the newest of every waiting agent
    }
    return { newest, statuses, error: '' };
  } catch (e) { return { newest: new Map(), statuses: null, error: because('requests', e).message }; }
}
async function isLocked(run = exec) {
  const out = await run('/usr/sbin/ioreg', ['-n', 'Root', '-d1']).catch((e) => { throw because('ioreg', e); });
  return /"IOConsoleLocked" = Yes/.test(out);
}
// `watch`: ids of asks whose result the caller waits for. `requests`: ids of agents' requests to look up.
// `wantsReply`: a press waits for the app's answer.
async function snapshot(watch = [], run = exec, requests = [], wantsReply = false) {
  // The lock comes first: a locked Mac reads nothing else, and its blank deck does not wait for anything.
  if (await isLocked(run)) return { locked: true };
  // A failure of the rest does not lose the lock's answer: the error carries it.
  return unlocked(watch, run, requests, wantsReply).catch((e) => { throw Object.assign(because('snapshot', e), { locked: false }); });
}
async function unlocked(watch, run, requests, wantsReply) {
  const query = (q) => sql(run, q), hosts = live(run);
  const [rows, asks, watched, host, id, benches, recipes, published, appUp, answer] = await Promise.all([
    hosts.then((h) => query(sessionsSQL([...h.map.keys()]))), query(ASKS), results(run, watch), hosts, keyID(run),
    query('SELECT p.id, p.name FROM projects p ORDER BY p.name COLLATE NOCASE, p.id;'), automations(query),
    preference(run, 'streamDeck.workbenchID').catch(() => undefined), // undefined: not known, so the deck keeps what it has
    running(run).then(() => true, (e) => e.code !== 1), // only 1 says "no such process"; a press checks again
    wantsReply ? reply(run) : null
  ]);
  const kids = new Map();
  for (const r of rows) if (host.map.has(r.id) && r.parent) kids.set(r.parent, (kids.get(r.parent) || 0) + 1);
  const all = rows.map((r) => ({ ...r, live: host.map.has(r.id), ...state(r, host.map.get(r.id), kids.get(r.id)) }));
  const byID = new Map(all.map((s) => [s.id, s]));
  const recent = (s) => Date.now() - Date.parse(s.seen) < RECENT;
  const sessions = all.filter((s) => s.live || recent(s)).sort((a, b) => a.id - b.id);
  const approval = all.filter((s) => s.name === 'approval'), asked = await permissions(run, approval.map((s) => s.id), requests), answered = new Set();
  // An answered agent stays in `approval` until its next tool ends: a decision not older than that state is its answer.
  // The hook writes the state before the request, so an older decision belongs to an earlier prompt.
  const hand = (s) => {
    const p = asked.newest.get(s.id), common = { id: s.id, at: s.at, kind: 'hand', title: s.title, bench: s.bench, session: s.id };
    if (p?.status === 'pending') return [{ key: 'r' + p.id, request: p.id, tool: p.tool, summary: p.summary, clipped: !!p.clipped, ...common }];
    const dialog = !!p?.dialog && Date.now() - Date.parse(p.dialog) >= DIALOG_DELAY; // still open, whatever happened to p
    if (!dialog && (p?.status === 'allowed' || p?.status === 'denied') && Date.parse(p.at) >= Date.parse(s.at)) { answered.add(s.id); return []; }
    return [{ key: 'p' + s.id, ...common }];
  };
  const wait = [
    ...approval.flatMap(hand),
    // The two reads are not one moment: an ask already read as closed does not wait.
    ...asks.filter((a) => (watched.get(a.id)?.status ?? 'open') === 'open').map((a) => {
      const own = byID.get(a.session);
      return { key: 'a' + a.id, id: a.id, at: a.at, ask: a.id, kind: a.kind, title: a.title, bench: a.bench, project: a.bench, session: a.session, live: !!(own && own.live), ...question(a), ...(a.kind === 'review' && { docType: a.doc_type, review: review(a) }) };
    }).sort((a, b) => b.live - a.live)
  ];
  return { sessions, wait, hostUp: host.answered, locked: false, keyID: id, watched, requests: asked.statuses, requestError: asked.error, answered, benches, published, appUp, reply: answer, ...recipes };
}
// The weekly limits in percent; null is an old reading or none. Codex names its week by the length: the highest limit of 7 days.
async function limits(run = exec) {
  let d;
  try { d = parsedPlans(await run(CLI, ['usage', 'plans', '--json', '--provider', 'all'])); }
  catch (e) {
    // The CLI fails when it cannot read one provider, and still prints the other one.
    try { d = parsedPlans(e.stdout); } catch { /* it printed nothing */ }
    if (!d?.providers?.some((p) => p.status)) throw because('usage plans', e);
  }
  const of = (name, is) => {
    const s = d.providers?.find((p) => p.provider === name)?.status;
    const all = s && !s.stale ? (s.limits ?? []).filter((l) => is(l) && typeof l.percent === 'number').map((l) => l.percent) : [];
    return all.length ? Math.round(Math.max(...all)) : null;
  };
  return { claude: of('claude', (l) => l.key === 'weekly_all'), codex: of('codex', (l) => l.window_duration_minutes === 10080) };
}
function parsedPlans(out) {
  try { const d = JSON.parse(out); if (d) return d; } catch { /* its message quotes the input */ }
  throw new Reason('usage plans printed no JSON');
}
// Both ways into the app need it running: a notification posted to a closed app is lost.
async function notify(run, json, ...name) {
  await running(run).catch(() => { throw new Error('Watchtower is not running'); });
  await run('/usr/bin/osascript', ['-l', 'JavaScript', path.join(__dirname, 'post.jxa'), json, ...name]).catch(() => { throw new Error('osascript failed'); });
}
const show = (payload, run = exec) => notify(run, JSON.stringify({ actionID: 'deck', payload })); // the app only navigates on it
const post = (json, run = exec) => notify(run, json, NOTIFICATION); // a signed answer or approval
async function launch(run = exec) {
  await run('/usr/bin/open', ['-b', 'com.watchtower.desktop']).catch(() => { throw new Error('open failed'); });
}
module.exports = { Reason, because, workspace, snapshot, isLocked, limits, launch, show, post, state };
