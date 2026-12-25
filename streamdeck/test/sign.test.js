'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE } = require('./support.js');
const { message, NOTIFICATION } = require(path.join(BIN, 'sign.js'));

const key = Buffer.from(FIXTURE.key, 'base64url');
const sign = (e) => message({ key, keyID: e.key, ask: e.ask, project: e.project, questionID: e.question_id, option: e.option, label: e.label, nonce: e.nonce, at: e.at });

test("every fixture example has the fixture's mac", () => {
  assert.equal(FIXTURE.examples.length, 3);
  for (const e of FIXTURE.examples) {
    const { question_id: _q, label: _l, ...wire } = e;
    assert.deepEqual(JSON.parse(sign(e)), wire);
  }
});

test('the message holds no label and no question id', () => {
  for (const e of FIXTURE.examples) {
    const raw = sign({ ...e, question_id: 'question-id-7', label: 'Ship "it"' });
    assert.deepEqual(Object.keys(JSON.parse(raw)), ['v', 'key', 'ask', 'project', 'option', 'nonce', 'at', 'mac']);
    assert.doesNotMatch(raw, /question-id-7|Ship/);
    assert.ok(!raw.includes(FIXTURE.key));
  }
});

test("the notification name is the fixture's", () => {
  assert.equal(NOTIFICATION, FIXTURE.notification);
});
