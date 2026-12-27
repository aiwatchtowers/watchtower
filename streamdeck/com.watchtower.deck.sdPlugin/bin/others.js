// What waits for the owner outside the workbench on screen: how much, whether some of it is new, and which one a press opens next.
'use strict';
const BLINK_MS = 30000;
// An agent is one item with its request and without it.
const identity = (w) => (w.kind === 'hand' ? 'p' + w.session : w.key);
const time = (w) => Date.parse(w.at) || 0, rank = (w) => (w.ask ? 0 : w.kind === 'hand' ? 1 : 2);
const newest = (a, b) => time(b) - time(a) || rank(a) - rank(b) || b.id - a.id;
class Others {
  constructor({ now = Date.now } = {}) { this.now = now; this.all = []; this.outside = []; this.opened = new Set(); this.until = 0; }
  // A read. `all`: every item of every workbench, and the personal approvals. `bench`: the workbench on screen, null on the picker.
  // `fresh`: the keys of what is new in this read, wherever it is. `known`: what still waits though this read could not say so.
  update(all, bench, { fresh = new Set(), known = new Map() } = {}) {
    const here = new Set(all.map(identity)), again = new Set(all.filter((w) => fresh.has(w.key)).map(identity));
    this.opened = new Set([...this.opened].filter((id) => (here.has(id) || known.has(id)) && !again.has(id)));
    this.all = [...all].sort(newest);
    this.look(bench);
    if (this.outside.some((w) => fresh.has(w.key))) this.until = this.now() + BLINK_MS;
  }
  // Another workbench is on screen. Nothing is new by that.
  look(bench) { this.outside = this.all.filter((w) => bench === null || w.bench !== bench); }
  get count() { return this.outside.length; }
  get blinks() { return this.now() < this.until; }
  // The newest item this key has not opened yet. After the last one it starts again; an item on screen that had no turn yet keeps
  // it for when it is outside again, so none is passed over for ever.
  next() {
    const unopened = (list) => list.filter((w) => !this.opened.has(identity(w)));
    if (!this.outside.length) return null;
    if (!unopened(this.outside).length) for (const w of unopened(this.all).length ? this.outside : this.all) this.opened.delete(identity(w));
    const [item] = unopened(this.outside);
    this.opened.add(identity(item));
    return item;
  }
}
module.exports = { Others, identity };
