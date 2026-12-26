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
// The font has no emoji; macOS draws them one em wide.
const EMOJI = /[\p{Extended_Pictographic}\p{Regional_Indicator}\ufe0f\u20e3]/u;
const advance = (c) => W[c] || (EMOJI.test(c) ? 1000 : W[c[0]] || 600);
const width = (s, size) => letters(s).reduce((sum, c) => sum + advance(c), 0) * size / 1000;
const svg = (body, grad) => `<svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">${grad
  ? `<defs><linearGradient id="g" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${grad[0]}"/><stop offset="1" stop-color="${grad[1]}"/></linearGradient></defs><rect width="144" height="144" fill="url(#g)"/>`
  : '<rect width="144" height="144" fill="#000"/>'}${body}</svg>`;
const text = (s, x, y, size, fill = '#fff', anchor = 'start') =>
  `<text x="${x}" y="${n(y)}" font-family="Avenir Next Condensed" font-weight="600" font-size="${size}" text-anchor="${anchor}" fill="${fill}">${esc(s)}</text>`;

// Whole words into lines of the key's width. A word is cut only when it cannot fit alone.
// One pass: every letter is measured once, and each line carries its width in font units.
function wrap(str, size) {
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
      out.push(c.slice(from, from + k).join('') + '-'); from += k; rest -= line;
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

// A session: the key is its state's colour. Working: a light runs along the bottom.
// Not live any more: a dark key with a thin line of the colour.
function session(s, t) {
  const c = TONE[s.tone];
  if (!s.live) return svg(`<rect width="5" height="144" fill="${c.c}" fill-opacity="0.7"/>` + title(s.title, t, '#9aa1ae'), DARK);
  const x = (t % 14) * 16 - 40;
  const light = s.face === 'work' ? `<rect y="139" width="144" height="5" fill="#fff" fill-opacity="0.12"/><rect x="${x}" y="139" width="44" height="5" rx="2.5" fill="#fff" fill-opacity="0.85"/>` : '';
  return svg(title(s.title, t, '#fff') + light, [c.a, c.b]);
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
  allowOnce: ['Allow', 'amber', true], deny: ['Deny', 'red', true], allowed: ['Allowed', 'green', true], denied: ['Denied', 'grey', true]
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
const over = (image, layer) => image.replace('</svg>', layer + '</svg>');
module.exports = { ROOM, letters, advance, request, tool, TONE, svg, session, waiting, more, button, limit, tape, option, dimmed, state, wave, over };
