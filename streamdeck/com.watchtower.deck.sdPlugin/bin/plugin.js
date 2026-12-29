'use strict';
const { Screen } = require('./screen.js'), { Answerer } = require('./answer.js'), { KeyReader } = require('./key.js'), { Sleeper, watch } = require('./sleep.js'), data = require('./data.js');
const net = require('node:net'), { readLoad } = require('./load.js');
const arg = (k) => process.argv[process.argv.indexOf(k) + 1];
const ws = new WebSocket('ws://127.0.0.1:' + arg('-port'));
const cells = new Map(), sent = new Map(); // context -> key index, context -> the key as last drawn: its picture and its press
const send = (m) => ws.readyState === 1 && ws.send(JSON.stringify(m));
const log = (message) => send({ event: 'logMessage', payload: { message } });
const keys = new KeyReader({ log });
const called = (id) => (typeof id === 'number' ? 'ask ' + id : (id[0] === 'm' ? 'automation ' : 'request ') + id.slice(1));
const answers = new Answerer({
  keys, post: (json, id) => data.post(json).catch((e) => { log(`${called(id)} not sent: ${e.message}`); throw e; }),
  onRefused: () => show({}, {}) // the app comes forward if it runs; its Settings say why it gave no key
});
const screen = new Screen(answers), sleeper = new Sleeper();
screen.locked = true; // until the lock is read once: no count, name or limit
let failing = '', unread = '', unlisted = '', timer = null, fast = false;
const asleep = () => sleeper.state === 'asleep';
function frame() {
  const slept = asleep();
  screen.tick(); sleeper.tick();
  if (slept && !asleep()) soon(); // the sleep was cancelled
  draw();
}
function draw() {
  if (!cells.size) return;
  const keys = sleeper.picture()?.map((image) => ({ image })) ?? screen.keys();
  for (const [context, i] of cells) {
    const image = keys[i].image, same = sent.get(context)?.image === image;
    sent.set(context, keys[i]);
    if (same) continue;
    send({ event: 'setImage', context, payload: { image: 'data:image/svg+xml;charset=utf8,' + encodeURIComponent(image), target: 0 } });
  }
}
// data.js writes the messages of an Error; the engine's own, such as a TypeError's, can quote a value.
const why = (e) => (e.name === 'Error' ? e.message : e.name);
// Twice a second while a result is unknown: it shows soon, and a late write shows before Not sent is over.
function schedule() {
  clearTimeout(timer);
  fast = screen.unsettled; timer = setTimeout(poll, fast ? 500 : 2000);
}
// Only the newest poll counts. `hurried`: it did not wait for its turn. `again`: a line came during such a poll.
let polls = 0, hurried = false, again = false;
// `doubt`: a lock line came during this poll, so an answer that is not "locked" can be older than the lock. It is dropped and the
// lock is read again, but never twice in a row: any program can post the notification.
let doubt = false, dropped = false;
const late = (locked) => (dropped = doubt && !dropped && !locked);
function retry() { rest(); return poll(true); } // the Mac may be locked: no limits are read until the answer
async function poll(now = false) {
  clearTimeout(timer); timer = null;
  hurried = now; again = doubt = false;
  const mine = ++polls;
  try {
    const { watch, requests, reply } = screen.wants(), got = await data.snapshot(watch, undefined, requests, reply);
    if (mine !== polls) return;
    if (late(got.locked)) return retry();
    const { place } = screen;
    lock(got.locked);
    screen.update(got); failing = '';
    if (got.locked || screen.place !== place) draw(); // not at the next frame: a press may come first
    if (!got.locked) { // a locked read says nothing of the rest
      if (got.requestError && got.requestError !== unread) log('requests not read: ' + got.requestError);
      unread = got.requestError || '';
      if (got.automationError && got.automationError !== unlisted) log('automations not read: ' + got.automationError);
      unlisted = got.automationError || '';
    }
  } catch (e) {
    if (mine !== polls) return;
    if (late(false)) return retry();
    if (e.locked === false) lock(false); // the lock was read and the rest was not
    else if (!screen.locked) { rest(); screen.limits({ claude: null, codex: null }); screen.measured(null); } // nobody knows: no limits until it is
    screen.error = 'x'; screen.leave(); draw();
    if (failing !== why(e)) log('read failed: ' + (failing = why(e)));
  }
  hurried = false;
  if (again) poll(true); else schedule();
}
// Polls now, also when a slow poll is under way: that one began too early to know. One such poll at a time.
function soon() {
  if (asleep()) return;
  if (hurried) again = true; else poll(true);
}
// A lock line during a hurried poll. That one may have read the lock before it, and can wait 8 s for the session host or the
// database with the names on the keys, so the lock is read alone. Only "locked" counts, and it ends that poll. One read at a time.
let peeking = false, missed = false;
async function peek() {
  if (peeking) { missed = true; return; }
  peeking = true;
  const mine = polls, locked = await data.isLocked().catch(() => false);
  peeking = false;
  if (locked && mine === polls) {
    polls++; hurried = again = dropped = missed = false;
    lock(true); screen.update({ locked: true }); failing = ''; draw();
    schedule();
  } else if (missed) { missed = false; if (hurried) peek(); } // a line came during the read
}
// What a read said of the lock.
function lock(locked) {
  if (locked && !screen.locked) away++;
  sleeper.lock(locked); screen.locked = locked;
  if (locked) rest(); else if (!reading) { reading = true; limits(); }
}
// The limits are read while the Mac is known to be unlocked: at once, then every minute.
let reading = false, limitTimer = null, limitReads = 0;
async function limits() {
  const mine = ++limitReads;
  let level = { claude: null, codex: null }, failed = '';
  try { level = await data.limits(); } catch (e) { failed = why(e); }
  if (mine !== limitReads) return; // the Mac locked or fell asleep: the old numbers stay
  screen.limits(level);
  if (failed) log('limits failed: ' + failed);
  limitTimer = setTimeout(limits, 60000);
}
function rest() { reading = false; limitReads++; clearTimeout(limitTimer); }
// The Mac's load is read every 8th frame, 2 s, while its keys are drawn and the Mac is known to be unlocked; at once when that begins.
// Until it is on, and once it is off, a read comes every 30 s: people who do not use it pay next to nothing.
// It is beside the poll, so a slow daemon holds nothing up.
let frames = 0, asking = false; // frames until the next read
const looking = () => reading && screen.bottom && !sleeper.picture() && [27, 28, 29].some((i) => [...cells.values()].includes(i));
async function load() {
  if (!looking()) { frames = 0; return; }
  if (frames-- > 0 || asking) return;
  frames = 7; asking = true;
  const got = await readLoad(net.connect, data.workspace, log);
  asking = false;
  if (!looking()) return; // the keys went away meanwhile, and the next look reads again
  screen.measured(got);
  if (screen.load === 'off') frames = 119;
}
// The Mac falls asleep in a second. No poll starts until it wakes, and one under way is dropped.
function sleep() {
  clearTimeout(timer); timer = null;
  polls++; away++; hurried = again = dropped = false;
  rest();
  sleeper.asleep(); screen.leave();
  sent.clear(); // to every key, also one that has this picture
  draw();
}
function wake() { sleeper.awake(); soon(); }
// Any program can post the notification behind a line, so a lock line changes nothing by itself.
function heard(line) {
  if (line === 'lock') { doubt = true; if (hurried) peek(); }
  if (line === 'lock' || line === 'unlock') soon();
  if (line === 'sleep') sleep();
  if (line === 'wake') wake();
}
let helper = null; // it starts with the socket: a failure is logged there
// One at a time, in the order of the presses: the Mac ends on the last one. Each command has a time limit, and a failure ends here.
// `away` counts the locks and the sleeps: what still waits then is dropped, and nothing is started or marked over the logo.
let shows = Promise.resolve(), away = 0;
function show(...press) {
  const mine = away, here = () => mine === away;
  return (shows = shows.then(() => (here() ? open(here, ...press) : undefined)));
}
// Shows a payload on the Mac; the logo's key starts the app when it does not run. `context`: the key that a failure is marked on, if one asked for this.
async function open(here, go, k, context) {
  let what = 'show';
  try {
    await data.show(go).catch((e) => {
      if (!k.launch || !here() || e.message !== 'Watchtower is not running') throw e;
      what = 'launch';
      return data.launch();
    });
  } catch (e) { if (here() && context) send({ event: 'showAlert', context }); log(`${what} failed: ${e.message}`); }
}
ws.onopen = () => { send({ event: arg('-registerEvent'), uuid: arg('-pluginUUID') }); poll(); setInterval(() => { frame(); load(); }, 250); helper = watch({ onLine: heard, log }); };
ws.onclose = () => process.exit(0);
process.on('SIGTERM', () => process.exit(0));
process.on('exit', () => { keys.stop(); helper?.stop(); }); // every way out: neither a key read nor the helper outlives the plugin
ws.onmessage = async ({ data: raw }) => {
  const m = JSON.parse(raw);
  if (m.event === 'willAppear') { const c = m.payload.coordinates; if (c && c.row < 4 && c.column < 8) { cells.set(m.context, c.row * 8 + c.column); sent.delete(m.context); } }
  if (m.event === 'willDisappear') { cells.delete(m.context); sent.delete(m.context); }
  if (m.event === 'systemDidWakeUp') wake();
  if (m.event === 'keyDown' && asleep()) { if (sleeper.wakes) wake(); } // and nothing else
  else if (m.event === 'keyDown' && !screen.locked && !sleeper.picture()) { // a key keeps its press until it is drawn again
    const k = sent.get(m.context); // what the key shows, not what a newer read would put there
    if (!k) return;
    let go = k.go;
    if (k.act) { go = k.act() || go; frame(); if (timer && !fast && screen.unsettled) schedule(); }
    if (go) await show(go, k, m.context);
  }
};
