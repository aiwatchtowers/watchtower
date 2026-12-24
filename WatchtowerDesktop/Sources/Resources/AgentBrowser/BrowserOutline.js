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
// The host of an origin, read with no base: an opaque one ("null", of a sandboxed
// frame) is no host, where a base would make it the document's own.
const originHost = origin => {
  if (origin === 'null') return '';
  try { return new URL(origin).hostname.replace(/\.$/, ''); } catch { return ''; }
};
// An empty or srcdoc frame has the origin of the page that made it. A sandboxed one
// has an opaque origin: its host is that of its own address, and none in srcdoc.
const ownHost = self.origin === 'null' ? originHost(location.origin) : originHost(self.origin);
if (!isGranted(ownHost)) return;

// This world may see closed shadow roots, and then WebKit's own ones of fields and
// media too, where a password field keeps its text in the clear. Only an element a
// page may give a root of its own shows one here, to these scripts and Playwright's.
{
  const hosts = ['article', 'aside', 'blockquote', 'body', 'div', 'footer', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6',
    'header', 'main', 'nav', 'p', 'section', 'span'];
  const own = name => Object.getOwnPropertyDescriptor(Element.prototype, name).get;
  const [shadowRoot, localName, namespace] = [own('shadowRoot'), own('localName'), own('namespaceURI')];
  const mayHost = element => {
    const name = localName.call(element);
    return namespace.call(element) === 'http://www.w3.org/1999/xhtml' && (hosts.includes(name) || name.includes('-'));
  };
  Object.defineProperty(Element.prototype, 'shadowRoot', {
    get() { return mayHost(this) ? shadowRoot.call(this) : null; }, configurable: false, enumerable: true
  });
}

const clean = text => (text || '').replace(/\s+/g, ' ').trim();
const cut = (text, length) => text.length > length ? text.slice(0, length - 1) + '…' : text;

const isVisible = element => {
  const box = call(element, 'getBoundingClientRect');
  const style = getComputedStyle(element);
  return box.width >= 1 && box.height >= 1 && style.visibility === 'visible' && style.display !== 'none';
};

// Every element in the order of the page, those of shadow roots included. The world
// of these scripts sees closed roots too, where WebKit offers that (BrowserScripts).
function* elements(root) {
  for (const element of call(root, 'querySelectorAll', '*')) {
    yield element;
    const inner = get(element, 'shadowRoot');
    if (inner) yield* elements(inner);
  }
}

// MARK: Frames

const frameTags = ['iframe', 'frame', 'object', 'embed'];
const isFrame = element => frameTags.includes(get(element, 'localName'));

// The script of this world in a frame it may enter: one of this origin and the grant.
const enter = frame => {
  try {
    const inner = get(frame, 'contentWindow')?.__wt;
    return inner?.ready === true ? inner : null;
  } catch {
    return null; // Of another origin.
  }
};

// The host a frame was given; an empty or srcdoc frame has the origin of the page
// that made it. Where a frame of another origin went since is not known here.
const frameHost = frame => {
  const tag = get(frame, 'localName');
  if (tag !== 'object' && call(frame, 'hasAttribute', 'srcdoc')) return ownHost;
  const address = get(frame, tag === 'object' ? 'data' : 'src');
  return address ? hostOf(address) : ownHost;
};

// A frame of another site, which the agent neither reads nor touches.
const isForeign = frame => {
  if (!isFrame(frame) || enter(frame)) return false;
  const host = frameHost(frame);
  return !!host && !isGranted(host);
};

// A frame this world cannot enter. Where its page is now is not known here: one whose
// address is of the grant may show another site since. Acts take it for foreign.
const isShut = element => isFrame(element) && !enter(element);

// Whether the page holds a frame this world cannot enter, through those it can.
const holdsShut = () => {
  for (const element of elements(document)) {
    if (!isFrame(element)) continue;
    const inner = enter(element);
    if (!inner || inner.holdsShut()) return true;
  }
  return false;
};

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
// frame this world may enter, `{host}` for one of the grant that it may not and
// whose own script is asked, the host alone for one of another site, loaded or
// not. Only a place in the main document and in frames it may enter has
// coordinates `act` can work out, so only those get a `ref`, and Playwright's own
// numbers would repeat in each.
const parts = (mode, ref, hide) => {
  [hides, fieldsOf] = [hide === true, new Map()];
  const all = [views[mode](ref)];
  for (const frame of elements(document)) {
    if (!isFrame(frame) || !isVisible(frame)) continue;
    const inner = enter(frame);
    const host = frameHost(frame);
    if (inner) {
      const [first, ...rest] = inner.parts(mode, mode === 'aria' ? null : ref, hide);
      all.push(`[frame: ${inner.host}]\n${first}`, ...rest);
    } else if (host && !isGranted(host)) {
      all.push(`[frame of another site: ${plain(host)}]`);
    } else if (host && host !== ownHost) {
      all.push({ host });
    }
  }
  return all;
};

// Whether every document around this one is of the grant. A page of another site
// may hold one of the grant's in a frame, to have it clicked in unseen.
const isInGrant = () => {
  const origins = location.ancestorOrigins;
  if (!origins) return false;
  // Spelled as the page's own host is, one trailing dot off; an opaque one is none.
  return [...origins].every(origin => {
    const host = originHost(origin);
    return host !== '' && isGranted(host);
  });
};

// Null in a frame whose page reads it itself, and in one inside a frame of another site.
const read = (mode, isMain, turn, hide) => {
  let holder = null;
  try { holder = frameElement; } catch { /* of another origin */ }
  if (!isMain) return holder || !isInGrant() ? null : { id, host: ownHost, parts: parts(mode, null, hide) };
  turnTo(turn);
  const all = parts(mode, refOf, hide);
  return { id, host: ownHost, parts: all, refs: { outline: given.before + refs.length, aria: given.sequence + 1 } };
};

// MARK: Places

// The innermost element at a point of a document, through the shadow roots on the way.
const hitIn = (owner, x, y) => {
  let hit = call(owner, 'elementFromPoint', x, y);
  for (let depth = 0; hit && depth < 64; depth += 1) {
    const root = get(hit, 'shadowRoot');
    const inner = root && call(root, 'elementFromPoint', x, y);
    if (!inner || inner === hit || call(inner, 'getRootNode') !== root) break;
    hit = inner;
  }
  return hit;
};

// Whether `node` is `outer` or in it, through the shadow roots between them.
const within = (outer, node) => {
  for (let at = node; at; at = get(at, 'parentNode') ?? (get(at, 'nodeType') === 11 ? get(at, 'host') : null)) {
    if (at === outer) return true;
  }
  return false;
};

// Where a frame's page starts, in the coordinates of the page around it: inside its
// border and its padding.
const originOf = frame => {
  const box = call(frame, 'getBoundingClientRect');
  const style = getComputedStyle(frame);
  return {
    x: box.left + get(frame, 'clientLeft') + (parseFloat(style.paddingLeft) || 0),
    y: box.top + get(frame, 'clientTop') + (parseFloat(style.paddingTop) || 0),
  };
};

// Whether a transform matrix only moves: in 2D or in depth, with no perspective.
const isMove = matrix => {
  if (matrix === 'none') return true;
  const [, kind, list] = matrix.match(/^(matrix3d|matrix)\((.*)\)$/) || [];
  const values = (list || '').split(',').map(Number);
  if (kind === 'matrix') return values.length === 6 && values[0] === 1 && values[1] === 0 && values[2] === 0 && values[3] === 1;
  const unit = [1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0];
  return kind === 'matrix3d' && values.length === 16 && unit.every((value, index) => values[index] === value) && values[15] === 1;
};

// The parts of a value split at its spaces where no parenthesis is open: a calc()
// has spaces of its own, and one may hold another. Null when the parentheses do
// not close.
const topParts = value => {
  const parts = [];
  let depth = 0, part = '';
  for (const char of value.trim()) {
    if (char === '(') depth++;
    if (char === ')' && --depth < 0) return null;
    if (depth === 0 && /\s/.test(char)) {
      if (part) parts.push(part);
      part = '';
    } else part += char;
  }
  if (depth !== 0) return null;
  if (part) parts.push(part);
  return parts;
};

// Whether a transform or a translate moves the element in depth. A translate that
// does not read as one to three lengths, or whose depth is not a plain zero, is
// taken for one.
const movesInDepth = style => {
  const [, list] = style.transform.match(/^matrix3d\((.*)\)$/) || [];
  if (list && Number(list.split(',')[14]) !== 0) return true;
  if (style.translate === 'none') return false;
  const parts = topParts(style.translate);
  if (!parts || parts.length < 1 || parts.length > 3) return true;
  const by = parts[2];
  return by !== undefined && !(/^[-+]?[\d.]+[a-z%]*$/i.test(by) && parseFloat(by) === 0);
};

// The slot an element is shown in: also one of a closed shadow root, which this
// world may see while `assignedSlot` does not tell.
const slotOf = element => {
  const slot = get(element, 'assignedSlot');
  if (slot) return slot;
  const around = get(element, 'parentElement');
  const root = around && get(around, 'shadowRoot');
  if (!root) return null;
  for (const each of call(root, 'querySelectorAll', 'slot')) {
    if (call(each, 'assignedNodes').includes(element)) return each;
  }
  return null;
};

// What an element is drawn inside: the slot it is shown in, else its parent, the
// host of its shadow root, and with `acrossFrames` the frame of its document. An
// error where that frame is of another origin.
const drawnParent = (element, acrossFrames) => {
  const slot = slotOf(element);
  if (slot) return slot;
  const next = get(element, 'parentElement');
  if (next) return next;
  const parent = get(element, 'parentNode');
  if (get(parent, 'nodeType') === 11) return get(parent, 'host');
  return acrossFrames ? windowOf(element).frameElement : null;
};

// Whether something around the element, in its own document, has a perspective,
// which draws a move in depth as a scale.
const inPerspective = element => {
  for (let at = element, depth = 0; depth < 4096; depth += 1) {
    const next = drawnParent(at, false);
    if (!next) return false;
    if (getComputedStyle(next).perspective !== 'none') return true;
    at = next;
  }
  return true;
};

// Whether a transform or a zoom scales, turns or skews the element or anything
// it is drawn inside, up to the main page: then a point inside a frame there cannot
// be worked out from outside. A move alone shows in the frame's box; a move in depth
// does too, unless a perspective around it scales it. `isStrict` counts any
// transform and any perspective as well, moves included. The walk goes as the page
// is drawn: a slotted element is inside its slot, which DOM parents skip.
const isTurned = (element, isStrict = false) => {
  for (let at = element, depth = 0; at; depth += 1) {
    if (depth >= 4096) return true;
    const style = getComputedStyle(at);
    if (isStrict && (style.transform !== 'none' || style.perspective !== 'none')) return true;
    if (style.rotate !== 'none' || style.scale !== 'none' || !isMove(style.transform)) return true;
    if (movesInDepth(style) && inPerspective(at)) return true;
    const zoom = parseFloat(style.zoom);
    if (Number.isFinite(zoom) && zoom !== 1) return true;
    try { at = drawnParent(at, true); } catch { return true; }
  }
  return false;
};

// Whether a click that goes into the frame may land in one this world cannot enter,
// wherever in it: when the point inside cannot be worked out.
const mayLandShut = frame => {
  const inner = enter(frame);
  return !inner || inner.holdsShut();
};

// Whether a click at x, y of a document stays out of frames this world cannot enter,
// through the frames it can, down to what lies at that point in the end.
const landsInside = (hit, x, y, clicks) => {
  for (let at = hit, depth = 0; at && isFrame(at); depth += 1) {
    const inner = enter(at) && get(at, 'contentDocument');
    if (!inner || depth >= 64) return false;
    if (isTurned(at)) return !clicks || !mayLandShut(at);
    const start = originOf(at);
    x -= start.x;
    y -= start.y;
    at = hitIn(inner, x, y);
  }
  return true;
};

// The box of an element in the main document's coordinates, through the frames
// around it; an error when something lies over its middle, or the click would land
// in a frame this world cannot enter. `clicks`: a click of the Mac goes to that
// point, which a scaled or turned frame on the way makes unknown.
const place = (element, clicks) => {
  let box = [...call(element, 'getClientRects')].find(rect => rect.width >= 1 && rect.height >= 1);
  if (!box) return { error: 'hidden' };
  const window = windowOf(element);
  const middle = (from, to, end) => (Math.max(from, 0) + Math.min(to, end)) / 2;
  let x = middle(box.left, box.right, window.innerWidth);
  let y = middle(box.top, box.bottom, window.innerHeight);
  for (let target = element; target;) {
    const hit = hitIn(get(target, 'ownerDocument'), x, y);
    if (hit && (target === element ? !landsInside(hit, x, y, clicks) : isShut(hit))) return { error: 'foreign' };
    // What is around it does not count: there the element is clipped, or lets
    // clicks through. The label of a field hands them on.
    const isThere = hit && (within(target, hit) || call(hit, 'closest', 'label')?.control === target);
    if (!isThere) return { error: 'covered' };
    const frame = windowOf(target).frameElement;
    if (!frame) break;
    if (clicks && isTurned(frame) && mayLandShut(frame)) return { error: 'foreign' };
    const start = originOf(frame);
    x += start.x;
    y += start.y;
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

// Why the element cannot take the action now, if it cannot.
const unfit = (element, action) => {
  const tag = get(element, 'localName');
  if (matches(element, ':disabled')) return 'disabled';
  if (action === 'type' && !takesText(element)) return 'textless';
  // Both open a window of the system's, which the page cannot close.
  // A key does it as well.
  const opens = ['click', 'press'].includes(action);
  if (opens && tag === 'select') return 'select';
  if (opens && tag === 'input' && element.type === 'color') return 'picker';
  return null;
};

// A click and a text, which starts with one, go to the point.
const clicksFor = action => ['click', 'type'].includes(action);

const locate = (ref, action) => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  const why = unfit(element, action);
  if (why) return { error: why };
  toMiddle(element);
  const isPlain = takesText(element) || ['checkbox', 'radio', 'range'].includes(get(element, 'type'));
  return { ...place(element, clicksFor(action)), isPlain };
};

// Where the element is now, and whether it still takes the action, with no
// scrolling: asked once more right before the click, after everything the act
// waited for.
const aimAt = (ref, action) => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  const why = unfit(element, action);
  return why ? { error: why } : place(element, clicksFor(action));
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

// Whether the element itself has the keyboard, not something inside it.
const holdsKeyboard = element => {
  if (activeIn(get(element, 'ownerDocument')) !== element) return false;
  const frame = windowOf(element).frameElement;
  return !frame || hasKeyboard(frame);
};

// Where a key would go now, followed through shadow roots and the frames this world
// may enter: "foreign" when the keyboard is in a frame of another site by its address,
// "shut" when it is in another frame this world cannot enter.
const keyTarget = () => {
  const active = activeIn(document);
  if (!active || !isFrame(active)) return 'ok';
  const inner = enter(active);
  if (inner) return inner.keyTarget();
  return isForeign(active) ? 'foreign' : 'shut';
};

// Whether the element has the keyboard; `force` gives it to it, which runs the page's
// focus handlers: `moved` tells that it did. `action` asks first what `locate` and
// `aimAt` ask.
const focus = (ref, force, action) => {
  const element = resolve(ref);
  if (!element) return { error: 'gone' };
  const why = action ? unfit(element, action) : null;
  if (why) return { error: why };
  const moved = !!force && !holdsKeyboard(element);
  if (moved) {
    windowOf(element).focus();
    call(element, 'focus', { preventScroll: true });
  }
  if (keyTarget() !== 'ok') return { error: 'foreign', moved };
  return { focused: hasKeyboard(element), moved };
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

// How it went with the last keys, and where the next would go: a page may hand the
// keyboard to a frame after any key. `isNext` starts a new record for those to come.
const keys = (ref, isNext) => {
  const element = resolve(ref);
  if (isNext) {
    if (!element) return { error: 'gone' };
    listen(element, { taken: 0, over: 0 });
  }
  const target = keyTarget();
  return { ...record, target, focused: target === 'ok' && !!element && hasKeyboard(element) };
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
  const point = place(element, false);
  if (point.error) return point;
  option.selected = true;
  element.dispatchEvent(new Event('input', { bubbles: true }));
  element.dispatchEvent(new Event('change', { bubbles: true }));
  return { ...point, isPlain: true };
};

// MARK: Quiet

const activity = { last: performance.now(), count: 0 };
let isWatching = false;
// The time a page takes to load is no quiet: what its `load` listeners set going comes after.
addEventListener('load', () => { activity.last = performance.now(); });

// A turn of the page's timers: one set now comes after every timer already due, and one set
// in that turn after what those timers set, as the move to an address a script gave.
const timerTurn = () => new Promise(done => setTimeout(() => setTimeout(done, 0), 0));

// Counts what changes from now on; answers how often and for how long nothing has.
// `start` begins anew, before an action; `lateTime` is the time for a late address, in ms.
// Otherwise it answers after a turn of the page's timers: however late the page runs, what
// was due by then has run, and WebKit has heard of a page it leads to before the answer.
const quiet = async (start, lateTime) => {
  if (!isWatching) {
    isWatching = true;
    const note = () => {
      activity.last = performance.now();
      activity.count += 1;
    };
    new MutationObserver(note).observe(document, { subtree: true, childList: true, attributes: true, characterData: true });
    for (const kind of ['input', 'change']) call(document, 'addEventListener', kind, note, true);
  }
  if (!start) await timerTurn();
  if (start) {
    activity.last = performance.now();
    [late.isOver, late.time] = [null, lateTime];
    late.turn += 1;
    hearKeys(); // Again each time, as `listen` does: `document.open` takes them away.
  }
  return { id, count: activity.count, quiet: performance.now() - activity.last, isLateOver: late.isOver };
};

// The frames of this document that this world finds; WebKit counts more where one
// is in a closed shadow root this world cannot see.
const frameCount = () => [...elements(document)].filter(element => isFrame(element) && get(element, 'contentWindow')).length;

// MARK: Screenshot

// The part of [x, y, width, height] within `clip`.
const cutTo = ([x, y, width, height], [left, top, clipWidth, clipHeight]) => {
  const [from, to] = [Math.max(x, left), Math.max(y, top)];
  return [from, to, Math.min(x + width, left + clipWidth) - from, Math.min(y + height, top + clipHeight) - to];
};

// The visible part of every frame this world cannot enter, in this document's
// viewport, through the frames it can, to any depth: what a screenshot paints grey.
// A frame it can enter that holds one is painted whole when it, something around
// it or its own page is drawn transformed, scaled, turned, zoomed or in
// perspective: no arithmetic on turned pages.
const shutFrames = depth => {
  const view = [0, 0, innerWidth, innerHeight];
  if (depth >= 64) return [view];
  const found = [];
  for (const element of elements(document)) {
    if (!isFrame(element)) continue;
    const box = call(element, 'getBoundingClientRect');
    const whole = [box.left, box.top, box.width, box.height];
    const inner = enter(element);
    if (!inner) {
      found.push(whole);
      continue;
    }
    if (!inner.holdsShut()) continue;
    const page = get(element, 'contentDocument');
    const top = page && (get(page, 'body') || get(page, 'documentElement'));
    if (!top || isTurned(top, true)) {
      found.push(whole);
      continue;
    }
    const start = originOf(element);
    for (const [x, y, width, height] of inner.shutFrames(depth + 1)) {
      found.push(cutTo([x + start.x, y + start.y, width, height], whole));
    }
  }
  return found.map(rect => cutTo(rect, view)).filter(([, , width, height]) => width > 0 && height > 0);
};

// The same for the main page, in the points of what is seen of it.
const closedFrames = () => {
  const seen = visualViewport;
  return shutFrames(0).map(([x, y, width, height]) =>
    [(x - seen.offsetLeft) * seen.scale, (y - seen.offsetTop) * seen.scale, width * seen.scale, height * seen.scale]);
};

// While a picture is taken, the frames this world cannot enter are not drawn at
// all: a filter, a reflection or a blur behind glass then has nothing of them to
// spread. Each gets an inline `visibility: hidden !important`, with no transition
// that would keep it visible for a while. Its whole style attribute as it was, or
// that it had none, is kept here with the one written, and the declarations the
// hiding writes as they were, to be put back after the picture exactly.
const hideRules = [['transition', 'none'], ['visibility', 'hidden']];
// What the hiding writes, each with the longhands of a shorthand after it: a
// shorthand given through a variable has none to copy, so it goes back whole.
const hideGroups = [
  ['transition', 'transition-property', 'transition-duration', 'transition-timing-function', 'transition-delay', 'transition-behavior'],
  ['visibility']
];
const declarations = style => hideGroups.map(group =>
  group.map(name => [call(style, 'getPropertyValue', name), call(style, 'getPropertyPriority', name)]));
let hidden = [];
let hiddenIn = [];
let hiddenDepth = 0;
let isHiding = false;
// Any write to a hidden frame's style while the picture is taken, even one that
// puts back what was there, and any frame put in, even one taken out again.
let watcher = null;
let isTouched = false;

const holdsFrame = node => get(node, 'nodeType') === 1 && (isFrame(node) || [...elements(node)].some(isFrame));
// A write to a hidden frame's style, or a frame put in.
const touches = records => records.some(record =>
  record.type === 'attributes' || [...record.addedNodes].some(holdsFrame));

// Hides them, here and in every frame this world can enter; false when one still
// shows. Below 64 levels a frame is hidden whole.
const hideShut = depth => {
  showShut();
  isHiding = true;
  hiddenDepth = depth;
  let isHeld = true;
  const roots = [document];
  for (const element of elements(document)) {
    const inner = get(element, 'shadowRoot');
    if (inner) roots.push(inner);
    if (!isFrame(element)) continue;
    const entered = enter(element);
    if (entered && depth < 64) {
      hiddenIn.push(entered);
      isHeld = entered.hideShut(depth + 1) && isHeld;
      continue;
    }
    const before = call(element, 'hasAttribute', 'style') ? call(element, 'getAttribute', 'style') : null;
    const style = get(element, 'style');
    const old = declarations(style);
    for (const [name, value] of hideRules) call(style, 'setProperty', name, value, 'important');
    hidden.push({ element, before, old, ours: declarations(style), set: call(element, 'getAttribute', 'style') });
    isHeld = isHeld && getComputedStyle(element).visibility === 'hidden';
  }
  isTouched = false;
  watcher = new MutationObserver(records => { isTouched = isTouched || touches(records); });
  for (const { element } of hidden) watcher.observe(element, { attributes: true, attributeFilter: ['style'] });
  for (const root of roots) watcher.observe(root, { childList: true, subtree: true });
  return isHeld;
};

// Whether the frames here now are the ones hidden: one put in or rendered anew
// while the picture was taken never was.
const sameFrames = () => {
  const own = new Set(hidden.map(({ element }) => element));
  const inners = new Set(hiddenIn);
  for (const element of elements(document)) {
    if (!isFrame(element)) continue;
    const inner = enter(element);
    if (inner && hiddenDepth < 64 ? !inners.has(inner) : !own.has(element)) return false;
  }
  return true;
};

// Puts each group of declarations the hiding wrote back as it was, through the
// style object, which a page's policy on style attributes does not govern. A group
// that still holds what the hiding set goes back whole (so does every one with
// `all`), a shorthand given through a variable too. In one the page wrote a part of,
// each longhand that still holds the hiding's goes back alone: whatever the page
// wrote stays.
const putBack = (element, old, ours, all) => {
  const style = get(element, 'style');
  const now = declarations(style);
  const same = (one, other) => JSON.stringify(one) === JSON.stringify(other);
  hideGroups.forEach((group, index) => {
    if (!all && !same(now[index], ours[index])) {
      group.forEach((name, at) => {
        if (at === 0 || !same(now[index][at], ours[index][at])) return;
        const [was, important] = old[index][at];
        if (was) call(style, 'setProperty', name, was, important);
        else call(style, 'removeProperty', name);
      });
      return;
    }
    const [[value, priority], ...longhands] = old[index];
    if (value) return call(style, 'setProperty', group[0], value, priority);
    call(style, 'removeProperty', group[0]);
    group.slice(1).forEach((name, at) => {
      const [was, important] = longhands[at];
      if (was) call(style, 'setProperty', name, was, important);
    });
  });
};

// Puts back what the frames' own style said, exactly; false when one showed
// meanwhile, the page wrote a hidden frame's style, a frame came, or a frame is here
// that was not hidden. What the page wrote since stays as the page wrote it. The
// attribute's own text goes back after the declarations: where a page's policy
// refuses style attributes, it keeps the text and the declarations stay as put back.
const showShut = () => {
  let isHeld = true;
  if (watcher) {
    isHeld = !isTouched && !touches(watcher.takeRecords());
    watcher.disconnect();
    watcher = null;
  }
  if (isHiding) isHeld = sameFrames() && isHeld;
  isHiding = false;
  for (const { element, before, old, ours, set } of hidden) {
    try {
      isHeld = isHeld && getComputedStyle(element).visibility === 'hidden';
      if (call(element, 'getAttribute', 'style') !== set) {
        isHeld = false;
        putBack(element, old, ours, false);
        continue;
      }
      putBack(element, old, ours, true);
      if (before === null) call(element, 'removeAttribute', 'style');
      else call(element, 'setAttribute', 'style', before);
      if (JSON.stringify(declarations(get(element, 'style'))) !== JSON.stringify(old)) {
        isHeld = false;
        putBack(element, old, ours, true);
      }
    } catch {
      isHeld = false;
    }
  }
  hidden = [];
  for (const inner of hiddenIn) {
    try { isHeld = inner.showShut() && isHeld; } catch { isHeld = false; }
  }
  hiddenIn = [];
  return isHeld;
};

// The scripts of the agent that run. WebKit ends a call whose promise nothing
// refers to any more, whenever it next collects garbage.
const held = new Set();
const hold = running => { held.add(running); };
const release = running => { held.delete(running); };

Object.defineProperty(globalThis, '__wt', {
  value: Object.freeze({
    ready: true, host: ownHost, parts, read, locate, aimAt, focus, keyTarget, holdsShut, listen, keys, caretToEnd, select, quiet, hold, release,
    frameCount, shutFrames, closedFrames, hideShut, showShut
  })
});
