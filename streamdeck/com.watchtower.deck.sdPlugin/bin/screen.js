// The screen: what each of the 32 keys shows now and what its press does.
'use strict';
const D = require('./draw.js'), { noAllow } = require('./request.js');
const LOOK = 'Look at this review on your Mac.';
const REASON = { questions: 'It has questions to answer.', open: 'The review has open points.' }; // any other: LOOK
const DOCUMENT = { spec: 'Spec', design: 'Design', plan: 'Plan' };
// The Answerer's name for what an item asks: an ask's number, or 'r' and a request's. An agent without a request has none.
const stateID = (w) => (w.request ? 'r' + w.request : w.ask);
class Screen {
  constructor(answers) { this.answers = answers; this.t = 0; this.data = null; this.seen = new Map(); this.answered = new Set(); this.locked = false; this.level = null; this.error = ''; this.open = null; this.item = null; this.page = 0; this.fx = null; }
  update(data) {
    this.error = ''; this.locked = data.locked;
    this.answers.update(data);
    // The data before the lock is kept, so unlocking compares with it.
    if (data.locked) { this.fx = null; return; }
    const first = !this.data, { fresh, closed } = this.compare(data);
    this.data = data;
    if (first) return;
    this.follow();
    if (fresh >= 0) { this.page = 0; this.fx = { kind: 'ripple', from: Math.min(fresh, 7), at: this.t }; }
    else if (closed) this.fx = { kind: 'boom', at: this.t };
  }
  // What is new in this read, by its place in the list, and whether something left. An agent is one item with its
  // request and without it: the hook writes its state before the request, and a read of the requests can fail.
  compare(data) {
    const had = this.seen, agents = new Set(data.wait.filter((w) => w.kind === 'hand').map((w) => w.session));
    // Agents the last good read left out as answered. While the requests cannot be read they are back on the row, but are not news.
    this.answered = data.requestError ? new Set([...this.answered].filter((id) => agents.has(id))) : data.answered || new Set();
    this.seen = new Map(); // item -> its request, kept while a read has the agent without one
    let fresh = -1;
    data.wait.forEach((w, i) => {
      const hand = w.kind === 'hand', id = hand ? 'p' + w.session : w.key, before = had.get(id);
      if (hand && this.answered.has(w.session)) return;
      if (fresh < 0 && (!had.has(id) || (w.request && before && w.request !== before))) fresh = i;
      this.seen.set(id, w.request || before);
    });
    return { fresh, closed: [...had.keys()].some((id) => !this.seen.has(id)) };
  }
  // The open screen after a read, and after a state's time is over.
  follow() {
    if (!this.open) return;
    const w = this.item, agent = w.kind === 'hand' && this.data.wait.find((x) => x.kind === 'hand' && x.session === w.session);
    const now = w.kind === 'hand' && !w.request ? agent : this.data.wait.find((x) => x.key === this.open);
    if (now) { this.item = now; this.open = now.key; return; } // an agent takes its request when that arrives
    if (this.result()) return; // it left the list, but the result of its press is still to be shown
    if (w.request) {
      const status = this.data.requests?.get(w.request);
      // Not read: the screen stays as it is until a read has this request, but a newer one of the agent already closes it.
      if (status === undefined && !agent?.request) return;
      if (status !== 'pending' || agent?.request) { this.answers.end(w, status); return; }
    }
    this.open = null;
  }
  // The requests to look up in the next read: the open one, and those whose result is unknown.
  get requests() { return [...new Set([...(this.open && this.item.request ? [this.item.request] : []), ...this.answers.watchRequests])]; }
  // The open item shows what became of a press. No wave runs over it: a wave's colour would change the result's.
  result() { return !['allow', undefined].includes(this.answers.state(stateID(this.item))?.name); }
  tick() {
    this.t++;
    for (const id of this.answers.tick()) if (this.open && stateID(this.item) === id) this.open = null;
    this.follow(); // Not sent is over: the keys are live again only if the item still waits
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
  // One item in the list: an agent's request, an ask, or an agent that only the Mac can answer.
  card(w, put) {
    const go = this.route(w);
    for (let i = 0; i < 32; i++) put(i, D.svg(''));
    if (w.request) this.request(w, go, put); else this.ask(w, go, put);
    put(23, D.button('Back'), { act: () => { this.open = null; } });
    put(31, D.button('On Mac', [D.TONE.blue.a, D.TONE.blue.b]), { go });
  }
  // The tool and the agent's title, the request's own text on the two middle rows, Allow and Deny below.
  request(w, go, put) {
    const s = this.answers.state(stateID(w)), why = noAllow(w);
    put(0, D.tool(w.tool));
    D.tape(w.title, 7).forEach((image, i) => put(1 + i, image, { go }));
    D.request(w.summary).forEach((image, i) => put(8 + i, image));
    if (why) D.tape(why, 4).forEach((image, i) => put(27 + i, image));
    if (!this.data.keyID && (!s || s.name === 'allow')) put(24, D.state('off'), { go });
    else if (s) put(s.option === 'deny' ? 26 : 24, D.state(s.name)); // the other key is dark and does nothing
    else {
      if (why) put(24, D.state('open'), { go }); else put(24, D.state('allowOnce'), { act: () => this.answers.decide(w, 'allow') });
      put(26, D.state('deny'), { act: () => this.answers.decide(w, 'deny') });
    }
  }
  // One ask: its question on the first row, then an option a row with its description beside it, or a review's one row.
  ask(w, go, put) {
    const s = w.ask ? this.answers.state(w.ask) : null;
    D.tape(w.kind === 'hand' ? 'Needs approval: ' + w.title : (w.kind !== 'review' && w.question) || w.title, 8).forEach((image, i) => put(i, image, { go }));
    if (w.kind === 'review') this.review(w, s, go, put);
    else if (!w.quick) put(8, D.state('open'), { go });
    else if (!this.data.keyID && (!s || s.name === 'allow')) put(8, D.state('off'), { go });
    else this.options(w, s, put);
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
