// Which automations the deck shows, their runs and what waits for an approval, on a database with Watchtower's own schema.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, execError, workspace } = require('./support.js');
const data = require(path.join(BIN, 'data.js')), SHARED = require('../testdata/automation-keys.json');

let n = 0;
// A confirmed and enabled automation of the owner's, started by hand; personal without a workbench.
function automation(w, extra = {}) {
  const slug = 'recipe-' + ++n;
  return w.insert('automations', {
    slug, scope: extra.project_id ? 'workbench' : 'personal', path: `/acme/${slug}.md`, name: 'Nightly check', trigger_kind: 'manual',
    trigger_spec: '{"manual":true}', enabled: 1, approval_hash: 'h1', confirmed_hash: 'h1', ...extra
  });
}
const run = (w, automation_id, status, extra = {}) => w.insert('automation_runs', { automation_id, trigger: 'manual', status, ...extra });
const bench = (w, name) => w.insert('projects', { name, folder_path: '/acme/' + ++n });
const button = (label, confirm = false) => ({ trigger_kind: 'button', trigger_spec: JSON.stringify({ button: { label, confirm } }) });

test('every shared case', async (t) => {
  assert.equal(SHARED.cases.length, 28);
  const w = workspace(t);
  w.db.exec('DROP INDEX idx_automations_scope_slug'); // the cases share slugs; the test's transaction rolls it back
  const ids = SHARED.cases.map((c, i) => w.insert('automations', { ...c.row, path: c.row.path + i }));
  const got = await data.snapshot([], w.run), byID = new Map(got.automations.map((a) => [a.id, a]));
  assert.equal(got.automationError, '');
  SHARED.cases.forEach((c, i) => {
    const a = byID.get(ids[i]), { startable, form, asks_first, label } = c.expect;
    assert.deepEqual(a && [a.form, a.asksFirst, a.label], startable ? [form, asks_first, label] : undefined, c.name);
  });
});

test('an automation carries what a key and a press need', async (t) => {
  const w = workspace(t), id = bench(w, 'Acme'), a = automation(w, { project_id: id, confirmed_hash: 'h9', approval_hash: 'h9' }), b = automation(w);
  assert.deepEqual((await data.snapshot([], w.run)).automations, [
    { id: a, bench: id, where: 'Acme', label: 'Nightly check', hash: 'h9', form: 'none', asksFirst: false, runs: [] },
    { id: b, bench: null, where: 'Personal', label: 'Nightly check', hash: 'h1', form: 'none', asksFirst: false, runs: [] }
  ]);
});

// StartFormField.init(from:) and decodeList in the Desktop: what they refuse is no form the app can show.
test('a form is unreadable when the app cannot read it', async (t) => {
  const field = (extra) => JSON.stringify([{ key: 'days', label: 'Days', type: 'number', ...extra }]);
  const bad = [
    'null', '{}', '5', ' ', '[null]', '["days"]', '[[]]', '[{"key":"a","label":"A"}]', '[{"key":"a","type":"text"}]', '[{"label":"A","type":"text"}]',
    field({ key: 5 }), field({ label: null }), field({ type: 'Number' }), field({ type: 'constructor' }), field({ required: 1 }), field({ options: 'a' }), field({ options: [1] }), field({ options: [null] }),
    field({ min: '1' }), field({ max: true }), field({ default: '7' }), field({ default: [] }), field({ default: {} }),
    '[{"key":"a","label":"A","type":"number","default":1e999}]', field({ type: 'text', default: 7 }), field({ type: 'select', default: true }),
    field({ type: 'toggle', default: 1 }), field({}).replace(']', ',null]')
  ];
  const good = [
    field({}), field({ default: 7, min: 1, max: 9.5, required: true }), field({ default: null, min: null, max: null, required: null, options: null }),
    field({ type: 'text', default: '' }), field({ type: 'textarea', default: 'x' }), field({ type: 'select', options: ['a'], default: 'a' }),
    field({ type: 'toggle', default: false }), field({ hint: { new: 1 } })
  ];
  const w = workspace(t);
  const want = new Map([...bad.map((x) => [x, 'unreadable']), ...good.map((x) => [x, 'readable']), ['', 'none'], ['[]', 'none'], [' [ ] ', 'none']].map(([text, form]) => [automation(w, { inputs_json: text }), [text, form]]));
  const { automations } = await data.snapshot([], w.run);
  assert.equal(automations.length, want.size);
  for (const a of automations) assert.deepEqual([want.get(a.id)[0], a.form], want.get(a.id));
});

// RecipeFrontmatter.trigger decodes the whole spec or nothing of it.
test('a trigger the app cannot read has no label and does not ask first', async (t) => {
  const w = workspace(t), name = 'Nightly check';
  const cases = [
    ['broken', name, false], ['null', name, false], ['[]', name, false], ['{"button":null}', name, false], ['{"button":[]}', name, false], ['{"button":{"confirm":true}}', name, true],
    ['{"button":{"label":5,"confirm":true}}', name, false], ['{"button":{"label":"Check now","confirm":"yes"}}', name, false],
    ['{"button":{"label":"Check now","confirm":true},"schedule":5}', name, false], ['{"button":{"label":"Check now","confirm":true},"event":[]}', name, false],
    ['{"button":{"label":"Check now","confirm":true},"event":{"where":{"kind":5}}}', name, false],
    ['{"button":{"label":"Check now","confirm":true},"event":{"type":null,"where":{"kind":"x"}},"schedule":null}', 'Check now', true]
  ];
  const ids = cases.map(([trigger_spec]) => automation(w, { trigger_kind: 'button', trigger_spec }));
  const byID = new Map((await data.snapshot([], w.run)).automations.map((a) => [a.id, a]));
  cases.forEach(([spec, label, asks], i) => assert.deepEqual([byID.get(ids[i]).label, byID.get(ids[i]).asksFirst], [label, asks], spec));
});

test('the order of automations', async (t) => {
  const w = workspace(t), mobile = bench(w, 'mobile'), acme = bench(w, 'Ácme'), zoo = bench(w, 'Zoo'), other = bench(w, 'MOBILE');
  const want = [
    [9, { project_id: acme, name: 'Zebra' }],
    [2, { project_id: acme, name: 'Alpha', trigger_kind: 'schedule' }],
    [8, { project_id: mobile, name: 'ämber' }], [11, { project_id: mobile, name: 'Amber', ...button('Zzz') }], // the name, not the label; then the id
    [7, { project_id: mobile, name: '', slug: 'berry' }], [10, { project_id: mobile, name: 'Éclair' }], [5, { project_id: mobile, name: 'fig' }],
    [6, { project_id: mobile, name: 'Alpha', trigger_kind: 'event' }], [4, { project_id: mobile, name: 'beta', trigger_kind: 'schedule' }],
    [3, { project_id: other, name: 'Alpha' }], [12, { project_id: zoo, name: 'Alpha' }],
    [1, { name: 'Alpha' }], [13, { name: 'Alpha', trigger_kind: 'schedule' }]
  ];
  for (const [id, extra] of want) automation(w, { id, ...extra });
  assert.deepEqual((await data.snapshot([], w.run)).automations.map((a) => a.id), want.map(([id]) => id));
});

test('runs of an automation', async (t) => {
  const w = workspace(t), many = automation(w), dry = automation(w), none = automation(w), all = automation(w);
  const old = run(w, many, 'waiting', { waiting_reason: 'session' }), ended = [];
  for (const status of ['succeeded', 'failed', 'cancelled', 'expired', 'timed_out', 'budget_exceeded', 'succeeded']) ended.push(run(w, many, status));
  const test1 = run(w, dry, 'running', { trigger: 'dry_run' });
  const active = [run(w, all, 'queued'), run(w, all, 'running'), run(w, all, 'waiting', { waiting_reason: 'app' })];
  const byID = new Map((await data.snapshot([], w.run)).automations.map((a) => [a.id, a.runs]));
  assert.deepEqual(byID.get(many).map((r) => r.id), [...ended.slice(-5).reverse(), old], 'the newest five and the old one that still runs');
  assert.deepEqual(byID.get(many).at(-1), { id: old, status: 'waiting', reason: 'session', dry: false });
  assert.deepEqual(byID.get(dry), [{ id: test1, status: 'running', reason: '', dry: true }]);
  assert.deepEqual(byID.get(none), []);
  assert.deepEqual(byID.get(all).map((r) => [r.id, r.status, r.reason]), [[active[2], 'waiting', 'app'], [active[1], 'running', ''], [active[0], 'queued', '']]);
});

test('active runs behind more than five newer ones are all there', async (t) => {
  const w = workspace(t), a = automation(w), active = [run(w, a, 'running'), run(w, a, 'waiting', { waiting_reason: 'ask' })];
  for (let i = 0; i < 6; i++) run(w, a, 'succeeded');
  assert.deepEqual((await data.snapshot([], w.run)).automations[0].runs.slice(5).map((r) => r.id), active.reverse());
});

test('what waits for an approval', async (t) => {
  const w = workspace(t), id = bench(w, 'Acme'), hour = (h) => `2030-01-01T${h}:00:00Z`;
  const waits = (a, started_at, waiting_reason = 'approval', extra = {}) => run(w, a, 'waiting', { waiting_reason, started_at, ...extra });
  const step = (run_id, seq, status, started_at) => w.insert('automation_run_steps', { run_id, seq, kind: 'tool', status, started_at });
  const own = automation(w, { project_id: id, name: ' Weekly report ', ...button('Send now') }), personal = automation(w);
  const off = automation(w, { enabled: 0 }), gone = automation(w, { removed_at: hour('01') }), unnamed = automation(w, { name: '', slug: 'no-name', parse_error: 'line 3', confirmed_hash: '' });
  const shipped = automation(w, { origin: 'builtin', builtin_id: 'nightly-check', trigger_kind: 'sync', name: 'Nightly watch' });
  const stepped = waits(own, hour('02'));
  step(stepped, 1, 'waiting', hour('05')); step(stepped, 2, 'waiting', hour('09')); step(stepped, 3, 'ok', hour('10'));
  const bare = waits(personal, hour('08'));
  step(bare, 1, 'ok', hour('11'));
  const others = [waits(off, hour('07')), waits(gone, hour('06')), waits(unnamed, hour('05')), waits(shipped, hour('04'))], tie = waits(personal, hour('04'));
  for (const reason of ['ask', 'session', 'app']) waits(personal, hour('12'), reason);
  run(w, personal, 'succeeded', { started_at: hour('13') });
  const got = await data.snapshot([], w.run), item = (runID, automation, title, at, bench = null) => ({ key: 'm' + runID, kind: 'run', id: runID, automation, bench, title, at });
  assert.deepEqual(got.approvals, [
    item(stepped, own, 'Weekly report', hour('09'), id), item(bare, personal, 'Nightly check', hour('08')), item(others[0], off, 'Nightly check', hour('07')),
    item(others[1], gone, 'Nightly check', hour('06')), item(others[2], unnamed, 'no-name', hour('05')), item(tie, personal, 'Nightly check', hour('04')),
    item(others[3], shipped, 'Nightly watch', hour('04'))
  ]);
  assert.deepEqual(got.automations.map((a) => a.id), [own, personal], 'it is on its own row only when it can be started');
  assert.deepEqual(got.wait, []);
});

test('the automations read alone fails', async (t) => {
  const w = workspace(t), id = bench(w, 'Acme');
  automation(w, { project_id: id });
  w.insert('owner_asks', { project_id: id, kind: 'question', title: 'T' });
  const broken = (stderr) => async (cmd, args) => { if (/FROM automations /.test(args.at(-1))) throw execError(cmd, args, 1, stderr); return w.run(cmd, args); };
  const got = await data.snapshot([], broken('Error: no such table: automations\n'));
  assert.deepEqual([got.automations, got.approvals, got.automationError], [null, [], 'Error: no such table: automations']);
  assert.deepEqual([got.benches, got.wait.length, got.sessions, got.appUp], [[{ id, name: 'Acme' }], 1, [], true]);
  assert.equal((await data.snapshot([], broken(''))).automationError, 'exit code 1');
});

// Nothing deletes old runs. When the list of runs to read drives the search, it is made once for an automation; as a check on each run
// it is made again for every run, and a few thousand runs take longer than the plugin waits.
test('the read of the runs does not make its list again for each run', async (t) => {
  const w = workspace(t);
  await data.snapshot([], w.run);
  const query = w.calls.map(([, args]) => args.at(-1)).find((q) => /FROM automations /.test(q)), plan = w.db.prepare('EXPLAIN QUERY PLAN ' + query).all();
  const runs = plan.filter((s) => /^(SEARCH|SCAN) r\b/.test(s.detail));
  assert.deepEqual(runs.map((s) => s.detail), ['SEARCH r USING INTEGER PRIMARY KEY (rowid=?)']);
  // Reads of the runs that find the ids: the active ones by their status, and the newest five.
  assert.equal(plan.filter((s) => /^SCAN (v|n)\b/.test(s.detail)).length, 0, 'only the runs of one automation');
});
