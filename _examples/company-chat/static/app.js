// The page knows one server: the shop's own. It never sees a Plexon key, a
// handle or the history format. It sends a message and reads the reply as
// four kinds of event: delta, tool, done, error.

const log = document.getElementById('log');
const empty = document.getElementById('empty');
const form = document.getElementById('form');
const input = document.getElementById('message');
const sendBtn = document.getElementById('send');
const stopBtn = document.getElementById('stop');
const resetBtn = document.getElementById('reset');
const devTurn = document.getElementById('dev-turn');
const devBalance = document.getElementById('dev-balance');

let running = null; // the AbortController of the turn in flight

function addMessage(role, text) {
  empty.hidden = true;
  const el = document.createElement('div');
  el.className = 'msg ' + role;
  el.textContent = text; // textContent, never innerHTML: a reply is text
  log.appendChild(el);
  log.scrollTop = log.scrollHeight;
  return el;
}

function addNotice(text) {
  const el = document.createElement('div');
  el.className = 'notice';
  el.setAttribute('role', 'alert');
  el.textContent = text;
  log.appendChild(el);
  log.scrollTop = log.scrollHeight;
}

function setRunning(controller) {
  running = controller;
  const busy = controller !== null;
  sendBtn.hidden = busy;
  stopBtn.hidden = !busy;
  resetBtn.disabled = busy;
  if (!busy) input.focus();
}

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

async function send(text) {
  const mine = addMessage('user', text);
  const reply = addMessage('assistant', '');
  reply.classList.add('writing');
  const controller = new AbortController();
  setRunning(controller);
  let finished = false;
  try {
    const res = await fetch('/api/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ message: text }),
      signal: controller.signal,
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new Error(body.error || 'Something went wrong. Try again.');
    }
    await readEvents(res.body, (ev) => {
      if (ev.type === 'tool') {
        reply.classList.add('looking');
      } else if (ev.type === 'delta') {
        reply.classList.remove('looking');
        reply.textContent += ev.text;
        log.scrollTop = log.scrollHeight;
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
    if (stopped && reply.textContent !== '') {
      // The server keeps what the customer saw of a stopped reply.
      reply.classList.add('stopped');
    } else {
      // The server dropped this turn from the history. Drop it here too, and
      // give the customer their words back to send again.
      reply.remove();
      mine.remove();
      if (input.value === '') input.value = text;
      if (!log.querySelector('.msg')) empty.hidden = false;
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
  for (const m of messages) addMessage(m.role, m.text);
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
  if (!text || running) return;
  input.value = '';
  input.style.height = '';
  send(text);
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
