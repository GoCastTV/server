const byId = (id) => document.getElementById(id);
const buttons = [...document.querySelectorAll('[data-key]')];
const dialog = byId('pairing');
const devicesDialog = byId('devices-dialog');
const aliasDialog = byId('alias-dialog');
const forgetDialog = byId('forget-dialog');
const textDialog = byId('text-dialog');
const textForm = byId('text-form');
const textInput = byId('remote-text');
const textFeedback = byId('text-feedback');
const textHint = byId('text-hint');
const defaultTextHint = textHint.textContent;
const sendText = byId('send-text');
const closeText = byId('close-text');
const keyboard = byId('keyboard');
const ip = byId('ip');
const manualEntry = byId('manual-entry');
const code = byId('code');
let devices = [];
let selected = '';
let serverState = 'loading';
let forgetTarget = '';
let aliasTarget = '';
let textTarget = '';
let textField = { available: false, text: '', label: '' };
let textLoading = false;
let textEdited = false;
let textLoad = 0;
let textPending = false;
let textComposing = false;
let operation = false;
let session = null;
let revision = 0;
let renderedDevices = '';
let discoveryRequest;
let queue = [];
let draining = false;
let warming = new Map();
let warmed = new Set();
let refreshing = false;

const QUEUE_LIMIT = 64;
const QUEUE_TTL = 30000;

const states = {
  loading: 'Checking…',
  connected: 'Connected',
  disconnected: 'Paired · idle',
  connecting: 'Connecting…',
  unpaired: 'Pairing required',
  pairing: 'Pairing in progress',
  offline: 'Server unavailable',
};

const errors = {
  device_not_found: 'This Chromecast is no longer saved.',
  invalid_alias: 'Use an alias of up to 48 characters.',
  invalid_ip: 'Enter the Chromecast’s local IPv4 address.',
  invalid_text: 'Text must be non-empty, single-line and contain no control characters.',
  ime_not_supported: 'This Chromecast does not support text input.',
  pairing_in_progress: 'Pairing is already in progress.',
  pairing_required: 'Pair the Chromecast to use the remote.',
  pairing_session_expired: 'The code expired. Request a new one.',
  pairing_session_not_found: 'The session ended. Request a new code.',
  invalid_pairing_code: 'Incorrect code. Check the six characters on the TV.',
  busy: 'Another command is in progress. Try again.',
  device_unavailable: 'The Chromecast is unreachable. Check that it is on the same network.',
  device_identity_changed: 'The Chromecast identity changed. Pair it again.',
  device_timeout: 'The Chromecast took too long to respond.',
  protocol_error: 'The Chromecast returned an unexpected response.',
  storage_error: 'GoCast TV Server could not save the pairing.',
  queue_full: 'Too many remote commands are pending. Try again in a moment.',
};

function message(element, value = '') {
  element.textContent = value;
  element.hidden = !value;
}

// The backend rejects aliases with control characters; strip them before proposing one.
function deviceAlias(name) {
  return [...name.replace(/\p{Cc}/gu, '')].slice(0, 48).join('').trim();
}

async function request(path, payload, method = payload === undefined ? 'GET' : 'POST', signal) {
  const options = { cache: 'no-store', method, signal };
  if (payload !== undefined) {
    options.headers = { 'Content-Type': 'application/json' };
    options.body = JSON.stringify(payload);
  }
  let response;
  try {
    response = await fetch('/api/' + path, options);
  } catch {
    throw new Error('Could not reach GoCast TV Server.');
  }
  if (response.status === 202 || response.status === 204) return;
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw Object.assign(new Error(errors[data.error] || 'GoCast TV Server could not complete the request.'), { code: data.error });
  }
  return data;
}

function queueFullError() {
  return Object.assign(new Error(errors.queue_full), { code: 'queue_full' });
}

function discardedError() {
  return Object.assign(new Error('The queued command was cancelled.'), { code: 'queue_discarded' });
}

// Every action captures its target and payload when it is enqueued, so a later
// device switch can never redirect it. The promise settles when the server
// admits the action (202), not when the TV executes it.
function enqueue(target, path, payload) {
  if (!target) return Promise.reject(Object.assign(new Error('Choose a Chromecast first.'), { code: 'device_not_found' }));
  if (queue.length >= QUEUE_LIMIT) return Promise.reject(queueFullError());
  return new Promise((resolve, reject) => {
    const now = Date.now();
    queue.push({ target, path, payload, createdAt: now, expiresAt: now + QUEUE_TTL, resolve, reject });
    void drain();
  });
}

function enqueueKey(key, target = selected) {
  return enqueue(target, 'key', { ip: target, key });
}

function enqueueText({ ip, text, replace }) {
  return enqueue(ip, 'text', { ip, text, replace });
}

// Remove only the given target's waiting actions; other devices keep theirs.
function discardPending(target) {
  const remaining = [];
  for (const item of queue) {
    if (target !== undefined && item.target !== target) {
      remaining.push(item);
      continue;
    }
    item.reject(discardedError());
  }
  queue = remaining;
}

async function drain() {
  if (draining) return;
  draining = true;
  try {
    while (queue.length) {
      const item = queue[0];
      if (Date.now() >= item.expiresAt) {
        queue.shift();
        item.reject(discardedError());
        continue;
      }
      try {
        await ensureWarm(item.target);
      } catch {
        discardPending(item.target);
        continue;
      }
      // The action may have been discarded while the device warmed.
      if (queue[0] !== item) continue;
      if (Date.now() >= item.expiresAt) {
        queue.shift();
        item.reject(discardedError());
        continue;
      }
      queue.shift();
      try {
        await request(item.path, item.payload);
        item.resolve();
      } catch (error) {
        item.reject(error);
        discardPending(item.target);
      }
    }
  } finally {
    draining = false;
  }
}

// One shared promise per target, so a key burst opens a single control
// session instead of one per key.
function ensureWarm(target) {
  if (!target) return Promise.resolve();
  if (warmed.has(target) || devices.find((device) => device.ip === target)?.state === 'connected') {
    return Promise.resolve();
  }
  const pending = warming.get(target);
  if (pending) return pending;
  const promise = (async () => {
    try {
      await request('connect', { ip: target });
      warmed.add(target);
      devices = devices.map((device) => device.ip === target ? { ...device, state: 'connected' } : device);
      revision++;
      render();
    } catch (error) {
      warmed.delete(target);
      discardPending(target);
      message(byId('feedback'), error.message);
      throw error;
    } finally {
      warming.delete(target);
    }
  })();
  promise.catch(() => {});
  warming.set(target, promise);
  return promise;
}

function reportQueueError(error) {
  if (error.code === 'queue_discarded') return;
  message(byId('feedback'), error.code === 'queue_full' ? errors.queue_full : error.message);
  void refresh();
}

function currentDevice() {
  return devices.find((device) => device.ip === selected);
}

const octet = /^(?:0|[1-9]\d{0,2})$/;

function validIP(value) {
  const parts = value.split('.');
  if (parts.length !== 4 || !parts.every((part) => octet.test(part))) return false;
  const [a, b, c, d] = parts.map(Number);
  if (c > 255 || d > 255) return false;
  return a === 10 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b <= 31);
}

// Mirrors the server's Cc plus U+2028/U+2029 rejection; Cf characters such as
// ZWJ and BOM are allowed on both sides.
function validText(value) {
  return value.trim() !== '' && !/[\u0000-\u001F\u007F-\u009F\u2028\u2029]/u.test(value);
}

function render() {
  const device = currentDevice();
  const state = serverState === 'online' ? device?.state || 'unpaired' : serverState;
  byId('status').textContent = states[state] || states.loading;
  byId('dot').dataset.state = state;
  const title = device?.alias || 'Chromecast';
  byId('device-title').textContent = title;
  byId('device').setAttribute('aria-label', 'Manage Chromecasts · ' + title);
  message(byId('selected-ip'), device?.ip);
  renderDeviceList();
  const controllable = state === 'connected' || state === 'disconnected';
  buttons.forEach((button) => { button.disabled = !controllable || operation; });
  byId('connect').hidden = state !== 'disconnected';
  byId('connect').disabled = operation;
  byId('pair-label').textContent = session ? 'Enter code' : 'Add Chromecast';
  byId('pair').disabled = operation || serverState !== 'online';
  byId('submit').disabled = operation || (!session && !validIP(ip.value.trim()));
  byId('save-alias').disabled = operation;
  byId('confirm-forget').disabled = operation;
  keyboard.disabled = !controllable || operation || textPending;
  renderText();
}

function renderText() {
  sendText.disabled = !canSend();
  textInput.disabled = textPending;
  closeText.disabled = textPending;
  if (textPending) textForm.setAttribute('aria-busy', 'true');
  else textForm.removeAttribute('aria-busy');
  sendText.dataset.busy = textPending ? 'true' : 'false';
  const hint = textDialog.open ? textHintText() : defaultTextHint;
  if (textHint.textContent !== hint) textHint.textContent = hint;
}

// The hint describes the fetched field, never the text the user has typed.
function textHintText() {
  if (textLoading) return 'Reading the TV’s current text…';
  if (!textField.available) return 'Current TV text unavailable. Sending appends at the cursor.';
  if (textField.text === '') return 'The TV field is empty.';
  return 'Editing the TV’s current text.';
}

function canSend() {
  if (textLoading || textPending) return false;
  const text = textInput.value;
  // An empty input clears a known non-empty field; otherwise it has nothing to send.
  if (text === '') return textField.available && textField.text !== '';
  return validText(text);
}

function renderDeviceList() {
  const list = byId('devices-list');
  const signature = JSON.stringify([selected, devices.map(({ ip, alias }) => [ip, alias])]);
  if (signature !== renderedDevices) {
    renderedDevices = signature;
    const template = byId('device-row');
    list.replaceChildren(...devices.map(({ ip, alias }) => {
      const row = template.content.firstElementChild.cloneNode(true);
      row.dataset.ip = ip;
      row.querySelector('.device-ip').textContent = ip;
      message(row.querySelector('.device-alias'), alias);
      row.querySelector('[data-action="edit"]').setAttribute('aria-label', 'Edit alias for ' + ip);
      row.querySelector('.device-current').hidden = ip !== selected;
      const use = row.querySelector('[data-action="use"]');
      use.hidden = ip === selected;
      use.setAttribute('aria-label', 'Use ' + ip);
      row.querySelector('[data-action="forget"]').setAttribute('aria-label', 'Forget ' + ip);
      return row;
    }));
    byId('devices-empty').hidden = devices.length > 0;
  }
  for (const button of list.querySelectorAll('button')) {
    button.disabled = operation || serverState !== 'online';
  }
}

async function refresh() {
  if (refreshing) return;
  refreshing = true;
  const version = revision;
  try {
    const list = await request('devices');
    if (version === revision) {
      devices = list;
      serverState = 'online';
      if (!currentDevice()) {
        const previous = selected;
        selected = devices[0]?.ip || '';
        if (previous && previous !== selected) discardPending(previous);
      }
      for (const device of devices) {
        if (device.state !== 'connected') warmed.delete(device.ip);
      }
      const present = new Set(devices.map((device) => device.ip));
      for (const ip of warmed) {
        if (!present.has(ip)) warmed.delete(ip);
      }
    }
  } catch {
    if (version === revision) serverState = 'offline';
  } finally {
    refreshing = false;
  }
  render();
}

async function perform(action, feedback) {
  if (operation) return;
  discardPending();
  operation = true;
  revision++;
  message(feedback);
  render();
  try {
    await action();
  } catch (error) {
    message(feedback, error.message);
  } finally {
    operation = false;
    revision++;
    await refresh();
  }
}

// The results region carries aria-busy; the live status sits outside it so
// "Looking…" is announced instead of being held back while the scan runs.
function setDiscoveryBusy(busy) {
  byId('discovery-progress').dataset.busy = busy ? 'true' : 'false';
  const results = byId('discovery-results');
  if (busy) results.setAttribute('aria-busy', 'true');
  else results.removeAttribute('aria-busy');
}

function stopDiscovery() {
  discoveryRequest?.abort();
  discoveryRequest = undefined;
  byId('scan').disabled = false;
  setDiscoveryBusy(false);
}

async function scanDevices() {
  stopDiscovery();
  const controller = new AbortController();
  discoveryRequest = controller;
  const list = byId('discovered-devices');
  list.hidden = true;
  list.replaceChildren();
  byId('scan').disabled = true;
  setDiscoveryBusy(true);
  message(byId('discovery-status'), 'Looking for Chromecasts…');
  try {
    const nearby = await request('discover', undefined, 'GET', controller.signal);
    if (controller.signal.aborted) return;
    if (!nearby.length) {
      message(byId('discovery-status'), 'No nearby Chromecasts found. Enter an IP address below.');
      return;
    }
    for (const device of nearby) {
      const row = byId('device-row').content.firstElementChild.cloneNode(true);
      row.querySelector('.device-ip').textContent = device.ip;
      message(row.querySelector('.device-alias'), device.name);
      const status = row.querySelector('.device-current');
      status.textContent = 'Already paired';
      status.hidden = !device.paired;
      for (const button of row.querySelectorAll('[data-action]:not([data-action="use"])')) button.remove();
      const choose = row.querySelector('[data-action="use"]');
      choose.textContent = 'Use this';
      choose.setAttribute('aria-label', 'Use ' + device.ip + ' for ' + device.name);
      choose.hidden = device.paired;
      choose.addEventListener('click', () => {
        manualEntry.open = true;
        ip.value = device.ip;
        byId('pair-alias').value = deviceAlias(device.name);
        render();
        ip.focus();
      });
      list.append(row);
    }
    message(byId('discovery-status'));
    list.hidden = false;
  } catch {
    if (!controller.signal.aborted) {
      message(byId('discovery-status'), 'Discovery is unavailable. Enter an IP address below.');
    }
  } finally {
    if (discoveryRequest === controller) stopDiscovery();
  }
}

byId('scan').addEventListener('click', () => void scanDevices());
ip.addEventListener('input', render);
dialog.addEventListener('close', stopDiscovery);

function showPairStep() {
  const hasCode = session !== null;
  if (hasCode) stopDiscovery();
  byId('ip-step').hidden = hasCode;
  ip.disabled = hasCode;
  byId('pair-alias').disabled = hasCode;
  byId('code-step').hidden = !hasCode;
  code.disabled = !hasCode;
  code.required = hasCode;
  byId('submit').textContent = hasCode ? 'Confirm' : 'Show code';
  if (dialog.open) {
    if (hasCode) code.focus();
    else if (manualEntry.open) ip.focus();
    else manualEntry.querySelector('summary').focus();
  }
  render();
}

function tick() {
  if (!session) return;
  const remaining = Math.ceil((session.expires - Date.now()) / 1000);
  if (remaining <= 0) {
    if (operation) return;
    session = null;
    code.value = '';
    message(byId('pair-feedback'), errors.pairing_session_expired);
    showPairStep();
    void refresh();
    return;
  }
  byId('timer').textContent = 'Expires in ' + remaining + ' s';
}

byId('pair').addEventListener('click', () => {
  if (!session) {
    ip.value = '';
    byId('pair-alias').value = '';
  }
  dialog.showModal();
  showPairStep();
  if (!session) void scanDevices();
});

byId('close').addEventListener('click', () => dialog.close());

byId('pair-form').addEventListener('submit', (event) => {
  event.preventDefault();
  if (!session && !validIP(ip.value.trim())) return;
  void perform(async () => {
    if (!session) {
      const address = ip.value.trim();
      const alias = byId('pair-alias').value.trim();
      const result = await request('pairing', alias ? { ip: address, alias } : { ip: address });
      session = { id: result.id, ip: address, expires: Date.now() + result.expires_in * 1000 };
      showPairStep();
      tick();
      return;
    }
    try {
      await request('pairing/confirm', { id: session.id, code: code.value.toUpperCase() });
    } catch (error) {
      if (['pairing_session_expired', 'pairing_session_not_found', 'protocol_error', 'device_unavailable', 'device_timeout', 'storage_error'].includes(error.code)) {
        session = null;
        showPairStep();
      }
      throw error;
    }
    if (session.ip !== selected) discardPending(selected);
    selected = session.ip;
    session = null;
    code.value = '';
    dialog.close();
    devicesDialog.close();
    showPairStep();
    try {
      await request('connect', { ip: selected });
    } catch (error) {
      message(byId('feedback'), error.message);
    }
  }, byId('pair-feedback'));
});

byId('connect').addEventListener('click', () => {
  void perform(() => request('connect', { ip: selected }), byId('feedback'));
});

for (const button of buttons) {
  button.addEventListener('click', () => {
    void enqueueKey(button.dataset.key).catch(reportQueueError);
  });
}

byId('device').addEventListener('click', () => devicesDialog.showModal());
byId('close-devices').addEventListener('click', () => devicesDialog.close());

byId('devices-list').addEventListener('click', (event) => {
  const button = event.target.closest('button[data-action]');
  if (!button) return;
  const address = button.closest('[data-ip]').dataset.ip;
  if (button.dataset.action === 'use') {
    if (address !== selected) discardPending(selected);
    selected = address;
    message(byId('feedback'));
    render();
    devicesDialog.close();
    if (currentDevice()?.state === 'disconnected') {
      void ensureWarm(address);
    }
    return;
  }
  if (button.dataset.action === 'edit') {
    aliasTarget = address;
    byId('alias-address').textContent = address;
    byId('edit-alias').value = devices.find(({ ip }) => ip === address)?.alias || '';
    message(byId('alias-feedback'));
    aliasDialog.showModal();
    byId('edit-alias').focus();
    return;
  }
  forgetTarget = address;
  message(byId('forget-description'), 'Remove ' + address + ' from this remote. You can pair it again later.');
  message(byId('forget-feedback'));
  forgetDialog.showModal();
  byId('cancel-forget').focus();
});

byId('cancel-alias').addEventListener('click', () => aliasDialog.close());

byId('alias-form').addEventListener('submit', (event) => {
  event.preventDefault();
  void perform(async () => {
    const path = 'devices/' + encodeURIComponent(aliasTarget);
    await request(path, { alias: byId('edit-alias').value.trim() }, 'PATCH');
    aliasDialog.close();
    byId('close-devices').focus();
  }, byId('alias-feedback'));
});

byId('cancel-forget').addEventListener('click', () => forgetDialog.close());

byId('forget-form').addEventListener('submit', (event) => {
  event.preventDefault();
  void perform(async () => {
    await request('devices/' + encodeURIComponent(forgetTarget), undefined, 'DELETE');
    forgetDialog.close();
    byId('close-devices').focus();
  }, byId('forget-feedback'));
});

keyboard.addEventListener('click', () => {
  if (textPending) return;
  textTarget = selected;
  textField = { available: false, text: '', label: '' };
  textEdited = false;
  textLoading = true;
  textInput.value = '';
  message(textFeedback);
  // Open and focus synchronously so the mobile keyboard keeps the tap gesture;
  // the field lookup happens after the dialog is already usable.
  textDialog.showModal();
  textInput.focus();
  renderText();
  void loadTextField();
});

async function loadTextField() {
  const target = textTarget;
  const load = ++textLoad;
  try {
    const status = await request('text/' + encodeURIComponent(target));
    if (load !== textLoad || !textDialog.open || target !== textTarget) return;
    textField = {
      available: status?.available === true,
      text: typeof status?.text === 'string' ? status.text : '',
      label: typeof status?.label === 'string' ? status.label : '',
    };
    // Never overwrite something the user typed while the lookup was in flight.
    if (textField.available && !textEdited && textInput.value === '' && !textPending) {
      textInput.value = textField.text;
      textInput.setSelectionRange(textField.text.length, textField.text.length);
    }
  } catch {
    if (load !== textLoad || !textDialog.open || target !== textTarget) return;
    textField = { available: false, text: '', label: '' };
  } finally {
    if (load === textLoad) {
      textLoading = false;
      renderText();
    }
  }
}

textInput.addEventListener('input', () => {
  textEdited = true;
  renderText();
});
textInput.addEventListener('compositionstart', () => { textComposing = true; });
textInput.addEventListener('compositionend', () => { textComposing = false; });

closeText.addEventListener('click', () => {
  if (!textPending) textDialog.close();
});

textDialog.addEventListener('cancel', (event) => {
  if (textPending) event.preventDefault();
});

textDialog.addEventListener('keydown', (event) => {
  if (textPending && event.key === 'Escape') event.preventDefault();
});

// Chromium 157 reports the dialog cancel event as non-cancelable; guard at the
// document level too so Escape cannot close the dialog while a send is pending,
// even when focus has moved off the disabled input.
document.addEventListener('keydown', (event) => {
  if (textDialog.open && textPending && event.key === 'Escape') event.preventDefault();
});

textDialog.addEventListener('click', (event) => {
  if (textPending || !isBackdrop(event)) return;
  textDialog.close();
  keyboard.focus();
});

function isBackdrop(event) {
  if (event.target !== textDialog) return false;
  const rect = textDialog.getBoundingClientRect();
  return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
}

// Keep a backdrop press from moving focus to the page body; the dialog close
// then returns focus to the keyboard button.
textDialog.addEventListener('mousedown', (event) => {
  if (isBackdrop(event)) event.preventDefault();
});

textDialog.addEventListener('close', () => {
  textLoad++;
  textPending = false;
  textLoading = false;
  textComposing = false;
  textEdited = false;
  textTarget = '';
  textField = { available: false, text: '', label: '' };
  textInput.value = '';
  message(textFeedback);
  renderText();
  render();
  keyboard.focus();
});

async function sendTextRequest(text) {
  const target = textTarget;
  let closed = false;
  try {
    await enqueueText({ ip: target, text, replace: textField.available });
    let enterFailed = false;
    if (text !== '') {
      try {
        await enqueueKey('enter', target);
      } catch (error) {
        enterFailed = true;
        const suffix = error.code === 'device_timeout' ? ' It may still have arrived.' : '';
        const detail = error.code === 'queue_discarded' ? '' : ' ' + error.message + suffix;
        message(byId('feedback'), 'Text queued, but Enter failed.' + detail);
      }
    }
    if (!enterFailed) {
      message(byId('feedback'), text === '' ? 'Clear queued' : 'Text queued');
    }
    textInput.value = '';
    textDialog.close();
    closed = true;
  } catch (error) {
    const suffix = error.code === 'device_timeout' ? ' It may still have arrived.' : '';
    message(textFeedback, error.message + suffix);
    void refresh();
  } finally {
    textPending = false;
    renderText();
    render();
    if (!closed && textDialog.open) textInput.focus();
  }
}

textForm.addEventListener('submit', (event) => {
  event.preventDefault();
  if (textPending || textLoading || textComposing) return;
  const text = textInput.value;
  if (!canSend()) {
    renderText();
    return;
  }
  if (new TextEncoder().encode(JSON.stringify({ ip: textTarget, text, replace: textField.available })).length > 4096) {
    message(textFeedback, 'Text is too long. Shorten it and try again.');
    return;
  }
  textPending = true;
  message(textFeedback);
  renderText();
  render();
  void sendTextRequest(text);
});

document.addEventListener('visibilitychange', () => {
  if (document.hidden) discardPending();
});

await refresh();
if (currentDevice()?.state === 'disconnected') {
  void ensureWarm(selected);
}
setInterval(tick, 1000);
setInterval(() => {
  if (!operation && !document.hidden) void refresh();
}, 3000);
