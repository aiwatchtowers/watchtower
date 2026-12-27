'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE } = require('./support.js');
const { message, reviewMessage, permissionMessage, automationMessage, NOTIFICATION } = require(path.join(BIN, 'sign.js'));

const key = Buffer.from(FIXTURE.key, 'base64url');
const sign = (e) => message({ key, keyID: e.key, ask: e.ask, project: e.project, questionID: e.question_id, option: e.option, label: e.label, nonce: e.nonce, at: e.at });
const signReview = (e) => reviewMessage({ key, keyID: e.key, ask: e.ask, project: e.project, docType: e.doc_type, title: e.title, nonce: e.nonce, at: e.at });
const signPermission = (e) => permissionMessage({ key, keyID: e.key, request: e.request, session: e.session, toolName: e.tool_name, summary: e.summary, behavior: e.behavior, nonce: e.nonce, at: e.at });
const signAutomation = (e) => automationMessage({ key, keyID: e.key, automation: e.automation, label: e.label, hash: e.confirmed_hash, confirmed: e.confirmed, nonce: e.nonce, at: e.at });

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

test("every review example has the fixture's mac", () => {
  assert.equal(FIXTURE.review_examples.length, 3);
  for (const e of FIXTURE.review_examples) {
    const { doc_type: _d, title: _t, ...wire } = e;
    assert.deepEqual(JSON.parse(signReview(e)), wire);
  }
});

test('the review message holds no title and no document type', () => {
  for (const e of FIXTURE.review_examples) {
    const raw = signReview({ ...e, doc_type: 'document-type-7', title: 'Ship "it"' });
    assert.deepEqual(Object.keys(JSON.parse(raw)), ['v', 'key', 'ask', 'project', 'verdict', 'nonce', 'at', 'mac']);
    assert.doesNotMatch(raw, /document-type-7|Ship/);
    assert.ok(!raw.includes(FIXTURE.key));
  }
});

test("every permission example has the fixture's mac", () => {
  assert.equal(FIXTURE.permission_examples.length, 4);
  for (const e of FIXTURE.permission_examples) {
    const { tool_name: _t, summary: _s, ...wire } = e;
    assert.deepEqual(JSON.parse(signPermission(e)), wire);
  }
});

test('the permission message holds no tool name and no summary', () => {
  for (const e of FIXTURE.permission_examples) {
    const raw = signPermission({ ...e, tool_name: 'tool-name-7', summary: 'rm -rf "build"' });
    assert.deepEqual(Object.keys(JSON.parse(raw)), ['v', 'key', 'request', 'session', 'behavior', 'nonce', 'at', 'mac']);
    assert.doesNotMatch(raw, /tool-name-7|build/);
    assert.ok(!raw.includes(FIXTURE.key));
  }
});

test("every automation example has the fixture's mac", () => {
  assert.equal(FIXTURE.automation_examples.length, 4);
  for (const e of FIXTURE.automation_examples) {
    const { label: _l, confirmed_hash: _h, ...wire } = e;
    assert.deepEqual(JSON.parse(signAutomation(e)), wire);
  }
});

test('the automation message holds no label and no hash', () => {
  for (const e of FIXTURE.automation_examples) {
    const raw = signAutomation({ ...e, label: 'Ship "it"', confirmed_hash: 'recipe-hash-7' });
    assert.deepEqual(Object.keys(JSON.parse(raw)), ['v', 'key', 'automation', 'confirmed', 'nonce', 'at', 'mac']);
    assert.doesNotMatch(raw, /recipe-hash-7|Ship/);
    assert.ok(!raw.includes(FIXTURE.key));
  }
});
