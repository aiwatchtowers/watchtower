// The workbench on the deck: the owner's choice here, or the one the app opened later.
'use strict';
class Follow {
  // `last`: the app's string at the last read that had one, undefined until then. `missing`: an opened workbench the list did not have yet.
  constructor() { this.bench = null; this.last = undefined; this.missing = null; }
  choose(id) { this.bench = id; this.missing = null; }
  // `published` is `<id>:<Unix ms>`, null when the app has stored none, undefined when it could not be read. Only a change of it
  // counts, its time included: an old string must not undo a choice. True when the workbench changed.
  update(published, benches) {
    const before = this.bench, has = (id) => benches.some((b) => b.id === id);
    if (published !== undefined && published !== this.last) {
      const early = this.last === undefined && this.bench !== null; // chosen before the first string was read: that one may be older
      this.last = published;
      if (!early) { this.missing = null; this.bench = /^\d+:\d+$/.test(published ?? '') ? parseInt(published, 10) : null; }
    }
    if (has(this.missing)) { this.bench = this.missing; this.missing = null; }
    // The string and the list are not read at one moment, so a new workbench can come one read later than its string.
    if (this.bench !== null && !has(this.bench)) { this.missing = this.bench; this.bench = null; }
    return this.bench !== before;
  }
}
module.exports = { Follow };
