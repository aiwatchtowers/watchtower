// Drawing: every key is a 144x144 SVG, basic shapes only (the Elgato app renders it with Qt).
'use strict';
const W = require('./widths.json');
const S = 144, COLS = 8, PAD = 12, ROOM = S - PAD * 2 + 4;
// Watchtower's state colours, as a light top and a deep bottom that white text stays readable on.
const TONE = {
  green: { c: '#30d158', a: '#23a047', b: '#0d5526' }, orange: { c: '#ff9f0a', a: '#c06a00', b: '#6b3300' },
  purple: { c: '#bf5af2', a: '#9340c4', b: '#4a1a6b' }, blue: { c: '#0a84ff', a: '#1f78dd', b: '#0b3a78' },
  red: { c: '#ff453a', a: '#d63a31', b: '#701510' }, grey: { c: '#98989d', a: '#585d69', b: '#2b2e37' }
};
const INK = '#231300', DARK = ['#20242d', '#12141a'], AMBER = ['#ffbe4d', '#ff8f0a'], PALE = ['#ffe3ae', '#ffbe4d'];
// Ask texts are written by others: XML's own signs are escaped, and what XML or a URI cannot carry is replaced.
const esc = (s) => String(s).toWellFormed().replace(/[\0-\x08\x0b\x0c\x0e-\x1f\ufffe\uffff]/g, '\ufffd').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
const n = (v) => Math.round(v * 10) / 10;
// Letters as a person sees them: a flag, a joined emoji or a letter with its accent is one, and is never cut.
const segmenter = new Intl.Segmenter('en', { granularity: 'grapheme' });
const letters = (s) => Array.from(segmenter.segment(s), (x) => x.segment);
// The font has no emoji and no East Asian letters; macOS draws both one em wide.
const EMOJI = /[\p{Extended_Pictographic}\p{Regional_Indicator}\ufe0f\u20e3]/u;
const WIDE = /[\p{Script=Han}\p{Script=Hangul}\u3000-\u33ff\ufe30-\ufe6f\uff01-\uff60\uffe0-\uffe6]/u;
const advance = (c) => W[c] || (EMOJI.test(c) || WIDE.test(c) ? 1000 : W[c[0]] || 600);
const width = (s, size) => letters(s).reduce((sum, c) => sum + advance(c), 0) * size / 1000;
const svg = (body, grad) => `<svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">${grad
  ? `<defs><linearGradient id="g" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${grad[0]}"/><stop offset="1" stop-color="${grad[1]}"/></linearGradient></defs><rect width="144" height="144" fill="url(#g)"/>`
  : '<rect width="144" height="144" fill="#000"/>'}${body}</svg>`;
const text = (s, x, y, size, fill = '#fff', anchor = 'start') =>
  `<text x="${x}" y="${n(y)}" font-family="Avenir Next Condensed" font-weight="600" font-size="${size}" text-anchor="${anchor}" fill="${fill}">${esc(s)}</text>`;

// Whole words into lines of the key's width. A word is cut only when it cannot fit alone.
// One pass: every letter is measured once, and each line carries its width in font units.
// `hyphen` stands where a word is cut.
function wrap(str, size, hyphen = '-') {
  const out = [], fits = (units) => units * size / 1000 <= ROOM;
  let used = 0;
  for (const word of str.split(/\s+/).filter(Boolean)) {
    const c = letters(word), w = c.map(advance);
    let rest = w.reduce((a, b) => a + b, 0), from = 0;
    if (out.length && fits(used + W[' '] + rest)) { out[out.length - 1] += ' ' + word; used += W[' '] + rest; continue; }
    while (!fits(rest)) {
      let k = 0, line = 0;
      while (from + k < c.length - 1 && (k === 0 || fits(line + w[from + k] + W['-']))) line += w[from + k++];
      for (const most = Math.max(1, c.length - from - 3); k > most;) line -= w[from + --k]; // never leaves one or two letters alone
      if (!k) break; // one letter wider than the key
      out.push(c.slice(from, from + k).join('') + hyphen); from += k; rest -= line;
    }
    out.push(c.slice(from).join('')); used = rest;
  }
  return out;
}
const whole = (str, size) => str.split(/\s+/).every((w) => width(w, size) <= ROOM);
const SIZES = [[40, 2], [36, 3], [31, 4]]; // size, lines on a key
// The largest size at which the title fits on one key; else pages of four lines.
function pages(str) {
  for (const [size, rows] of SIZES) { const l = wrap(str, size); if (l.length <= rows && whole(str, size)) return { size, list: [l] }; }
  const size = whole(str, 31) ? 31 : 27, l = wrap(str, size), list = [];
  for (let i = 0; i < l.length; i += 4) list.push(l.slice(i, i + 4));
  return { size, list };
}
function block(l, size, fill) {
  const h = size * 1.06, y0 = 72 - (l.length - 1) * h / 2 + size * 0.34;
  return l.map((x, i) => text(x, PAD, y0 + i * h, size, fill)).join('');
}
function title(s, t, fill) { const p = pages(s); return block(p.list[Math.floor(t / 12) % p.list.length], p.size, fill); }

// The light that runs along the bottom of a key where something works.
const running = (t) => `<rect y="139" width="144" height="5" fill="#fff" fill-opacity="0.12"/><rect x="${(t % 14) * 16 - 40}" y="139" width="44" height="5" rx="2.5" fill="#fff" fill-opacity="0.85"/>`;
// A session: the key is its state's colour. Working: a light runs along the bottom.
// Not live any more: a dark key with a thin line of the colour.
function session(s, t) {
  const c = TONE[s.tone];
  if (!s.live) return svg(`<rect width="5" height="144" fill="${c.c}" fill-opacity="0.7"/>` + title(s.title, t, '#9aa1ae'), DARK);
  return svg(title(s.title, t, '#fff') + (s.face === 'work' ? running(t) : ''), [c.a, c.b]);
}
// Something that waits for the owner: bright amber; an approval blinks.
const waiting = (w, t) => svg(title(w.title, t, INK), w.kind === 'hand' && Math.floor(t / 3) % 2 ? PALE : AMBER);
const more = (count) => svg(text('+' + count, 72, 90, 54, '#ffbe4d', 'middle'), DARK);
const button = (word, grad = DARK) => svg(text(word, 72, 84, 38, '#fff', 'middle'), grad);
// The week's plan limit as a ring; null (no reading) is the empty ring.
const ring = (stroke) => `<circle cx="72" cy="72" r="58" fill="none" stroke="${stroke}" stroke-width="11"/>`;
function arc(level) {
  const c = level >= 90 ? TONE.red.c : level >= 70 ? TONE.orange.c : TONE.green.c, a = level / 100 * 2 * Math.PI;
  if (level >= 99.9) return ring(c); // an arc that ends where it starts draws nothing
  const x = n(72 + 58 * Math.sin(a)), y = n(72 - 58 * Math.cos(a));
  return `<path d="M72 14A58 58 0 ${a > Math.PI ? 1 : 0} 1 ${x} ${y}" fill="none" stroke="${c}" stroke-width="11" stroke-linecap="round"/>`;
}
function limit(level) {
  const known = level !== null;
  return svg(ring('#2a2e38') + (known ? arc(level) : '') + text(known ? level + '%' : '–', 72, 82, 42, '#fff', 'middle') + text('week', 72, 106, 24, '#9aa1ae', 'middle'));
}
// The question on the card, read key by key; an answer is one amber key.
function tape(str, keys) {
  const size = whole(str, 33) ? 33 : 28, l = wrap(str, size), out = [];
  for (let i = 0; i < l.length; i += 3) out.push(l.slice(i, i + 3));
  if (out.length > keys) {
    out.length = keys;
    const k = out[keys - 1], last = letters(k.at(-1));
    do last.pop(); while (width(last.join('') + '…', size) > ROOM);
    k[k.length - 1] = last.join('').trimEnd() + '…';
  }
  return out.map((x) => svg(block(x, size, '#fff'), DARK));
}
const option = (label, t) => svg(title(label, t, INK), AMBER);
// The other options after a press.
const dimmed = (label, t) => svg(title(label, t, '#9aa1ae'), DARK);
// The words that stand on an option's key instead of its label, on Approve's, and on Allow's and Deny's. Amber is a key to press, as an option is.
// `true`: one word in the middle of the key, as on a button.
const STATE = {
  allow: ['Allow on Mac', 'blue'], sending: ['Sending', 'grey'], sent: ['Sent', 'green'], closed: ['Already closed', 'grey'], failed: ['Not sent', 'red'],
  approve: ['Approve', 'amber'], approved: ['Approved', 'green'], off: ['Turn on in Settings', 'blue'], open: ['Open on Mac', 'blue'],
  allowOnce: ['Allow', 'amber', true], deny: ['Deny', 'red', true], allowed: ['Allowed', 'green', true], denied: ['Denied', 'grey', true],
  seeMac: ['See Mac', 'blue'], done: ['Done', 'green'], runFailed: ['Failed', 'red']
};
function state(name) {
  const [words, tone, middle] = STATE[name], amber = tone === 'amber', fill = amber ? INK : '#fff';
  return svg(middle ? text(words, 72, 84, 38, fill, 'middle') : title(words, 0, fill), amber ? AMBER : [TONE[tone].a, TONE[tone].b]);
}
// The ripple of a new ask and the glow of a closed one.
function wave(col, row, from, age, color) {
  const d = Math.hypot(col - from % COLS, row - Math.floor(from / COLS)), hit = 1 - Math.abs(d - age * 1.3) / 1.5;
  return hit > 0 ? `<rect width="144" height="144" fill="${color}" fill-opacity="${n(hit * 0.9)}"/>` : '';
}
// A stored text drawn exactly. The Stream Deck app draws with QtSvg, which takes U+00A0 for a space: without xml:space it
// drops leading ones and joins a run into one.
const exact = (s, y, size) => text(s.replaceAll(' ', '\u00a0'), PAD, y, size).replace('<text ', '<text xml:space="preserve" ');
const mark = (x, y, fill) => `<rect x="${x}" y="${n(y - 20)}" width="4" height="24" rx="2" fill="${fill}"/>`;
// The tool's name on one key, whole when request.js finds a size for it; else cut as any other text, and then there is no Allow.
function tool(name) {
  const { nameLayout } = require('./request.js'), whole = nameLayout(name);
  if (!whole) return tape(name, 1)[0] || svg(''); // a name of only whitespace has no word to draw
  const { size, lines } = whole, h = size * 1.06, y0 = 72 - (lines.length - 1) * h / 2 + size * 0.34;
  return svg(lines.map((l, i) => {
    const y = y0 + i * h;
    return (l.text.includes(' ') ? exact(l.text, y, size) : text(l.text, PAD, y, size)) + (l.cut ? mark(138, y, AMBER[0]) : '');
  }).join(''), DARK);
}
// An agent's request, letter by letter on at most 15 keys: a blue mark where a stored line starts, an amber one where a word goes on.
function request(summary) {
  const { layout } = require('./request.js'); // here, not at the top: request.js measures with this file
  const { size, rows, lines } = layout(summary), h = size * 1.13, y0 = 72 - (rows - 1) * h / 2 + size * 0.34, out = [];
  for (let i = 0; i < lines.length; i += rows) {
    out.push(svg(lines.slice(i, i + rows).map((l, row) => {
      const y = y0 + row * h;
      return exact(l.text, y, size) + (l.starts ? mark(4, y, '#4da3ff') : '') + (l.cut ? mark(138, y, AMBER[0]) : '');
    }).join(''), DARK));
  }
  return out;
}
// The Watchtower logo, 469 units high around (512.5, 511.5).
const LOGO = 'M478 313L493 305V322L504 317V299L519 291V308L531 302V286L547 277V629H478ZM560 287L572 294V312L560 305ZM581 300L593 307V325L581 318ZM461 403L471 409V424L461 417ZM400 425L412 418V431L420 427V414L433 407V420L441 416V403L453 397V625C453 672 478 698 515 698C552 698 572 668 572 625V488L584 495V508L592 512V500L605 507V520L613 524V512L625 518V630C625 695 585 746 515 746C445 746 400 690 400 625Z';
const NIGHT = ['#24083a', '#14021f'], GOLD = '#ffa000';
// The logo `h` high with its middle at (cx, cy).
function place(h, cx, cy, opacity = 1) {
  const k = h / 469;
  return `<path transform="translate(${n(cx - 512.5 * k)} ${n(cy - 511.5 * k)}) scale(${k.toFixed(4)})" d="${LOGO}" fill="${GOLD}" fill-opacity="${n(opacity)}"/>`;
}
const logo = () => svg(place(112, 72, 72), NIGHT);
const benches = (lit) => svg([0, 1, 2, 3].map((i) =>
  `<rect x="${44 + (i % 2) * 31}" y="${28 + (i >> 1) * 31}" width="25" height="25" rx="5" fill="${lit ? GOLD : '#c9ced8'}"/>`).join('') + text('Benches', 72, 122, 28, '#fff', 'middle'), DARK);
// What waits elsewhere: dark at zero, else amber; it blinks after a new one.
function others(count, t, blink) {
  if (!count) return svg(text('0', 72, 86, 54, '#5d6472', 'middle') + text('others', 72, 120, 28, '#5d6472', 'middle'), DARK);
  return svg(text(count, 72, 86, 70, INK, 'middle') + text('others', 72, 122, 28, INK, 'middle'), blink && t % 6 < 3 ? PALE : AMBER);
}
// One provider's weekly limit; null (no reading) is the empty ring.
function plan(name, level) {
  const known = level !== null;
  return svg(ring('#2a2e38') + (known ? arc(level) : '') + text(known ? level + '%' : '–', 72, 80, 40, '#fff', 'middle') + text(name, 72, 106, 24, '#9aa1ae', 'middle'));
}
// As much of a text as fits before an ellipsis.
function cut(s, size, room) {
  const c = letters(s), most = room * 1000 / size - W['…'];
  let k = 0;
  for (let used = 0; k < c.length && used + advance(c[k]) <= most; k++) used += advance(c[k]);
  return c.slice(0, k).join('').trimEnd() + '…';
}
// A name below a key's top line: the largest size at which it is whole in `max` lines, else the smallest, cut.
// No word holds a new line, so it marks the wrap's own hyphens apart from the name's.
function name(s, y0, max, fill) {
  for (const size of [34, 30, 26]) {
    const l = wrap(s, size, '\n'), h = size * 1.06, fits = l.length <= max && whole(s, size) && y0 + (l.length - 1) * h <= 132;
    if (!fits && size !== 26) continue;
    if (l.length > max) { // the last line goes on into the next one, as far as there is room
      const last = l[max - 1], next = l[max];
      l.splice(max - 1, Infinity, cut(last.endsWith('\n') ? last.slice(0, -1) + next : last + ' ' + next, size, ROOM));
    }
    return l.map((x, i) => text(x.replace('\n', '-'), PAD, y0 + i * h, size, fill)).join('');
  }
}
// A small line beside a name, from x to the end of the room.
function small(s, x, y, fill) {
  const room = ROOM - (x - PAD);
  return text(width(s, 22) <= room ? s : cut(s, 22, room), x, y, 22, fill);
}
// A workbench: its live sessions, what waits there, and the light when a session works.
function bench({ name: title, live, waits, work }, t) {
  const size = Math.min(30, 66 / String(waits).length); // three digits and more get smaller, to stay inside the circle
  const badge = waits ? `<circle cx="116" cy="29" r="20" fill="${GOLD}"/>` + text(waits, 116, 29 + size * 11 / 30, size, INK, 'middle') : '';
  return svg(text(live + ' live', PAD, 38, 24, '#9aa1ae') + badge + name(title, 82, 2) + (work ? running(t) : ''), ['#2f3646', '#171b25']);
}
const all = (count) => svg(text(count, 72, 82, 54, '#fff', 'middle') + text('all', 72, 116, 30, '#9aa1ae', 'middle'), DARK);
// The looks of an automation that are words alone.
const WORDS = { sending: 'sending', seeMac: 'seeMac', done: 'done', failed: 'runFailed', notSent: 'failed', off: 'off', allow: 'allow' };
const play = (fill) => `<path d="M13 16L33 28L13 40Z" fill="${fill}"/>`;
// An automation. `where` is its workbench on the picker; on an amber key it takes the name's second line, in ink, because grey cannot be read there.
function auto({ label, where, look }, t) {
  if (WORDS[look]) return state(WORDS[look]);
  if (look === 'runAgain') return svg(title('Run? Press again', 0, INK), t % 6 < 3 ? AMBER : PALE);
  if (look === 'waits') return svg(play(INK) + text('Waits', 40, 38, 26, INK) + name(label, 78, where ? 1 : 2, INK) + (where ? small(where, PAD, 114, INK) : ''), AMBER);
  return svg(play('#4da3ff') + (where ? small(where, 40, 35, '#9aa1ae') : '') + name(label, 74, 3) + (look === 'running' ? running(t) : ''), DARK);
}
const over = (image, layer) => image.replace('</svg>', layer + '</svg>');
module.exports = { ROOM, letters, advance, request, tool, TONE, svg, session, waiting, more, button, limit, tape, option, dimmed, state, wave, over, NIGHT, GOLD, n, place, logo, benches, others, plan, bench, all, auto };
