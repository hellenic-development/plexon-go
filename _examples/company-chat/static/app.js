// The page knows one server: the shop's own. It never sees a Plexon key, a
// handle or the history format. It sends a message, with pictures when the
// customer attached some and the web switches when the server offers them,
// and reads the reply as nine kinds of event: picture, delta, tool (the food
// lookup is running), step (a sentence about a step on the web or in the
// company's documents), results (pages found, listed under the reply),
// passages (passages of the company's documents, listed under the reply),
// cite, done, error.

const log = document.getElementById('log');
const empty = document.getElementById('empty');
const form = document.getElementById('form');
const input = document.getElementById('message');
const sendBtn = document.getElementById('send');
const stopBtn = document.getElementById('stop');
const resetBtn = document.getElementById('reset');
const attachBtn = document.getElementById('attach');
const fileInput = document.getElementById('file');
const tray = document.getElementById('tray');
const devTurn = document.getElementById('dev-turn');
const devBalance = document.getElementById('dev-balance');
const webBox = document.getElementById('web');
const webOneCall = document.getElementById('web-onecall');
const webDeep = document.getElementById('web-deep');
const devStore = document.getElementById('dev-store');

const MAX_PICTURES = 3;
const MAX_SIDE = 1568; // a photo is shrunk to this before it is sent

let running = null; // the AbortController of the turn in flight
let pending = []; // pictures attached to the message being written, as data URIs
let webOffered = false; // the server was started with -web

// --- Following the bottom ---------------------------------------------------
//
// The log follows new text as long as the customer is at the bottom. Scrolling
// up to read an older message lets go of it; scrolling back down takes hold
// again. One observer covers every way the log grows: a new message, a piece
// of a reply, a picture that finished loading, a status line, a list of
// results opened.

let following = true;
let placedAt = 0; // where the last toBottom left the log

function toBottom() {
  log.scrollTop = log.scrollHeight;
  placedAt = log.scrollTop;
  // On a very short window the page itself may scroll as well.
  window.scrollTo(0, document.documentElement.scrollHeight);
}

// Only the customer moving up lets go. Growing text never moves the scroll
// position, so a position above where toBottom left it means the customer
// scrolled. This is checked on the scroll event and again right before every
// automatic scroll: a scroll event arrives a frame late, and a piece of text
// landing in that frame must not pull the customer back down.
function settle() {
  const gap = log.scrollHeight - log.clientHeight - log.scrollTop;
  if (gap < 60) following = true;
  else if (log.scrollTop < placedAt - 40) following = false;
  return following;
}

log.addEventListener('scroll', settle);

// The observer runs before the browser paints the change, so the log is
// never shown a frame behind its own text.
new MutationObserver(() => {
  if (following && log.scrollTop >= placedAt - 40) toBottom();
  else following = false;
}).observe(log, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['class', 'hidden', 'open'] });

new ResizeObserver(() => {
  if (following) toBottom();
}).observe(log);

// Removing messages (a failed turn, a new conversation) can shorten the log,
// which moves the position without the customer touching it.
function reseat() {
  following = true;
  toBottom();
}

// --- Markdown ---------------------------------------------------------------
//
// A reply is Markdown, and the page shows it as such: tables, lists, headings,
// code. Two libraries do the work, both served by this server from /vendor:
// marked turns Markdown into HTML, and DOMPurify removes anything from that
// HTML that could act. The second step is not optional. A model repeats what
// it reads, and it reads what customers write and what tools return, so a
// reply is untrusted input like any other.
//
// A citation mark is kept in the reply's text as a placeholder: two
// private-use characters around this page load's random value and the mark's
// number. Markdown leaves it alone, and placeMarks turns it into a link after
// the Markdown is rendered. Text in a reply cannot spell out a mark, since it
// cannot know the value.

const NONCE = Array.from(crypto.getRandomValues(new Uint8Array(6)), (b) => b.toString(16).padStart(2, '0')).join('');
const MARK_OPEN = '\u{E000}' + NONCE + ':';
const MARK_CLOSE = '\u{E001}';
const MARK_BODY = MARK_OPEN + '\\d+' + MARK_CLOSE;
const MARK = new RegExp('^' + MARK_OPEN + '(\\d+)' + MARK_CLOSE + '$');
const MARKS = new RegExp('(' + MARK_BODY + ')');
const ALL_MARKS = new RegExp(MARK_BODY, 'g');
const markOf = (n) => MARK_OPEN + n + MARK_CLOSE;

marked.use({
  gfm: true,
  breaks: true, // a single line break in a reply is a line break on the page
  walkTokens(token) {
    // A picture in a reply would make the browser fetch an address the model
    // chose, and an address can carry data out. Show it as a link instead.
    if (token.type === 'image') {
      const label = token.text || token.href;
      token.type = 'link';
      token.tokens = [{ type: 'text', raw: label, text: label, escaped: false }];
    }
    // A mark right after a bare address is read as part of it. It leaves the
    // address here, before the cleaning: taken out after it, a mark in the
    // middle of an address could leave one the cleaning never saw.
    if (token.type === 'link') token.href = token.href.replace(ALL_MARKS, '');
  },
});

const CLEAN = {
  FORBID_TAGS: ['img', 'picture', 'source', 'video', 'audio', 'iframe', 'object', 'embed', 'svg', 'math', 'style', 'form', 'button', 'textarea', 'select'],
  FORBID_ATTR: ['style', 'class', 'id', 'name', 'srcset', 'background'],
  // Links may be http, https, mailto or tel. The second half lets through
  // values with no scheme at all, which is every attribute that is not a
  // link (type="checkbox", align="right") and relative addresses.
  ALLOWED_URI_REGEXP: /^(?:(?:https?|mailto|tel):|[^a-z]|[a-z+.\-]+(?:[^a-z+.\-:]|$))/i,
};

// renderMarkdown shows text in el as Markdown. It is called again with the
// whole reply so far each time a piece arrives: half a table reads as text
// until its last row lands, then becomes a table.
function renderMarkdown(el, text) {
  el.innerHTML = DOMPurify.sanitize(marked.parse(text), CLEAN);
  for (const a of el.querySelectorAll('a')) {
    a.target = '_blank';
    a.rel = 'noopener noreferrer nofollow';
  }
  // A task list keeps its checkboxes, which only show state.
  for (const box of el.querySelectorAll('input')) {
    if (box.type === 'checkbox') box.disabled = true;
    else box.remove();
  }
  // A wide table scrolls inside its message, not the whole page.
  for (const table of el.querySelectorAll('table')) {
    const wrap = document.createElement('div');
    wrap.className = 'table-scroll';
    table.replaceWith(wrap);
    wrap.appendChild(table);
  }
}

// --- Sources and citation marks ---------------------------------------------
//
// A reply that used the web carries marks: a small number at the end of the
// text a source supports. The server numbers a source at its first citation,
// so the marks read 1, 2, 3 in order. Under the reply the page lists the
// cited sources by those numbers, and folds the other pages the web turn
// found below them, unnumbered.
//
// Every address and title here came from a search result or a page the model
// read, so they are untrusted like the reply itself. They go into the page
// through DOM calls and textContent, never into HTML as a string, and an
// address is only ever a link the customer may open in a new tab: the page
// never loads it.

const isWebAddress = (address) => /^https?:\/\//i.test(address);

function hostOf(address) {
  try {
    return new URL(address).hostname;
  } catch {
    return address;
  }
}

// sourceLink answers a link to a source, opened in a new tab that learns
// nothing about this page.
function sourceLink(src, text) {
  const a = document.createElement('a');
  a.href = src.url;
  a.target = '_blank';
  a.rel = 'noopener noreferrer nofollow';
  a.textContent = text;
  return a;
}

function citeMark(src) {
  const sup = document.createElement('sup');
  sup.className = 'cite';
  const a = sourceLink(src, String(src.n));
  const name = src.title || hostOf(src.url);
  a.title = name;
  a.setAttribute('aria-label', `Source ${src.n}: ${name}`);
  sup.appendChild(a);
  return sup;
}

// placeMarks turns the placeholders in a rendered reply into marks. A mark
// for a number the page has no source for, or one that is not a web address,
// is dropped. A mark that falls inside a link of the reply goes right after
// that link, since a link cannot hold another.
function placeMarks(el, sources) {
  const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  const found = [];
  while (walker.nextNode()) {
    if (walker.currentNode.nodeValue.includes(MARK_OPEN)) found.push(walker.currentNode);
  }
  for (const node of found) {
    const words = document.createDocumentFragment();
    const marks = [];
    for (const piece of node.nodeValue.split(MARKS)) {
      const m = MARK.exec(piece);
      if (!m) {
        if (piece) words.append(piece);
        continue;
      }
      const src = sources.get(Number(m[1]));
      if (!src || !isWebAddress(src.url)) continue;
      if (node.parentElement.closest('a')) marks.push(citeMark(src));
      else words.append(citeMark(src));
    }
    const link = node.parentElement.closest('a');
    node.replaceWith(words);
    if (link && marks.length) link.after(...marks);
  }
}

// renderReply shows a reply with its marks.
function renderReply(el, raw, sources) {
  renderMarkdown(el, raw);
  placeMarks(el, sources);
}

// A line a mark must not be glued to: a code fence, a rule, a heading's
// underline.
const BLOCK_LINE = /^ {0,3}(?:`{3,}|~{3,}|(?:- *){3,}|(?:\* *){3,}|(?:_ *){3,}|=+) *$/;
const TABLE_ROW = /^ {0,3}\|.*\|$/;

// withMark answers text with a mark put at its end, where the Markdown still
// reads it. Both the live reply and a reloaded one place their marks through
// it, so the two always render alike.
//
// Glued to a fence, a rule or a heading's underline, the mark turns that line
// into words: the rest of a reply would render inside a code block. So it
// goes on the next line. After a table row it would be a cell past the last
// column and be dropped, so it goes inside the row's last cell. Right after
// closing underscores it stops them closing, so it goes just inside them.
// After a line break it would open the next line: it would fold the next list
// item into the last one, or start the next paragraph. So it goes before the
// break, at the end of the words.
function withMark(text, mark) {
  const body = text.replace(/\s+$/, '');
  const tail = text.slice(body.length);
  const broken = tail.includes('\n');
  const last = body.slice(body.lastIndexOf('\n') + 1);
  if (body !== '' && BLOCK_LINE.test(last)) {
    return body + (broken ? tail : '\n') + mark;
  }
  if (TABLE_ROW.test(last)) {
    let at = body.length - 1;
    while (body[at - 1] === ' ') at--;
    return body.slice(0, at) + mark + body.slice(at) + tail;
  }
  const closing = (tail === '' || broken) && /(?<=[^\s_])_+$/.exec(body);
  if (closing) return body.slice(0, closing.index) + mark + body.slice(closing.index) + tail;
  if (broken) return body + mark + tail;
  return text + mark;
}

// withMarks puts a reply's kept marks back into its text, for a page that was
// reloaded. A mark's place counts the text as this page's strings do, and it
// is placed the way the live reply placed it.
function withMarks(text, marks) {
  let out = '';
  let at = 0;
  for (const m of [...marks].sort((a, b) => a.at - b.at)) {
    const cut = Math.min(Math.max(m.at, at), text.length);
    out = withMark(out + text.slice(at, cut), markOf(m.n));
    at = cut;
  }
  return out + text.slice(at);
}

// sourceList answers a list of sources: the title as the link, the site name
// beside it, and the number when the source has one.
function sourceList(tag, sources, label) {
  const list = document.createElement(tag);
  if (label) list.setAttribute('aria-label', label);
  for (const src of sources) {
    const item = document.createElement('li');
    if (src.n) item.value = src.n;
    const name = src.title || hostOf(src.url);
    if (isWebAddress(src.url)) item.appendChild(sourceLink(src, name));
    else item.append(name);
    if (src.site && src.site !== name) {
      const site = document.createElement('span');
      site.className = 'site';
      site.textContent = src.site;
      item.append(' ', site);
    }
    list.appendChild(item);
  }
  return list;
}

// addSources lists under a reply the sources it cited, in number order, and
// folds the other pages the web turn found below them. A reply that cites
// nothing lists the pages found: the first five, the rest folded the same way.
function addSources(el, cited, results) {
  const numbered = [...cited.values()].sort((a, b) => a.n - b.n);
  const citedURLs = new Set(numbered.map((s) => s.url));
  let rest = results.filter((r) => !citedURLs.has(r.url));
  if (numbered.length === 0 && rest.length === 0) return;
  const box = document.createElement('div');
  box.className = 'sources';
  if (numbered.length > 0) {
    box.appendChild(sourceList('ol', numbered, 'Sources'));
  } else {
    box.appendChild(sourceList('ul', rest.slice(0, 5), 'Pages found'));
    rest = rest.slice(5);
  }
  if (rest.length > 0) {
    const more = document.createElement('details');
    const summary = document.createElement('summary');
    summary.textContent = rest.length === 1 ? '1 more result' : `${rest.length} more results`;
    more.append(summary, sourceList('ul', rest, 'More results'));
    box.appendChild(more);
  }
  el.appendChild(box);
}

// addPassages lists under a reply the passages of the company's documents
// that the turn's searches and reads found, folded: the summary says how many
// and from which store. Each entry shows where the passage sits (the document,
// then the headings above it) and its text under that.
//
// The text is the company's own documents, and the server passed it on from a
// tool. It is treated like any text a person wrote: it goes into the page
// through DOM calls and textContent, never into HTML as a string.
function addPassages(el, store, passages) {
  if (!passages || passages.length === 0) return;
  const box = document.createElement('div');
  box.className = 'sources passages';
  const fold = document.createElement('details');
  const summary = document.createElement('summary');
  const from = store || 'the company documents';
  summary.textContent = passages.length === 1 ? `1 passage from ${from}` : `${passages.length} passages from ${from}`;
  const list = document.createElement('ul');
  list.setAttribute('aria-label', 'Passages');
  for (const p of passages) {
    const item = document.createElement('li');
    const where = document.createElement('span');
    where.className = 'where';
    where.textContent = [p.document, ...(p.path || [])].filter(Boolean).join(' > ');
    const text = document.createElement('p');
    text.textContent = p.text;
    item.append(where, text);
    list.appendChild(item);
  }
  fold.append(summary, list);
  box.appendChild(fold);
  el.appendChild(box);
}

// addStep puts an empty, hidden status line under a new reply's text. It is
// there before the first step arrives: some screen readers skip a status line
// that is created and filled in the same task.
function addStep(reply) {
  const step = document.createElement('p');
  step.className = 'step';
  step.setAttribute('role', 'status');
  step.hidden = true;
  textOf(reply).after(step);
}

// showStep shows one step on the web in the reply's status line, in the
// server's words. A screen reader reads it out as it changes.
function showStep(reply, text) {
  const step = reply.querySelector('.step');
  if (!step) return;
  step.hidden = false;
  step.textContent = text;
}

function hideStep(reply) {
  const step = reply.querySelector('.step');
  if (step) step.hidden = true;
}

function addWebNote(el) {
  const note = document.createElement('p');
  note.className = 'web-note';
  note.textContent = 'The web was not available for this answer.';
  el.appendChild(note);
}

// --- Messages ---------------------------------------------------------------

// addPicture shows a picture in a message, above its words.
function addPicture(el, src) {
  let row = el.querySelector('.pictures');
  if (!row) {
    row = document.createElement('div');
    row.className = 'pictures';
    el.prepend(row);
  }
  const img = document.createElement('img');
  img.src = src; // always a data URI: attached here, or fetched by the server
  img.alt = 'Picture in the message';
  img.addEventListener('load', () => following && toBottom());
  row.appendChild(img);
}

// addMessage shows a message. A reply from the history may carry what it had
// when it was written: its marks, the sources they number, the other pages
// found, the note that the web was not available, and the passages of the
// company's documents it found.
function addMessage(role, text, pictures = [], view = {}) {
  empty.hidden = true;
  following = true; // a new message always comes into view
  const el = document.createElement('div');
  el.className = 'msg ' + role;
  for (const src of pictures) addPicture(el, src);
  const body = document.createElement('div');
  body.className = 'text';
  el.appendChild(body);
  // The customer's own words stay plain text. A reply is Markdown.
  if (role === 'assistant') {
    const cited = new Map((view.sources || []).map((s) => [s.n, s]));
    renderReply(body, withMarks(text, view.marks || []), cited);
    addSources(el, cited, view.results || []);
    if (view.no_web) addWebNote(el);
    addPassages(el, view.store, view.passages);
  } else {
    body.textContent = text;
  }
  log.appendChild(el);
  toBottom();
  return el;
}

const textOf = (el) => el.querySelector('.text');

function addNotice(text) {
  following = true;
  const el = document.createElement('div');
  el.className = 'notice';
  el.setAttribute('role', 'alert');
  el.textContent = text;
  log.appendChild(el);
  toBottom();
}

function setRunning(controller) {
  running = controller;
  const busy = controller !== null;
  sendBtn.hidden = busy;
  stopBtn.hidden = !busy;
  resetBtn.disabled = busy;
  attachBtn.disabled = busy;
  if (!busy) input.focus();
}

// --- Pictures ---------------------------------------------------------------

// shrink reads a picture file and answers it as a JPEG data URI no larger
// than MAX_SIDE on its long side. A phone photo of several megabytes becomes
// a few hundred kilobytes, which is all a model needs to read a plate.
async function shrink(file) {
  const bitmap = await createImageBitmap(file);
  const scale = Math.min(1, MAX_SIDE / Math.max(bitmap.width, bitmap.height));
  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.round(bitmap.width * scale));
  canvas.height = Math.max(1, Math.round(bitmap.height * scale));
  const ctx = canvas.getContext('2d');
  ctx.fillStyle = '#fff'; // a transparent PNG gets a white ground, not black
  ctx.fillRect(0, 0, canvas.width, canvas.height);
  ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  bitmap.close();
  return canvas.toDataURL('image/jpeg', 0.85);
}

function drawTray() {
  tray.replaceChildren();
  tray.hidden = pending.length === 0;
  pending.forEach((src, i) => {
    const chip = document.createElement('div');
    chip.className = 'chip';
    const img = document.createElement('img');
    img.src = src;
    img.alt = 'Picture ' + (i + 1);
    const remove = document.createElement('button');
    remove.type = 'button';
    remove.title = 'Remove picture';
    remove.setAttribute('aria-label', 'Remove picture ' + (i + 1));
    remove.textContent = '×';
    remove.addEventListener('click', () => {
      pending.splice(i, 1);
      drawTray();
      input.focus();
    });
    chip.append(img, remove);
    tray.appendChild(chip);
  });
}

async function attach(files) {
  for (const file of files) {
    if (!file.type.startsWith('image/')) continue;
    if (pending.length >= MAX_PICTURES) {
      addNotice('Send at most three pictures in one message.');
      break;
    }
    try {
      pending.push(await shrink(file));
    } catch {
      addNotice('That picture could not be read. Try a JPEG or a PNG.');
    }
  }
  drawTray();
  input.focus();
}

attachBtn.addEventListener('click', () => fileInput.click());

fileInput.addEventListener('change', () => {
  attach([...fileInput.files]);
  fileInput.value = ''; // so the same file can be picked again
});

// A picture copied from anywhere can be pasted into the message box.
input.addEventListener('paste', (e) => {
  const files = [...e.clipboardData.files].filter((f) => f.type.startsWith('image/'));
  if (files.length === 0) return;
  e.preventDefault();
  attach(files);
});

// And dropped on the composer.
form.addEventListener('dragover', (e) => {
  if (![...e.dataTransfer.types].includes('Files')) return;
  e.preventDefault();
  form.classList.add('dropping');
});
form.addEventListener('dragleave', () => form.classList.remove('dropping'));
form.addEventListener('drop', (e) => {
  e.preventDefault();
  form.classList.remove('dropping');
  attach([...e.dataTransfer.files]);
});

// --- A turn -----------------------------------------------------------------

// readEvents reads a text/event-stream body and calls onEvent with each
// event's JSON. EventSource cannot POST, so the stream is read by hand.
async function readEvents(body, onEvent) {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');
    let end;
    while ((end = buffer.indexOf('\n\n')) !== -1) {
      const block = buffer.slice(0, end);
      buffer = buffer.slice(end + 2);
      for (const line of block.split('\n')) {
        if (!line.startsWith('data:')) continue;
        let ev;
        try {
          ev = JSON.parse(line.slice(5));
        } catch {
          throw new Error('The connection was lost. Try again.');
        }
        onEvent(ev);
      }
    }
  }
}

async function send(text, pictures = []) {
  const mine = addMessage('user', text, pictures);
  const reply = addMessage('assistant', '');
  addStep(reply);
  const words = textOf(reply);
  let raw = ''; // the reply as it was written, with its marks, before it is rendered
  const cited = new Map(); // the reply's cited sources by number
  const results = []; // the pages the web turn found, in the order found
  const passages = []; // the passages of the company's documents, in the order found
  let passageStore = ''; // the name of the store they came from
  let noWeb = false; // the turn asked for the web and the model had none
  reply.classList.add('writing');
  const controller = new AbortController();
  setRunning(controller);
  let finished = false;
  const ask = { message: text, images: pictures };
  if (webOffered) {
    ask.web = { one_call: webOneCall.checked, deep: webOneCall.checked && webDeep.checked };
  }
  try {
    const res = await fetch('/api/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(ask),
      signal: controller.signal,
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new Error(body.error || 'Something went wrong. Try again.');
    }
    await readEvents(res.body, (ev) => {
      if (ev.type === 'picture') {
        // A picture link in the message, which the server downloaded.
        addPicture(mine, ev.text);
      } else if (ev.type === 'tool') {
        // The food lookup is running. Only the latest status shows, so a
        // step on the web before it goes.
        reply.classList.remove('writing');
        hideStep(reply);
        reply.classList.add('looking');
      } else if (ev.type === 'step') {
        // One step on the web or in the company's documents, worded by the
        // server. The latest one shows until text arrives, and again between
        // the pieces of a deep search or between the calls of a searched turn.
        reply.classList.remove('writing', 'looking');
        showStep(reply, ev.text);
      } else if (ev.type === 'results') {
        results.push(...(ev.sources || []));
      } else if (ev.type === 'passages') {
        // The server sends each passage once, however many calls found it.
        passageStore = ev.store || passageStore;
        passages.push(...(ev.passages || []));
      } else if (ev.type === 'cite') {
        // The mark goes at the end of the text written so far. Its first
        // citation brings the source, with its number.
        if (ev.source) cited.set(ev.source.n, ev.source);
        raw = withMark(raw, markOf(ev.n));
        renderReply(words, raw, cited);
      } else if (ev.type === 'delta') {
        reply.classList.remove('looking', 'writing');
        hideStep(reply);
        raw += ev.text;
        renderReply(words, raw, cited);
      } else if (ev.type === 'done') {
        finished = true;
        noWeb = ev.no_web === true;
        const tokens = (ev.tokens || 0).toLocaleString('en');
        devTurn.textContent = `${tokens} tokens, ${(ev.cost_credits || 0).toFixed(4)} credits`;
      } else if (ev.type === 'error') {
        throw new Error(ev.text);
      }
    });
    if (!finished) throw new Error('The connection was lost. Try again.');
  } catch (err) {
    const stopped = err.name === 'AbortError';
    // Any other failure may have left the server still writing: end the call.
    if (!stopped) controller.abort();
    if (stopped && raw !== '') {
      // The server keeps what the customer saw of a stopped reply.
      reply.classList.add('stopped');
    } else {
      // The server dropped this turn from the history. Drop it here too, and
      // give the customer their words and pictures back to send again.
      reply.remove();
      mine.remove();
      if (input.value === '') input.value = text;
      if (pending.length === 0) {
        pending = pictures.slice();
        drawTray();
      }
      if (!log.querySelector('.msg')) empty.hidden = false;
      reseat();
      if (!stopped) addNotice(err.message);
    }
  } finally {
    reply.classList.remove('writing', 'looking');
    reply.querySelector('.step')?.remove();
    // A reply that stays, whole or stopped, lists the sources it used.
    if (reply.isConnected) {
      addSources(reply, cited, results);
      if (noWeb) addWebNote(reply);
      addPassages(reply, passageStore, passages);
    }
    setRunning(null);
    loadBalance();
  }
}

async function loadHistory() {
  const res = await fetch('/api/history');
  if (!res.ok) return;
  const { messages } = await res.json();
  for (const m of messages) addMessage(m.role, m.text, m.images || [], m);
}

// loadConfig shows the web switches when the server offers them. On such a
// server every message may already search the web, through the tools the
// model picks. The switches choose the other way: Search in one call, which
// costs less and has no food lookup, and Deep search with it. They start off
// and stay as the visitor sets them for the next messages. It also names, in
// the developer panel, the knowledge store a server started with -knowledge
// reads.
async function loadConfig() {
  try {
    const res = await fetch('/api/config');
    if (!res.ok) return;
    const body = await res.json();
    webOffered = body.web === true;
    webBox.hidden = !webOffered;
    if (typeof body.knowledge === 'string' && body.knowledge !== '') devStore.textContent = body.knowledge;
  } catch {
    // Without the config the page offers what it always did.
  }
}

// Deep search is a kind of search in one call: it can only be on while that
// is.
webOneCall.addEventListener('change', () => {
  webDeep.disabled = !webOneCall.checked;
  if (!webOneCall.checked) webDeep.checked = false;
});

async function loadBalance() {
  try {
    const res = await fetch('/api/balance');
    const body = await res.json();
    if (!res.ok) devBalance.textContent = body.error;
    else if (body.new) devBalance.textContent = 'no account yet (the first message creates it)';
    else devBalance.textContent = body.available_credits.toLocaleString('en');
  } catch {
    devBalance.textContent = 'not read';
  }
}

form.addEventListener('submit', (e) => {
  e.preventDefault();
  const text = input.value.trim();
  if ((!text && pending.length === 0) || running) return;
  const pictures = pending;
  pending = [];
  drawTray();
  input.value = '';
  input.style.height = '';
  send(text, pictures);
});

input.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault();
    form.requestSubmit();
  }
});

input.addEventListener('input', () => {
  input.style.height = '';
  input.style.height = Math.min(input.scrollHeight, 160) + 'px';
});

stopBtn.addEventListener('click', () => running && running.abort());

resetBtn.addEventListener('click', async () => {
  const res = await fetch('/api/reset', { method: 'POST' });
  if (!res.ok) return;
  log.querySelectorAll('.msg, .notice').forEach((el) => el.remove());
  empty.hidden = false;
  reseat();
  pending = [];
  drawTray();
  loadBalance();
  devTurn.textContent = 'none yet';
  input.focus();
});

document.querySelectorAll('.starter').forEach((btn) => {
  btn.addEventListener('click', () => {
    if (!running) send(btn.textContent);
  });
});

loadConfig();
loadHistory();
loadBalance();
input.focus();
