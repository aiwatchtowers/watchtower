'use strict';
const { Screen } = require('./screen.js'), { Answerer } = require('./answer.js'), { KeyReader } = require('./key.js'), data = require('./data.js');
const arg = (k) => process.argv[process.argv.indexOf(k) + 1];
const ws = new WebSocket('ws://127.0.0.1:' + arg('-port'));
const cells = new Map(), sent = new Map(); // context -> key index, context -> the key as last drawn: its picture and its press
const send = (m) => ws.readyState === 1 && ws.send(JSON.stringify(m));
const log = (message) => send({ event: 'logMessage', payload: { message } });
const keys = new KeyReader({ log });
const called = (id) => (typeof id === 'number' ? 'ask ' + id : (id[0] === 'm' ? 'automation ' : 'request ') + id.slice(1));
const answers = new Answerer({
  keys, post: (json, id) => data.post(json).catch((e) => { log(`${called(id)} not sent: ${e.message}`); throw e; })
});
const screen = new Screen(answers);
let failing = '', unread = '', unlisted = '', timer = null, fast = false;
function frame() { screen.tick(); draw(); }
function draw() {
  if (!cells.size) return;
  const keys = screen.keys();
  for (const [context, i] of cells) {
    const image = keys[i].image, same = sent.get(context)?.image === image;
    sent.set(context, keys[i]);
    if (same) continue;
    send({ event: 'setImage', context, payload: { image: 'data:image/svg+xml;charset=utf8,' + encodeURIComponent(image), target: 0 } });
  }
}
// Twice a second while a result is unknown: it shows soon, and a late write shows before Not sent is over.
function schedule() {
  clearTimeout(timer);
  fast = screen.unsettled; timer = setTimeout(poll, fast ? 500 : 2000);
}
async function poll() {
  timer = null;
  try {
    const { watch, requests, reply } = screen.wants(), got = await data.snapshot(watch, undefined, requests, reply);
    const { place } = screen;
    screen.update(got); failing = '';
    if (screen.place !== place) draw(); // not at the next frame: a press may come first
    if (!got.locked) { // a locked read says nothing of the rest
      if (got.requestError && got.requestError !== unread) log('requests not read: ' + got.requestError);
      unread = got.requestError || '';
      if (got.automationError && got.automationError !== unlisted) log('automations not read: ' + got.automationError);
      unlisted = got.automationError || '';
    }
  }
  catch (e) { screen.error = 'x'; draw(); if (failing !== e.message) log('read failed: ' + (failing = e.message)); }
  schedule();
}
async function limits() {
  try { screen.limits(await data.limits()); } catch (e) { screen.limits({ claude: null, codex: null }); log('limits failed: ' + e.message); }
  setTimeout(limits, 60000);
}
// One at a time, in the order of the presses: the Mac ends on the last one. Each command has a time limit, and a failure ends here.
let shows = Promise.resolve();
const show = (...press) => (shows = shows.then(() => open(...press)));
// Shows a payload on the Mac; the logo's key starts the app when it does not run.
async function open(go, k, context) {
  let what = 'show';
  try {
    await data.show(go).catch((e) => {
      if (!k.launch || e.message !== 'Watchtower is not running') throw e;
      what = 'launch';
      return data.launch();
    });
  } catch (e) { send({ event: 'showAlert', context }); log(`${what} failed: ${e.message}`); }
}
ws.onopen = () => { send({ event: arg('-registerEvent'), uuid: arg('-pluginUUID') }); poll(); limits(); setInterval(frame, 250); };
ws.onclose = () => process.exit(0);
process.on('SIGTERM', () => process.exit(0));
process.on('exit', () => keys.stop()); // every way out: macOS's dialog must not outlive the plugin
ws.onmessage = async ({ data: raw }) => {
  const m = JSON.parse(raw);
  if (m.event === 'willAppear') { const c = m.payload.coordinates; if (c && c.row < 4 && c.column < 8) { cells.set(m.context, c.row * 8 + c.column); sent.delete(m.context); } }
  if (m.event === 'willDisappear') { cells.delete(m.context); sent.delete(m.context); }
  if (m.event === 'keyDown' && !screen.locked) { // the keys go blank only at the next frame
    const k = sent.get(m.context); // what the key shows, not what a newer read would put there
    if (!k) return;
    let go = k.go;
    if (k.act) { go = k.act() || go; frame(); if (timer && !fast && screen.unsettled) schedule(); }
    if (go) await show(go, k, m.context);
  }
};
