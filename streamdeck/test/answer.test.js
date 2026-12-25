'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, settle, option, ask, review, snapshot, rig } = require('./support.js');
const { WAIT_MS } = require(path.join(BIN, 'answer.js'));

const watched = (id, status, ...labels) => snapshot({ wait: [], watched: new Map([[id, { status, labels }]]) });
async function sending(post) {
  const r = rig({ post });
  await r.ready();
  r.answers.press(ask(), 0);
  assert.deepEqual(r.answers.state(1), { name: 'sending', option: 0 });
  return r;
}

test('the first press asks and is not sent', async () => {
  const r = rig();
  r.answers.update(snapshot());
  assert.equal(r.children.length, 0, 'nothing asks by itself');
  r.answers.press(ask(), 1);
  assert.equal(r.children.length, 1);
  assert.deepEqual(r.answers.state(1), { name: 'allow', option: 1 });
  await r.allow();
  assert.equal(r.answers.state(1), null);
  assert.deepEqual(r.posted, []);
  r.answers.press(ask(), 1);
  assert.equal(r.children.length, 1);
  assert.equal(r.posted.length, 1);
});

test('a press posts the signed message of that option', async () => {
  const r = await sending(), [m] = r.posted;
  assert.deepEqual({ ...m, mac: undefined }, { v: 1, key: KEY_ID, ask: 1, project: 1, option: 0, nonce: '00000000-0000-4000-8000-000000000001', at: 1700000000, mac: undefined });
  assert.match(m.mac, /^[0-9a-f]{64}$/);
});

test('a press in a second ask during the read starts nothing and sends nothing', async () => {
  const r = rig();
  r.answers.update(snapshot());
  r.answers.press(ask(1), 0);
  r.answers.press(ask(2), 2);
  r.answers.press(ask(1), 1);
  assert.equal(r.children.length, 1);
  assert.deepEqual(r.answers.state(1), { name: 'allow', option: 1 });
  assert.deepEqual(r.answers.state(2), { name: 'allow', option: 2 });
  await r.allow();
  assert.deepEqual(r.posted, []);
});

test('Allow or Deny makes options live in every ask', async () => {
  for (const end of ['allow', 'deny']) {
    const r = rig();
    r.answers.update(snapshot());
    r.answers.press(ask(1), 0);
    r.answers.press(ask(2), 0);
    await r[end]();
    assert.equal(r.answers.state(1), null, end);
    assert.equal(r.answers.state(2), null, end);
    r.answers.press(ask(2), 0);
    assert.equal(r.answers.state(2).name, end === 'allow' ? 'sending' : 'allow');
    assert.equal(r.children.length, end === 'allow' ? 1 : 2);
  }
});

test('a dialog left open never times out', async () => {
  const r = rig();
  r.answers.update(snapshot());
  r.answers.press(ask(), 0);
  r.pass(3600e3);
  assert.equal(r.answers.state(1).name, 'allow');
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
  r.answers.press(ask(), 1);
  assert.equal(r.posted.length, 1, 'not live yet');
  r.pass(1999);
  assert.equal(r.answers.state(1).name, 'failed');
  assert.deepEqual(r.pass(1), [], 'the ask stays on the screen');
  assert.equal(r.answers.state(1), null);
  r.answers.press(ask(), 1);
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
  for (const i of [0, 1, 2]) r.answers.press(ask(), i);
  assert.equal(r.posted.length, 1);
  assert.deepEqual(r.answers.state(1), { name: 'sending', option: 0 });
  r.answers.update(watched(1, 'answered', 'In the database'));
  r.answers.press(ask(), 1);
  assert.equal(r.posted.length, 1, 'nor after Sent');
});

test('recommended option sends its stored index', async () => {
  const r = rig();
  await r.ready();
  r.answers.press(ask(5, { options: [option(2, 'C', '', true), option(0, 'A'), option(1, 'B')] }), 2);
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
  r.answers.press(ask(2), 1);
  r.answers.update(watched(2, 'withdrawn'));
  assert.equal(r.answers.state(1).name, 'sending');
  assert.equal(r.answers.state(2).name, 'closed');
  assert.deepEqual(r.answers.watch, [1]);
  assert.deepEqual(r.pass(2000), [2]);
  assert.equal(r.answers.state(1).name, 'sending');
});

test('a new key id asks again', async () => {
  const r = rig();
  await r.ready();
  r.answers.update(snapshot({ keyID: OTHER_KEY_ID }));
  r.answers.press(ask(), 0);
  assert.equal(r.answers.state(1).name, 'allow');
  assert.deepEqual(r.posted, []);
  assert.equal(r.children.length, 2);
  assert.ok(r.children[1].args.includes(OTHER_KEY_ID));
});

test('a key id that changes during the read: the old key is dropped', async () => {
  const r = rig();
  r.answers.update(snapshot());
  r.answers.press(ask(), 0);
  r.answers.update(snapshot({ keyID: OTHER_KEY_ID }));
  await r.allow();
  assert.equal(r.answers.state(1), null);
  r.answers.press(ask(), 0);
  assert.equal(r.children.length, 2);
  assert.deepEqual(r.posted, []);
});

test('a key id that changes while the dialog is open: the old read is ended and the next press asks for the new key', async () => {
  const r = rig();
  r.answers.update(snapshot());
  r.answers.press(ask(), 0);
  r.answers.update(snapshot({ keyID: OTHER_KEY_ID }));
  assert.equal(r.children[0].killed, true);
  r.answers.press(ask(), 1);
  assert.equal(r.children.length, 2);
  assert.ok(r.children[1].args.includes(OTHER_KEY_ID));
  r.children[0].exit(null); // the ended process closes late
  await settle();
  assert.deepEqual(r.answers.state(1), { name: 'allow', option: 1 });
  assert.equal(r.keys.busy, true);
  await r.allow();
  assert.equal(r.answers.state(1), null);
  r.answers.press(ask(), 1);
  assert.equal(r.posted[0].key, OTHER_KEY_ID);
});

test('the switch is off: a press reads nothing and sends nothing', async () => {
  const r = rig();
  await r.ready();
  r.answers.update(snapshot({ keyID: null }));
  r.answers.press(ask(), 0);
  assert.equal(r.answers.state(1), null);
  assert.equal(r.children.length, 1);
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
  r.answers.press(ask(), 1);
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
  r.answers.press(ask(), 0);
  assert.equal(r.posted.length, 2, 'the key is still in memory after the lock');
});

test('the fast poll lasts until the result is known or Not sent is over', async () => {
  const r = rig();
  await r.ready();
  assert.equal(r.answers.unsettled, false);
  r.answers.press(ask(), 0);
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
  return r;
}

test('Approve posts the signed message with the title and the document type as stored', async () => {
  const e = FIXTURE.review_examples[0], r = rig();
  await r.ready();
  r.answers.random = () => e.nonce;
  r.clock.ms = e.at * 1000 + 999;
  r.answers.update(snapshot({ keyID: e.key }));
  if (e.key !== KEY_ID) { r.answers.approve(review()); await r.allow(); }
  r.answers.approve(review(e.ask, { project: e.project, docType: e.doc_type, title: e.title }));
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
    r.answers.approve(review());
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
  r.answers.approve(review());
  assert.equal(r.answers.state(1).name, 'sending');
  assert.deepEqual(r.pass(1), []);
  assert.equal(r.answers.state(1).name, 'failed');
  r.pass(1999);
  assert.equal(r.answers.state(1).name, 'failed');
  r.answers.approve(review());
  assert.equal(r.posted.length, 1, 'not live yet');
  assert.deepEqual(r.pass(1), [], 'the review stays on the screen');
  assert.equal(r.answers.state(1), null);
  r.answers.approve(review());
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

test('after a restart the first Approve shows Allow on Mac and posts nothing', async () => {
  for (const end of ['allow', 'deny']) {
    const r = rig();
    r.answers.update(snapshot({ wait: [review()] }));
    r.answers.approve(review());
    assert.equal(r.answers.state(1).name, 'allow');
    assert.equal(r.children.length, 1);
    await r[end]();
    assert.equal(r.answers.state(1), null);
    assert.deepEqual(r.posted, []);
    r.answers.approve(review());
    assert.equal(r.posted.length, end === 'allow' ? 1 : 0);
  }
});

test('the switch is off: Approve reads nothing and sends nothing', async () => {
  const r = rig();
  r.answers.update(snapshot({ keyID: null }));
  r.answers.approve(review());
  assert.equal(r.answers.state(1), null);
  assert.equal(r.children.length, 0);
});
