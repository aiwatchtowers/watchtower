// How loaded the Mac is: the daemon's command mac_load.get, asked over its socket (internal/tower/socket.go).
// A read starts no process. `workspace`, which finds the folder, starts one: for the first read, and at most once a minute while reads fail.
'use strict';
const fs = require('node:fs/promises'), path = require('node:path');
const { Reason, because } = require('./data.js');
const LIMIT = 1000; // for a whole read
const LONGEST = 65536; // characters of an answer without its end
const AGAIN = 60e3; // from one lookup of the folder to the next
// By `connect`, what stays from one read to the next. `folder`: the workspace, null until it is found.
// `looked`: when it was last looked up. `lookup`: the one under way. `missing`: why it failed. `line`: the open connection. `reason`: the last one logged.
const kept = new WeakMap();
// { cpu, ram, ssd, pressure }: whole percent, null for an absent number. 'off': switched off, or a daemon without the command. null: no answer.
// One read at a time. It never throws; `log` gets why there is no answer, once until that changes. `now` never goes back.
async function readLoad(connect, workspace, log = () => {}, now = () => performance.now()) {
  if (!kept.has(connect)) kept.set(connect, { folder: null, looked: -Infinity, lookup: null, missing: null, line: null, reason: '', count: 0 });
  const k = kept.get(connect), turn = { over: false }, look = () => lookUp(k, workspace, now());
  let timer, got = null, reason = '';
  try {
    const late = new Promise((_, no) => { timer = setTimeout(() => no(new Reason('no answer')), LIMIT); });
    const { status, result, refusal } = await Promise.race([late, ask(k, turn, connect, look)]);
    if (status === 'refused' && refusal?.code === 'unsupported') { reason = 'unsupported'; got = 'off'; }
    else if (status !== 'ok') throw new Reason('refused');
    else if (typeof result?.enabled !== 'boolean') throw new Reason('not readable');
    else got = result.enabled ? numbers(result) : 'off';
  } catch (e) {
    k.line?.close(); k.line = null; // the next read connects again
    look(); // the app may have opened another workspace; the known folder stays until the answer
    reason = because('socket', e).message;
  }
  turn.over = true; clearTimeout(timer);
  if (reason && reason !== k.reason) log('load not read: ' + reason);
  k.reason = reason;
  return got;
}
// One lookup at a time, also when it hangs, and none within a minute of the last one, whatever became of that.
function lookUp(k, workspace, at) {
  if (k.lookup || at - k.looked < AGAIN) return;
  k.looked = at;
  k.lookup = workspace().then((folder) => { k.folder = folder; }, (e) => { k.missing = e; }).then(() => { k.lookup = null; });
}
// The daemon's response.
async function ask(k, turn, connect, look) {
  if (!k.folder) { look(); await k.lookup; }
  if (!k.folder) throw k.missing;
  if (!k.line) {
    const sock = await socket(k.folder);
    if (turn.over) throw new Reason('no answer'); // the read ended meanwhile, and a newer one may have a connection
    const line = k.line = open(connect(sock), () => { if (k.line === line) k.line = null; });
  }
  return k.line.ask({ v: 1, id: String(++k.count), command: 'mac_load.get' });
}
// The daemon names another path when this one is too long for a socket.
async function socket(folder) {
  try { return (await fs.readFile(path.join(folder, 'tower.sock.path'), 'utf8')).trim(); }
  catch (e) { if (e.code === 'ENOENT') return path.join(folder, 'tower.sock'); throw e; }
}
// A connection: a request is a line, and so is its answer. `gone` is called when it ends, also between two reads.
function open(c, gone) {
  let text = '', wait = null;
  const end = (e) => { gone(); c.destroy(); wait?.no(e); wait = null; };
  c.setEncoding('utf8');
  c.on('error', end); c.on('close', () => end(new Reason('closed')));
  c.on('data', (d) => {
    const lines = (text += d).split('\n');
    text = lines.pop();
    for (const line of lines) {
      let answer = null;
      try { answer = JSON.parse(line); } catch { /* the parser's message quotes its input */ }
      if (!answer) return end(new Reason('not readable'));
      if (wait && answer.id === wait.id) { wait.ok(answer); wait = null; }
    }
    if (text.length > LONGEST) end(new Reason('answer too long'));
  });
  return {
    ask: (request) => new Promise((ok, no) => { wait = { ok, no, id: request.id }; c.write(JSON.stringify(request) + '\n'); }),
    close: () => c.destroy()
  };
}
function numbers({ cpu_percent: cpu, mem_used: used, mem_total: memory, disk_free: free, disk_total: disk, mem_pressure: pressure }) {
  const known = (...all) => all.every(Number.isFinite), whole = (percent) => Math.round(Math.min(Math.max(percent, 0), 100));
  return {
    cpu: known(cpu) ? whole(cpu) : null,
    ram: known(used, memory) && memory > 0 ? whole(used / memory * 100) : null,
    ssd: known(free, disk) && disk > 0 ? whole((1 - free / disk) * 100) : null,
    pressure
  };
}
module.exports = { readLoad };
