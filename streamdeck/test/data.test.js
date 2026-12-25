'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const data = require(path.join(__dirname, '../com.watchtower.deck.sdPlugin/bin/data.js'));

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

test('show passes the payload to the script as an argument, never inside it', async () => {
  const calls = [];
  const payload = { type: 'project', projectId: '1', pane: 'terminal', subjectId: `"'); run(` };
  await data.show(payload, async (cmd, args) => { calls.push([cmd, args]); return ''; });
  assert.deepEqual(calls.map(([cmd]) => cmd), ['/usr/bin/pgrep', '/usr/bin/osascript']);
  assert.deepEqual(calls[1][1], ['-l', 'JavaScript', '-e', data.JXA, JSON.stringify({ actionID: 'deck', payload })]);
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
  const got = await data.snapshot(async (cmd) => { calls.push(cmd); return '"IOConsoleLocked" = Yes'; });
  assert.deepEqual(got, { locked: true });
  assert.deepEqual(calls, [IOREG]);
});

test('a failed lock read is a failed snapshot', async () => {
  const calls = [];
  await assert.rejects(data.snapshot(async (cmd) => { calls.push(cmd); throw new Error('no ioreg'); }), /no ioreg/);
  assert.deepEqual(calls, [IOREG]);
});

const plans = (claude) => async () => JSON.stringify({ providers: [{ provider: 'claude', ...claude }] });

test('the week limit is a rounded percent', async () => {
  assert.equal(await data.week(plans({ status: { limits: [{ key: 'weekly_all', percent: 61.6 }] } })), 62);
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
