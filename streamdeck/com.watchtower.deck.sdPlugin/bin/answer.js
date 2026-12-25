// What happens to an option, or to Approve, after its press, for each ask on its own.
'use strict';
const { randomUUID } = require('node:crypto');
const { message, reviewMessage } = require('./sign.js');
const WAIT_MS = 8000, SHOW_MS = 2000; // for the answer in the database; for its result on the key
class Answerer {
  constructor({ keys, post, now = Date.now, random = randomUUID }) {
    Object.assign(this, { keys, post, now, random });
    this.keyID = null; this.states = new Map(); // ask id -> { name, option, until?, done?, mine? }
  }
  // null | { name: 'allow'|'sending'|'sent'|'approved'|'closed'|'failed', option: its stored index, null for Approve }
  state(id) { const s = this.states.get(id); return s ? { name: s.name, option: s.option } : null; }
  get sending() { return [...this.states.values()].some((s) => s.name === 'sending'); }
  // The asks whose result is still unknown. A late write can follow `failed`.
  get watch() { return [...this.states].filter(([, s]) => s.name === 'sending' || s.name === 'failed').map(([id]) => id); }
  press(ask, option) {
    const { label } = ask.options.find((o) => o.index === option);
    this.start(ask, option, 'sent', (got) => got.labels.length === 1 && got.labels[0] === label,
      (common) => message({ ...common, questionID: ask.questionID, option, label }));
  }
  approve(ask) {
    this.start(ask, null, 'approved', (got) => got.verdict === 'approved', (common) => reviewMessage({ ...common, docType: ask.docType, title: ask.title }));
  }
  // `done`: the state after an answer that `mine` takes as this press's own; any other answer is 'closed'.
  start(ask, option, done, mine, sign) {
    const id = ask.ask, now = this.now(), s = this.states.get(id);
    if ((s && s.name !== 'allow') || !this.keyID) return;
    const key = this.keys.busy ? null : this.keys.current(this.keyID);
    if (!key) { // this press only asks for the key, so no answer lands long after its press
      this.states.set(id, { name: 'allow', option });
      if (!this.keys.busy) this.keys.read(this.keyID).then(() => this.allowed());
      return;
    }
    const sent = { name: 'sending', option, until: now + WAIT_MS, done, mine };
    this.states.set(id, sent);
    this.post(sign({ key, keyID: this.keyID, ask: id, project: ask.project, nonce: this.random(), at: Math.floor(now / 1000) }), id).catch(() => { if (this.states.get(id) === sent) this.show(id, sent, 'failed'); });
  }
  // A dialog closed, with the key or without it. A read ended for a newer one leaves that one's keys as they are.
  allowed() { if (!this.keys.busy) for (const [id, s] of this.states) if (s.name === 'allow') this.states.delete(id); }
  show(id, s, name) { this.states.set(id, { ...s, name, until: this.now() + SHOW_MS }); }
  update(snapshot) {
    if (snapshot.locked) return; // it knows nothing of the key id or the asks
    this.keyID = snapshot.keyID;
    this.keys.current(this.keyID); // drops the key of an earlier id
    for (const id of this.watch) {
      const got = snapshot.watched.get(id); // undefined: this read began before the press
      if (got === undefined || got?.status === 'open') continue;
      const s = this.states.get(id);
      this.show(id, s, got && got.status !== 'withdrawn' && s.mine(got) ? s.done : 'closed');
    }
  }
  // Moves the states on. Returns the asks whose result was shown long enough: their screen is over.
  tick() {
    const over = [], now = this.now();
    for (const [id, s] of [...this.states]) {
      if (s.name === 'allow' || now < s.until) continue;
      if (s.name === 'sending') { this.show(id, s, 'failed'); continue; }
      this.states.delete(id);
      if (s.name !== 'failed') over.push(id);
    }
    return over;
  }
}
module.exports = { Answerer, WAIT_MS };
