// Advance of every letter in the deck's font, in 1/1000 em. Run on a Mac from the repository root:
// osascript -l JavaScript streamdeck/widths.js > streamdeck/com.watchtower.deck.sdPlugin/bin/widths.json
ObjC.import('AppKit');
const f = $.NSFont.fontWithNameSize('AvenirNextCondensed-DemiBold', 1000), out = {};
let chars = ''; for (let i = 32; i < 127; i++) chars += String.fromCharCode(i); for (let i = 0x410; i < 0x450; i++) chars += String.fromCharCode(i); chars += 'ЁёІіЇїЄєҐґ…–—«»№';
for (const c of chars) out[c] = Math.round($(c).sizeWithAttributes($({ NSFont: f })).width);
JSON.stringify(out);
