// The signing key, read from the login keychain through macOS's own dialog. It stays in this
// process's memory: never in a file, a log or a command's arguments.
'use strict';
const child = require('node:child_process');
class KeyReader {
  constructor({ spawn = child.spawn, log = () => {} } = {}) {
    this.spawn = spawn; this.log = log;
    this.wanted = null; // the key id in use now; a read of any other one is dropped
    this.id = null; this.key = null; this.process = null; this.reading = null;
  }
  get busy() { return this.reading !== null; }
  // The key of this id if it is in memory. Another id drops the key.
  current(id) {
    this.wanted = id;
    if (this.id !== id) this.drop();
    return this.key;
  }
  // Whether the key is in memory now. One read at a time: a second call waits for the first dialog.
  read(id) {
    this.wanted = id;
    this.reading ??= this.run(id).then((key) => {
      this.reading = null; this.process = null;
      if (!key || this.wanted !== id) return false;
      this.id = id; this.key = key;
      return true;
    });
    return this.reading;
  }
  stop() {
    this.wanted = null;
    this.drop();
    this.process?.kill();
  }
  drop() { this.key?.fill(0); this.key = null; this.id = null; }
  // The 32 bytes, or null. No time limit: the dialog waits for the owner.
  run(id) {
    return new Promise((ok) => {
      const out = [], no = (reason) => { this.log('key not read: ' + reason); ok(null); };
      try {
        this.process = this.spawn('/usr/bin/security', ['find-generic-password', '-s', 'com.watchtower.deck', '-a', id, '-w'], { stdio: ['ignore', 'pipe', 'ignore'] });
      } catch { return no('security did not start'); }
      this.process.stdout?.on('data', (d) => out.push(d));
      this.process.on('error', () => no('security did not start'));
      this.process.on('close', (code) => {
        if (code !== 0) return no('exit ' + code);
        const text = Buffer.concat(out).toString('latin1').replace(/\n$/, '');
        if (!/^[A-Za-z0-9_-]{43}$/.test(text)) return no('not a 32-byte key'); // 43 letters of base64url are 32 bytes
        ok(Buffer.from(text, 'base64url'));
      });
    });
  }
}
module.exports = { KeyReader };
