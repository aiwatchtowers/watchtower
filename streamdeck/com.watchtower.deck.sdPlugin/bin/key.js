// The signing key, asked from the app over its socket for each press. The app checks who asks. The key is never
// in a file, a log or a command's arguments, and the reader keeps none.
'use strict';
const net = require('node:net'), os = require('node:os'), path = require('node:path');
const DECK_SOCKET = path.join(os.homedir(), 'Library/Application Support/Watchtower/deck.sock');
const LIMIT = 1000; // for a whole read
const LONGEST = 4096; // bytes of a line without its end
class KeyReader {
  constructor({ connect = net.connect, path = DECK_SOCKET, log = () => {} } = {}) {
    this.connect = connect; this.path = path; this.log = log;
    this.reads = new Set(); // what ends each read under way
  }
  // { id, key: the 32 bytes }, 'refused' when the app took the connection and closed it with no byte, or null. It never rejects.
  read() {
    return new Promise((ok) => {
      let socket = null, got = Buffer.alloc(0);
      const end = (answer, why) => {
        if (!this.reads.delete(stop)) return; // it is over already
        clearTimeout(timer);
        socket?.destroy();
        if (why) this.log(why);
        ok(answer);
      };
      const no = (reason) => end(null, 'key not read: ' + reason), stop = () => no('stopped');
      const timer = setTimeout(() => no('no answer'), LIMIT);
      this.reads.add(stop);
      try { socket = this.connect(this.path); } catch { no('no connection'); return; }
      socket.on('data', (d) => {
        got = Buffer.concat([got, d]);
        const at = got.indexOf('\n');
        if (at < 0 && got.length <= LONGEST) return;
        const answer = at < 0 ? null : parsed(got.toString('utf8', 0, at));
        if (answer) end(answer); else no('not a key');
      });
      socket.on('end', () => (got.length ? no('cut off') : end('refused', 'key refused')));
      socket.on('error', () => no(got.length ? 'cut off' : 'no connection'));
      socket.on('close', () => no('cut off'));
    });
  }
  stop() { for (const stop of [...this.reads]) stop(); }
}
// The answer in a line, or null.
function parsed(line) {
  let got;
  try { got = JSON.parse(line); } catch { return null; } // its message quotes the line
  const { id, key } = got ?? {};
  if (typeof id !== 'string' || !id || typeof key !== 'string' || !/^[A-Za-z0-9_-]{43}$/.test(key)) return null; // 43 letters of base64url are 32 bytes
  return { id, key: Buffer.from(key, 'base64url') };
}
module.exports = { KeyReader, DECK_SOCKET };
