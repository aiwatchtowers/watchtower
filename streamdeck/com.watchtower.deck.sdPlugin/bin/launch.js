// What a press on an automation does, and what its key shows until the run is over: the tables of the spec, section 5.
'use strict';
const { randomUUID } = require('node:crypto');
const { automationMessage } = require('./sign.js'), { WAIT_MS } = require('./answer.js');
const SHOW_MS = 2000, AGAIN_MS = 5000; // a result on the key; the time for the second press
const ACTIVE = ['queued', 'running', 'waiting'];
const activeRun = (runs = []) => runs.find((r) => ACTIVE.includes(r.status));
const newest = (runs = []) => Math.max(0, ...runs.map((r) => r.id));
const openRun = (automation, run) => ({ type: 'automation_run', automationId: String(automation), runId: String(run) });
const same = (a, b) => a.id === b.id && a.hash === b.hash && a.label === b.label;
class Launcher {
  constructor({ keys, post, now = Date.now, random = randomUUID }) {
    Object.assign(this, { keys, post, now, random });
    this.keyID = null; this.appUp = false;
    this.runs = new Map(); this.running = new Set(); // the last good read: automation id -> its runs; the ids of the active ones
    this.states = new Map(); // automation id -> { name, until?, nonce?, before? }
    this.sent = new Map(); // automation id -> the state of its last press sent, until a run of it is seen or the app refuses it
    this.asked = null; // the one pending second press: { id, hash, label, at, until, over? }
  }
  get unsettled() { return [...this.states.values()].some((s) => s.name === 'sending'); }
  get wantsReply() { return this.unsettled; }
  // The look of its key, as draw.js names it.
  look(automation) {
    const run = activeRun(automation.runs);
    if (run) return run.status === 'waiting' ? 'waits' : 'running';
    return this.states.get(automation.id)?.name || (this.waitsFor(automation) ? 'runAgain' : 'ready');
  }
  // Its active run on the Mac, for a key that shows one. Any other key that is not live does nothing.
  goTo({ id, runs }) { const run = activeRun(runs); return run ? { go: openRun(id, run.id) } : {}; }
  // The next press on it is the second one.
  waitsFor(automation) { const a = this.asked; return !!a && !a.over && this.now() < a.until && same(a, automation); }
  // `automation` is the one its key showed, so what is signed is what the owner saw. `at`: where that key is, if there is one.
  press(automation, at) {
    const { id, hash, label } = automation, { asked } = this, second = this.waitsFor(automation);
    // The row moved and brought this one under the finger that was asked to press again: it is asked too, whatever it is.
    const moved = !!asked && asked.id !== id && asked.at !== undefined && asked.at === at && this.now() < asked.until;
    this.cancel();
    const run = activeRun(automation.runs) || activeRun(this.runs.get(id)), s = this.states.get(id);
    if (run) return openRun(id, run.id);
    if (s && s.name !== 'allow') return undefined;
    if (!this.keyID) { this.show(id, 'off'); return {}; }
    const key = this.keys.busy ? null : this.keys.current(this.keyID);
    if (!key) { // this press only asks for the key, so no start lands long after its press; tick() ends the state
      this.states.set(id, { name: 'allow' });
      if (!this.keys.busy) this.keys.read(this.keyID);
    } else if (!this.appUp) this.show(id, 'notSent');
    else if (automation.form === 'none' && (automation.asksFirst || moved) && !second) this.asked = { id, hash, label, at, until: this.now() + AGAIN_MS };
    else this.send(automation, key, second ? 1 : 0);
    return undefined;
  }
  send({ id, label, hash, runs }, key, confirmed) {
    const now = this.now(), nonce = this.random();
    const sent = { name: 'sending', until: now + WAIT_MS, nonce, before: Math.max(newest(runs), newest(this.runs.get(id))) };
    this.states.set(id, sent); this.sent.set(id, sent);
    this.post(automationMessage({ key, keyID: this.keyID, automation: id, label, hash, confirmed, nonce, at: Math.floor(now / 1000) }), 'm' + id).catch(() => {
      if (this.sent.get(id) === sent) this.sent.delete(id);
      if (this.states.get(id) === sent) this.show(id, 'notSent');
    });
  }
  show(id, name) { this.states.set(id, { name, until: this.now() + SHOW_MS }); }
  cancel() { this.asked = null; }
  // A read of the database, the app's answer and whether the app runs.
  update(snapshot) {
    if (snapshot.locked) { // the owner left: a dialog may stay open, everything else is forgotten
      this.cancel(); this.sent.clear();
      for (const [id, s] of this.states) if (s.name !== 'allow') this.states.delete(id);
      return;
    }
    this.keyID = snapshot.keyID; this.appUp = snapshot.appUp;
    if (!snapshot.automations) return; // not read: nothing is known of the runs, so no state ends by it
    const seen = this.running, active = (a) => a.runs.filter((r) => ACTIVE.includes(r.status));
    this.runs = new Map(snapshot.automations.map((a) => [a.id, a.runs]));
    this.running = new Set(snapshot.automations.flatMap(active).map((r) => r.id));
    for (const a of snapshot.automations) this.follow(a, seen, snapshot.reply);
    // Cancelled, but its place is kept until its time is over: the press may still come, on what is there now.
    const { asked } = this;
    if (asked && !snapshot.automations.some((a) => same(a, asked) && !activeRun(a.runs))) asked.over = true;
  }
  // The state of one automation after a read. `seen`: the runs that were active at the read before.
  follow({ id, runs }, seen, reply) {
    const s = this.states.get(id), sent = this.sent.get(id);
    if (activeRun(runs)) { this.states.delete(id); this.sent.delete(id); return; } // the key shows the run
    const ended = runs.find((r) => !r.dry && (seen.has(r.id) || (sent && r.id > sent.before)));
    if (ended) { this.sent.delete(id); this.show(id, ended.status === 'succeeded' ? 'done' : 'failed'); }
    else if (s?.name === 'sending' && reply?.nonce === s.nonce) {
      if (reply.result === 'refused') this.sent.delete(id);
      this.show(id, reply.result === 'opened' ? 'seeMac' : 'notSent');
    }
  }
  // Ends what is over.
  tick() {
    const now = this.now();
    if (this.asked && now >= this.asked.until) this.cancel();
    for (const [id, s] of [...this.states]) {
      if (s.name === 'allow') { if (!this.keys.busy) this.states.delete(id); } // the dialog closed, with the key or without it
      else if (now >= s.until) { if (s.name === 'sending') this.show(id, 'notSent'); else this.states.delete(id); }
    }
  }
}
module.exports = { Launcher, openRun };
