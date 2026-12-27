// The animation of a locked Mac: small logos light up, go out from the edges, and one big logo appears with a searchlight crossing it.
// It holds only the logo: no name, count or limit.
'use strict';
const { svg, place, n, NIGHT, GOLD } = require('./draw.js');
const FRAMES = 88, COLS = 8, KEYS = 32, S = 144; // a frame is a quarter of a second
const clamp = (x) => Math.max(0, Math.min(1, x));
// The big logo is as high as the deck. The picture runs on from key to key as if they touched: each tower then stands on a key of its own.
const HIGH = 4 * S * 0.99, HALF = 113 * HIGH / 469; // half its width
function picture(col, row, f) {
  const d = col + row, mid = Math.abs(col - 3.5) + Math.abs(row - 1.5);
  const up = clamp((f - d * 1.2) / 4) * (0.75 + 0.25 * Math.sin((f - d * 2) / 3)); // light up, corner to corner
  const small = up * clamp(1 - (f - 34 - (5 - mid) * 1.4) / 3); // go out, edges first
  const big = clamp((f - 44 - mid * 1.2) / 4) * clamp(1 - (f - 80 - mid * 0.8) / 4);
  let body = '';
  if (small > 0.02) body += place(104, S / 2, S / 2, small);
  if (big > 0.02) {
    // What lies outside a key is left out: a key without a change is not sent again.
    const beam = -500 + (f - 50) * 60 - col * S, x = 3.5 * S - col * S;
    if (beam + 260 > 0 && beam - 120 < S) body += `<path d="M${beam} -20h260l-120 190h-260Z" fill="${GOLD}" fill-opacity="${n(big * 0.22)}"/>`;
    if (x + HALF > 0 && x - HALF < S) body += place(HIGH, x, 2 * S - row * S, big);
  }
  return svg(body, NIGHT);
}
const made = [];
const frame = (t) => made[t % FRAMES] ??= Array.from({ length: KEYS }, (_, i) => picture(i % COLS, Math.floor(i / COLS), t % FRAMES));
module.exports = { FRAMES, frame, STILL: frame(62), BLACK: svg('') };
