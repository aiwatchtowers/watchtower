'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, fakeSpawn } = require('./support.js');
const { KeyReader } = require(path.join(BIN, 'key.js'));

const KEY = Buffer.from(FIXTURE.key, 'base64url');
function reader() {
  const logs = [], { spawn, children } = fakeSpawn();
  return { keys: new KeyReader({ spawn, log: (m) => logs.push(m) }), children, logs };
}

test('Deny is false and keeps no key', async () => {
  const { keys, children, logs } = reader(), read = keys.read(KEY_ID);
  assert.equal(keys.busy, true);
  children[0].exit(128);
  assert.equal(await read, false);
  assert.equal(keys.busy, false);
  assert.equal(keys.current(KEY_ID), null);
  assert.deepEqual(logs, ['key not read: exit 128']);
});

test('a failed exit is no key, whatever was printed', async () => {
  const { keys, children } = reader(), read = keys.read(KEY_ID);
  children[0].exit(1, FIXTURE.key + '\n');
  assert.equal(await read, false);
  assert.equal(keys.current(KEY_ID), null);
});

test('Allow keeps the decoded key', async () => {
  const { keys, children } = reader(), read = keys.read(KEY_ID);
  assert.equal(children[0].cmd, '/usr/bin/security');
  assert.deepEqual(children[0].args, ['find-generic-password', '-s', 'com.watchtower.deck', '-a', KEY_ID, '-w']);
  children[0].stdout.emit('data', Buffer.from(FIXTURE.key.slice(0, 10))); // output may come in pieces
  children[0].exit(0, FIXTURE.key.slice(10) + '\n');
  assert.equal(await read, true);
  assert.deepEqual(keys.current(KEY_ID), KEY);
});

test('text that is not 32 bytes is refused', async () => {
  const bad = ['', '\n', FIXTURE.key.slice(1), FIXTURE.key + 'AA', FIXTURE.key + '=', FIXTURE.key.slice(0, -1) + '+', FIXTURE.key + '\n' + FIXTURE.key];
  for (const text of bad) {
    const { keys, children, logs } = reader(), read = keys.read(KEY_ID);
    children[0].exit(0, text);
    assert.equal(await read, false, JSON.stringify(text));
    assert.equal(keys.current(KEY_ID), null);
    assert.deepEqual(logs, ['key not read: not a 32-byte key']);
  }
});

test('two reads start one process', async () => {
  const { keys, children } = reader(), first = keys.read(KEY_ID), second = keys.read(KEY_ID);
  assert.equal(children.length, 1);
  children[0].exit(0, FIXTURE.key + '\n');
  assert.deepEqual(await Promise.all([first, second]), [true, true]);
});

test('a read that ends after the key id changed is dropped', async () => {
  for (const next of [OTHER_KEY_ID, null]) {
    const { keys, children } = reader(), read = keys.read(KEY_ID);
    assert.equal(keys.current(next), null);
    children[0].exit(0, FIXTURE.key + '\n');
    assert.equal(await read, false);
    assert.equal(keys.current(KEY_ID), null);
  }
});

// A dialog left hidden must not hold back the dialog for the new key.
test('a read for another id ends the old process and starts its own; the old one ending late changes nothing', async () => {
  for (const change of [(keys) => keys.current(OTHER_KEY_ID), () => {}]) {
    const { keys, children } = reader(), old = keys.read(KEY_ID);
    change(keys);
    const next = keys.read(OTHER_KEY_ID);
    assert.equal(children[0].killed, true);
    assert.equal(children.length, 2);
    assert.equal(children[1].args[4], OTHER_KEY_ID);
    children[0].exit(null);
    assert.equal(await old, false);
    assert.equal(keys.busy, true, 'the newer read is still waiting');
    keys.stop();
    assert.equal(children[1].killed, true, 'and it is still the one that stop ends');
    children[1].exit(null);
    assert.equal(await next, false);
  }
});

test('a changed key id drops the key in memory', async () => {
  const { keys, children } = reader(), read = keys.read(KEY_ID);
  children[0].exit(0, FIXTURE.key + '\n');
  await read;
  const held = keys.current(KEY_ID);
  assert.equal(keys.current(OTHER_KEY_ID), null);
  assert.equal(keys.current(KEY_ID), null);
  assert.ok(held.every((b) => b === 0), 'the bytes are wiped');
});

test('stop ends the process', async () => {
  const { keys, children } = reader(), read = keys.read(KEY_ID);
  keys.stop();
  assert.equal(children[0].killed, true);
  children[0].exit(0, FIXTURE.key + '\n'); // Allow pressed at the same moment
  assert.equal(await read, false);
  assert.equal(keys.current(KEY_ID), null);
  assert.doesNotThrow(() => keys.stop());
});

test('security that cannot start is a failed read, and the next read starts again', async () => {
  const { keys, children, logs } = reader(), read = keys.read(KEY_ID);
  children[0].emit('error', new Error('spawn ENOENT'));
  assert.equal(await read, false);
  assert.equal(keys.busy, false);
  keys.read(KEY_ID);
  assert.equal(children.length, 2);
  const throwing = new KeyReader({ spawn: () => { throw new Error('EAGAIN'); }, log: (m) => logs.push(m) });
  assert.equal(await throwing.read(KEY_ID), false);
  assert.equal(throwing.busy, false);
  assert.deepEqual(logs, ['key not read: security did not start', 'key not read: security did not start']);
});

test('the key is never in arguments or logs', async () => {
  const outputs = [[0, FIXTURE.key + '\n'], [0, FIXTURE.key + FIXTURE.key], [1, FIXTURE.key]];
  for (const [code, out] of outputs) {
    const { keys, children, logs } = reader(), read = keys.read(KEY_ID);
    children[0].exit(code, out);
    await read;
    const seen = JSON.stringify([children[0].cmd, children[0].args, children[0].options, logs]);
    assert.ok(!seen.includes(FIXTURE.key));
    assert.ok(!seen.includes(KEY.toString('hex')));
  }
});
