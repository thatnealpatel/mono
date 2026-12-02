'use strict';

const SVG = 'http://www.w3.org/2000/svg';
const ROW = 32, H = 22, GAP = 80, PAD = 9, SLOT = 15;
const LENS = 5;  // power of the magnifying glass at full size

const $ = (id) => document.getElementById(id);

// What is drawn. The server lays the graph
// out afresh from this on every change.
const state = {
  root: '',
  open: new Set(),    // nodes whose links are drawn
  pinned: new Set(),  // nodes drawn whatever their kind
  selected: '',       // key of the selected node
  cycle: 0,           // number of the selected cycle
};
const view = { x: 40, y: 40, k: 1 };  // pan and zoom
let graph = { nodes: [], edges: [] };
let placed = new Map();               // key → { x, y, w, node, el }
const details = new Map();            // key → promise of its detail
const widths = new Map();             // label → width
let drawing = 0;                      // latest refresh
let hover = '';                       // key of the node under the pointer
let hovering = 0;                     // timer of the preview to come
let glass = null;                     // where the pointer is on the canvas
let focus = null;                     // where the glass looks, while it is out
let aimed = '';                       // key of the node the glass looks at

function fill(e, attrs, children, set) {
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v !== false && v != null) set(k, v);
  }
  for (const c of children) {
    if (c !== false && c != null && c !== '') e.append(c);
  }
  return e;
}
function el(name, attrs, ...children) {
  const e = document.createElement(name);
  return fill(e, attrs, children, (k, v) => e.setAttribute(k, v));
}
// show makes children all that e holds,
// leaving out those that are not there.
function show(e, ...children) {
  e.replaceChildren();
  return fill(e, null, children);
}
function svg(name, attrs, ...children) {
  const e = document.createElementNS(SVG, name);
  return fill(e, attrs, children, (k, v) => e.setAttribute(k, v));
}

async function getJSON(url) {
  const r = await fetch(url);
  if (!r.ok) {
    const e = await r.json().catch(() => ({}));
    throw new Error(e.error || (e.mode === 'miss' ? 'no such declaration' : 'request failed'));
  }
  return r.json();
}
function fail(err) {
  $('status').textContent = err ? String(err.message || err) : '';
}

function detail(key) {
  if (!details.has(key)) {
    // /api/decl answers a name too, with every declaration that has it.
    const p = getJSON('/api/decl?key=' + encodeURIComponent(key))
      .then((a) => a.matches.find((m) => (m.key || m.name) === key) || a.matches[0]);
    p.catch(() => details.delete(key));
    details.set(key, p);
  }
  return details.get(key);
}

// label names every node of g in short: by
// the last part of its name, which is where
// a theorem says what it proves. A last part
// that says little alone, as in Eq.symm or
// Foo._simp_1, keeps the part before it, and
// nodes left with the same label keep enough
// to tell them apart. The full name is shown
// while the pointer is on the node.
function label(g) {
  const telling = (s) => !/^_|_\d+$/.test(s) && (s.includes('_') || s.length >= 12);
  const short = (n) => n.parts.slice(-n.keep).join('.');
  for (const n of g.nodes) {
    n.parts = n.name.split('.');
    n.keep = Math.min(n.parts.length, telling(n.parts[n.parts.length - 1]) ? 1 : 2);
  }
  for (let again = true; again;) {
    again = false;
    const same = new Map();
    for (const n of g.nodes) same.set(short(n), (same.get(short(n)) || []).concat(n));
    for (const ns of same.values()) {
      if (ns.length < 2) continue;
      for (const n of ns) {
        if (n.keep < n.parts.length) { n.keep++; again = true; }
      }
    }
  }
  for (const n of g.nodes) {
    const s = short(n);
    n.label = s.length > 64 ? s.slice(0, 31) + '…' + s.slice(-31) : s;
  }
}

// tint colors a node by the namespace its
// name starts with, which its label leaves
// out. A name with no namespace has none.
function tint(n) {
  if (n.parts.length < 2) return null;
  let h = 0;
  for (const c of n.parts[0]) h = (h * 31 + c.codePointAt(0)) % 360;
  return `hsl(${h} 70% 50%)`;
}
function textWidth(s) {
  if (!widths.has(s)) {
    const m = $('measure');
    m.textContent = s;
    widths.set(s, m.getComputedTextLength() || s.length * 7.3);
  }
  return widths.get(s);
}
function kindClass(n) {
  switch (n.kind) {
  case 'theorem': case 'axiom': return n.kind;
  case 'def': case 'instance': case 'opaque': return 'def';
  case 'inductive': case 'structure': case 'class': return 'type';
  }
  return 'other';
}
function describe(n) {
  if (!n.known) return 'not indexed';
  return n.kind + (n.unresolved ? ', proof unavailable' : '');
}

// refresh asks for the graph and draws it,
// keeping the node named anchor where it is
// on the screen.
// query names the graph as it is, or as it
// would be with one more node open, in the
// words /api/graph is asked in.
function query(also) {
  const q = new URLSearchParams({ root: state.root });
  for (const k of state.open) q.append('open', k);
  if (also) q.append('open', also);
  for (const k of state.pinned) q.append('pin', k);
  if ($('statements').checked) q.set('statements', '1');
  if ($('all').checked) q.set('all', '1');
  return q;
}
function graphURL(also) {
  return '/api/graph?' + query(also);
}

// The fragment of the page's address holds
// the view: that query, and the selection.
// So a view is a link, and Back undoes a
// change to one. here is the view as the
// fragment would say it, and there is what
// the fragment says.
function here() {
  const q = query();
  if (state.selected) q.set('select', state.selected);
  return q.toString();
}
function there() {
  return new URLSearchParams(location.hash.slice(1)).toString();
}

// remember writes the view to the fragment,
// as a new entry in the history or over the
// current one. It reports whether the view
// was not the one already there.
function remember(push) {
  if (!state.root || here() === there()) return false;
  history[push ? 'pushState' : 'replaceState'](null, '', '#' + here());
  notice();
  return true;
}

// notice says something beside the controls
// until the view next changes.
function notice(...children) {
  show($('notice'), ...children);
}

async function refresh(anchor) {
  if (!state.root) return;
  remember(true);
  const turn = ++drawing;
  let g;
  try {
    g = await getJSON(graphURL());
  } catch (err) {
    if (turn === drawing) fail(err);
    return;
  }
  if (turn !== drawing) return;
  fail(null);
  const before = placed.get(anchor);
  graph = g;
  placed = place(g);
  const after = placed.get(anchor);
  if (before && after) {
    view.x += (before.x - after.x) * view.k;
    view.y += (before.y - after.y) * view.k;
  } else {
    home();
  }
  draw();
}

// place turns the layers and rows of g into
// positions, by key.
function place(g) {
  label(g);
  const cols = [];
  let top = Infinity;
  for (const n of g.nodes) {
    n.w = textWidth(n.label) + 2 * PAD + (n.more ? SLOT : 0) + (n.unresolved ? SLOT : 0);
    cols[n.layer] = Math.max(cols[n.layer] || 0, n.w);
    top = Math.min(top, n.row);
  }
  const xs = [];
  let x = 0;
  for (let i = 0; i < cols.length; i++) {
    xs[i] = x;
    x += (cols[i] || 0) + GAP;
  }
  const at = new Map();
  for (const n of g.nodes) {
    at.set(n.key, { x: xs[n.layer], y: (n.row - top) * ROW, w: n.w, node: n, el: null });
  }
  return at;
}

// curve joins the right of a to the left of
// b. Within a cycle b is not to the right,
// and the curve goes round to its far side.
function curve(a, b, off) {
  const x1 = a.x + a.w, y1 = a.y + H / 2 + off, y2 = b.y + H / 2 + off;
  if (b.x > a.x) {
    const x2 = b.x - 1, dx = Math.max(30, (x2 - x1) / 2);
    return `M${x1},${y1} C${x1 + dx},${y1} ${x2 - dx},${y2} ${x2},${y2}`;
  }
  const x2 = b.x + b.w + 1, out = Math.max(x1, x2) + 24 + Math.abs(y2 - y1) / 4;
  return `M${x1},${y1} C${out},${y1} ${out},${y2} ${x2},${y2}`;
}

// home puts the root at the left of the
// canvas, halfway down, at full size.
function home() {
  const p = placed.get(state.root);
  if (!p) return;
  view.k = 1;
  view.x = 40 - p.x;
  view.y = ($('canvas').clientHeight || 600) / 2 - p.y;
  applyView();
}

function applyView() {
  $('graph').setAttribute('transform', `translate(${view.x},${view.y}) scale(${view.k})`);
  magnify($('lens').classList.contains('on'));
}

function draw() {
  unpreview();
  aimed = '';
  applyView();
  const cycles = new Map();
  for (const p of placed.values()) {
    const c = p.node.cycle;
    if (!c) continue;
    if (!cycles.has(c)) cycles.set(c, []);
    cycles.get(c).push(p);
  }
  const boxes = [];
  for (const [c, ps] of cycles) {
    const x = Math.min(...ps.map((p) => p.x)) - 8;
    const y = Math.min(...ps.map((p) => p.y)) - 18;
    const r = Math.max(...ps.map((p) => p.x + p.w)) + 44;
    const b = Math.max(...ps.map((p) => p.y + H)) + 8;
    const box = svg('g', { class: 'cycle', 'data-cycle': c },
      svg('title', {}, 'These declarations each refer, directly or not, to all the others.'),
      svg('rect', { x, y, width: r - x, height: b - y, rx: 6 }),
      svg('text', { x: x + 6, y: y + 12 }, `cycle of ${ps.length}`));
    box.addEventListener('click', () => selectCycle(c));
    boxes.push(box);
  }
  $('cycles').replaceChildren(...boxes);

  const paths = [];
  for (const e of graph.edges) {
    const a = placed.get(e.from), b = placed.get(e.to);
    e.els = [];
    if (!a || !b) continue;
    if (e.proof) {
      e.els.push(svg('path', { class: 'edge proof', d: curve(a, b, 0), 'marker-end': 'url(#arrow)' }));
    }
    if (e.type) {
      e.els.push(svg('path', { class: 'edge statement', d: curve(a, b, e.proof ? 4 : 0), 'marker-end': 'url(#arrow)' }));
    }
    paths.push(...e.els);
  }
  $('edges').replaceChildren(...paths);

  const nodes = [];
  for (const p of placed.values()) {
    const n = p.node;
    const cls = ['node', kindClass(n), !n.known && 'unknown', n.unresolved && 'unresolved'];
    let slot = p.w - PAD - 2;
    const marks = [];
    if (n.more) {
      const t = svg('text', { class: 'toggle', x: slot - 8, y: 15 }, n.open ? '−' : '+');
      t.addEventListener('click', (ev) => { ev.stopPropagation(); toggle(n.key); });
      marks.push(t);
      slot -= SLOT;
    }
    if (n.unresolved) marks.push(svg('text', { class: 'badge', x: slot - 8, y: 15 }, '?'));
    p.el = svg('g', { class: cls.filter(Boolean).join(' '), transform: `translate(${p.x},${p.y})` },
      svg('rect', { width: p.w, height: H, rx: 4 }),
      tint(n) && svg('rect', { class: 'tint', width: p.w, height: H, rx: 4, style: `fill: ${tint(n)}` }),
      svg('text', { x: PAD, y: 15 }, n.label),
      ...marks);
    p.el.addEventListener('click', () => select(n.key));
    p.el.addEventListener('dblclick', () => { if (n.more) toggle(n.key); });
    p.el.addEventListener('pointerenter', () => enter(n));
    p.el.addEventListener('pointerleave', unpreview);
    nodes.push(p.el);
  }
  $('nodes').replaceChildren(...nodes);
  restyle();
}

// restyle marks the selection without
// redrawing, so a double click still lands
// on the node the first click selected.
function restyle() {
  for (const [key, p] of placed) {
    if (p.el) p.el.classList.toggle('selected', key === state.selected);
  }
  for (const box of $('cycles').children) {
    box.classList.toggle('selected', Number(box.getAttribute('data-cycle')) === state.cycle);
  }
  const hot = [];
  for (const e of graph.edges) {
    const on = e.from === state.selected || e.to === state.selected;
    for (const p of e.els || []) {
      p.classList.toggle('hot', on);
      if (on) hot.push(p);
    }
  }
  $('edges').append(...hot);  // draw them over the rest
}

function where(d) {
  return d.file && ` · ${d.file}${d.line ? `:${d.line}` : ''}`;
}

// card says what the node under the pointer
// is: its label leaves out the namespace,
// and its statement is otherwise a click
// away. It sits in a corner, clear of the
// preview that the same pointer brings up.
function card(n) {
  const write = (d) => show($('card'),
    el('b', {}, n.name),
    el('div', { class: 'meta' }, describe(n), d && where(d)),
    d && el('pre', {}, d.signature));
  write(null);
  if (n.known) detail(n.key).then((d) => { if (hover === n.key) write(d); }, () => {});
}

// enter is the pointer coming to rest on a
// node: its card, and soon its preview.
function enter(n) {
  hover = n.key;
  card(n);
  if (n.more && !n.open) hovering = setTimeout(() => preview(n.key), 200);
}

// preview shows, greyed, what opening the
// node under the pointer would add, each
// where opening it would put it. Nothing
// already drawn moves, as it would then.
async function preview(key) {
  let g;
  try {
    g = await getJSON(graphURL(key));
  } catch (err) {
    return;
  }
  const from = placed.get(key);
  if (hover !== key || !from) return;
  const at = place(g), to = at.get(key);
  const pos = (k) => {
    const p = at.get(k);
    return placed.get(k) || (p && { x: p.x + from.x - to.x, y: p.y + from.y - to.y, w: p.w, node: p.node });
  };
  const drawn = new Set(graph.edges.map((e) => e.from + '\n' + e.to));
  const ghosts = [];
  for (const e of g.edges) {
    const a = pos(e.from), b = pos(e.to);
    if (!a || !b || drawn.has(e.from + '\n' + e.to)) continue;
    ghosts.push(svg('path', { class: 'edge ghost' + (e.proof ? '' : ' statement'), d: curve(a, b, 0), 'marker-end': 'url(#arrow)' }));
  }
  for (const n of g.nodes) {
    if (placed.has(n.key)) continue;
    const p = pos(n.key);
    ghosts.push(svg('g', { class: 'ghost', transform: `translate(${p.x},${p.y})` },
      svg('rect', { width: p.w, height: H, rx: 4 }),
      svg('text', { x: PAD, y: 15 }, n.label)));
  }
  $('ghosts').replaceChildren(...ghosts);
}
function unpreview() {
  clearTimeout(hovering);
  hover = '';
  $('card').replaceChildren();
  $('ghosts').replaceChildren();
}

function toggle(key) {
  if (state.open.has(key)) state.open.delete(key);
  else state.open.add(key);
  return refresh(key);
}

// reveal draws the link from parent to key,
// which the kind filter may be hiding.
async function reveal(parent, key) {
  state.open.add(parent);
  state.pinned.add(key);
  await refresh(parent);
  select(key);
}

function setRoot(key) {
  return jump({ root: key, open: [key], statements: $('statements').checked, all: $('all').checked }, true);
}

// jump replaces the view by v, which is one
// as the server's /api/jump has them, and
// reports whether that changed it. What v
// selects is brought into sight.
async function jump(v, push) {
  if (v.root !== state.root) placed = new Map();
  state.root = v.root;
  state.open = new Set(v.open || []);
  state.pinned = new Set(v.pin || []);
  state.selected = v.select || v.root;
  state.cycle = 0;
  $('statements').checked = !!v.statements;
  $('all').checked = !!v.all;
  document.title = v.root + ' · leandoc view';
  const moved = remember(push);
  const key = state.selected;
  await refresh(v.root);
  if (state.selected !== key) return moved;
  const p = placed.get(key), box = $('canvas').getBoundingClientRect();
  if (p) {
    const x = view.x + p.x * view.k, y = view.y + p.y * view.k;
    if (x < 0 || x + p.w * view.k > box.width || y < 0 || y + H * view.k > box.height) {
      view.x += box.width / 2 - x - p.w * view.k / 2;
      view.y += box.height / 2 - y;
      applyView();
    }
  }
  select(key);
  return moved;
}

// arrive takes a view the server passes on
// from an agent, and says so: the view has
// changed under the reader's hands.
async function arrive(v) {
  const had = state.root;
  const moved = await jump(v, true);
  const undo = el('button', { title: 'Go back to the view before' }, 'undo');
  undo.addEventListener('click', () => history.back());
  notice('view set through /api/jump', had && moved && undo);
}

function linkList(title, parent, links) {
  if (!links.length) return [];
  const items = links.map((l) => {
    const li = el('li', { class: placed.has(l.key) && 'shown', title: 'Show in the graph' },
      l.name, ' ', el('span', { class: 'kind' }, describe(l)));
    li.addEventListener('click', () => reveal(parent, l.key));
    return li;
  });
  return [el('h3', {}, `${title} (${links.length})`), el('ul', { class: 'links' }, ...items)];
}

// rendered holds a docstring the server made
// HTML of. Its links open apart from the
// graph, and those within it go nowhere:
// the fragment of this page holds the view.
function rendered(html) {
  const div = el('div', { class: 'markdown' });
  div.innerHTML = html;
  for (const a of div.querySelectorAll('a[href]')) {
    if (a.getAttribute('href').startsWith('#')) a.removeAttribute('href');
    else fill(a, { target: '_blank', rel: 'noopener noreferrer' }, [], (k, v) => a.setAttribute(k, v));
  }
  return div;
}

async function select(key) {
  state.selected = key;
  state.cycle = 0;
  remember(false);
  restyle();
  const panel = $('panel');
  const p = placed.get(key);
  if (p && !p.node.known) {
    panel.replaceChildren(
      el('h2', {}, key),
      el('p', { class: 'warn' }, 'This declaration is in no index: its module is not built, or could not be read.'));
    return;
  }
  let d;
  try {
    d = await detail(key);
  } catch (err) {
    if (state.selected === key) panel.replaceChildren(el('h2', {}, key), el('p', { class: 'warn' }, String(err.message || err)));
    return;
  }
  if (state.selected !== key || state.cycle) return;

  const open = el('button', {}, state.open.has(key) ? 'Collapse' : 'Expand');
  open.addEventListener('click', () => toggle(key).then(() => select(key)));
  const root = el('button', {}, 'Start from here');
  root.addEventListener('click', () => setRoot(key));
  const proof = d.links.filter((l) => l.proof);
  const statement = d.links.filter((l) => l.type);
  show(panel,
    el('h2', {}, d.name),
    el('div', { class: 'meta' }, d.kind, where(d)),
    d.key && el('div', { class: 'meta' }, d.key),
    el('pre', {}, d.signature),
    d.unresolved && el('p', { class: 'warn' },
      'The proof of this declaration is not available in this build, so what it uses is unknown. It is not a verified leaf.'),
    d.html && rendered(d.html),
    el('div', {}, p && p.node.more && open, key !== state.root && root),
    d.body && el('details', {}, el('summary', {}, 'Source'), el('pre', {}, d.body)),
    ...linkList('Proof uses', key, proof),
    ...linkList('Statement mentions', key, statement),
    !d.unresolved && !proof.length && el('p', { class: 'meta' }, 'Its proof refers to no other declaration.'));
  panel.scrollTop = 0;
}

function selectCycle(c) {
  state.selected = '';
  state.cycle = c;
  restyle();
  const members = graph.nodes.filter((n) => n.cycle === c);
  const items = members.map((n) => {
    const li = el('li', {}, n.name, ' ', el('span', { class: 'kind' }, describe(n)));
    li.addEventListener('click', () => select(n.key));
    return li;
  });
  $('panel').replaceChildren(
    el('h2', {}, `Cycle of ${members.length} declarations`),
    el('p', {}, 'Each of these refers, directly or through the others, to every one of them. No edge has been dropped: the arrows inside the box are the references as recorded.'),
    el('ul', { class: 'links' }, ...items));
}

// Picking a theorem.
let asked = 0, active = -1, offered = [];

function offer(nodes) {
  offered = nodes;
  active = nodes.length ? 0 : -1;
  const items = nodes.map((n, i) => {
    const li = el('li', { class: i === active && 'active' }, n.name, ' ', el('span', { class: 'kind' }, describe(n)));
    li.addEventListener('mousedown', (ev) => { ev.preventDefault(); pick(n); });
    return li;
  });
  $('results').replaceChildren(...items);
}
function pick(n) {
  $('results').replaceChildren();
  offered = [];
  $('q').value = n.name;
  $('q').blur();
  setRoot(n.key);
}
let timer = 0;
$('q').addEventListener('input', () => {
  clearTimeout(timer);
  timer = setTimeout(async () => {
    const q = $('q').value.trim();
    const turn = ++asked;
    if (!q) return offer([]);
    try {
      const found = await getJSON('/api/search?q=' + encodeURIComponent(q));
      if (turn !== asked) return;
      const nodes = found.matches.map((m) => (
        { key: m.key || m.name, name: m.name, kind: m.kind, known: true, unresolved: m.unresolved }));
      fail(null);
      offer(nodes);
      if (!nodes.length) $('results').replaceChildren(el('li', { class: 'none' }, 'No declaration matches.'));
    } catch (err) {
      if (turn === asked) fail(err);
    }
  }, 150);
});
$('q').addEventListener('keydown', (ev) => {
  if (ev.key === 'Escape') {
    offer([]);
    $('q').blur();
  } else if (ev.key === 'Enter') {
    if (offered[active]) pick(offered[active]);
  } else if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
    if (!offered.length) return;
    ev.preventDefault();
    active = (active + (ev.key === 'ArrowDown' ? 1 : offered.length - 1)) % offered.length;
    const items = $('results').children;
    for (let i = 0; i < items.length; i++) items[i].classList.toggle('active', i === active);
    if (items[active] && items[active].scrollIntoView) items[active].scrollIntoView({ block: 'nearest' });
  }
});
$('q').addEventListener('blur', () => offer([]));
document.addEventListener('keydown', (ev) => {
  if (ev.key === '/' && document.activeElement !== $('q')) {
    ev.preventDefault();
    $('q').focus();
    $('q').select();
  }
});

$('statements').addEventListener('change', () => refresh(state.selected || state.root));
$('all').addEventListener('change', () => refresh(state.selected || state.root));
$('home').addEventListener('click', home);

// Dragging the background pans. Scrolling,
// or pinching, zooms about the pointer.
let drag = null;
let dragged = false;  // the last press moved the canvas
const canvas = $('canvas');
canvas.addEventListener('pointerdown', (ev) => {
  dragged = false;
  if (ev.button !== 0 || ev.target.closest('.node, .cycle')) return;
  drag = { x: ev.clientX - view.x, y: ev.clientY - view.y };
  canvas.setPointerCapture(ev.pointerId);
  canvas.classList.add('dragging');
});
canvas.addEventListener('pointermove', (ev) => {
  if (!drag) return;
  dragged = dragged || Math.hypot(ev.clientX - drag.x - view.x, ev.clientY - drag.y - view.y) > 3;
  view.x = ev.clientX - drag.x;
  view.y = ev.clientY - drag.y;
  applyView();
});
const drop = () => { drag = null; canvas.classList.remove('dragging'); };
canvas.addEventListener('pointerup', drop);
canvas.addEventListener('pointercancel', drop);

// Holding Ctrl or Command puts a magnifying
// glass under the pointer: a second drawing
// of the graph, enlarged. The glass grows
// stronger as the canvas is zoomed out, so
// that what it shows shrinks with the square
// root of the canvas and not in step with
// it: at a twentieth of full size its text
// is still that of the page.
//
// While the glass is out, where it looks
// moves that many times slower than the
// pointer does. The enlarged drawing then
// stands still and the glass slides over
// it, so the pointer is as fine a tool in
// the glass as it is on the canvas. What it
// points at is no longer what is under it,
// so the graph stops taking the pointer and
// the canvas works out which node is meant.
// Putting the glass away leaves the pointer
// on what the glass last looked at.
function power() {
  return LENS / Math.sqrt(view.k);
}
function magnify(on) {
  on = on && glass !== null;
  $('lens').classList.toggle('on', on);
  $('canvas').classList.toggle('magnified', on);
  if (!on) {
    // A page cannot move the pointer to where
    // the glass looked, so the canvas moves
    // to put that place under the pointer.
    const from = focus, key = aimed;
    focus = null;
    aimed = '';
    if (!from) return;
    unpreview();
    if (!glass) return;
    view.x += glass.x - from.x;
    view.y += glass.y - from.y;
    applyView();
    if (placed.has(key)) enter(placed.get(key).node);
    return;
  }
  if (!focus) focus = { x: glass.x, y: glass.y };
  $('lens').setAttribute('transform', `translate(${glass.x},${glass.y})`);
  $('lens-view').setAttribute('transform', `scale(${power()}) translate(${-focus.x},${-focus.y})`);
  aim();
}

// aim returns the place of the node the
// glass looks at, if any, and has that node
// treated as the one under the pointer.
function aim() {
  const x = (focus.x - view.x) / view.k, y = (focus.y - view.y) / view.k;
  let at = null;
  for (const p of placed.values()) {
    if (x >= p.x && x <= p.x + p.w && y >= p.y && y <= p.y + H) at = p;
  }
  const key = at ? at.node.key : '';
  if (key !== aimed) {
    unpreview();
    aimed = key;
    if (at) enter(at.node);
  }
  return at;
}
canvas.addEventListener('pointermove', (ev) => {
  const box = canvas.getBoundingClientRect();
  const to = { x: ev.clientX - box.left, y: ev.clientY - box.top };
  if (focus && glass) {
    focus.x += (to.x - glass.x) / power();
    focus.y += (to.y - glass.y) / power();
  }
  glass = to;
  magnify(ev.ctrlKey || ev.metaKey);
});
canvas.addEventListener('pointerleave', () => { glass = null; magnify(false); });
for (const type of ['keydown', 'keyup']) {
  window.addEventListener(type, (ev) => {
    if (ev.key === 'Control' || ev.key === 'Meta') magnify(type === 'keydown');
  });
}
window.addEventListener('blur', () => magnify(false));
canvas.addEventListener('click', () => {
  const p = focus && !dragged && aim();
  if (!p) return;
  const x = (focus.x - view.x) / view.k;
  if (p.node.more && x > p.x + p.w - PAD - SLOT) toggle(p.node.key);
  else select(p.node.key);
});
canvas.addEventListener('dblclick', () => {
  const p = focus && aim();
  if (p && p.node.more) toggle(p.node.key);
});
canvas.addEventListener('wheel', (ev) => {
  ev.preventDefault();
  // A wheel reports lines or pages, a
  // trackpad pixels, and a pinch small
  // steps with Ctrl set.
  const unit = ev.deltaMode === 1 ? 16 : ev.deltaMode === 2 ? 400 : 1;
  const step = ev.deltaY * unit / (ev.ctrlKey ? 100 : 500);
  const box = canvas.getBoundingClientRect();
  // Under the glass, zoom about what it shows.
  const px = focus ? focus.x : ev.clientX - box.left, py = focus ? focus.y : ev.clientY - box.top;
  const k = Math.min(4, Math.max(0.05, view.k * Math.exp(-step)));
  view.x = px - (px - view.x) * k / view.k;
  view.y = py - (py - view.y) * k / view.k;
  view.k = k;
  applyView();
}, { passive: false });

// fromHash shows the view the fragment
// holds. A fragment that is only a key is
// that declaration, opened.
function fromHash() {
  const text = location.hash.slice(1);
  let v;
  if (text.startsWith('root=')) {
    const q = new URLSearchParams(text);
    v = {
      root: q.get('root'), open: q.getAll('open'), pin: q.getAll('pin'),
      statements: q.has('statements'), all: q.has('all'), select: q.get('select'),
    };
  } else {
    let key = '';
    try {
      key = decodeURIComponent(text);
    } catch (err) {
      key = '';
    }
    v = { root: key, open: [key], statements: $('statements').checked, all: $('all').checked };
  }
  if (!v.root || state.root && here() === there()) return;
  $('q').value = v.root;
  notice();
  jump(v, false);
}
window.addEventListener('hashchange', fromHash);

// The server passes on each view posted to
// /api/jump, and tells a page just opened
// of the last, which is where to start if
// the address did not say.
const events = new EventSource('/api/events');
events.addEventListener('jump', (ev) => arrive(JSON.parse(ev.data)));
events.addEventListener('last', (ev) => { if (!state.root) arrive(JSON.parse(ev.data)); });

$('panel').replaceChildren(
  el('h2', {}, 'leandoc view'),
  el('p', {}, 'Pick a theorem to see what its proof uses. An arrow from A to B means the elaborated proof term of A mentions B; it is not a tactic trace, and does not say B is indispensable.'),
  el('p', {}, 'Click a node to read its statement. Use + and − on a node, or double-click it, to expand and collapse what it uses in place. A declaration used along several paths is drawn once.'),
  el('p', {}, 'Only theorems and axioms are drawn unless "all kinds" is on; the panel always lists every reference, and clicking one draws it.'));
fromHash();
if (!state.root) $('q').focus();
