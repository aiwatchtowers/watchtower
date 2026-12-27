// How loaded the Mac is: the daemon's command mac_load.get, asked over its socket (internal/tower/socket.go).
// It starts no process; `workspace` starts one, for the first read and after a failure.
'use strict';
const fs = require('node:fs/promises'), path = require('node:path');
const { Reason, because } = require('./data.js');
const LIMIT = 1000; // for a whole read
// By `connect`, what stays from one read to the next. `folder`: the workspace. `line`: the open connection. `reason`: the last one logged.
const kept = new WeakMap();
// { cpu, ram, ssd, pressure }: whole percent, null for an absent number. 'off': switched off, or a daemon without the command. null: no answer.
// One read at a time. It never throws; `log` gets why there is no answer, once until that changes.
async function readLoad(connect, workspace, log = () => {}) {
  if (!kept.has(connect)) kept.set(connect, { folder: null, line: null, reason: '', count: 0 });
  const k = kept.get(connect), turn = { over: false };
  let timer, got = null, reason = '';
  try {
    const late = new Promise((_, no) => { timer = setTimeout(() => no(new Reason('no answer')), LIMIT); });
    const { status, result, refusal } = await Promise.race([late, ask(k, turn, connect, workspace)]);
    if (status === 'refused' && refusal?.code === 'unsupported') { reason = 'unsupported'; got = 'off'; }
    else if (status !== 'ok') throw new Reason('refused');
    else if (typeof result?.enabled !== 'boolean') throw new Reason('not readable');
    else got = result.enabled ? numbers(result) : 'off';
  } catch (e) {
    k.line?.close(); k.line = k.folder = null; // the next read starts anew
    reason = because('socket', e).message;
  }
  turn.over = true; clearTimeout(timer);
  if (reason && reason !== k.reason) log('load not read: ' + reason);
  k.reason = reason;
  return got;
}
// The daemon's response.
async function ask(k, turn, connect, workspace) {
  k.folder ??= await workspace();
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
