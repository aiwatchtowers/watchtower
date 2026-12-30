// The screen: what each of the 32 keys shows now and what its press does.
'use strict';
const D = require('./draw.js'), { Follow } = require('./follow.js'), { Others, identity } = require('./others.js'), { noAllow } = require('./request.js'), { Launcher, openRun } = require('./launch.js');
const LOOK = 'Look at this review on your Mac.';
const REASON = { questions: 'It has questions to answer.', open: 'The review has open points.' }; // any other: LOOK
const PRESSURE = new Map([['normal', D.TONE.green.c], ['warning', D.TONE.orange.c], ['critical', D.TONE.red.c]]), UNKNOWN = '#9aa1ae'; // any other pressure: a neutral ring
const DOCUMENT = { spec: 'Spec', design: 'Design', plan: 'Plan' };
// The Answerer's name for what an item asks: an ask's number, or 'r' and a request's. An agent without a request has none.
const stateID = (w) => (w.request ? 'r' + w.request : w.ask);
// The items of one page, how many are on the others, and the page after it. `turn` is cut to the pages there are.
function page(items, size, turn) {
  if (items.length <= size) return { shown: items, rest: 0, turn: 0, next: 0 };
  const room = size - 1, pages = Math.ceil(items.length / room), at = Math.min(turn, pages - 1), shown = items.slice(at * room, (at + 1) * room);
  return { shown, rest: items.length - shown.length, turn: at, next: (at + 1) % pages };
}
class Screen {
  constructor(answers, { now = Date.now } = {}) {
    this.answers = answers; this.now = now; this.t = 0;
    this.launches = new Launcher({ keys: answers.keys, post: answers.post, now: answers.now, random: answers.random, onRefused: answers.onRefused });
    this.data = null; this.locked = false; this.error = ''; this.level = { claude: null, codex: null };
    this.load = 'off'; // see measured()
    this.seen = new Map(); this.answered = new Set(); this.listed = false; // see compare()
    this.open = null; this.item = null; this.fx = null;
    this.follows = new Follow(); this.others = new Others({ now }); this.show('picker');
  }
  get bench() { return this.follows.bench; }
  // Which screen is up, with which open item, and which workbenches there are. When a read changes it, the keys drawn before lead nowhere.
  get place() { return JSON.stringify([this.view, this.bench, this.open, this.data?.benches.map((b) => b.id)]); }
  get unsettled() { return this.answers.unsettled || this.launches.unsettled; }
  // What the next read looks up.
  wants() { return { watch: this.answers.watch, requests: this.requests, reply: this.launches.wantsReply }; }
  limits(level) { this.level = level; }
  // What load.js read. No answer is a dash only when the last answer was "on": the keys of a load that is off, or was never on, stay dark.
  measured(load) { if (load || this.load !== 'off') this.load = load; }
  // `bench`, `sessions` or `picker`, on its first pages. An open ask stays over it. A wave belongs to the screen it began on.
  // `read`: a read brought it, not the owner, whose finger may be on its way to the second press.
  show(view, { read = false } = {}) {
    this.view = view; this.fx = null; this.launches.leave();
    if (read) this.launches.retire(); else this.launches.cancel();
    this.page = this.autoPage = this.sessionPage = this.benchPage = this.pickPage = 0; this.settle();
  }
  // The keys go away or change their meaning: a press whose key is still being read is not sent. One that was sent keeps its result.
  leave() { this.answers.leave(); this.launches.leave(); }
  // A view with nothing to show falls back. Every change of the view or the workbench ends here.
  settle() {
    if (this.bench === null) this.view = 'picker';
    else if (this.view === 'sessions' && this.sessions(this.bench).length < 9) this.view = 'bench';
    this.others.look(this.onScreen);
  }
  // The workbench whose items Others leaves out: the one on screen. null on the picker.
  get onScreen() { return this.view === 'picker' ? null : this.bench; }
  // The owner chooses a workbench on the deck.
  enter(bench) { this.follows.choose(bench, this.now()); this.show('bench'); }
  sessions(bench) { return this.data.sessions.filter((s) => s.bench === bench); }
  // The first row of one workbench: what waits for the owner there. null: the personal approvals.
  waits(bench) { return [...this.data.wait, ...this.data.approvals].filter((w) => w.bench === bench); }
  update(data) {
    if (this.error) this.launches.retire(); // No data was up: a new screen, which a read brought
    this.error = ''; this.locked = data.locked;
    this.answers.update(data); this.launches.update(data);
    // The data before the lock is kept, so unlocking compares with it.
    if (data.locked) { this.fx = null; return; }
    const first = !this.data, { view } = this, { fresh, closed } = this.compare(data);
    this.data = data;
    const switched = this.follows.update(data.published, data.benches);
    if (switched) this.show('bench', { read: true }); else this.settle();
    const all = [null, ...data.benches.map((b) => b.id)].flatMap((id) => this.waits(id));
    this.others.update(all, this.onScreen, { fresh: first ? new Set() : fresh, known: this.seen });
    if (first) return;
    this.follow();
    if (switched || view !== 'bench') return; // a wave belongs to the view the owner had before this read
    const from = this.waits(this.bench).findIndex((w) => fresh.has(w.key));
    if (from >= 0) { this.page = 0; this.fx = { kind: 'ripple', from: Math.min(from, 7), at: this.t }; }
    else if (closed.has(this.bench)) this.fx = { kind: 'boom', at: this.t };
  }
  // The keys of what is new in this read, and the workbenches something left. An agent is one item with its
  // request and without it: the hook writes its state before the request, and a read of the requests can fail.
  compare(data) {
    const had = this.seen, agents = new Set(data.wait.filter((w) => w.kind === 'hand').map((w) => w.session)), fresh = new Set();
    // Agents the last good read left out as answered. While the requests cannot be read they are back on the row, but are not news.
    this.answered = data.requestError ? new Set([...this.answered].filter((id) => agents.has(id))) : data.answered || new Set();
    this.seen = new Map(); // item -> its workbench, and its request, kept while a read has the agent without one
    for (const w of [...data.wait, ...data.approvals]) {
      const hand = w.kind === 'hand', id = identity(w), before = had.get(id);
      if (hand && this.answered.has(w.session)) continue;
      const known = before || (w.kind === 'run' && !this.listed); // the first list of approvals is not news
      if (!known || (w.request && before?.request && w.request !== before.request)) fresh.add(w.key);
      this.seen.set(id, { bench: w.bench, request: w.request || before?.request });
    }
    this.listed ||= !!data.automations;
    // Without the automations nothing is known of the approvals: they did not leave.
    if (!data.automations) for (const [id, w] of had) if (id[0] === 'm') this.seen.set(id, w);
    return { fresh, closed: new Set([...had].filter(([id]) => !this.seen.has(id)).map(([, w]) => w.bench)) };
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
  result() { return !!this.answers.state(stateID(this.item)); }
  tick() {
    this.t++;
    this.launches.tick();
    for (const id of this.answers.tick()) if (this.open && stateID(this.item) === id) this.open = null;
    this.follow(); // Not sent is over: the keys are live again only if the item still waits
  }
  // [{ image, go?, act?, launch? }] — go: a payload for the app; act: a change of the deck's own screen, which may return a payload
  // to show; launch: the press starts the app when it does not run.
  keys() {
    const t = this.t, d = this.data, out = [];
    const put = (i, image, press = {}) => { out[i] = { image, ...press }; };
    for (let i = 0; i < 32; i++) put(i, D.svg(''));
    if (this.locked && !this.error) return out;
    if (this.error || !d) {
      if (this.error) { put(11, D.button('No')); put(12, D.button('data')); if (!this.locked) this.app(put); }
      return this.forgetful(out);
    }
    if (this.open) this.card(this.item, put);
    else {
      if (this.view === 'picker') this.picker(d, put, t); else if (this.view === 'sessions') this.all(put, t); else this.home(d, put, t);
      this.app(put); this.places(put, t);
    }
    if (this.open && this.result()) this.fx = null;
    if (this.fx) {
      const age = t - this.fx.at;
      if (age > (this.fx.kind === 'ripple' ? 9 : 12)) this.fx = null;
      else for (let i = 0; i < 32; i++) {
        const layer = D.wave(i % 8, i >> 3, this.fx.from || 0, age, this.fx.kind === 'ripple' ? '#ffb340' : '#30d158');
        if (layer) out[i].image = D.over(out[i].image, layer);
      }
    }
    return this.forgetful(out);
  }
  // While a key waits for its second press, every other one forgets that, a blank one too, and then does its own work.
  forgetful(out) {
    const { asked } = this.launches;
    if (asked) out.forEach((k, i) => { const { act } = k; if (i !== asked.at) k.act = () => { this.launches.cancel(); return act?.(); }; });
    return out;
  }
  // One band of keys from `first`. `turn` names the field with its page; More is its last key and turns only this band.
  band(put, first, size, items, turn, key) {
    const p = page(items, size, this[turn]);
    this[turn] = p.turn;
    p.shown.forEach((x, i) => put(first + i, ...key(x, first + i)));
    if (p.rest) put(first + size - 1, D.more(p.rest), { act: () => { this[turn] = p.next; this.leave(); } });
  }
  // One workbench: what waits, its sessions, its automations.
  home(d, put, t) {
    const sessions = this.sessions(this.bench), many = sessions.length > 8;
    this.band(put, 0, 8, this.waits(this.bench), 'page', (w) => (w.kind === 'run' ? this.approval(w, null, t) : [D.waiting(w, t), { go: this.route(w), act: () => this.openItem(w) }]));
    sessions.slice(0, many ? 7 : 8).forEach((s, i) => put(8 + i, ...this.session(s, t)));
    if (many) put(15, D.all(sessions.length), { act: () => this.show('sessions') });
    this.band(put, 16, 8, (d.automations || []).filter((a) => a.bench === this.bench), 'autoPage', (a, at) => this.automation(a, null, t, at));
  }
  all(put, t) {
    this.band(put, 0, 23, this.sessions(this.bench), 'sessionPage', (s) => this.session(s, t));
    put(23, D.button('Back'), { act: () => this.show('bench') });
  }
  // Every workbench, then the personal approvals and every automation.
  picker(d, put, t) {
    this.band(put, 0, 16, d.benches, 'benchPage', ({ id, name }) => {
      const live = this.sessions(id).filter((s) => s.live);
      const image = D.bench({ name, live: live.length, waits: this.waits(id).length, work: live.some((s) => s.face === 'work') }, t);
      return [image, { go: { type: 'project', projectId: String(id), pane: 'board' }, act: () => this.enter(id) }];
    });
    this.band(put, 16, 8, [...this.waits(null), ...(d.automations || [])], 'pickPage', (a, at) => (a.kind === 'run' ? this.approval(a, 'Personal', t) : this.automation(a, a.where, t, at)));
  }
  session(s, t) { return [D.session(s, t), { go: { type: 'project', projectId: String(s.bench), pane: 'terminal', subjectId: String(s.id) } }]; }
  approval(w, where, t) { return [D.auto({ label: w.title, where, look: 'waits' }, t), { go: openRun(w.automation, w.id) }]; }
  // Only a key drawn live starts it: a state can end before the next frame draws the key live again.
  automation(a, where, t, at) {
    const look = this.launches.look(a, at), press = () => ({ act: () => this.launches.press(a, at, look === 'runAgain') });
    return [D.auto({ label: a.label, where, look }, t), look === 'ready' || look === 'runAgain' ? press() : this.launches.goTo(a)];
  }
  // Whether keys() draws the row of app().
  get bottom() { return !this.locked && (!!this.error || (!!this.data && !this.open)); }
  // The keys of the bottom row that need no data of the deck: the app, the Mac's load, and the limits.
  app(put) {
    put(24, D.logo(), { go: {}, launch: true });
    if (this.load !== 'off') {
      const { cpu = null, ram = null, ssd = null, pressure } = this.load ?? {}, go = { type: 'mac_load' };
      put(27, D.plan('CPU', cpu), { go }); put(28, D.plan('RAM', ram, PRESSURE.get(pressure) ?? UNKNOWN), { go }); put(29, D.plan('SSD', ssd), { go });
    }
    put(30, D.plan('Claude', this.level.claude), { go: { type: 'plan_usage' } }); put(31, D.plan('Codex', this.level.codex), { go: { type: 'plan_usage' } });
  }
  // The workbenches, and what waits outside the one on screen: on the picker, everywhere.
  places(put, t) {
    const picking = this.view === 'picker', { count, blinks } = this.others;
    put(25, D.benches(picking), this.bench === null ? {} : { act: () => this.show(picking ? 'bench' : 'picker') });
    put(26, D.others(count, t, blinks), count ? { act: () => this.visit(this.others.next()) } : {});
  }
  // What the item's own key does in its workbench. A personal approval has none, so the screen stays.
  visit(w) {
    if (!w) return undefined; // it left after the key was drawn
    if (w.bench !== null) this.enter(w.bench);
    if (w.kind === 'run') return openRun(w.automation, w.id);
    return this.openItem(w);
  }
  // An item of the first row on the deck; returns where the Mac shows it.
  openItem(w) { this.open = w.key; this.item = w; this.launches.leave(); return this.route(w); }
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
    put(23, D.button('Back'), { act: () => { this.open = null; this.answers.leave(); } });
    put(31, D.button('On Mac', [D.TONE.blue.a, D.TONE.blue.b]), { go });
  }
  // The tool and the agent's title, the request's own text on the two middle rows, Allow and Deny below.
  request(w, go, put) {
    const s = this.answers.state(stateID(w)), why = noAllow(w);
    put(0, D.tool(w.tool));
    D.tape(w.title, 7).forEach((image, i) => put(1 + i, image, { go }));
    D.request(w.summary).forEach((image, i) => put(8 + i, image));
    if (why) D.tape(why, 4).forEach((image, i) => put(27 + i, image));
    if (!this.data.keyID && !s) put(24, D.state('off'), { go });
    else if (s) put(s.option === 'deny' ? 26 : 24, D.state(s.name)); // the other key is dark and does nothing
    else {
      if (why) put(24, D.state('open'), { go }); else put(24, D.state('allowOnce'), { act: () => { this.answers.decide(w, 'allow'); } });
      put(26, D.state('deny'), { act: () => { this.answers.decide(w, 'deny'); } });
    }
  }
  // One ask: its question on the first row, then an option a row with its description beside it, or a review's one row.
  ask(w, go, put) {
    const s = w.ask ? this.answers.state(w.ask) : null;
    D.tape(w.kind === 'hand' ? 'Needs approval: ' + w.title : (w.kind !== 'review' && w.question) || w.title, 8).forEach((image, i) => put(i, image, { go }));
    if (w.kind === 'review') this.review(w, s, go, put);
    else if (!w.quick) put(8, D.state('open'), { go });
    else if (!this.data.keyID && !s) put(8, D.state('off'), { go });
    else this.options(w, s, put);
  }
  // Key 8 and the text beside it. A press that is on its way keeps its state, whatever the review becomes meanwhile.
  review(w, s, go, put) {
    const say = (words) => D.tape(words, 6).forEach((x, i) => put(9 + i, x));
    if (!s && w.review !== 'ready') { put(8, D.state('open'), { go }); say(REASON[w.review] || LOOK); return; }
    if (!s && !this.data.keyID) { put(8, D.state('off'), { go }); return; }
    if (s) put(8, D.state(s.name)); else put(8, D.state('approve'), { act: () => { this.answers.approve(w); } });
    say(s?.name === 'failed' ? LOOK : `${DOCUMENT[w.docType] || 'Document'}. Read it on your Mac, then press.`);
  }
  // The card's order (OwnerAskQuickRow): recommended first. A press carries the stored index.
  options(w, s, put) {
    const best = (o) => o.recommended, order = [...w.options.filter(best), ...w.options.filter((o) => !best(o))];
    order.forEach((o, row) => {
      const at = 8 + row * 8;
      // Only a key drawn live answers: its state can end before the next frame draws it live again.
      if (!s) put(at, D.option(o.label, this.t), { act: () => { this.answers.press(w, o.index); } });
      else put(at, s.option === o.index ? D.state(s.name) : D.dimmed(o.label, this.t));
      D.tape([best(o) && 'Best pick.', o.description].filter(Boolean).join(' '), 6).forEach((x, i) => put(at + 1 + i, x));
    });
  }
}
module.exports = { Screen };
