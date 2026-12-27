// The workbench on the deck: the owner's choice here, or the one the app opened later.
'use strict';
class Follow {
  // `last`: the app's string at the last read that had one, undefined until then. `missing`: an opened workbench the list did not have yet.
  // `chosen`: when the owner chose on the deck, in Unix ms.
  constructor() { this.bench = null; this.last = undefined; this.missing = null; this.chosen = 0; }
  choose(id, at) { this.bench = id; this.missing = null; this.chosen = at; }
  // `published` is `<id>:<Unix ms>`, null when the app has stored none, undefined when it could not be read. Only a change of it
  // counts, and only one that is not older than the choice on the deck. True when the workbench changed.
  update(published, benches) {
    const before = this.bench, has = (id) => benches.some((b) => b.id === id);
    if (published !== undefined && published !== this.last) {
      const value = /^(\d+):(\d+)$/.exec(published ?? '');
      // No value has no time. If there was one before, it went just now: the app opened another database, and the ids mean nothing.
      const at = value ? Number(value[2]) : this.last ? Infinity : 0;
      this.last = published;
      if (at >= this.chosen) { this.missing = null; this.bench = value ? Number(value[1]) : null; }
    }
    if (has(this.missing)) { this.bench = this.missing; this.missing = null; }
    // The string and the list are not read at one moment, so a new workbench can come one read later than its string.
    if (this.bench !== null && !has(this.bench)) { this.missing = this.bench; this.bench = null; }
    return this.bench !== before;
  }
}
module.exports = { Follow };
