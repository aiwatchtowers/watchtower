// The signed answer: the twin of StreamDeckMessage in the Desktop. Both sides test streamdeck/testdata/answer-mac.json.
'use strict';
const { createHmac } = require('node:crypto');
const NOTIFICATION = 'com.watchtower.desktop.deck-answer', VERSION = 1;
// The JSON to post. The question's id and the option's label are signed but never sent.
function message({ key, keyID, ask, project, questionID, option, label, nonce, at }) {
  const mac = createHmac('sha256', key);
  // Each field with its length in bytes, so no two lists of fields give the same bytes.
  for (const field of ['watchtower-deck-answer', VERSION, keyID, ask, project, questionID, option, label, nonce, at]) {
    mac.update(`${Buffer.byteLength(String(field))}:${field}`);
  }
  return JSON.stringify({ v: VERSION, key: keyID, ask, project, option, nonce, at, mac: mac.digest('hex') });
}
module.exports = { NOTIFICATION, message };
