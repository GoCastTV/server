const byId = (id) => document.getElementById(id);
const buttons = [...document.querySelectorAll('[data-key]')];
const dialog = byId('pairing');
const devicesDialog = byId('devices-dialog');
const aliasDialog = byId('alias-dialog');
const forgetDialog = byId('forget-dialog');
const ip = byId('ip');
const manualEntry = byId('manual-entry');
const code = byId('code');
let devices = [];
let selected = '';
let serverState = 'loading';
let forgetTarget = '';
let aliasTarget = '';
let operation = false;
let session = null;
let revision = 0;
let renderedDevices = '';
let discoveryRequest;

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
  storage_error: 'gocast-tv could not save the pairing.',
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
    throw new Error('Could not reach gocast-tv.');
  }
  if (response.status === 204) return;
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw Object.assign(new Error(errors[data.error] || 'gocast-tv could not complete the request.'), { code: data.error });
  }
  return data;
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
  const version = revision;
  try {
    const list = await request('devices');
    if (version === revision) {
      devices = list;
      serverState = 'online';
      if (!currentDevice()) selected = devices[0]?.ip || '';
    }
  } catch {
    if (version === revision) serverState = 'offline';
  }
  render();
}

async function perform(action, feedback) {
  if (operation) return;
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
    void perform(() => request('key', { ip: selected, key: button.dataset.key }), byId('feedback'));
  });
}

byId('device').addEventListener('click', () => devicesDialog.showModal());
byId('close-devices').addEventListener('click', () => devicesDialog.close());

byId('devices-list').addEventListener('click', (event) => {
  const button = event.target.closest('button[data-action]');
  if (!button) return;
  const address = button.closest('[data-ip]').dataset.ip;
  if (button.dataset.action === 'use') {
    selected = address;
    message(byId('feedback'));
    render();
    devicesDialog.close();
    if (currentDevice()?.state === 'disconnected') {
      void perform(() => request('connect', { ip: address }), byId('feedback'));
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

await refresh();
if (currentDevice()?.state === 'disconnected') {
  void perform(() => request('connect', { ip: selected }), byId('feedback'));
}
setInterval(tick, 1000);
setInterval(() => {
  if (!operation && !document.hidden) void refresh();
}, 3000);
