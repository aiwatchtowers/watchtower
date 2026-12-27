// The signed answer, approval and permission decision: the twins of StreamDeckMessage, StreamDeckReviewMessage and StreamDeckPermissionMessage in the Desktop. Both sides test streamdeck/testdata/answer-mac.json.
'use strict';
const { createHmac } = require('node:crypto');
const NOTIFICATION = 'com.watchtower.desktop.deck-answer', VERSION = 1, REVIEW_VERSION = 2, PERMISSION_VERSION = 3, APPROVED = 'approved';
// Each field with its length in bytes, so no two lists of fields give the same bytes.
function sign(key, fields) {
  const mac = createHmac('sha256', key);
  for (const field of fields) mac.update(`${Buffer.byteLength(String(field))}:${field}`);
  return mac.digest('hex');
}
// The JSON to post. The question's id and the option's label are signed but never sent.
function message({ key, keyID, ask, project, questionID, option, label, nonce, at }) {
  const mac = sign(key, ['watchtower-deck-answer', VERSION, keyID, ask, project, questionID, option, label, nonce, at]);
  return JSON.stringify({ v: VERSION, key: keyID, ask, project, option, nonce, at, mac });
}
// The JSON that approves a review. The document type and the title are signed as the database holds them, but never sent.
function reviewMessage({ key, keyID, ask, project, docType, title, nonce, at }) {
  const mac = sign(key, ['watchtower-deck-review', REVIEW_VERSION, keyID, ask, project, docType, title, APPROVED, nonce, at]);
  return JSON.stringify({ v: REVIEW_VERSION, key: keyID, ask, project, verdict: APPROVED, nonce, at, mac });
}
// The JSON that allows or denies a permission request. The tool name and the summary are signed as the database holds them, but never sent.
function permissionMessage({ key, keyID, request, session, toolName, summary, behavior, nonce, at }) {
  const mac = sign(key, ['watchtower-deck-permission', PERMISSION_VERSION, keyID, request, session, toolName, summary, behavior, nonce, at]);
  return JSON.stringify({ v: PERMISSION_VERSION, key: keyID, request, session, behavior, nonce, at, mac });
}
module.exports = { NOTIFICATION, message, reviewMessage, permissionMessage };
