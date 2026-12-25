// The screen: what each of the 32 keys shows now and what its press does.
'use strict';
const D = require('./draw.js');
const LOOK = 'Look at this review on your Mac.';
const REASON = { questions: 'It has questions to answer.', open: 'The review has open points.' }; // any other: LOOK
const DOCUMENT = { spec: 'Spec', design: 'Design', plan: 'Plan' };
class Screen {
  constructor(answers) { this.answers = answers; this.t = 0; this.data = null; this.locked = false; this.level = null; this.error = ''; this.open = null; this.item = null; this.page = 0; this.fx = null; }
  update(data) {
    this.error = ''; this.locked = data.locked;
    this.answers.update(data);
    // The data before the lock is kept, so unlocking compares with it.
    if (data.locked) { this.fx = null; return; }
    const old = this.data; this.data = data;
    if (!old) return;
    const had = new Set(old.wait.map((w) => w.key)), has = new Set(data.wait.map((w) => w.key));
    const fresh = data.wait.findIndex((w) => !had.has(w.key));
    const closed = old.wait.some((w) => !has.has(w.key));
    this.item = data.wait.find((w) => w.key === this.open) || this.item;
    if (this.open && !has.has(this.open) && !this.held()) this.open = null;
    if (fresh >= 0) { this.page = 0; this.fx = { kind: 'ripple', from: Math.min(fresh, 7), at: this.t }; }
    else if (closed) this.fx = { kind: 'boom', at: this.t };
  }
  // The open ask left the list, but the result of its press is still to be shown.
  held() { return ['sending', 'sent', 'approved', 'closed', 'failed'].includes(this.answers.state(this.item.ask)?.name); }
  // The open ask shows what became of a press. No wave runs over it: a wave's colour would change the result's.
  result() { return !['allow', undefined].includes(this.answers.state(this.item.ask)?.name); }
  tick() {
    this.t++;
    for (const id of this.answers.tick()) if (this.open === 'a' + id) this.open = null;
    // Not sent is over: the ask is live again only if it still waits.
    if (this.open && !this.held() && !this.data.wait.some((w) => w.key === this.open)) this.open = null;
  }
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
    if (this.open) this.card(this.item, put); else this.home(d, put, t);
    if (this.open && this.result()) this.fx = null;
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
    d.wait.slice(from, from + size).forEach((w, i) => put(i, D.waiting(w, t), { go: this.route(w), act: () => { this.open = w.key; this.item = w; } }));
    if (many) put(7, D.more(d.wait.length - Math.min(size, d.wait.length - from)), { act: () => { this.page = (this.page + 1) % pages; } });
    d.sessions.forEach((s, i) => put(8 + i, D.session(s, t), { go: { type: 'project', projectId: String(s.bench), pane: 'terminal', subjectId: String(s.id) } }));
  }
  route(w) {
    const p = { type: 'project', projectId: String(w.bench), pane: w.session ? 'terminal' : 'board' };
    if (w.session) p.subjectId = String(w.session);
    if (w.ask) p.askId = String(w.ask);
    return p;
  }
  // One ask: its question on the first row, then an option a row with its description beside it, or a review's one row.
  card(w, put) {
    const go = this.route(w), s = w.ask ? this.answers.state(w.ask) : null;
    for (let i = 0; i < 32; i++) put(i, D.svg(''));
    D.tape(w.kind === 'hand' ? 'Needs approval: ' + w.title : (w.kind !== 'review' && w.question) || w.title, 8).forEach((image, i) => put(i, image, { go }));
    if (w.kind === 'review') this.review(w, s, go, put);
    else if (!w.quick) put(8, D.state('open'), { go });
    else if (!this.data.keyID && (!s || s.name === 'allow')) put(8, D.state('off'), { go });
    else this.options(w, s, put);
    put(23, D.button('Back'), { act: () => { this.open = null; } });
    put(31, D.button('On Mac', [D.TONE.blue.a, D.TONE.blue.b]), { go });
  }
  // Key 8 and the text beside it. A press that is on its way keeps its state, whatever the review becomes meanwhile.
  review(w, s, go, put) {
    const say = (words) => D.tape(words, 6).forEach((x, i) => put(9 + i, x)), pressed = s && s.name !== 'allow';
    if (!pressed && w.review !== 'ready') { put(8, D.state('open'), { go }); say(REASON[w.review] || LOOK); return; }
    if (!pressed && !this.data.keyID) { put(8, D.state('off'), { go }); return; }
    if (s) put(8, D.state(s.name)); else put(8, D.state('approve'), { act: () => this.answers.approve(w) });
    say(s?.name === 'failed' ? LOOK : `${DOCUMENT[w.docType] || 'Document'}. Read it on your Mac, then press.`);
  }
  // The card's order (OwnerAskQuickRow): recommended first. A press carries the stored index.
  options(w, s, put) {
    const best = (o) => o.recommended, order = [...w.options.filter(best), ...w.options.filter((o) => !best(o))];
    order.forEach((o, row) => {
      const at = 8 + row * 8;
      // Only a key drawn live answers: its state can end before the next frame draws it live again.
      if (!s) put(at, D.option(o.label, this.t), { act: () => this.answers.press(w, o.index) });
      else put(at, s.option === o.index ? D.state(s.name) : D.dimmed(o.label, this.t));
      D.tape([best(o) && 'Best pick.', o.description].filter(Boolean).join(' '), 6).forEach((x, i) => put(at + 1 + i, x));
    });
  }
}
module.exports = { Screen };
