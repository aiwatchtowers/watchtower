// What a press on an automation does, and what its key shows until the run is over: the tables of the spec, section 5.
'use strict';
const { randomUUID } = require('node:crypto');
const { automationMessage } = require('./sign.js'), { WAIT_MS } = require('./answer.js');
const SHOW_MS = 2000, AGAIN_MS = 5000, PRESS_MS = 600000; // a result on the key; the time for the second press; how long a run can still be that of a press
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
    this.states = new Map(); // automation id -> { name, until?, nonce?, before?, at? }
    this.sent = new Map(); // automation id -> the state of its last press sent, until a run of it is seen, the app refuses it or its time is over
    this.asked = null; // the one pending second press: { at, id, hash, label, until, over? }. It belongs to the key `at`
  }
  get unsettled() { return [...this.states.values()].some((s) => s.name === 'sending'); }
  get wantsReply() { return this.unsettled; }
  // The look of its key, as draw.js names it. `at`: which key that is, here and below.
  look(automation, at) {
    const run = activeRun(automation.runs);
    if (run) return run.status === 'waiting' ? 'waits' : 'running';
    return this.states.get(automation.id)?.name || (this.waitsFor(automation, at) ? 'runAgain' : 'ready');
  }
  // Its active run on the Mac, for a key that shows one. Any other key that is not live does nothing.
  goTo({ id, runs }) { const run = activeRun(runs); return run ? { go: openRun(id, run.id) } : {}; }
  // The next press on it is the second one.
  waitsFor(automation, at) { return this.holds(at) && !this.asked.over && same(this.asked, automation); }
  // That key was asked to press again less than 5 s ago: a press on it confirms what it shows or only asks, whatever a read
  // brought under the finger.
  holds(at) { const a = this.asked; return !!a && a.at === at && this.now() < a.until; }
  // `automation` is the one its key showed, so what is signed is what the owner saw.
  // `asking`: the key as drawn shows Run? Press again, also when its time ended before the next frame.
  // On the key that asked, only a start or a new question ends the question; a press on another key ends it in Screen.forgetful().
  press(automation, at, asking = false) {
    const { id, hash, label } = automation, second = this.waitsFor(automation, at), held = this.holds(at);
    const run = activeRun(automation.runs) || activeRun(this.runs.get(id)), s = this.states.get(id);
    if (run) return openRun(id, run.id);
    if (s && s.name !== 'allow') return undefined;
    if (!this.keyID) { this.show(id, 'off'); return {}; }
    const key = this.keys.busy ? null : this.keys.current(this.keyID);
    if (!key) { // this press only asks for the key, so no start lands long after its press; tick() ends the state
      this.states.set(id, { name: 'allow' });
      if (!this.keys.busy) this.keys.read(this.keyID);
    } else if (!this.appUp) this.show(id, 'notSent');
    else if (!second && (held || asking || (automation.form === 'none' && automation.asksFirst))) this.asked = { at, id, hash, label, until: this.now() + AGAIN_MS };
    else { this.cancel(); this.send(automation, key, second ? 1 : 0); }
    return undefined;
  }
  send({ id, label, hash, runs }, key, confirmed) {
    const now = this.now(), nonce = this.random();
    const sent = { name: 'sending', at: now, until: now + WAIT_MS, nonce, before: Math.max(newest(runs), newest(this.runs.get(id))) };
    this.states.set(id, sent); this.sent.set(id, sent);
    this.post(automationMessage({ key, keyID: this.keyID, automation: id, label, hash, confirmed, nonce, at: Math.floor(now / 1000) }), 'm' + id).catch(() => {
      if (this.sent.get(id) === sent) this.sent.delete(id);
      if (this.states.get(id) === sent) this.show(id, 'notSent');
    });
  }
  show(id, name) { this.states.set(id, { name, until: this.now() + SHOW_MS }); }
  cancel() { this.asked = null; }
  // Ends the question, but keeps its key until its time is over: the press may still come, on what is there now.
  retire() { if (this.asked) this.asked.over = true; }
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
    this.forget();
    for (const a of snapshot.automations) this.follow(a, seen, snapshot.reply);
    const { asked } = this;
    if (asked && !snapshot.automations.some((a) => same(a, asked) && !activeRun(a.runs))) this.retire();
  }
  // The state of one automation after a read. `seen`: the runs that were active at the read before.
  follow({ id, runs }, seen, reply) {
    const s = this.states.get(id), sent = this.sent.get(id);
    if (activeRun(runs)) { this.states.delete(id); this.sent.delete(id); return; } // the key shows the run
    const answer = sent && reply?.nonce === sent.nonce ? reply.result : null;
    if (answer === 'refused') { // so a run that ended is not of this press
      this.sent.delete(id);
      if (s === sent) this.show(id, 'notSent'); // else the 8 s are over, and it was shown
      return;
    }
    const ended = runs.find((r) => !r.dry && (seen.has(r.id) || (sent && r.id > sent.before)));
    if (ended) { this.sent.delete(id); this.show(id, ended.status === 'succeeded' ? 'done' : 'failed'); }
    else if (answer && s === sent) this.show(id, 'seeMac');
  }
  // A press made too long ago has no run any more.
  forget() { for (const [id, s] of this.sent) if (this.now() >= s.at + PRESS_MS) this.sent.delete(id); }
  // Ends what is over.
  tick() {
    const now = this.now();
    if (this.asked && now >= this.asked.until) this.cancel();
    this.forget();
    for (const [id, s] of [...this.states]) {
      if (s.name === 'allow') { if (!this.keys.busy) this.states.delete(id); } // the dialog closed, with the key or without it
      else if (now >= s.until) { if (s.name === 'sending') this.show(id, 'notSent'); else this.states.delete(id); }
    }
  }
}
module.exports = { Launcher, openRun };
