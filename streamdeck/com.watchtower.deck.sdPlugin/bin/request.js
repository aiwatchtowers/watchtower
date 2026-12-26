// What an agent asks to do, as the lines on the keys, and when the deck may offer Allow. No drawing here.
'use strict';
const W = require('./widths.json');
const { ROOM, letters, advance } = require('./draw.js');
const KEYS = 15, SIZES = [[34, 3], [27, 4]]; // size, lines on a key

// Every character of the request, in lines of the key's width. Only two things are not in a line's text:
// the new line before one that `starts`, and the one space at a wrap. After `cut` nothing is left out.
// A word too long for the room beside its indent starts there and is cut: an indent on its own line could not be seen.
function wrap(summary, size) {
  const out = [], fits = (units) => units * size / 1000 <= ROOM;
  summary.split('\n').forEach((stored, row) => {
    let line = null, used = 0, starts = row > 0;
    const end = (cut) => { out.push({ text: line, starts, cut }); starts = false; };
    for (const word of stored.split(' ')) { // a run of spaces gives empty words, each with its own space
      let c = letters(word), w = c.map(advance);
      let rest = w.reduce((a, b) => a + b, 0), from = 0;
      if (line !== null && fits(used + W[' '] + rest)) { line += ' ' + word; used += W[' '] + rest; continue; }
      if (line !== null && !line.trim() && fits(used + W[' '] + w[0])) { // never for an empty word, or without room for one letter
        c = [...line, ' ', ...c]; w = c.map(advance); rest += used + W[' '];
      } else if (line !== null) end(false);
      while (!fits(rest) && from < c.length - 1) {
        let to = from + 1, units = w[from];
        while (fits(units + w[to])) units += w[to++];
        line = c.slice(from, to).join(''); end(true);
        from = to; rest -= units;
      }
      line = c.slice(from).join(''); used = rest;
    }
    end(false);
  });
  return out;
}

// Large letters when the whole request fits in them, else small ones; past 15 keys the last line is an ellipsis.
function layout(summary) {
  for (const [size, rows] of SIZES) {
    const lines = wrap(summary, size);
    if (lines.length <= KEYS * rows) return { size, rows, fits: true, lines };
  }
  const [size, rows] = SIZES.at(-1);
  return { size, rows, fits: false, lines: [...wrap(summary, size).slice(0, KEYS * rows - 1), { text: '…', starts: false, cut: false }] };
}

// The tool's name on its one key: the largest letters that show it whole, or null when none do. The two larger sizes are
// those of the deck's other texts. Cut words get a mark and no hyphen: `a-b` and a cut `ab` must not look the same.
function nameLayout(tool) {
  for (const [size, rows] of [[33, 3], [28, 3], [27, 4]]) {
    const lines = wrap(tool, size);
    if (lines.length <= rows && (size < 33 || !lines.some((l) => l.cut))) return { size, lines };
  }
  return null;
}

// The twin of PermissionAllowBlock (WatchtowerKit, PermissionAllowRule.swift). The app also resolves symlinks; the deck cannot.
const PATH_TOOLS = new Set(['Edit', 'Write', 'NotebookEdit']);
const SETTINGS_DIRS = new Set(['.claude', '.codex', '.agents']);
const SETTINGS_FILES = new Set([
  '.zshrc', '.zshenv', '.zprofile', '.zlogin', '.bashrc', '.bash_profile', '.bash_login', '.profile',
  '.mcp.json', '.envrc', '.gitconfig'
]);
const SETTINGS_PAIRS = new Set(['.git/hooks', '.git/config', '.watchtower/workflow.md']);
function isSettingsPath(file) {
  const parts = file.toLowerCase().split('/').filter(Boolean);
  return parts.some((p, i) => SETTINGS_DIRS.has(p) || SETTINGS_PAIRS.has(p + '/' + parts[i + 1])) || SETTINGS_FILES.has(parts.at(-1));
}
function allowBlock(tool, summary, clipped) {
  if (clipped) return 'clipped';
  return PATH_TOOLS.has(tool) && isSettingsPath(summary) ? 'settingsPath' : null;
}

// A character without a measured width may be drawn wrong or not at all, and a request without a visible one says nothing.
// By code point, not by letter: an accent on its own letter counts too.
const readable = (summary) => summary.trim() !== '' && Array.from(summary).every((c) => c === '\n' || Object.hasOwn(W, c));

// A space at the end of a drawn line looks like none, and to a shell `\` and `\ ` are not the same. So does one after a full
// line: the wrap leaves it out, and only an empty line that no new line started is left of it.
const hidesSpace = (lines) => lines.some(({ text, starts }, i) => text.endsWith(' ') || (text === '' && i > 0 && !starts));

// Why there is no Allow, in the words the deck shows; null when there is one. The first reason wins.
function noAllow({ tool, summary, clipped }) {
  const block = allowBlock(tool, summary, clipped);
  if (block === 'clipped') return 'Too long to read here.';
  if (block === 'settingsPath') return 'It changes agent or shell settings.';
  const drawn = layout(summary), name = nameLayout(tool);
  if (!readable(summary) || hidesSpace(drawn.lines)) return 'Read it on your Mac.';
  if (!readable(tool) || tool.includes('\n') || (name && hidesSpace(name.lines))) return 'Read it on your Mac.';
  return drawn.fits && name ? null : 'Too long to read here.';
}
module.exports = { layout, nameLayout, allowBlock, noAllow };
