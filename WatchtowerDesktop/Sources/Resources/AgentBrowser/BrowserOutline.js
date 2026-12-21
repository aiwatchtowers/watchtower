// What Watchtower's own side of a page offers the agent: the views `read`
// gives, the places `act` aims at, and how long the page has been quiet.
//
// Not a file of its own: BrowserScripts puts it into one function with
// `grantedDomains` (the domains of the grant) and `makePlaywright` (builds the
// vendored script), and runs it at the start of every document in the content
// world "agent", which the page neither sees nor changes. It leaves one name
// there, `__wt`, and only on a granted host.

// A form answers with its field of a name, and a document with its picture of
// one, before its own property: those are asked past that, on the prototypes.
const known = new WeakMap();
const property = (node, name) => {
  const prototype = Object.getPrototypeOf(node);
  if (!known.has(prototype)) known.set(prototype, new Map());
  const names = known.get(prototype);
  if (!names.has(name)) {
    let holder = prototype;
    while (holder && !Object.getOwnPropertyDescriptor(holder, name)) holder = Object.getPrototypeOf(holder);
    names.set(name, holder && Object.getOwnPropertyDescriptor(holder, name));
  }
  return names.get(name);
};
const get = (node, name) => {
  const found = property(node, name);
  return found?.get ? found.get.call(node) : found?.value;
};
const call = (node, name, ...args) => get(node, name)?.apply(node, args);

const windowOf = element => get(get(element, 'ownerDocument'), 'defaultView');
const attribute = (element, name) => call(element, 'getAttribute', name);
const matches = (element, selector) => call(element, 'matches', selector);

const hostOf = address => {
  try { return new URL(address, get(document, 'baseURI')).hostname.replace(/\.$/, ''); } catch { return ''; }
};
const isGranted = host => grantedDomains.some(domain => host === domain || host.endsWith('.' + domain));
// An empty or srcdoc frame has the origin of the page that made it.
const ownHost = hostOf(self.origin);
if (!isGranted(ownHost)) return;

const clean = text => (text || '').replace(/\s+/g, ' ').trim();
const cut = (text, length) => text.length > length ? text.slice(0, length - 1) + '…' : text;

const isVisible = element => {
  const box = call(element, 'getBoundingClientRect');
  const style = getComputedStyle(element);
  return box.width >= 1 && box.height >= 1 && style.visibility === 'visible' && style.display !== 'none';
};

// Every element in the order of the page, those of open shadow roots included.
function* elements(root) {
  for (const element of call(root, 'querySelectorAll', '*')) {
    yield element;
    const inner = get(element, 'shadowRoot');
    if (inner) yield* elements(inner);
  }
}

// MARK: Refs

// A ref is for one element for as long as its page is shown: reading again never
// gives its number to another. The app counts the pages and the refs given so far
// in this browser, and the next page goes on from there, also one that comes back
// from the history with all this still in it.
let refs = [];
let numbers = new WeakMap();
const given = { page: null, before: 0, sequence: 0 };
const refOf = element => {
  if (!numbers.has(element)) numbers.set(element, refs.push(element));
  return 'o' + (given.before + numbers.get(element));
};

let playwright;
const engine = () => {
  playwright ??= makePlaywright();
  // It puts "f" and this number before its refs, which it counts from 1 itself.
  playwright._frameSeq = given.sequence;
  return playwright;
};

const turnTo = turn => {
  if (turn.page === given.page) return;
  Object.assign(given, { page: turn.page, before: turn.outline, sequence: turn.aria });
  refs = [];
  numbers = new WeakMap();
  if (playwright) for (const element of elements(document)) delete element._ariaRef;
};

const resolve = ref => {
  let element = null;
  if (/^o\d+$/.test(ref)) element = refs[Number(ref.slice(1)) - given.before - 1];
  else if (playwright) {
    try { element = playwright.querySelector(playwright.parseSelector('aria-ref=' + ref), document, false); } catch { /* gone */ }
  }
  return element && get(element, 'isConnected') && windowOf(element) ? element : null;
};

// MARK: Views

const interesting = 'h1,h2,h3,a[href],button,input:not([type=hidden]),select,textarea,summary,[role=button],[role=link],'
  + '[role=tab],[role=checkbox],[role=radio],[role=menuitem],[role=option],[role=switch],[contenteditable=""],[contenteditable=true]';

const roles = { a: 'link', button: 'button', select: 'combobox', textarea: 'textbox', summary: 'button' };
const inputRoles = {
  checkbox: 'checkbox', radio: 'radio', submit: 'button', button: 'button', reset: 'button', image: 'button', file: 'button', range: 'slider'
};
const roleOf = element => {
  // Printed as it is, so only what is a word: the page could write a ref with it.
  const own = clean(attribute(element, 'role')).split(' ')[0];
  if (/^[a-z]+$/i.test(own)) return own.toLowerCase();
  const tag = get(element, 'localName');
  if (tag === 'input') return inputRoles[element.type] || 'textbox';
  return roles[tag] || (get(element, 'isContentEditable') ? 'textbox' : /^[a-z]+$/.test(tag) ? tag : 'element');
};

const fields = ['input', 'select', 'textarea'];

const textless = ['checkbox', 'radio', 'submit', 'button', 'reset', 'image', 'file', 'range', 'color', 'hidden'];

// While a sign-in is open what a field holds is the owner's: a password the page shows
// as text, a code. The app says when, with every read. The field then reads as `filled`,
// whatever the page made it of, and so does all that is in it or takes its text.
const filled = '(filled)';
let hides = false;
let fieldsOf = new Map();

const getter = (type, name) => Object.getOwnPropertyDescriptor(type.prototype, name).get;
// Asked directly: while Playwright reads, the properties give what it may see.
const rawText = getter(Node, 'textContent');
const rawValue = { input: getter(HTMLInputElement, 'value'), textarea: getter(HTMLTextAreaElement, 'value') };

const isControl = element => {
  const tag = get(element, 'localName');
  return tag === 'textarea' || (tag === 'input' && !textless.includes(element.type));
};
const isPad = element => get(element, 'isContentEditable') === true
  || clean(attribute(element, 'role')).toLowerCase().split(' ').some(role => ['textbox', 'searchbox'].includes(role));
const isElement = node => get(node, 'nodeType') === 1;

// The outermost field that shows `node`, through the shadow roots around it.
const fieldOf = node => {
  const path = [];
  let field = null;
  for (let at = node; at; at = get(at, 'assignedSlot') ?? get(at, 'parentNode') ?? (get(at, 'nodeType') === 11 ? get(at, 'host') : null)) {
    if (fieldsOf.has(at)) {
      field = fieldsOf.get(at);
      break;
    }
    path.push(at);
  }
  for (const at of path.reverse()) {
    field ??= isElement(at) && (isPad(at) || isControl(at)) ? at : null;
    fieldsOf.set(at, field);
  }
  return field;
};

const holds = field => {
  const raw = rawValue[get(field, 'localName')];
  if (raw) return raw.call(field) !== '';
  const roots = [field];
  if (get(field, 'shadowRoot')) roots.push(get(field, 'shadowRoot'));
  for (const root of roots) {
    if (clean(rawText.call(root))) return true;
    for (const element of elements(root)) {
      const inner = get(element, 'shadowRoot');
      if ((inner && clean(rawText.call(inner))) || (isControl(element) && holds(element))) return true;
    }
  }
  return false;
};

// As shown, with `filled` in the place of each field: what is in one is not looked for
// in the text around it, where one digit would be found everywhere.
const textAround = node => {
  if (get(node, 'nodeType') === 3) {
    const around = get(node, 'parentElement');
    const style = around && getComputedStyle(around);
    if (style?.visibility !== 'visible') return '';
    return style.whiteSpace.startsWith('pre') ? rawText.call(node) : rawText.call(node).replace(/\s+/g, ' ');
  }
  if (!isElement(node) || ['script', 'style', 'noscript', 'template', 'select'].includes(get(node, 'localName'))) return '';
  const display = getComputedStyle(node).display;
  if (display === 'none' || isControl(node)) return '';
  if (get(node, 'localName') === 'br') return '\n';
  const field = fieldOf(node);
  const text = field ? (holds(field) ? filled : '') : [...get(node, 'childNodes')].map(textAround).join('');
  if (display === 'table-cell') return text.trim() + '\t';
  return /^(inline|contents|ruby)/.test(display) ? text : `\n${text.trim()}\n`;
};

// A picture of vectors has no text as shown, only the text in it.
const textOf = element => {
  if (hides) {
    const field = fieldOf(element);
    if (field) return holds(field) ? filled : '';
    if (isElement(element) && [...call(element, 'querySelectorAll', '*')].some(fieldOf)) {
      return [...get(element, 'childNodes')].map(textAround).join('').trim();
    }
  }
  return get(element, 'innerText') ?? rawText.call(element);
};

const nameOf = element => {
  const tag = get(element, 'localName');
  const by = (attribute(element, 'aria-labelledby') || '').split(/\s+/).filter(Boolean).map(id => {
    const labelling = call(call(element, 'getRootNode'), 'getElementById', id);
    return labelling ? textOf(labelling) : '';
  }).join(' ');
  const label = get(element, 'labels')?.[0];
  const isButton = tag === 'input' && inputRoles[element.type] === 'button';
  const choices = [
    attribute(element, 'aria-label'), by, label && labelText(label), attribute(element, 'placeholder'), attribute(element, 'title'),
    attribute(element, 'alt'), fields.includes(tag) || get(element, 'isContentEditable') || (hides && isPad(element)) ? '' : textOf(element),
    isButton ? element.value : '', call(element, 'querySelector', 'img[alt]')?.alt
  ];
  return cut(clean(choices.find(text => clean(text))), 80);
};

// Without what the field in it says, the options of a select above all.
const labelText = label => [...label.childNodes]
  .filter(node => !call(node, 'querySelector', 'input,select,textarea') && !fields.includes(get(node, 'localName')))
  .map(node => {
    if (hides && fieldOf(node)) return textOf(node);
    return node instanceof Text ? node.data : isElement(node) ? (hides ? textOf(node) : get(node, 'innerText')) : '';
  }).join(' ');

const stateOf = (element, role) => {
  if (hides && fieldOf(element)) return holds(element) ? ` = ${filled}` : '';
  if (role === 'checkbox' || role === 'radio' || role === 'switch') {
    return (get(element, 'checked') ?? attribute(element, 'aria-checked') === 'true') ? ' [x]' : ' [ ]';
  }
  if (role === 'combobox' && get(element, 'localName') === 'select') return ` = ${JSON.stringify(cut(clean(element.selectedOptions[0]?.label), 40))}`;
  const value = get(element, 'value');
  if (role !== 'textbox' || typeof value !== 'string' || !value) return '';
  return element.type === 'password' ? ` = ${filled}` : ` = ${JSON.stringify(cut(clean(value), 40))}`;
};

const outline = ref => {
  const lines = [];
  const seen = new Set();
  for (const element of elements(document)) {
    const field = hides ? fieldOf(element) : null;
    // Of a field the field alone, also one that is listed only now.
    if (field ? field !== element : !matches(element, interesting)) continue;
    if (!isVisible(element)) continue;
    const name = nameOf(element);
    const tag = get(element, 'localName');
    if (!field && /^h[1-3]$/.test(tag)) {
      if (name) lines.push(`${tag} ${JSON.stringify(name)}`);
      continue;
    }
    const role = roleOf(element);
    if (role === 'link') {
      // The same link twice: a picture and its caption.
      const key = addressOf(element) + '|' + name;
      if (!name || seen.has(key)) continue;
      seen.add(key);
    }
    const off = matches(element, ':disabled') ? ' (disabled)' : '';
    lines.push(`  ${role} ${JSON.stringify(name)}${ref ? ` [${ref(element)}]` : ''}${stateOf(element, role)}${off}`);
  }
  return lines.join('\n');
};

// Playwright prints what every field holds. Its script reads it through this world's own
// prototypes, so a password, and all that `hides` is about, can be kept from it and not
// from the page.
const withoutSecrets = read => {
  const changed = [];
  const change = (type, name, read) => {
    const own = Object.getOwnPropertyDescriptor(type.prototype, name);
    changed.push([type.prototype, name, own]);
    Object.defineProperty(type.prototype, name, { ...own, get() { return read(this, own.get); } });
  };
  // Of the texts in a field the first one that is asked for stands for all.
  const first = new Map();
  const textIn = (node, raw) => {
    const field = fieldOf(node);
    const text = raw.call(node);
    if (!field || !clean(text)) return text;
    if (!first.has(field)) first.set(field, node);
    return first.get(field) === node ? filled : '';
  };
  change(HTMLInputElement, 'value', (element, raw) => {
    const text = raw.call(element);
    return text && (element.type === 'password' || (hides && isControl(element))) ? filled : text;
  });
  if (hides) {
    change(HTMLTextAreaElement, 'value', (element, raw) => raw.call(element) && filled);
    change(Node, 'nodeValue', (node, raw) => get(node, 'nodeType') === 3 ? textIn(node, raw) : raw.call(node));
    change(Node, 'textContent', (node, raw) => {
      if (get(node, 'nodeType') === 3) return textIn(node, raw);
      return isElement(node) && (fieldOf(node) || [...call(node, 'querySelectorAll', '*')].some(fieldOf)) ? textOf(node) : raw.call(node);
    });
  }
  try { return read(); } finally {
    for (const [prototype, name, own] of changed) Object.defineProperty(prototype, name, own);
  }
};

// Nothing in an address may end its line or look like the next thing on it. One
// that does not parse comes as the page wrote it, and so does part of `mailto:`.
const plain = address => address.replace(/["\p{Cc}\p{Cf}\p{Z}]/gu, encodeURIComponent);

const aria = ref => {
  const body = get(document, 'body');
  if (!body) return '';
  // Playwright puts an address in quotes only where its format needs them, and
  // keeps in those what ends a line for others than YAML.
  const text = withoutSecrets(() => engine().ariaSnapshot(body, { mode: 'ai' }))
    .replace(/^( *- \/url: )([^\n]+)$/gm, (line, start, address) => start
      + (address.startsWith('"') ? address.replace(/[\p{Cf}\p{Zl}\p{Zp}]/gu, encodeURIComponent) : plain(address)));
  return ref ? text : text.replace(/ \[ref=[^\]]*\]/g, '');
};

const text = () => {
  const body = get(document, 'body');
  return ((body && textOf(body)) || '').replace(/[^\S\n]+\n/g, '\n').replace(/\n{3,}/g, '\n\n').trim();
};

const isInField = element => hides && fieldOf(element) !== null;

const tables = () => [...elements(document)].filter(element => get(element, 'localName') === 'table' && isVisible(element) && !isInField(element))
  .map(table => [...table.rows].map(row => [...row.cells].map(cell => clean(textOf(cell))).join(' | ')).join('\n')).join('\n\n');

// In a picture of vectors a link's address is an object, with the text as written.
const addressOf = link => {
  const written = link.href?.baseVal;
  if (written === undefined) return plain(String(link.href));
  try { return plain(new URL(written, get(document, 'baseURI')).href); } catch { return plain(written); }
};

const links = () => [...new Set([...elements(document)].filter(element => matches(element, 'a[href]') && isVisible(element) && !isInField(element))
  .map(link => `${JSON.stringify(nameOf(link))} -> ${addressOf(link)}`))].join('\n');

const views = { outline, aria, text, tables, links };

const id = crypto.getRandomValues(new Uint32Array(4)).join('-');

// The view of this document, then one part for each frame on it: the text of a
// frame this world may enter, `{host}` for one it may not and whose own script
// is asked, a mark for one the boundary keeps empty. Only a place in the main
// document and in frames it may enter has coordinates `act` can work out, so only
// those get a `ref`, and Playwright's own numbers would repeat in each.
const parts = (mode, ref, hide) => {
  [hides, fieldsOf] = [hide === true, new Map()];
  const all = [views[mode](ref)];
  for (const frame of elements(document)) {
    if (!['iframe', 'frame'].includes(get(frame, 'localName')) || !isVisible(frame)) continue;
    let inner = null;
    try { inner = frame.contentWindow?.__wt; } catch { /* of another origin */ }
    const host = frame.hasAttribute('srcdoc') || !frame.src ? ownHost : hostOf(frame.src);
    if (inner?.ready === true) {
      const [first, ...rest] = inner.parts(mode, mode === 'aria' ? null : ref, hide);
      all.push(`[frame: ${inner.host}]\n${first}`, ...rest);
    } else if (host && !isGranted(host)) {
      all.push(`[blocked frame: ${plain(host)}]`);
    } else if (host && host !== ownHost) {
      all.push({ host });
    }
  }
  return all;
};

// Null in a frame whose page reads it itself.
const read = (mode, isMain, turn, hide) => {
  let holder = null;
  try { holder = frameElement; } catch { /* of another origin */ }
  if (!isMain) return holder ? null : { id, host: ownHost, parts: parts(mode, null, hide) };
  turnTo(turn);
  const all = parts(mode, refOf, hide);
  return { id, host: ownHost, parts: all, refs: { outline: given.before + refs.length, aria: given.sequence + 1 } };
};

// MARK: Places

// The box of an element in the main document's coordinates, through the frames
// around it; null when something lies over its middle.
const place = element => {
  let box = [...call(element, 'getClientRects')].find(rect => rect.width >= 1 && rect.height >= 1);
  if (!box) return { error: 'hidden' };
  const window = windowOf(element);
  const middle = (from, to, end) => (Math.max(from, 0) + Math.min(to, end)) / 2;
  let x = middle(box.left, box.right, window.innerWidth);
  let y = middle(box.top, box.bottom, window.innerHeight);
  for (let target = element; target;) {
    const hit = call(call(target, 'getRootNode'), 'elementFromPoint', x, y);
    // What is around it does not count: there the element is clipped, or lets
    // clicks through. The label of a field hands them on.
    const isThere = hit && (hit === target || call(target, 'contains', hit) || call(hit, 'closest', 'label')?.control === target);
    if (!isThere) return { error: 'covered' };
    const frame = windowOf(target).frameElement;
    if (!frame) break;
    const outer = frame.getBoundingClientRect();
    x += outer.left + frame.clientLeft;
    y += outer.top + frame.clientTop;
    target = frame;
  }
  const seen = visualViewport;
  return { x: (x - seen.offsetLeft) * seen.scale, y: (y - seen.offsetTop) * seen.scale };
};

const takesText = element => {
  const tag = get(element, 'localName');
  if (get(element, 'isContentEditable') || tag === 'textarea') return !get(element, 'readOnly');
  return tag === 'input' && !element.readOnly
    && !textless.includes(element.type);
};

const toMiddle = element => call(element, 'scrollIntoView', { block: 'center', inline: 'center', behavior: 'instant' });

const locate = (ref, action) => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  const tag = get(element, 'localName');
  if (matches(element, ':disabled')) return { error: 'disabled' };
  if (action === 'type' && !takesText(element)) return { error: 'textless' };
  // Both open a window of the system's, which the page cannot close.
  // A key does it as well.
  const opens = ['click', 'press'].includes(action);
  if (opens && tag === 'select') return { error: 'select' };
  if (opens && tag === 'input' && element.type === 'color') return { error: 'picker' };
  toMiddle(element);
  const isPlain = takesText(element) || ['checkbox', 'radio', 'range'].includes(get(element, 'type'));
  return { ...place(element), isPlain };
};

const activeIn = root => {
  let active = get(root, 'activeElement');
  for (let inner; active && (inner = get(active, 'shadowRoot')?.activeElement);) active = inner;
  return active;
};

// In a frame it has the keyboard only while each page around it gives it to the frame.
const hasKeyboard = element => {
  const active = activeIn(get(element, 'ownerDocument'));
  if (active !== element && !call(element, 'contains', active)) return false;
  const frame = windowOf(element).frameElement;
  return !frame || hasKeyboard(frame);
};

// Whether the element has the keyboard; `force` gives it to it.
const focus = (ref, force) => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  if (force) {
    windowOf(element).focus();
    call(element, 'focus', { preventScroll: true });
  }
  return { focused: hasKeyboard(element) };
};

// What came of the keys sent since the last `listen`: how many went to the element
// typed into, and how many were over, in whichever frame. A frame writes into the
// record of the page that listens, so what it wrote stays when the frame goes.
let aim = null;
let record = { taken: 0, over: 0 };
const hear = event => {
  if (!event.isTrusted) return;
  if (event.type === 'keyup') record.over += 1;
  else if (event.composedPath().includes(aim)) record.taken += 1;
};

// How it is with the time a page has, after a click or a key, to change its address by
// itself: null until one is heard, false while that time runs, true when it is up. A
// timer of the page's own thread, set once the page's listeners are done: however late
// the page runs, a shorter timer that those listeners set comes before it. The last of
// the click, the key down and the key up counts: a page may act on any of them.
const late = { isOver: null, time: 0, turn: 0 };
const hearAct = event => {
  if (!event.isTrusted) return;
  late.isOver = false;
  const turn = late.turn += 1;
  setTimeout(() => setTimeout(() => { if (turn === late.turn) late.isOver = true; }, late.time), 0);
};

// Now, so before any listener of the page, which may keep an event to itself.
const hearKeys = () => {
  for (const kind of ['keydown', 'keyup']) addEventListener(kind, hear, true);
  for (const kind of ['click', 'keydown', 'keyup']) addEventListener(kind, hearAct, true);
};
hearKeys();

// `document.open` takes every listener of a page away, so they are added again
// each time; one that is still there keeps its place.
const listen = (element, fresh) => {
  [aim, record] = [element, fresh];
  hearKeys();
  for (let index = 0; index < frames.length; index += 1) {
    try { frames[index].__wt?.listen(element, fresh); } catch { /* of another origin */ }
  }
};

// How it went with the last keys; `isNext` starts a new record for those to come.
const keys = (ref, isNext) => {
  const element = resolve(ref);
  if (isNext) {
    if (!element) return { error: 'gone' };
    listen(element, { taken: 0, over: 0 });
  }
  return { ...record, focused: !!element && hasKeyboard(element) };
};

// What is typed goes behind what is there.
const caretToEnd = ref => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  try {
    element.setSelectionRange(element.value.length, element.value.length);
  } catch {
    call(get(element, 'ownerDocument'), 'getSelection')?.modify('move', 'forward', get(element, 'isContentEditable') ? 'documentboundary' : 'lineboundary');
  }
  return {};
};

const select = (ref, wanted) => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  if (get(element, 'localName') !== 'select') return { error: 'optionless' };
  if (matches(element, ':disabled')) return { error: 'disabled' };
  const option = [...element.options].find(item => !item.disabled && item.value === wanted)
    || [...element.options].find(item => !item.disabled && clean(item.label) === clean(wanted));
  if (!option) return { error: 'option' };
  toMiddle(element);
  const point = place(element);
  if (point.error) return point;
  option.selected = true;
  element.dispatchEvent(new Event('input', { bubbles: true }));
  element.dispatchEvent(new Event('change', { bubbles: true }));
  return { ...point, isPlain: true };
};

// MARK: Quiet

const activity = { last: performance.now(), count: 0 };
let isWatching = false;

// Counts what changes from now on; answers how often and for how long nothing has.
// `start` begins anew, before an action; `lateTime` is the time for a late address, in ms.
const quiet = (start, lateTime) => {
  if (!isWatching) {
    isWatching = true;
    const note = () => {
      activity.last = performance.now();
      activity.count += 1;
    };
    new MutationObserver(note).observe(document, { subtree: true, childList: true, attributes: true, characterData: true });
    for (const kind of ['input', 'change']) call(document, 'addEventListener', kind, note, true);
  }
  if (start) {
    activity.last = performance.now();
    [late.isOver, late.time] = [null, lateTime];
    late.turn += 1;
    hearKeys(); // Again each time, as `listen` does: `document.open` takes them away.
  }
  return { id, count: activity.count, quiet: performance.now() - activity.last, isLateOver: late.isOver };
};

// Where the page's own tags take styles and scripts from: origins, in the order of the
// page. A page may have any number of tags, so it stops early.
const sources = () => {
  const origins = new Set();
  let left = 5000;
  for (const element of call(document, 'querySelectorAll', 'link[rel~="stylesheet" i][href], script[src]')) {
    if (left-- === 0 || origins.size === 200) break;
    const address = get(element, get(element, 'localName') === 'link' ? 'href' : 'src');
    if (typeof address !== 'string' || !/^https?:/i.test(address)) continue;
    try { origins.add(new URL(address).origin); } catch { /* not an address */ }
  }
  return { origins: [...origins] };
};

// The scripts of the agent that run. WebKit ends a call whose promise nothing
// refers to any more, whenever it next collects garbage.
const held = new Set();
const hold = running => { held.add(running); };
const release = running => { held.delete(running); };

Object.defineProperty(globalThis, '__wt', {
  value: Object.freeze({
    ready: true, host: ownHost, parts, read, locate, focus, listen, keys, caretToEnd, select, quiet, hold, release, sources
  })
});
