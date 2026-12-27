// The animation of a locked Mac.
'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), path = require('node:path');
const { BIN, matches, wellFormed } = require('./support.js');
const { FRAMES, frame, STILL, BLACK } = require(path.join(BIN, 'saver.js')), D = require(path.join(BIN, 'draw.js'));

const loop = Array.from({ length: FRAMES }, (_, i) => frame(i));
const sheet = (images) => images.map((image) => ({ image }));

test('the loop', () => {
  assert.equal(FRAMES, 88);
  for (const pictures of loop) assert.equal(pictures.length, 32);
  assert.equal(frame(88), frame(0));
  assert.equal(frame(5), frame(5));
  assert.equal(STILL, frame(62));
  assert.equal(BLACK, D.svg(''));
});

test('frame 62 has the big logo over three columns', () => {
  const scale = (image) => +(image.match(/scale\(([\d.]+)\)/)?.[1] ?? 0);
  STILL.forEach((image, i) => assert.equal(scale(image) > 1, [2, 3, 4].includes(i % 8), `key ${i}`));
  loop[20].forEach((image, i) => assert.ok(scale(image) > 0 && scale(image) < 1, `key ${i}`));
});

test('no text in the animation', () => {
  for (const image of [...loop.flat(), ...STILL, BLACK]) assert.ok(!image.includes('<text'));
});

test('every picture is well-formed', () => {
  for (const image of new Set(loop.flat())) { wellFormed(image); assert.doesNotMatch(image, /NaN|undefined/); }
});

test('the pictures of the loop', () => {
  matches('saver-20.svg', sheet(loop[20]));
  matches('saver-62.svg', sheet(loop[62]));
});
