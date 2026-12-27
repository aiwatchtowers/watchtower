// The automations a key can start, their runs, and the runs that wait for an approval. The twin of Automation, StartForm and
// QuickRunCatalog in the Desktop; both sides test streamdeck/testdata/automation-keys.json.
'use strict';
const ACTIVE = "'queued','running','waiting'";
const STARTABLE = `a.enabled=1 AND a.removed_at IS NULL AND a.parse_error='' AND a.confirmed_hash<>'' AND a.confirmed_hash=a.approval_hash
 AND a.origin='owner' AND a.trigger_kind<>'sync'`;
// One query, so a key and the item that waits are of one moment. An approval may belong to an automation no key starts:
// a disabled, a built-in or a removed one. Runs: every active one and the newest five.
// The ids of the runs come first: with `status IN (…) OR id IN (newest five)` SQLite lists the newest five again for each run.
const SQL = `SELECT a.id, a.project_id AS bench, (SELECT p.name FROM projects p WHERE p.id=a.project_id) AS folder, a.name, a.slug, a.trigger_kind AS kind,
 a.trigger_spec AS spec, a.inputs_json AS inputs, a.confirmed_hash AS hash, (${STARTABLE}) AS startable,
 (SELECT json_group_array(json_object('id', r.id, 'status', r.status, 'reason', r.waiting_reason, 'dry', r.trigger='dry_run',
   'at', COALESCE((SELECT s.started_at FROM automation_run_steps s WHERE s.run_id=r.id AND s.status='waiting' ORDER BY s.seq DESC LIMIT 1), r.started_at)))
  FROM automation_runs r WHERE r.id IN (SELECT v.id FROM automation_runs v WHERE v.automation_id=a.id AND v.status IN (${ACTIVE})
   UNION ALL SELECT id FROM (SELECT n.id FROM automation_runs n WHERE n.automation_id=a.id ORDER BY n.id DESC LIMIT 5))) AS runs
 FROM automations a WHERE (${STARTABLE}) OR EXISTS (SELECT 1 FROM automation_runs w WHERE w.automation_id=a.id AND w.status='waiting' AND w.waiting_reason='approval');`;

// Trims what Swift's .whitespacesAndNewlines trims. JavaScript's trim() also takes U+FEFF and leaves U+0085 and U+200B, and
// one other byte in a label is a bad signature to the app.
const SPACE = '[\\t-\\r \\x85\\xa0\\u1680\\u2000-\\u200b\\u2028\\u2029\\u202f\\u205f\\u3000]+', EDGES = new RegExp(`^${SPACE}|${SPACE}$`, 'g');
const trim = (s) => s.replace(EDGES, '');

const parse = (text) => { try { return JSON.parse(text); } catch { return undefined; } };
const object = (x) => typeof x === 'object' && x !== null && !Array.isArray(x), string = (x) => typeof x === 'string';
const number = (x) => typeof x === 'number' && Number.isFinite(x), bool = (x) => typeof x === 'boolean';
const maybe = (is) => (x) => x === undefined || x === null || is(x); // Swift's decodeIfPresent
// The type of a field's default, by the field's type; also the list of the types there are.
const DEFAULTS = new Map([['text', string], ['textarea', string], ['select', string], ['toggle', bool], ['number', number]]);
const field = (f) => object(f) && string(f.key) && string(f.label) && DEFAULTS.has(f.type) && maybe(DEFAULTS.get(f.type))(f.default) &&
  maybe(bool)(f.required) && maybe((o) => Array.isArray(o) && o.every(string))(f.options) && maybe(number)(f.min) && maybe(number)(f.max);
// As StartFormField.decodeList: a form with one field the app cannot read is no form it can show.
function form(text) {
  if (!text) return 'none';
  const all = parse(text);
  if (!Array.isArray(all) || !all.every(field)) return 'unreadable';
  return all.length ? 'readable' : 'none';
}
// The button of a trigger, as RecipeFrontmatter.trigger reads it: a spec with one part of the wrong shape is no spec.
function button(text) {
  const s = parse(text), strings = (w) => object(w) && Object.values(w).every(string);
  const whole = object(s) && maybe(string)(s.schedule) && maybe((b) => object(b) && maybe(string)(b.label) && maybe(bool)(b.confirm))(s.button) &&
    maybe((e) => object(e) && maybe(string)(e.type) && maybe(strings)(e.where))(s.event);
  return (whole && s.button) || {};
}

const names = new Intl.Collator(undefined, { sensitivity: 'base' });
const fold = (s) => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase();
const place = (a) => (a.bench === null ? null : a.folder || 'Workbench #' + a.bench);
// The order of the app's quick run: workbenches by name and Personal last, started by hand first, then the name (not the button's label).
function order(a, b) {
  if (a.bench !== b.bench) {
    if (a.bench === null || b.bench === null) return a.bench === null ? 1 : -1;
    const x = fold(place(a)), y = fold(place(b));
    return x === y ? a.bench - b.bench : x < y ? -1 : 1;
  }
  const alone = (r) => r.kind === 'schedule' || r.kind === 'event', title = (r) => r.name || r.slug;
  return alone(a) - alone(b) || names.compare(title(a), title(b)) || a.id - b.id;
}

// `query` runs one read. A failed read costs the rest of the deck nothing: `automationError` says what happened.
async function automations(query) {
  let rows;
  try { rows = await query(SQL); } catch (e) { return { automations: null, approvals: [], automationError: e.message }; }
  const approvals = [], list = [];
  for (const r of rows.sort(order)) {
    const own = r.kind === 'button' ? button(r.spec) : {}, asked = form(r.inputs);
    const name = trim(r.name) || trim(r.slug), label = trim(own.label || '') || name; // the label is signed
    const runs = JSON.parse(r.runs).sort((a, b) => b.id - a.id);
    for (const w of runs) {
      if (w.status === 'waiting' && w.reason === 'approval') approvals.push({ key: 'm' + w.id, kind: 'run', id: w.id, automation: r.id, bench: r.bench, title: name, at: w.at });
    }
    if (r.startable) {
      list.push({
        id: r.id, bench: r.bench, where: place(r) ?? 'Personal', label, hash: r.hash, form: asked, asksFirst: own.confirm === true && asked === 'none',
        runs: runs.map(({ id, status, reason, dry }) => ({ id, status, reason, dry: !!dry }))
      });
    }
  }
  const time = (a) => Date.parse(a.at) || 0;
  return { automations: list, approvals: approvals.sort((a, b) => time(b) - time(a) || b.id - a.id), automationError: '' };
}
module.exports = { automations, trim };
