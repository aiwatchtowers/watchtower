// How the plugin asks the app for its signing key: one connection a read, and nothing kept after it.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, FIXTURE, KEY_ID, OTHER_KEY_ID, fakeConnect, keyLine } = require('./support.js');
const { KeyReader, DECK_SOCKET } = require(path.join(BIN, 'key.js'));

const KEY = Buffer.from(FIXTURE.key, 'base64url'), WHERE = '/fake/deck.sock';
const failed = (code) => Object.assign(new Error('connect ' + code), { code });
function reader() {
  const logs = [], { connect, sockets } = fakeConnect();
  return { keys: new KeyReader({ connect, path: WHERE, log: (m) => logs.push(m) }), sockets, logs };
}
// One read, answered by `answer(socket)`: what it gave, what was logged, and its socket.
async function once(answer) {
  const { keys, sockets, logs } = reader(), read = keys.read();
  assert.equal(sockets.length, 1);
  answer(sockets[0]);
  const got = await read;
  assert.equal(sockets[0].destroyed, true, 'the socket is closed whatever came');
  return { got, logs };
}

test('the socket is in the folder of the app, and a read connects there', () => {
  assert.ok(DECK_SOCKET.endsWith('/Library/Application Support/Watchtower/deck.sock'));
  const { keys, sockets } = reader();
  assert.equal(sockets.length, 0, 'nothing connects before a read');
  keys.read();
  assert.equal(sockets[0].path, WHERE);
  keys.stop();
});

test('a whole line gives the id and the 32 bytes', async () => {
  const { got, logs } = await once((s) => s.say(keyLine(KEY_ID)));
  assert.deepEqual(got, { id: KEY_ID, key: KEY });
  assert.equal(got.key.length, 32);
  assert.deepEqual(logs, []);
});

test('a line split over two chunks gives the key', async () => {
  const line = keyLine(KEY_ID);
  const { got } = await once((s) => { s.say(line.slice(0, 60)); s.say(line.slice(60)); });
  assert.deepEqual(got, { id: KEY_ID, key: KEY });
});

test('no socket is no key', async () => {
  const { got, logs } = await once((s) => s.emit('error', failed('ENOENT')));
  assert.equal(got, null);
  assert.deepEqual(logs, ['key not read: no connection']);
  const throwing = new KeyReader({ connect: () => { throw failed('EMFILE'); }, path: WHERE });
  assert.equal(await throwing.read(), null);
});

test('a connection refused is no key', async () => {
  const { got, logs } = await once((s) => s.emit('error', failed('ECONNREFUSED')));
  assert.equal(got, null);
  assert.deepEqual(logs, ['key not read: no connection']);
});

test('a cut line is no key', async () => {
  // Also a whole line without its newline, and one cut by an error.
  for (const cut of [(s) => { s.say(keyLine(KEY_ID).slice(0, 60)); s.emit('end'); }, (s) => { s.say(keyLine(KEY_ID).trimEnd()); s.emit('end'); },
    (s) => { s.say('{'); s.emit('error', failed('ECONNRESET')); }, (s) => s.emit('close')]) {
    const { got, logs } = await once(cut);
    assert.equal(got, null);
    assert.equal(logs.length, 1);
    assert.match(logs[0], /^key not read: (cut off|no connection)$/);
  }
});

test('closed with no byte is a refusal', async () => {
  const { got, logs } = await once((s) => { s.emit('connect'); s.emit('end'); s.emit('close'); });
  assert.equal(got, 'refused');
  assert.deepEqual(logs, ['key refused']);
});

test('a line that is not a 32-byte key is no key', async () => {
  const whole = { id: KEY_ID, key: FIXTURE.key };
  const bad = [{ ...whole, key: FIXTURE.key.slice(1) }, { ...whole, key: FIXTURE.key + 'A' }, { ...whole, key: FIXTURE.key.slice(1) + '+' }, { ...whole, key: 5 }, { id: KEY_ID },
    { key: FIXTURE.key }, { ...whole, id: '' }, { ...whole, id: 7 }, null, [], FIXTURE.key].map((x) => JSON.stringify(x) + '\n');
  for (const line of [...bad, FIXTURE.key + '\n', '\n', 'x'.repeat(5000)]) {
    const { got, logs } = await once((s) => s.say(line));
    assert.equal(got, null, line.slice(0, 90));
    assert.deepEqual(logs, ['key not read: not a key']);
  }
});

test('no answer within 1 s is no key', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { keys, sockets, logs } = reader(), read = keys.read();
  sockets[0].say('{"id"');
  t.mock.timers.tick(999);
  assert.equal(sockets[0].destroyed, false);
  t.mock.timers.tick(1);
  assert.equal(sockets[0].destroyed, true);
  assert.equal(await read, null);
  sockets[0].say(keyLine(KEY_ID)); sockets[0].emit('end'); // too late
  assert.deepEqual(logs, ['key not read: no answer']);
});

test('stop ends every read under way', async () => {
  const { keys, sockets } = reader(), reads = [keys.read(), keys.read()];
  keys.stop();
  assert.deepEqual(sockets.map((s) => s.destroyed), [true, true]);
  sockets[0].say(keyLine(KEY_ID));
  assert.deepEqual(await Promise.all(reads), [null, null]);
  assert.doesNotThrow(() => keys.stop());
});

test('two reads at once have their own connections and answers', async () => {
  const { keys, sockets } = reader(), first = keys.read(), second = keys.read();
  assert.equal(sockets.length, 2);
  sockets[1].emit('end');
  assert.equal(await second, 'refused');
  assert.equal(sockets[0].destroyed, false);
  sockets[0].say(keyLine(OTHER_KEY_ID));
  assert.equal((await first).id, OTHER_KEY_ID);
});

test('the key is never in the log, nor in the reader after the read', async () => {
  const seen = [];
  for (const answer of [(s) => s.say(keyLine(KEY_ID)), (s) => { s.say(keyLine(KEY_ID).trimEnd()); s.emit('end'); }, (s) => s.say(FIXTURE.key + '\n'), (s) => s.say(`{"key":"${FIXTURE.key}"}\n`)]) {
    const { keys, sockets, logs } = reader(), read = keys.read();
    answer(sockets[0]);
    await read;
    seen.push(...logs);
    assert.ok(![...keys.reads].length, 'no read is left');
    assert.ok(!Object.values(keys).some((v) => Buffer.isBuffer(v) || v === FIXTURE.key));
  }
  assert.equal(seen.length, 3);
  for (const text of [FIXTURE.key, KEY.toString('hex'), KEY_ID, '{']) assert.ok(!seen.join('\n').includes(text));
});
