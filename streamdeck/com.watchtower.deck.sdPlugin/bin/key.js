// The signing key, read from the login keychain through macOS's own dialog. It stays in this
// process's memory: never in a file, a log or a command's arguments.
'use strict';
const child = require('node:child_process');
class KeyReader {
  constructor({ spawn = child.spawn, log = () => {} } = {}) {
    this.spawn = spawn; this.log = log;
    this.id = null; this.key = null;
    this.process = null; this.reading = null; this.readingID = null; // the one read under way
  }
  get busy() { return this.reading !== null; }
  // The key of this id if it is in memory. Another id drops the key and ends a read of the old one.
  current(id) {
    this.abandon(id);
    if (this.id !== id) this.drop();
    return this.key;
  }
  // Whether the key is in memory now. One read at a time: a second call waits for the first dialog.
  read(id) {
    this.abandon(id);
    if (this.reading) return this.reading;
    const reading = this.run(id).then((key) => {
      if (this.reading !== reading) return false; // abandoned: the state is a newer read's
      this.reading = null; this.process = null;
      if (!key) return false;
      this.id = id; this.key = key;
      return true;
    });
    this.readingID = id;
    return (this.reading = reading);
  }
  // Ends the read under way, and its process, when it is for another id than this one.
  abandon(id) {
    if (!this.reading || this.readingID === id) return;
    this.process?.kill();
    this.process = null; this.reading = null;
  }
  stop() {
    this.abandon(null);
    this.drop();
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
