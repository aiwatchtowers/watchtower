// A locked or sleeping Mac: which pictures its keys show, and the helper that hears macOS's notifications.
'use strict';
const child = require('node:child_process'), path = require('node:path');
const { frame, STILL, BLACK } = require('./saver.js');
const NIGHT = 30 * 60e3; // locked for this long, the keys go black
const CANCELLED = 240; // ticks, one minute of running time: a sleep that never came is over
const HELD = 8; // ticks, two seconds: macOS still waits for the helper, and a press must not bring the names back
const AGAIN = 60e3;
const ALL_BLACK = STILL.map(() => BLACK);
class Sleeper {
  // `since`: when the lock was seen, null: unlocked. `t`: the animation's frame, -1 before its first tick. `slept`: ticks since the
  // sleep line, null: awake. `logo`: the still logo stays, also after waking, until the lock is read.
  constructor({ now = Date.now } = {}) { this.now = now; this.since = null; this.t = -1; this.slept = null; this.logo = false; }
  get state() {
    if (this.slept !== null) return 'asleep';
    if (this.since === null) return 'awake';
    return this.now() - this.since >= NIGHT ? 'black' : 'saver';
  }
  // What a read of the lock said. A lock that was seen before keeps its time.
  lock(isLocked) {
    if (isLocked && (this.since === null || this.logo)) this.t = -1;
    this.since = isLocked ? this.since ?? this.now() : null;
    this.logo = false;
  }
  asleep() { this.slept = 0; this.logo = true; }
  awake() { this.slept = null; }
  // Whether a press ends the sleep.
  get wakes() { return this.slept !== null && this.slept >= HELD; }
  tick() {
    this.t++;
    if (this.slept !== null && ++this.slept >= CANCELLED) this.awake();
  }
  // The 32 pictures, or null: the screens draw.
  picture() {
    if (this.logo) return STILL;
    if (this.since === null) return null;
    return this.state === 'black' ? ALL_BLACK : frame(Math.max(this.t, 0));
  }
}
// Runs watch.jxa and gives each whole line it prints to `onLine`. When it ends, or does not start, it is tried again a minute later.
function watch({ spawn = child.spawn, onLine, log = () => {} }) {
  let running = null, timer = null, stopped = false, failing = '';
  function start() {
    let text = '', over = false;
    const end = (reason) => {
      if (over || stopped) return; // a child that did not start can report an error and a close
      over = true; running = null;
      if (failing !== reason) log('watch.jxa ' + (failing = reason)); // once, until it runs again
      timer = setTimeout(start, AGAIN);
    };
    try { running = spawn('/usr/bin/osascript', ['-l', 'JavaScript', path.join(__dirname, 'watch.jxa')], { stdio: ['ignore', 'pipe', 'ignore'] }); }
    catch { return end('did not start'); }
    running.stdout?.on('data', (d) => {
      const lines = (text += d).split('\n');
      text = lines.pop();
      for (const line of lines) { if (line === 'ready') failing = ''; onLine(line); }
    });
    running.on('error', () => end('did not start'));
    running.on('close', (code) => end('ended: exit ' + code));
  }
  start();
  return { stop() { stopped = true; clearTimeout(timer); running?.kill(); } };
}
module.exports = { Sleeper, watch };
