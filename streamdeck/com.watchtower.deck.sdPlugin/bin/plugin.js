'use strict';
const { Screen } = require('./screen.js'), data = require('./data.js');
const arg = (k) => process.argv[process.argv.indexOf(k) + 1];
const ws = new WebSocket('ws://127.0.0.1:' + arg('-port')), screen = new Screen();
const cells = new Map(), sent = new Map(); // context -> key index, context -> last picture
const send = (m) => ws.readyState === 1 && ws.send(JSON.stringify(m));
const log = (message) => send({ event: 'logMessage', payload: { message } });
let failing = '';
const PROFILE = 'profiles/Watchtower';
function frame() {
  screen.tick();
  if (!cells.size) return;
  const keys = screen.keys();
  for (const [context, i] of cells) {
    const image = keys[i].image;
    if (sent.get(context) === image) continue;
    sent.set(context, image);
    send({ event: 'setImage', context, payload: { image: 'data:image/svg+xml;charset=utf8,' + encodeURIComponent(image), target: 0 } });
  }
}
async function poll() {
  try { screen.update(await data.snapshot()); failing = ''; }
  catch (e) { screen.error = 'x'; if (failing !== e.message) log('read failed: ' + (failing = e.message)); }
  setTimeout(poll, 2000);
}
async function limits() {
  try { screen.level = await data.week(); } catch (e) { log('limits failed: ' + e.message); }
  setTimeout(limits, 60000);
}
ws.onopen = () => { send({ event: arg('-registerEvent'), uuid: arg('-pluginUUID') }); poll(); limits(); setInterval(frame, 250); };
ws.onclose = () => process.exit(0);
ws.onmessage = async ({ data: raw }) => {
  const m = JSON.parse(raw);
  if (m.event === 'willAppear') { const c = m.payload.coordinates; if (c && c.row < 4 && c.column < 8) { cells.set(m.context, c.row * 8 + c.column); sent.delete(m.context); } }
  if (m.event === 'willDisappear') { cells.delete(m.context); sent.delete(m.context); }
  if (m.event === 'keyDown') {
    const k = screen.keys()[cells.get(m.context)];
    if (!k) return;
    if (k.act) { k.act(); frame(); }
    if (k.go) try { await data.show(k.go); } catch (e) { send({ event: 'showAlert', context: m.context }); log('show failed: ' + e.message); }
  }
};
