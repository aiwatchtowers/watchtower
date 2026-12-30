'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, keyLine, settle, option, ask, review, request, snapshot, rig } = require('./support.js');
const { WAIT_MS } = require(path.join(BIN, 'answer.js'));

const watched = (id, status, ...labels) => snapshot({ wait: [], watched: new Map([[id, { status, labels }]]) });
async function sending(post) {
  const r = rig({ post });
  await r.ready();
  r.answers.press(ask(), 0);
  assert.deepEqual(r.answers.state(1), { name: 'sending', option: 0 });
  await settle();
  return r;
}

test('a press posts the signed message of that option', async () => {
  const r = await sending(), [m] = r.posted;
  assert.deepEqual({ ...m, mac: undefined }, { v: 1, key: KEY_ID, ask: 1, project: 1, option: 0, nonce: '00000000-0000-4000-8000-000000000001', at: 1700000000, mac: undefined });
  assert.match(m.mac, /^[0-9a-f]{64}$/);
});

// The key is read for each press: an option, Approve, and Allow or Deny.
const PRESSES = [['an option', 1, (a) => a.press(ask(), 0)], ['Approve', 1, (a) => a.approve(review())], ['Deny', 'r5', (a) => a.decide(request(), 'deny')]];
const LISTED = { wait: [ask(), request()] };
function pressed(go, post) {
  const r = rig({ post });
  r.answers.update(snapshot(LISTED));
  assert.equal(r.sockets.length, 0, 'nothing is read before a press');
  go(r.answers);
  return r;
}

test('the first press is sent, and each press reads the key anew', async () => {
  for (const [what, id, go] of PRESSES) {
    const r = pressed(go);
    assert.deepEqual([r.answers.state(id).name, r.sockets.length, r.posted.length], ['sending', 1, 0], what);
    await r.give();
    assert.deepEqual([r.answers.state(id).name, r.posted.length], ['sending', 1], what);
    r.pass(8000); r.pass(2000);
    go(r.answers);
    assert.equal(r.sockets.length, 2, what);
    await r.give();
    assert.equal(r.posted.length, 2, what);
  }
});

test('the time in the message is that of the press', async () => {
  const r = pressed(PRESSES[0][2]);
  r.clock.ms += 900;
  await r.give();
  assert.equal(r.posted[0].at, 1700000000);
});

test('no key: Not sent, nothing is posted, and the app is not opened', async () => {
  for (const [what, id, go] of PRESSES) {
    const r = pressed(go);
    await r.cut();
    assert.equal(r.answers.state(id).name, 'failed', what);
    r.pass(1999);
    assert.equal(r.answers.state(id).name, 'failed', what);
    assert.deepEqual(r.pass(1), [], 'the item stays on the screen');
    assert.deepEqual([r.answers.state(id), r.posted, r.refusals], [null, [], 0], what);
  }
});

test('the app refuses the key: See Mac for 2 s, and the app is asked for once', async () => {
  for (const [what, id, go] of PRESSES) {
    const r = pressed(go);
    await r.refuse();
    assert.deepEqual([r.answers.state(id).name, r.refusals], ['seeMac', 1], what);
    assert.equal(r.answers.unsettled, false, 'no result is to come');
    r.pass(1999);
    assert.equal(r.answers.state(id).name, 'seeMac', what);
    assert.deepEqual(r.pass(1), [], 'the item stays on the screen, live again');
    assert.deepEqual([r.answers.state(id), r.posted, r.refusals], [null, [], 1], what);
  }
});

test('the requests could not be read: a press whose key is still read stays', async () => {
  const r = pressed(PRESSES[2][2]);
  r.answers.update(snapshot({ wait: [ask()], requests: null, requestError: 'database is locked' }));
  await r.give();
  assert.deepEqual(r.posted.map((m) => m.request), [5]);
});

test('a key that comes after the press is over is not used', async () => {
  const [option, , deny] = PRESSES.map((p) => p[2]), over = {
    'the ask left the list': [option, (r) => r.answers.update(snapshot({ wait: [] }))],
    'the ask was answered on the Mac, with the same option': [option, (r) => r.answers.update(watched(1, 'answered', 'In the database'))],
    'the request was decided on the Mac': [deny, (r) => r.answers.update(snapshot({ ...LISTED, requests: new Map([[5, 'denied']]) }))],
    'a newer request took its place, in a read that does not have its status': [deny, (r) => r.answers.update(snapshot({ wait: [ask(), request(6)], requests: new Map() }))],
    'the agent stopped waiting': [deny, (r) => r.answers.update(snapshot({ wait: [ask()], requests: new Map([[5, 'pending']]) }))],
    'Back': [option, (r) => r.answers.leave()],
    'the Mac locked': [option, (r) => r.answers.update({ locked: true })],
    'the switch went off': [option, (r) => r.answers.update(snapshot({ ...LISTED, keyID: null }))]
  };
  for (const [what, [go, end]] of Object.entries(over)) for (const how of ['give', 'refuse', 'cut']) {
    const r = pressed(go);
    end(r);
    await r[how]();
    assert.deepEqual([r.answers.state(1), r.answers.state('r5'), r.posted, r.refusals], [null, null, [], 0], what + ', ' + how);
  }
});

test('a read of the list that still has the ask does not end its press', async () => {
  const r = pressed(PRESSES[0][2]);
  r.answers.update(snapshot({ ...LISTED, watched: new Map([[1, { status: 'open', labels: [] }]]) }));
  await r.give();
  assert.equal(r.posted.length, 1);
});

test('a newer press while an older one is still read: only the newer one is sent', async () => {
  const r = pressed(PRESSES[0][2]);
  r.answers.leave();
  r.answers.press(ask(), 1);
  await r.give(undefined, r.sockets[0]);
  assert.deepEqual([r.posted, r.answers.state(1)], [[], { name: 'sending', option: 1 }]);
  await r.give(undefined, r.sockets[1]);
  assert.deepEqual(r.posted.map((m) => m.option), [1]);
});

test('Back does not take back what was sent', async () => {
  const r = await sending();
  r.answers.leave();
  assert.equal(r.answers.state(1).name, 'sending');
});

test('the message carries the id that came with the key, not the one read before the press', async () => {
  for (const [what, , go] of PRESSES) {
    const r = pressed(go);
    await r.give(keyLine(OTHER_KEY_ID));
    assert.deepEqual(r.posted.map((m) => m.key), [OTHER_KEY_ID], what);
  }
});

test('the key is wiped once the message is signed', async () => {
  const r = rig(), read = r.keys.read.bind(r.keys);
  let key;
  r.keys.read = () => read().then((got) => { key = got.key; return got; });
  r.answers.update(snapshot(LISTED));
  r.answers.press(ask(), 0);
  await r.give();
  assert.equal(r.posted.length, 1);
  assert.deepEqual(key, Buffer.alloc(32));
});

test('sent after the answer has this label, then home after 2 s', async () => {
  for (const status of ['answered', 'delivered']) {
    const r = await sending();
    assert.deepEqual(r.answers.watch, [1]);
    r.answers.update(watched(1, 'open'));
    assert.equal(r.answers.state(1).name, 'sending');
    r.answers.update(watched(1, status, 'In the database'));
    assert.deepEqual(r.answers.state(1), { name: 'sent', option: 0 });
    assert.deepEqual(r.pass(1999), []);
    assert.equal(r.answers.state(1).name, 'sent');
    assert.deepEqual(r.pass(1), [1], 'tick names the ask whose screen is over');
    assert.equal(r.answers.state(1), null);
  }
});

test('closed for another label, withdrawn and superseded', async () => {
  const ends = [['answered', 'In a file'], ['delivered', 'In a file'], ['answered'], ['withdrawn']]; // no label: a reply or Dismiss
  for (const [status, ...labels] of ends) {
    const r = await sending();
    r.answers.update(watched(1, status, ...labels));
    assert.deepEqual(r.answers.state(1), { name: 'closed', option: 0 }, status + labels);
    assert.deepEqual(r.pass(2000), [1]);
    assert.equal(r.answers.state(1), null);
  }
});

test('an ask whose row is gone is closed', async () => {
  const r = await sending();
  r.answers.update(snapshot({ wait: [], watched: new Map([[1, null]]) }));
  assert.equal(r.answers.state(1).name, 'closed');
});

test('failed at 8 s, live again 2 s later', async () => {
  const r = await sending();
  r.pass(7999);
  assert.equal(r.answers.state(1).name, 'sending');
  assert.deepEqual(r.pass(1), []);
  assert.deepEqual(r.answers.state(1), { name: 'failed', option: 0 });
  r.answers.press(ask(), 1); await settle();
  assert.equal(r.posted.length, 1, 'not live yet');
  r.pass(1999);
  assert.equal(r.answers.state(1).name, 'failed');
  assert.deepEqual(r.pass(1), [], 'the ask stays on the screen');
  assert.equal(r.answers.state(1), null);
  r.answers.press(ask(), 1); await settle();
  assert.equal(r.posted.length, 2);
});

test('an answer read after Not sent is still shown', async () => {
  const r = await sending();
  r.pass(8000);
  assert.deepEqual(r.answers.watch, [1]);
  r.answers.update(watched(1, 'answered', 'In the database'));
  assert.equal(r.answers.state(1).name, 'sent');
});

test('a press during sending does nothing', async () => {
  const r = await sending();
  for (const i of [0, 1, 2]) r.answers.press(ask(), i); await settle();
  assert.equal(r.posted.length, 1);
  assert.deepEqual(r.answers.state(1), { name: 'sending', option: 0 });
  r.answers.update(watched(1, 'answered', 'In the database'));
  r.answers.press(ask(), 1); await settle();
  assert.equal(r.posted.length, 1, 'nor after Sent');
});

test('recommended option sends its stored index', async () => {
  const r = rig();
  await r.ready();
  r.answers.press(ask(5, { options: [option(2, 'C', '', true), option(0, 'A'), option(1, 'B')] }), 2); await settle();
  assert.equal(r.posted[0].option, 2);
  r.answers.update(watched(5, 'answered', 'C'));
  assert.equal(r.answers.state(5).name, 'sent');
});

test('a failed read is not a closed ask', async () => {
  const r = await sending();
  // A failed read gives no snapshot at all; one that began before the press knows nothing of this ask.
  r.answers.update(snapshot({ wait: [] }));
  assert.equal(r.answers.state(1).name, 'sending');
});

test('a result belongs to its own ask', async () => {
  const r = await sending();
  r.answers.press(ask(2), 1); await settle();
  r.answers.update(watched(2, 'withdrawn'));
  assert.equal(r.answers.state(1).name, 'sending');
  assert.equal(r.answers.state(2).name, 'closed');
  assert.deepEqual(r.answers.watch, [1]);
  assert.deepEqual(r.pass(2000), [2]);
  assert.equal(r.answers.state(1).name, 'sending');
});

test('the switch is off: a press reads nothing and sends nothing', async () => {
  const r = rig();
  await r.ready();
  r.answers.update(snapshot({ keyID: null }));
  r.answers.press(ask(), 0); await settle();
  assert.equal(r.answers.state(1), null);
  assert.equal(r.sockets.length, 0);
  assert.deepEqual(r.posted, []);
});

test('the app is not running: failed at once', async () => {
  const r = await sending(async () => { throw new Error('Watchtower is not running'); });
  await settle();
  assert.deepEqual(r.answers.state(1), { name: 'failed', option: 0 });
  r.pass(2000);
  assert.equal(r.answers.state(1), null);
});

test('a post that fails late does not touch a newer press', async () => {
  let fail;
  const r = await sending(() => (fail ? null : new Promise((_, no) => { fail = no; })));
  r.pass(8000); r.pass(2000);
  r.answers.press(ask(), 1); await settle();
  fail(new Error('timeout'));
  await settle();
  assert.deepEqual(r.answers.state(1), { name: 'sending', option: 1 });
});

test('a locked Mac does not stop the clock of a sent message', async () => {
  const r = await sending();
  r.answers.update({ locked: true }); // no result can be read
  assert.equal(r.answers.state(1).name, 'sending');
  r.pass(8000);
  assert.equal(r.answers.state(1).name, 'failed');
  r.answers.update({ locked: true });
  r.pass(2000);
  assert.equal(r.answers.state(1), null);
  r.answers.press(ask(), 0); await settle();
  assert.equal(r.posted.length, 2, 'the key is read again after the lock');
});

test('the fast poll lasts until the result is known or Not sent is over', async () => {
  const r = rig();
  await r.ready();
  assert.equal(r.answers.unsettled, false);
  r.answers.press(ask(), 0); await settle();
  assert.equal(r.answers.unsettled, true);
  r.pass(8000);
  assert.equal(r.answers.unsettled, true, 'a late write can still land');
  r.pass(2000);
  assert.equal(r.answers.unsettled, false);
});

test("8 s is at least twice the app's limit", () => {
  assert.equal(WAIT_MS, FIXTURE.limits.deck_wait_s * 1000);
  assert.ok(FIXTURE.limits.deck_wait_s >= 2 * FIXTURE.limits.app_max_age_s);
});

// Approve, on a finished review.
const judged = (status, verdict = null) => snapshot({ wait: [], watched: new Map([[1, { status, labels: [], verdict }]]) });
async function approving(post) {
  const r = rig({ post });
  await r.ready();
  r.answers.approve(review());
  assert.equal(r.answers.state(1).name, 'sending');
  await settle();
  return r;
}

test('Approve posts the signed message with the title and the document type as stored', async () => {
  const e = FIXTURE.review_examples[0], r = rig();
  await r.ready();
  r.answers.random = () => e.nonce;
  r.clock.ms = e.at * 1000 + 999;
  r.answers.update(snapshot({ keyID: e.key }));
  r.trusted = false;
  r.answers.approve(review(e.ask, { project: e.project, docType: e.doc_type, title: e.title }));
  await r.give(keyLine(e.key));
  const { doc_type: _d, title: _t, ...wire } = e;
  assert.deepEqual(r.posted, [wire]);
});

test('approved after the verdict approved, then home after 2 s', async () => {
  for (const status of ['answered', 'delivered']) {
    const r = await approving();
    assert.deepEqual(r.answers.watch, [1]);
    r.answers.update(judged('open'));
    assert.equal(r.answers.state(1).name, 'sending');
    r.answers.update(judged(status, 'approved')); // the deck's own approval, or one made on the Mac
    assert.equal(r.answers.state(1).name, 'approved');
    r.answers.approve(review()); await settle();
    assert.equal(r.posted.length, 1, 'a result has no press');
    assert.deepEqual(r.pass(1999), []);
    assert.equal(r.answers.state(1).name, 'approved');
    assert.deepEqual(r.pass(1), [1]);
    assert.equal(r.answers.state(1), null);
  }
});

test('a review closed another way: Already closed', async () => {
  for (const got of [judged('answered', 'changes'), judged('delivered', 'changes'), judged('answered'), judged('withdrawn'), snapshot({ watched: new Map([[1, null]]) })]) {
    const r = await approving();
    r.answers.update(got);
    assert.equal(r.answers.state(1).name, 'closed');
    assert.deepEqual(r.pass(2000), [1]);
  }
});

test('an approval fails at 8 s and is live again 2 s later', async () => {
  const r = await approving();
  r.pass(7999);
  r.answers.approve(review()); await settle();
  assert.equal(r.answers.state(1).name, 'sending');
  assert.deepEqual(r.pass(1), []);
  assert.equal(r.answers.state(1).name, 'failed');
  r.pass(1999);
  assert.equal(r.answers.state(1).name, 'failed');
  r.answers.approve(review()); await settle();
  assert.equal(r.posted.length, 1, 'not live yet');
  assert.deepEqual(r.pass(1), [], 'the review stays on the screen');
  assert.equal(r.answers.state(1), null);
  r.answers.approve(review()); await settle();
  assert.equal(r.posted.length, 2);
  assert.notEqual(r.posted[0].nonce, r.posted[1].nonce);
});

test('a write that lands during Not sent: Approved', async () => {
  const r = await approving();
  r.pass(8000);
  assert.deepEqual(r.answers.watch, [1]);
  r.answers.update(judged('answered', 'approved'));
  assert.equal(r.answers.state(1).name, 'approved');
  assert.deepEqual(r.pass(2000), [1]);
});

test('the app is not running: an approval fails at once', async () => {
  const r = await approving(async () => { throw new Error('Watchtower is not running'); });
  await settle();
  assert.equal(r.answers.state(1).name, 'failed');
});

test('the switch is off: Approve reads nothing and sends nothing', async () => {
  const r = rig();
  r.answers.update(snapshot({ keyID: null }));
  r.answers.approve(review()); await settle();
  assert.equal(r.answers.state(1), null);
  assert.equal(r.sockets.length, 0);
});

// Allow and Deny, on an agent's request.
const stored = (status, id = 5) => snapshot({ wait: [], requests: new Map([[id, status]]) });
async function deciding(behavior = 'allow', post) {
  const r = rig({ post });
  await r.ready();
  r.answers.decide(request(), behavior);
  assert.deepEqual(r.answers.state('r5'), { name: 'sending', option: behavior });
  await settle();
  return r;
}

test('Allow and Deny post the signed message with the tool and the text as stored', async () => {
  for (const e of FIXTURE.permission_examples) {
    const r = rig();
    r.answers.random = () => e.nonce;
    r.clock.ms = e.at * 1000 + 999;
    r.answers.update(snapshot({ keyID: e.key }));
    const item = request(e.request, { session: e.session, tool: e.tool_name, summary: e.summary });
    r.answers.decide(item, e.behavior);
    await r.give(keyLine(e.key));
    const { tool_name: _t, summary: _s, ...wire } = e;
    assert.deepEqual(r.posted, [wire]);
  }
});

test('the result of a decision is what is stored, whoever wrote it', async () => {
  const ends = [['allowed', 'allowed'], ['denied', 'denied'], ['answered_on_mac', 'closed'], ['expired', 'closed'], [null, 'closed']];
  for (const pressed of ['allow', 'deny']) for (const [status, name] of ends) {
    const r = await deciding(pressed);
    r.answers.update(stored('pending'));
    assert.equal(r.answers.state('r5').name, 'sending');
    r.answers.update(stored(status));
    assert.deepEqual(r.answers.state('r5'), { name, option: pressed }, `${pressed}, ${status}`);
    r.answers.decide(request(), 'allow'); await settle();
    assert.equal(r.posted.length, 1, 'a result has no press');
    assert.deepEqual(r.pass(1999), []);
    assert.equal(r.answers.state('r5').name, name);
    assert.deepEqual(r.pass(1), ['r5']);
    assert.equal(r.answers.state('r5'), null);
  }
});

test('a decision fails at 8 s and is live again 2 s later', async () => {
  const r = await deciding();
  r.pass(7999);
  r.answers.decide(request(), 'deny'); await settle();
  assert.deepEqual(r.answers.state('r5'), { name: 'sending', option: 'allow' });
  assert.deepEqual(r.pass(1), []);
  assert.deepEqual(r.answers.state('r5'), { name: 'failed', option: 'allow' });
  r.pass(1999);
  r.answers.decide(request(), 'deny'); await settle();
  assert.equal(r.posted.length, 1, 'not live yet');
  assert.deepEqual(r.pass(1), [], 'the request stays on the screen');
  assert.equal(r.answers.state('r5'), null);
});

test('the app is not running: a decision fails at once', async () => {
  const r = await deciding('deny', async () => { throw new Error('Watchtower is not running'); });
  await settle();
  assert.deepEqual(r.answers.state('r5'), { name: 'failed', option: 'deny' });
});

test('a decision that lands during Not sent shows its result', async () => {
  const r = await deciding();
  r.pass(8000);
  assert.deepEqual(r.answers.watchRequests, [5]);
  r.answers.update(stored('allowed'));
  assert.equal(r.answers.state('r5').name, 'allowed');
  assert.deepEqual(r.pass(2000), ['r5']);
});

test('Allow, Not sent, Deny, then a late allowed: Allowed', async () => {
  const r = await deciding('allow');
  r.pass(8000); r.pass(2000);
  r.answers.decide(request(), 'deny'); await settle();
  assert.deepEqual(r.posted.map((m) => m.behavior), ['allow', 'deny']);
  assert.notEqual(r.posted[0].nonce, r.posted[1].nonce);
  r.answers.update(stored('allowed'));
  assert.deepEqual(r.answers.state('r5'), { name: 'allowed', option: 'deny' });
});

test('request 5 and ask 5 have their own results', async () => {
  const r = await deciding();
  r.answers.press(ask(5), 1); await settle();
  assert.deepEqual([r.answers.watch, r.answers.watchRequests], [[5], [5]]);
  assert.equal(r.posted.length, 2);
  r.answers.update({ ...watched(5, 'withdrawn'), requests: new Map([[5, 'pending']]) });
  assert.deepEqual([r.answers.state(5).name, r.answers.state('r5').name], ['closed', 'sending']);
  assert.deepEqual(r.pass(2000), [5]);
  r.answers.update({ ...watched(5, 'answered', 'In a file'), requests: new Map([[5, 'denied']]) });
  assert.deepEqual([r.answers.state(5), r.answers.state('r5').name], [null, 'denied']);
  assert.deepEqual(r.pass(2000), ['r5']);
});

test('the switch goes off during Sending: the result is still shown, and nothing more is sent', async () => {
  const r = await deciding();
  r.answers.update({ ...stored('pending'), keyID: null });
  assert.equal(r.answers.state('r5').name, 'sending');
  r.pass(8000);
  assert.equal(r.answers.state('r5').name, 'failed');
  r.pass(2000);
  r.answers.decide(request(), 'allow'); await settle();
  assert.equal(r.answers.state('r5'), null);
  assert.equal(r.posted.length, 1);
  const late = await deciding();
  late.answers.update({ ...stored('allowed'), keyID: null });
  assert.equal(late.answers.state('r5').name, 'allowed');
});

test('a read without requests changes no decision', async () => {
  const r = await deciding();
  for (const requests of [null, undefined, new Map()]) { // failed, not run, begun before the press
    r.answers.update(snapshot({ requests }));
    assert.equal(r.answers.state('r5').name, 'sending');
  }
  r.pass(8000);
  r.answers.update(snapshot({ requests: null }));
  assert.equal(r.answers.state('r5').name, 'failed');
});

test('the fast poll lasts while only a request is unsettled', async () => {
  const r = await deciding();
  assert.deepEqual([r.answers.watch, r.answers.watchRequests, r.answers.unsettled], [[], [5], true]);
  r.pass(8000);
  assert.deepEqual([r.answers.watchRequests, r.answers.unsettled], [[5], true], 'Not sent');
  r.answers.update(stored('denied'));
  assert.deepEqual([r.answers.watchRequests, r.answers.unsettled], [[], false]);
});

test('a request that is over without a press: Already closed; after its own press, the stored result', async () => {
  for (const status of ['allowed', 'denied', 'expired', null]) {
    const r = rig();
    await r.ready();
    r.answers.end(request(), status);
    assert.equal(r.answers.state('r5').name, 'closed');
    assert.deepEqual(r.pass(2000), ['r5']);
  }
  for (const [status, name] of [['allowed', 'allowed'], ['denied', 'denied'], ['expired', 'closed']]) {
    const r = await deciding('deny');
    r.pass(8000); r.pass(2000);
    r.answers.end(request(), status); // the write came after Not sent was over
    assert.deepEqual(r.answers.state('r5'), { name, option: 'deny' });
  }
});

test('a decision that was not posted is not remembered as sent', async () => {
  let fail = true;
  const r = await deciding('allow', async () => { if (fail) throw new Error('Watchtower is not running'); });
  await settle();
  r.pass(2000);
  r.answers.end(request(), 'allowed'); // decided on the Mac
  assert.deepEqual(r.answers.state('r5'), { name: 'closed', option: null });
  // One that was posted before it still counts.
  r.pass(2000);
  fail = false; r.answers.decide(request(6), 'allow'); await settle(); r.pass(8000); r.pass(2000);
  fail = true; r.answers.decide(request(6), 'deny'); await settle(); r.pass(2000);
  r.answers.end(request(6), 'allowed');
  assert.deepEqual(r.answers.state('r6'), { name: 'allowed', option: 'allow' });
});
