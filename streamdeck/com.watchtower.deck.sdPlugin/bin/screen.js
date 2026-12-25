// The screen: what each of the 32 keys shows now and what its press does.
'use strict';
const D = require('./draw.js');
class Screen {
  constructor() { this.t = 0; this.data = null; this.locked = false; this.level = null; this.error = ''; this.open = null; this.page = 0; this.fx = null; }
  update(data) {
    this.error = ''; this.locked = data.locked;
    // The data before the lock is kept, so unlocking compares with it.
    if (data.locked) { this.fx = null; return; }
    const old = this.data; this.data = data;
    if (!old) return;
    const had = new Set(old.wait.map((w) => w.key)), has = new Set(data.wait.map((w) => w.key));
    const fresh = data.wait.findIndex((w) => !had.has(w.key));
    const closed = old.wait.some((w) => !has.has(w.key));
    if (this.open && !has.has(this.open)) this.open = null;
    if (fresh >= 0) { this.page = 0; this.fx = { kind: 'ripple', from: Math.min(fresh, 7), at: this.t }; }
    else if (closed) this.fx = { kind: 'boom', at: this.t };
  }
  tick() { this.t++; }
  async readLimit(week, log) {
    try { this.level = await week(); } catch (e) { this.level = null; log('limits failed: ' + e.message); }
  }
  // [{ image, go?, act? }] — go: a payload for the app; act: a change of the deck's own screen.
  keys() {
    const t = this.t, d = this.data, out = [];
    const put = (i, image, press = {}) => { out[i] = { image, ...press }; };
    for (let i = 0; i < 32; i++) put(i, D.svg(''));
    if (this.locked && !this.error) return out;
    if (this.error || !d) {
      if (this.error) { put(11, D.button('No')); put(12, D.button('data')); }
      return out;
    }
    put(24, D.button('Mac'), { go: {} }); put(31, D.limit(this.level), { go: { type: 'plan_usage' } });
    const item = this.open && d.wait.find((w) => w.key === this.open);
    if (item) this.card(item, put); else this.home(d, put, t);
    if (this.fx) {
      const age = t - this.fx.at;
      if (age > (this.fx.kind === 'ripple' ? 9 : 12)) this.fx = null;
      else for (let i = 0; i < 32; i++) {
        const layer = D.wave(i % 8, i >> 3, this.fx.from || 0, age, this.fx.kind === 'ripple' ? '#ffb340' : '#30d158');
        if (layer) out[i].image = D.over(out[i].image, layer);
      }
    }
    return out;
  }
  home(d, put, t) {
    const many = d.wait.length > 8, size = many ? 7 : 8, pages = Math.ceil(d.wait.length / size) || 1;
    if (this.page >= pages) this.page = 0;
    const from = this.page * size;
    d.wait.slice(from, from + size).forEach((w, i) => put(i, D.waiting(w, t), { go: this.route(w), act: () => { this.open = w.key; } }));
    if (many) put(7, D.more(d.wait.length - Math.min(size, d.wait.length - from)), { act: () => { this.page = (this.page + 1) % pages; } });
    d.sessions.forEach((s, i) => put(8 + i, D.session(s, t), { go: { type: 'project', projectId: String(s.bench), pane: 'terminal', subjectId: String(s.id) } }));
  }
  route(w) {
    const p = { type: 'project', projectId: String(w.bench), pane: w.session ? 'terminal' : 'board' };
    if (w.session) p.subjectId = String(w.session);
    if (w.ask) p.askId = String(w.ask);
    return p;
  }
  card(w, put) {
    const go = this.route(w), opts = (w.options || []).slice(0, 8);
    const body = w.kind === 'hand' ? 'Needs approval: ' + w.title : w.question || w.title;
    const room = opts.length ? 16 : 24;
    for (let i = 0; i < 24; i++) put(i, D.svg(''));
    D.tape(body, room).forEach((image, i) => put(i, image, { go }));
    opts.forEach((o, i) => put(16 + i, D.option(o, this.t), { go }));
    put(24, D.button('Back'), { act: () => { this.open = null; } });
    put(25, D.button('On Mac', [D.TONE.blue.a, D.TONE.blue.b]), { go });
  }
}
module.exports = { Screen };
