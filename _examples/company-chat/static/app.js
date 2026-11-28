// The page knows one server: the shop's own. It never sees a Plexon key, a
// handle or the history format. It sends a message, with pictures when the
// customer attached some, and reads the reply as five kinds of event: picture,
// delta, tool, done, error.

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

const MAX_PICTURES = 3;
const MAX_SIDE = 1568; // a photo is shrunk to this before it is sent

let running = null; // the AbortController of the turn in flight
let pending = []; // pictures attached to the message being written, as data URIs

// --- Following the bottom ---------------------------------------------------
//
// The log follows new text as long as the customer is at the bottom. Scrolling
// up to read an older message lets go of it; scrolling back down takes hold
// again. One observer covers every way the log grows: a new message, a piece
// of a reply, a picture that finished loading, a status line.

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
}).observe(log, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['class'] });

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

function addMessage(role, text, pictures = []) {
  empty.hidden = true;
  following = true; // a new message always comes into view
  const el = document.createElement('div');
  el.className = 'msg ' + role;
  for (const src of pictures) addPicture(el, src);
  const body = document.createElement('div');
  body.className = 'text';
  // The customer's own words stay plain text. A reply is Markdown.
  if (role === 'assistant') renderMarkdown(body, text);
  else body.textContent = text;
  el.appendChild(body);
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
  const words = textOf(reply);
  let raw = ''; // the reply as it was written, before it is rendered
  reply.classList.add('writing');
  const controller = new AbortController();
  setRunning(controller);
  let finished = false;
  try {
    const res = await fetch('/api/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ message: text, images: pictures }),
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
        reply.classList.add('looking');
      } else if (ev.type === 'delta') {
        reply.classList.remove('looking', 'writing');
        raw += ev.text;
        renderMarkdown(words, raw);
      } else if (ev.type === 'done') {
        finished = true;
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
    setRunning(null);
    loadBalance();
  }
}

async function loadHistory() {
  const res = await fetch('/api/history');
  if (!res.ok) return;
  const { messages } = await res.json();
  for (const m of messages) addMessage(m.role, m.text, m.images || []);
}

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

loadHistory();
loadBalance();
input.focus();
