// Which workbench the deck shows: the table of the spec, section 3.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN } = require('./support.js');
const { Follow } = require(path.join(BIN, 'follow.js'));

const BENCHES = [1, 2, 3].map((id) => ({ id, name: 'acme ' + id }));
// A deck after these reads of the app's string.
function after(...reads) {
  const f = new Follow();
  for (const published of reads) f.update(published, BENCHES);
  return f;
}

test('the plugin starts: the published workbench', () => {
  const f = new Follow();
  assert.equal(f.bench, null);
  assert.equal(f.update('2:1700000000000', BENCHES), true);
  assert.equal(f.bench, 2);
});

test('nothing published: no workbench', () => {
  const f = new Follow();
  assert.equal(f.update(null, BENCHES), false);
  assert.equal(f.bench, null);
});

test('the app removes its value: no workbench, but a later choice stays', () => {
  const f = after('2:1');
  assert.equal(f.update(null, BENCHES), true);
  assert.equal(f.bench, null);
  f.choose(1, 3);
  assert.equal(f.update(null, BENCHES), false);
  assert.equal(f.bench, 1);
});

test('a published workbench that is not in the database: none, until a read has it', () => {
  const f = after('9:1');
  assert.equal(f.bench, null);
  // The string and the list are not read at one moment: a workbench opened right after it was made comes a poll later.
  assert.equal(f.update('9:1', [...BENCHES, { id: 9, name: 'new' }]), true);
  assert.equal(f.bench, 9);
  const chosen = after('9:1');
  chosen.choose(1, 3);
  assert.equal(chosen.update('9:1', [...BENCHES, { id: 9, name: 'new' }]), false, 'a choice is later than the string');
  assert.equal(chosen.bench, 1);
});

test('the open workbench is deleted: none, and it does not come back', () => {
  const f = after('2:1');
  assert.equal(f.update('2:1', [BENCHES[0]]), true);
  assert.equal(f.bench, null);
  assert.equal(f.update('2:1', [BENCHES[0]]), false);
});

test('the Mac opens another workbench', () => {
  const f = after('2:1');
  assert.equal(f.update('3:2', BENCHES), true);
  assert.equal(f.bench, 3);
});

test('an unchanged string does not undo a choice on the deck', () => {
  const f = after('2:1');
  f.choose(1, 3);
  assert.equal(f.update('2:1', BENCHES), false);
  assert.equal(f.bench, 1);
});

test('the same id with a new time, after a restart of the app, counts', () => {
  const f = after('2:1');
  f.choose(1, 3);
  assert.equal(f.update('2:5', BENCHES), true);
  assert.equal(f.bench, 2);
  assert.equal(f.update('2:9', BENCHES), false, 'it is on the deck already');
});

test('a string that does not parse is no value', () => {
  for (const broken of ['', '2', '2:', ':1', 'x:1', '2:x', '2:1:3', ' 2:1', '-2:1']) assert.equal(after(broken).bench, null, JSON.stringify(broken));
  assert.equal(after('2:1', 'broken').bench, null);
});

test('an unread string keeps the workbench', () => {
  const f = after('2:1');
  assert.equal(f.update(undefined, BENCHES), false);
  assert.equal(f.bench, 2);
  assert.equal(f.update('2:1', BENCHES), false);
  f.choose(1, 3);
  f.update(undefined, BENCHES);
  assert.equal(f.update('2:1', BENCHES), false, 'still the old string');
  assert.equal(f.bench, 1);
});

test('the Mac opens a workbench, then the owner chooses another before the next read: the choice stays', () => {
  const f = after('1:1');
  f.choose(3, 6);
  assert.equal(f.update('2:5', BENCHES), false);
  assert.equal(f.bench, 3);
  assert.equal(f.update('2:5', BENCHES), false);
  assert.equal(f.update('2:7', BENCHES), true, 'opened after the choice');
  assert.equal(f.bench, 2);
});

test('the first string that can be read counts by its time too', () => {
  for (const [published, bench] of [['2:2', 1], ['2:4', 2], [null, 1], ['broken', 1]]) {
    const f = after(undefined);
    f.choose(1, 3);
    f.update(published, BENCHES);
    assert.equal(f.bench, bench, String(published));
  }
});

test('a value the app removed, or broke, is noticed after the choice: no workbench', () => {
  for (const published of [null, 'broken']) {
    const f = after('2:1');
    f.choose(1, 3);
    assert.equal(f.update(published, BENCHES), true);
    assert.equal(f.bench, null);
  }
});

test("the Mac's echoes of two choices end on the second", () => {
  const f = after('3:1');
  f.choose(1, 3); f.choose(2, 4);
  f.update('1:5', BENCHES);
  f.update('2:6', BENCHES);
  assert.equal(f.bench, 2);
});
