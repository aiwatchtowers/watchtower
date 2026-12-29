// What happens to an option, to Approve, or to Allow and Deny after its press, for each ask and each agent's request on its own.
'use strict';
const { randomUUID } = require('node:crypto');
const { message, reviewMessage, permissionMessage } = require('./sign.js');
const WAIT_MS = 8000, SHOW_MS = 2000; // for the answer in the database; for its result on the key
// The state that a stored ask, or a stored request, gives to a press; null while it still waits for its answer.
// `done`: the state after an answer that `mine` takes as this press's own; any other answer is 'closed'.
const settled = (done, mine) => (got) => (got?.status === 'open' ? null : got && got.status !== 'withdrawn' && mine(got) ? done : 'closed');
// A decision counts whoever wrote it: only what is stored has reached the agent.
const decided = (status) => (status === 'pending' ? null : status === 'allowed' || status === 'denied' ? status : 'closed');
class Answerer {
  // `onRefused`: the app did not give the key.
  constructor({ keys, post, now = Date.now, random = randomUUID, onRefused = () => {} }) {
    Object.assign(this, { keys, post, now, random, onRefused });
    this.keyID = null; this.states = new Map(); // ask id, or 'r' and a request's id -> { name, option, until, judge?, reading? }; `reading`: its key is not here yet, so nothing was sent
    this.sent = new Map(); // the same ids -> the state of the last press sent, until its result was shown
  }
  // null | { name: 'sending'|'sent'|'approved'|'allowed'|'denied'|'closed'|'failed'|'seeMac', option: its stored index, 'allow' or 'deny', null for Approve }
  state(id) { const s = this.states.get(id); return s ? { name: s.name, option: s.option } : null; }
  // The presses whose result is still unknown. A late write can follow `failed`.
  get unknown() { return [...this.states].filter(([, s]) => s.name === 'sending' || s.name === 'failed').map(([id]) => id); }
  get watch() { return this.unknown.filter((id) => typeof id === 'number'); }
  get watchRequests() { return this.unknown.filter((id) => typeof id === 'string').map((id) => Number(id.slice(1))); }
  get unsettled() { return this.unknown.length > 0; }
  press(ask, option) {
    const { label } = ask.options.find((o) => o.index === option);
    this.start(ask.ask, option, settled('sent', (got) => got.labels.length === 1 && got.labels[0] === label),
      (common) => message({ ...common, ask: ask.ask, project: ask.project, questionID: ask.questionID, option, label }));
  }
  approve(ask) {
    this.start(ask.ask, null, settled('approved', (got) => got.verdict === 'approved'),
      (common) => reviewMessage({ ...common, ask: ask.ask, project: ask.project, docType: ask.docType, title: ask.title }));
  }
  // `behavior`: 'allow' or 'deny'.
  decide(item, behavior) {
    const id = 'r' + item.request;
    this.start(id, behavior, decided, (common) => permissionMessage({ ...common, request: item.request, session: item.session, toolName: item.tool, summary: item.summary, behavior }));
  }
  // A request on the screen is over with no press under way. One that was sent earlier shows its late
  // result; `status` undefined: that is not read yet.
  end(item, status) {
    const id = 'r' + item.request, sent = this.sent.get(id);
    if (sent && status === undefined) return;
    this.show(id, { option: sent ? sent.option : null }, sent ? decided(status) || 'closed' : 'closed');
  }
  // Each press asks the app for the key, so its message is posted once that came. `at` is the time of the press.
  start(id, option, judge, sign) {
    const now = this.now();
    if (this.states.has(id) || !this.keyID) return;
    const press = { name: 'sending', option, until: now + WAIT_MS, judge, reading: true };
    this.states.set(id, press);
    this.keys.read().then((got) => {
      if (this.states.get(id) !== press) return; // the ask closed or the owner left meanwhile: nothing is sent for this press
      if (got === 'refused') { this.show(id, press, 'seeMac'); this.onRefused(); return; }
      if (!got) { this.show(id, press, 'failed'); return; }
      const before = this.sent.get(id);
      press.reading = false; this.sent.set(id, press);
      const json = sign({ key: got.key, keyID: got.id, nonce: this.random(), at: Math.floor(now / 1000) });
      got.key.fill(0);
      this.post(json, id).catch(() => {
        if (this.sent.get(id) === press) { if (before) this.sent.set(id, before); else this.sent.delete(id); } // nothing was sent
        if (this.states.get(id) === press) this.show(id, press, 'failed');
      });
    });
  }
  // Takes back the presses whose key is still being read, or those of them that `gone(id)` names.
  leave(gone = () => true) { for (const [id, s] of this.states) if (s.reading && gone(id)) this.states.delete(id); }
  show(id, s, name) { this.states.set(id, { ...s, name, reading: false, until: this.now() + SHOW_MS }); }
  update(snapshot) {
    if (snapshot.locked) { this.leave(); return; } // it knows nothing of the key id, the asks or the requests
    this.keyID = snapshot.keyID;
    if (!this.keyID) this.leave();
    // An ask that left the list, or a request that did in a read which knows it.
    this.leave((id) => (typeof id === 'number' ? !snapshot.wait.some((w) => w.ask === id)
      : snapshot.requests?.has(Number(id.slice(1))) && !snapshot.wait.some((w) => 'r' + w.request === id)));
    for (const id of this.unknown) {
      // undefined: this read began before the press, or the requests could not be read
      const got = typeof id === 'number' ? snapshot.watched.get(id) : snapshot.requests?.get(Number(id.slice(1)));
      const s = this.states.get(id), name = got === undefined ? null : s.judge(got);
      if (name && s.reading) this.states.delete(id); else if (name) this.show(id, s, name); // while reading, nothing was sent: it is not this press's own result
    }
  }
  // Moves the states on. Returns the ids whose result was shown long enough: their screen is over.
  tick() {
    const over = [], now = this.now();
    for (const [id, s] of [...this.states]) {
      if (now < s.until) continue;
      if (s.name === 'sending') { this.show(id, s, 'failed'); continue; }
      this.states.delete(id);
      if (s.name !== 'failed' && s.name !== 'seeMac') { this.sent.delete(id); over.push(id); }
    }
    return over;
  }
}
module.exports = { Answerer, WAIT_MS };
