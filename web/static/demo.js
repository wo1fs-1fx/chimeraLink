// ChimeraLink UI — in-memory mock of the local API and its SSE stream.
//
// Used when the page is opened with "#demo" ("#demo-firstrun" shows the welcome
// sheet; add "-windows" or "-linux" to pretend to be that OS). "#demo-linux" is the
// Mac + Linux home of docs/SPEC.md §8: this device is a Linux laptop whose window
// talks to the background service (shell "headless"), and the other devices are
// Macs and a Raspberry Pi. The mock has the same interface as the HTTP client in
// app.js — request(method, path, body, opts) and openEvents() returning an
// EventSource-like object — and emits the same SSE events with the same JSON shapes
// (docs/SPEC.md §4, plus the desktop-companion events of §8.2, which the UI
// ignores), so the UI runs exactly the code paths it runs against the real core.
// Nothing here touches the network.

import { ApiError, MAX_TEXT_BYTES, isTerminal, sha256, textBytes, toHex } from './lib.js';

const KB = 1024;
const MB = 1024 * KB;
const GB = 1024 * MB;
/** Snapshots list at most this many top-level items; item_count has the total (transfer.Snapshot). */
const MAX_ITEM_SUMMARIES = 50;

const CONNECTING = 0;
const OPEN = 1;
const CLOSED = 2;

/** Builds a fake 64-hex device ID from an 8-hex seed. */
function deviceId(seed) {
  return seed.repeat(8);
}

function shortId(id) {
  return `${id.slice(0, 4)}-${id.slice(4, 8)}`.toUpperCase();
}

/** Like protocol.Fingerprint: the first 20 hex characters of the ID (80 bits), uppercase, in groups of 4. */
function fingerprint(id) {
  return id.slice(0, 20).toUpperCase().match(/.{4}/g).join(' ');
}

/** A transfer's verification code as the core shows it ("482 913"): six random digits here. */
function newCode() {
  const n = crypto.getRandomValues(new Uint32Array(1))[0] % 1000000;
  const digits = String(n).padStart(6, '0');
  return `${digits.slice(0, 3)} ${digits.slice(3)}`;
}

/** A stand-in SHA-256 (lowercase hex) for a demo build. */
function demoSum(name) {
  return toHex(sha256(new TextEncoder().encode(`ChimeraLink demo build: ${name}`)));
}

function randomHex(chars) {
  const bytes = new Uint8Array(Math.ceil(chars / 2));
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('').slice(0, chars);
}

function iso(ms) {
  return new Date(ms).toISOString();
}

function clone(v) {
  return v === undefined ? undefined : JSON.parse(JSON.stringify(v));
}

function delay(ms, signal) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new DOMException('The operation was aborted.', 'AbortError'));
      return;
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    function onAbort() {
      clearTimeout(timer);
      reject(new DOMException('The operation was aborted.', 'AbortError'));
    }
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

/** EventSource look-alike fed by the mock server. */
class MockEventSource extends EventTarget {
  constructor(server) {
    super();
    this.readyState = CONNECTING;
    this.server = server;
    server.sources.add(this);
    setTimeout(() => this.tryOpen(), 220);
  }

  tryOpen() {
    if (this.readyState !== CONNECTING) return;
    if (!this.server.up) {
      this.dispatchEvent(new Event('error'));
      setTimeout(() => this.tryOpen(), 1500);
      return;
    }
    this.readyState = OPEN;
    this.dispatchEvent(new Event('open'));
    this.emit('hello', this.server.state());
  }

  emit(name, data) {
    if (this.readyState !== OPEN) return;
    // "staged" may legitimately be null; only a missing payload becomes {}.
    this.dispatchEvent(new MessageEvent(name, { data: JSON.stringify(data === undefined ? {} : data) }));
  }

  /** The server went away: behave like EventSource (error, then retry). */
  drop() {
    if (this.readyState !== OPEN) return;
    this.readyState = CONNECTING;
    this.dispatchEvent(new Event('error'));
    setTimeout(() => this.tryOpen(), 1500);
  }

  close() {
    this.readyState = CLOSED;
    this.server.sources.delete(this);
  }
}

/**
 * Creates the mock API. empty: nothing nearby and nothing sent yet (#demo-empty: the
 * searching box, then its help).
 * @param {{firstRun?: boolean, os?: 'macos'|'windows'|'linux', empty?: boolean}} [options]
 */
export function createMockApi({ firstRun = false, os = 'macos', empty = false } = {}) {
  const now = Date.now();
  const linux = os === 'linux';
  // The Linux flavour's window talks to the background service (serve --headless),
  // except on first run, which shows a downloaded copy that can install itself.
  const service = linux && !firstRun;
  const selfId = deviceId('4f2a9c1b');
  const home = os === 'windows' ? 'C:\\Users\\Morgan' : linux ? '/home/morgan' : '/Users/Morgan';
  const sep = os === 'windows' ? '\\' : '/';
  const downloads = `${home}${sep}Downloads`;

  const server = { up: true, sources: new Set(), state: () => fullState() };

  const self = {
    id: selfId,
    short_id: shortId(selfId),
    fingerprint: fingerprint(selfId),
    name: os === 'windows' ? 'Living Room PC' : linux ? 'Linux Laptop' : 'My MacBook Pro',
    platform: os,
    kind: 'laptop',
    version: '1.1.1',
    port: 47474,
    receive: 'everyone',
    addresses: ['203.0.113.23'],
  };

  const makePeer = (seed, name, platform, kind, extra) => {
    const id = deviceId(seed);
    return {
      id,
      short_id: shortId(id),
      name,
      platform,
      kind,
      version: '1.1.1',
      receive: 'everyone',
      trusted: false,
      source: 'broadcast',
      address: '',
      last_seen: iso(now),
      fingerprint: fingerprint(id),
      ...extra,
    };
  };

  // The trusted device with a request waiting: a Windows gaming laptop by default,
  // a Mac in the Linux flavour.
  const buddy = linux
    ? makePeer('9b3e71c4', 'MacBook Pro', 'macos', 'laptop', { trusted: true, address: '203.0.113.20:47474' })
    : makePeer('9b3e71c4', 'Gaming PC', 'windows', 'laptop', { trusted: true, address: '203.0.113.40:47474' });
  const air = makePeer('5d17e2a8', 'MacBook Air', 'macos', 'laptop', { address: '203.0.113.31:47474' });
  const pi = makePeer('c0ffee42', 'raspberrypi', 'linux', 'server', { receive: 'trusted', source: 'manual', address: '203.0.113.50:47474' });
  const imac = makePeer('7a6e0d93', 'Office iMac', 'macos', 'desktop', { receive: 'off', source: 'scan', address: '203.0.113.60:47474' });
  const peers = [buddy, air, pi, imac];
  // How the other devices answer this one's offers: the trusted buddy accepts at once (it
  // trusts this device back), the MacBook Air asks its user (so the send shows its code),
  // the others turn it away (only trusted devices / not receiving).
  const acceptsAtOnce = new Set([buddy.id]);

  const settings = {
    device_name: self.name,
    download_dir: downloads,
    receive_mode: 'everyone',
    // Off, so that the trusted device still asks (the demo shows a request).
    auto_accept_trusted: false,
    copy_text_to_clipboard: true,
    open_window_on_request: true,
    notifications: true,
    launch_at_login: false,
    render_enabled: false,
    blender_path: '',
    trusted_devices: [{ id: buddy.id, name: buddy.name, platform: buddy.platform, added_at: iso(now - 9 * 86400e3) }],
    manual_peers: ['203.0.113.50:47474'],
  };

  let warnings = [
    os === 'windows'
      ? 'Your network "Home" is set to Public, so other devices can\'t see this PC. Set it to Private in Settings → Network & Internet.'
      : 'The firewall blocks all incoming connections, so other devices can\'t send to this computer. Allow incoming connections for ChimeraLink in your firewall settings.',
  ];
  if (linux) warnings = []; // the Linux core reports no network warnings

  const env = {
    os,
    shell: service ? 'headless' : 'browser',
    version: '1.1.1',
    ui_port: 47475,
    peer_port: 47474,
    first_run: firstRun,
    can_self_install: os !== 'macos' && firstRun,
    installed: !(os !== 'macos' && firstRun),
    native_pick: !service, // a headless core has no picker (POST /pick answers 501)
    warnings,
    networking: !(os === 'windows' && firstRun),
    service, // the systemd background service: Settings shows how to stop it instead of Quit
    instance: randomHex(16), // per core process; a relaunch gets a new one
    blender: !empty, // Blender on this computer: the Render view shows
  };

  let staged = {
    items: [
      { name: 'Quarterly Report.pdf', size: 2.4 * MB, dir: false, files: 1 },
      { name: 'Design Assets', size: 318 * MB, dir: true, files: 42 },
      { name: 'notes.txt', size: 3 * KB, dir: false, files: 1 },
    ],
    file_count: 44,
    total_bytes: Math.round(2.4 * MB + 318 * MB + 3 * KB),
    paths: [`${home}${sep}Documents${sep}Quarterly Report.pdf`, `${home}${sep}Design Assets`, `${home}${sep}notes.txt`],
  };

  const installer = (name, label, size) => ({ name, label, size, sha256: demoSum(name) });
  const installers = linux
    ? [
        // The Linux service offers itself plus what its installers folder holds; no Windows build.
        installer('chimeralink-linux-x64', 'Linux (x86-64)', Math.round(10.4 * MB)),
        installer('chimeralink-linux-arm64', 'Linux (ARM64, e.g. Raspberry Pi)', Math.round(9.9 * MB)),
        installer('ChimeraLink-macOS.zip', 'macOS', Math.round(21.6 * MB)),
      ]
    : [
        installer('ChimeraLink-Windows-x64.exe', 'Windows (64-bit)', Math.round(9.8 * MB)),
        installer('chimeralink-linux-x64', 'Linux (x86-64)', Math.round(10.4 * MB)),
        installer('chimeralink-linux-arm64', 'Linux (ARM64)', Math.round(9.9 * MB)),
      ];
  let share = { enabled: false, urls: [], expires_at: '', files: installers };

  /** Transfers by id (insertion order = creation order). */
  const transfers = new Map();
  /** Mock-only data per transfer: {entries, supplied, timer}. */
  const extra = new Map();
  let secondRequestSent = false;
  /** Like the transfer manager's counter: every transfer event gets a higher rev. */
  let lastRev = 0;

  const peerRef = (p) => ({ id: p.id, name: p.name, platform: p.platform, kind: p.kind });

  /** Like transfer.Snapshot: the first MAX_ITEM_SUMMARIES items plus item_count. */
  function withItems(items) {
    return { items: items.slice(0, MAX_ITEM_SUMMARIES), item_count: items.length };
  }

  function addTransfer(t) {
    const snap = {
      id: randomHex(32),
      reason: '',
      items: [],
      item_count: 0,
      file_count: 0,
      total_bytes: 0,
      done_bytes: 0,
      bytes_per_sec: 0,
      verify_code: '',
      created_at: iso(Date.now()),
      updated_at: iso(Date.now()),
      ...t,
      rev: ++lastRev,
    };
    if (!snap.reason) delete snap.reason;
    transfers.set(snap.id, snap);
    extra.set(snap.id, { entries: null, supplied: 0, timer: 0 });
    return snap;
  }

  // ---- fixtures -----------------------------------------------------------
  const pendingRequest = addTransfer({
    direction: 'in',
    kind: 'files',
    state: 'pending',
    peer: peerRef(buddy),
    ...withItems(
      linux
        ? [
            { name: 'Screenshots', size: 48 * MB, dir: true, files: 24 },
            { name: 'prompts.md', size: 4 * KB, dir: false, files: 1 },
            { name: 'Screen Recording 2026-11-30.mov', size: Math.round(1.4 * GB), dir: false, files: 1 },
          ]
        : [
            { name: 'Screenshots', size: 48 * MB, dir: true, files: 24 },
            { name: 'game-settings.json', size: 4 * KB, dir: false, files: 1 },
            { name: 'Clip 2026-11-30.mp4', size: Math.round(1.4 * GB), dir: false, files: 1 },
          ],
    ),
    file_count: 26,
    total_bytes: Math.round(48 * MB + 4 * KB + 1.4 * GB),
    verify_code: '482 913', // this transfer's code: the request dialog shows it
    trusted: true,
    created_at: iso(now - 12e3),
    updated_at: iso(now - 12e3),
  });

  const active = addTransfer({
    direction: 'out',
    kind: 'files',
    state: 'transferring',
    peer: peerRef(air),
    ...withItems([{ name: 'Project Files', size: Math.round(2.4 * GB), dir: true, files: 380 }]),
    file_count: 380,
    total_bytes: Math.round(2.4 * GB),
    done_bytes: Math.round(0.84 * GB),
    bytes_per_sec: 38 * MB,
    verify_code: '316 027', // the MacBook Air asked its user; the code stays on the snapshot
    created_at: iso(now - 40e3),
    updated_at: iso(now),
  });

  addTransfer({
    direction: 'in',
    kind: 'files',
    state: 'done',
    peer: peerRef(air),
    ...withItems([{ name: 'Vacation Photos', size: 812 * MB, dir: true, files: 128 }]),
    file_count: 128,
    total_bytes: 812 * MB,
    done_bytes: 812 * MB,
    saved_paths: [`${downloads}${sep}Vacation Photos`],
    verify_code: '590 412',
    created_at: iso(now - 2.1 * 3600e3),
    updated_at: iso(now - 2 * 3600e3),
    finished_at: iso(now - 2 * 3600e3),
  });

  // 64 loose photos: the snapshot lists the first 50, item_count says 64.
  const photos = Array.from({ length: 64 }, (_, i) => ({
    name: `IMG_${4101 + i}.HEIC`,
    size: Math.round((2.2 + ((i * 7) % 10) / 10) * MB),
    dir: false,
    files: 1,
  }));
  const photoBytes = photos.reduce((sum, p) => sum + p.size, 0);
  addTransfer({
    direction: 'in',
    kind: 'files',
    state: 'done',
    peer: peerRef(buddy),
    ...withItems(photos),
    file_count: photos.length,
    total_bytes: photoBytes,
    done_bytes: photoBytes,
    saved_paths: photos.slice(0, MAX_ITEM_SUMMARIES).map((p) => `${downloads}${sep}${p.name}`),
    verify_code: '208 664',
    trusted: true,
    created_at: iso(now - 3.1 * 3600e3),
    updated_at: iso(now - 3 * 3600e3),
    finished_at: iso(now - 3 * 3600e3),
  });

  addTransfer({
    direction: 'out',
    kind: 'files',
    state: 'failed',
    reason: 'The connection to raspberrypi was lost.',
    peer: peerRef(pi),
    ...withItems([{ name: 'backup-2026-11.tar.gz', size: Math.round(3.1 * GB), dir: false, files: 1 }]),
    file_count: 1,
    total_bytes: Math.round(3.1 * GB),
    done_bytes: Math.round(1.2 * GB),
    verify_code: '', // accepted at once: no code
    created_at: iso(now - 5.2 * 3600e3),
    updated_at: iso(now - 5 * 3600e3),
    finished_at: iso(now - 5 * 3600e3),
  });

  addTransfer({
    direction: 'in',
    kind: 'text',
    state: 'done',
    peer: peerRef(buddy),
    text: 'https://example.com/recipes/banana-bread',
    verify_code: '771 305',
    trusted: true,
    created_at: iso(now - 25 * 60e3),
    updated_at: iso(now - 25 * 60e3),
    finished_at: iso(now - 25 * 60e3),
  });

  // Newest first, like Manager.List.
  function listTransfers() {
    return [...transfers.values()].reverse().map(clone);
  }

  // While Windows first-run setup defers networking, nothing nearby exists yet.
  const offline = () => !env.networking;
  const NETWORK_EVENTS = new Set(['peers', 'transfer', 'staged', 'attention', 'notify', 'badge', 'show']);

  function fullState() {
    return clone({
      self,
      settings,
      peers: offline() ? [] : peers,
      transfers: offline() ? [] : listTransfers(),
      staged: offline() ? null : staged,
      share,
      env,
      renders: [...renders.values()].reverse(),
    });
  }

  function emit(name, data) {
    if (offline() && NETWORK_EVENTS.has(name)) return;
    for (const source of server.sources) source.emit(name, clone(data));
  }

  function emitTransfer(t) {
    t.rev = ++lastRev; // the snapshot (and later lists) carry the rev of their latest event
    emit('transfer', t);
  }

  // ---- desktop-companion events (docs/SPEC.md §8.2) -----------------------
  // The real core also streams notify / badge (and show) for desktop companions,
  // in the same JSON as the macOS shell messages. The web UI must ignore them, so
  // the demo sends them too.

  function pendingCount() {
    let n = 0;
    for (const t of transfers.values()) if (t.direction === 'in' && t.state === 'pending') n++;
    return n;
  }

  let lastBadge = pendingCount(); // the fixtures' request was announced before the demo began

  function emitBadge() {
    const count = pendingCount();
    if (count === lastBadge) return;
    lastBadge = count;
    emit('badge', { count });
  }

  /** Mirrors Summary() in internal/app/notify.go. */
  function summary(t) {
    if (t.kind === 'text') return 'a text snippet';
    const count = t.item_count > 0 ? t.item_count : t.items.length;
    if (count === 0) return `${t.file_count} ${t.file_count === 1 ? 'file' : 'files'}`;
    if (count > 1) return `${count} items`;
    const item = t.items[0];
    if (!item.dir) return item.name;
    return item.files ? `${item.name} (${item.files} ${item.files === 1 ? 'file' : 'files'})` : `${item.name} (empty folder)`;
  }

  function emitNotify(t, category) {
    if (!settings.notifications) return;
    const body = category === 'request' ? `${t.peer.name} wants to send you ${summary(t)}` : `Received ${summary(t)} from ${t.peer.name}`;
    emit('notify', { title: 'ChimeraLink', body, transfer_id: t.id, category });
  }

  // ---- transfer simulation -------------------------------------------------

  function setState(t, state, reason) {
    if (isTerminal(t.state)) return;
    t.state = state;
    if (reason) t.reason = reason;
    t.updated_at = iso(Date.now());
    if (isTerminal(state)) {
      t.finished_at = t.updated_at;
      t.bytes_per_sec = 0;
      clearInterval(extra.get(t.id)?.timer);
    }
    emitTransfer(t);
    if (state === 'done' && t.direction === 'in' && t.kind === 'files') emitNotify(t, 'received');
    emitBadge();
  }

  function complete(t) {
    t.done_bytes = t.total_bytes;
    if (t.direction === 'in' && t.kind === 'files') {
      t.saved_paths = t.items.map((i) => `${settings.download_dir}${sep}${i.name}`);
    }
    setState(t, 'done');
  }

  /** Advances done_bytes 4×/s; browser uploads cannot outrun the supplied bytes. */
  function runProgress(t, speed) {
    const data = extra.get(t.id);
    clearInterval(data.timer);
    if (t.total_bytes <= 0) {
      complete(t);
      return;
    }
    data.timer = setInterval(() => {
      if (isTerminal(t.state)) {
        clearInterval(data.timer);
        return;
      }
      const jitter = 0.8 + Math.random() * 0.4;
      const cap = t.browser_upload ? data.supplied : t.total_bytes;
      const next = Math.min(cap, t.done_bytes + speed * jitter * 0.25);
      const moved = next - t.done_bytes;
      t.done_bytes = next;
      t.bytes_per_sec = t.bytes_per_sec * 0.6 + moved * 4 * 0.4;
      t.updated_at = iso(Date.now());
      if (t.done_bytes >= t.total_bytes) {
        clearInterval(data.timer);
        complete(t);
      } else {
        emitTransfer(t);
      }
    }, 250);
  }

  /**
   * An offer's way through the other device: it turns it away, accepts it at once, or asks
   * its user. Then, like the real core, the two devices work out this transfer's code (the
   * snapshot gets verify_code while it waits) and the other user answers after comparing it.
   */
  function simulateOutgoing(t, peer) {
    const asks = peer.receive === 'everyone' && !acceptsAtOnce.has(peer.id);
    setTimeout(() => setState(t, 'waiting'), 350);
    if (asks) {
      setTimeout(() => {
        if (t.state !== 'waiting') return;
        t.verify_code = newCode();
        t.updated_at = iso(Date.now());
        emitTransfer(t);
      }, 650);
    }
    setTimeout(
      () => {
        if (isTerminal(t.state)) return;
        if (peer.receive === 'off') {
          setState(t, 'declined', `${peer.name} isn't receiving files right now.`);
        } else if (peer.receive === 'trusted') {
          setState(t, 'declined', `${peer.name} only accepts files from devices it trusts.`);
        } else if (t.kind === 'text') {
          complete(t);
        } else {
          setState(t, 'transferring');
          runProgress(t, 24 * MB + Math.random() * 30 * MB);
        }
      },
      asks ? 4200 + Math.random() * 1600 : 1500 + Math.random() * 900,
    );
  }

  function spawnSecondRequest() {
    if (secondRequestSent) return;
    secondRequestSent = true;
    setTimeout(() => {
      const t = addTransfer({
        direction: 'in',
        kind: 'files',
        state: 'pending',
        peer: peerRef(air),
        ...withItems([{ name: 'Keynote Draft.key', size: 86 * MB, dir: false, files: 1 }]),
        file_count: 1,
        total_bytes: 86 * MB,
        verify_code: '107 554',
        trusted: air.trusted,
      });
      emitTransfer(t);
      emit('attention', { reason: 'request', transfer_id: t.id });
      emitNotify(t, 'request');
      emitBadge();
    }, 6000);
  }

  function trustDevice(peer, trusted) {
    peer.trusted = trusted;
    settings.trusted_devices = settings.trusted_devices.filter((d) => d.id !== peer.id);
    if (trusted) {
      settings.trusted_devices.push({ id: peer.id, name: peer.name, platform: peer.platform, added_at: iso(Date.now()) });
    }
    emit('settings', settings);
    emit('peers', peers);
  }

  // ---- helpers for handlers -------------------------------------------------

  const fail = (status, message) => {
    throw new ApiError(status, message);
  };

  function findTransfer(id) {
    return transfers.get(id) ?? fail(404, 'That transfer no longer exists.');
  }

  function findPeer(id) {
    return peers.find((p) => p.id === id) ?? fail(404, 'That device is no longer available.');
  }

  function baseName(p) {
    const parts = String(p).split(/[\\/]/).filter(Boolean);
    return parts[parts.length - 1] || String(p);
  }

  function itemsFromEntries(entries) {
    const items = new Map();
    for (const e of entries) {
      const top = e.path.split('/')[0];
      let item = items.get(top);
      if (!item) {
        item = { name: top, size: 0, dir: false, files: 0 };
        items.set(top, item);
      }
      if (e.path.includes('/') || e.dir) item.dir = true;
      if (!e.dir) {
        item.size += e.size;
        item.files += 1;
      }
    }
    return [...items.values()];
  }

  function stagedFromPaths(paths) {
    const items = paths.map((p) => ({ name: baseName(p), size: 12 * MB, dir: !/\.[a-z0-9]{1,5}$/i.test(baseName(p)), files: 1 }));
    return {
      items,
      file_count: items.length,
      total_bytes: items.reduce((a, i) => a + i.size, 0),
      paths: [...paths],
    };
  }

  function createOutgoing(peer, fields) {
    const t = addTransfer({
      direction: 'out',
      state: 'preparing',
      peer: peerRef(peer),
      verify_code: '', // known once the other device asks its user (simulateOutgoing)
      ...fields,
    });
    emitTransfer(t);
    simulateOutgoing(t, peer);
    return t;
  }

  // ---- route handlers ---------------------------------------------------------

  function send(body) {
    const peer = findPeer(body?.peer_id);
    const modes = ['paths', 'staged', 'text', 'clipboard'].filter((k) => {
      const v = body[k];
      return v !== undefined && v !== false && !(Array.isArray(v) && v.length === 0);
    });
    if (modes.length !== 1) fail(400, 'Send exactly one of paths, staged, text or clipboard.');
    if (modes[0] === 'text' || modes[0] === 'clipboard') {
      const text = modes[0] === 'text' ? String(body.text) : 'Remember to water the plants on Friday!';
      if (!text.trim()) fail(400, 'There is no text to send.');
      if (textBytes(text) > MAX_TEXT_BYTES) fail(400, 'Text is larger than 1 MB.');
      return { transfer_id: createOutgoing(peer, { kind: 'text', text, items: [], item_count: 0 }).id };
    }
    let view;
    if (modes[0] === 'staged') {
      if (!staged) fail(400, 'Nothing is ready to send.');
      view = staged;
      staged = null;
      emit('staged', null);
    } else {
      view = stagedFromPaths(body.paths.map(String));
    }
    const t = createOutgoing(peer, {
      kind: 'files',
      ...withItems(clone(view.items)),
      file_count: view.file_count,
      total_bytes: view.total_bytes,
    });
    return { transfer_id: t.id };
  }

  function sendBrowser(body) {
    const peer = findPeer(body?.peer_id);
    const files = Array.isArray(body?.files) ? body.files : fail(400, 'files must be a list.');
    if (!files.length) fail(400, 'Nothing to send.');
    for (const f of files) {
      if (typeof f?.path !== 'string' || !f.path || f.path.startsWith('/') || f.path.split('/').some((c) => !c || c === '.' || c === '..')) {
        fail(400, `Invalid path in manifest: ${String(f?.path)}`);
      }
      if (!(f.size >= 0) || (f.dir && f.size !== 0)) fail(400, `Invalid size for ${f.path}`);
    }
    const t = createOutgoing(peer, {
      kind: 'files',
      ...withItems(itemsFromEntries(files)),
      file_count: files.filter((f) => !f.dir).length,
      total_bytes: files.reduce((a, f) => a + (f.dir ? 0 : f.size), 0),
      browser_upload: true,
    });
    extra.get(t.id).entries = files.map((f) => ({ ...f }));
    return { transfer_id: t.id };
  }

  async function supplyFile(id, index, signal) {
    const t = findTransfer(id);
    const data = extra.get(id);
    const entry = data?.entries?.[index];
    if (!entry || entry.dir || !(entry.size > 0)) fail(400, 'No such file in this transfer.');
    // Block (like the engine) until the receiver accepted and it is this file's turn.
    while (t.state !== 'transferring' && !isTerminal(t.state)) await delay(150, signal);
    if (isTerminal(t.state)) fail(409, 'This transfer has ended.');
    let end = 0;
    for (let i = 0; i <= index; i++) end += data.entries[i].dir ? 0 : data.entries[i].size;
    data.supplied = Math.max(data.supplied, end);
    while (t.done_bytes < end && !isTerminal(t.state)) await delay(150, signal);
    if (t.done_bytes < end) fail(409, 'This transfer has ended.');
    return {};
  }

  function accept(id, trust) {
    const t = findTransfer(id);
    if (t.direction !== 'in' || t.state !== 'pending') fail(409, 'This request is no longer waiting for you.');
    const peer = peers.find((p) => p.id === t.peer.id);
    if (trust && peer && !peer.trusted) trustDevice(peer, true);
    if (t.kind === 'text') {
      complete(t);
    } else {
      setState(t, 'transferring');
      runProgress(t, 55 * MB);
    }
    spawnSecondRequest();
    return {};
  }

  function decline(id) {
    const t = findTransfer(id);
    if (t.direction !== 'in' || t.state !== 'pending') fail(409, 'This request is no longer waiting for you.');
    setState(t, 'declined', 'You declined.');
    spawnSecondRequest();
    return {};
  }

  function cancel(id) {
    const t = findTransfer(id);
    if (isTerminal(t.state)) fail(409, 'This transfer has already finished.');
    setState(t, 'cancelled', 'You cancelled.');
    return {};
  }

  function requireDone(id) {
    const t = findTransfer(id);
    if (t.state !== 'done') fail(409, 'This transfer has not finished.');
    return {};
  }

  function patchSettings(body) {
    if (!body || typeof body !== 'object') fail(400, 'Expected a JSON object.');
    const keys = ['device_name', 'download_dir', 'receive_mode', 'auto_accept_trusted', 'copy_text_to_clipboard', 'open_window_on_request', 'notifications', 'launch_at_login', 'render_enabled', 'blender_path'];
    for (const k of Object.keys(body)) if (!keys.includes(k)) fail(400, `Unknown setting "${k}".`);
    if ('device_name' in body) {
      const name = String(body.device_name).trim();
      if (!name || Array.from(name).length > 64) fail(400, 'Device names must be 1–64 characters.');
      settings.device_name = name;
      self.name = name;
    }
    if ('download_dir' in body) {
      const dir = String(body.download_dir).trim();
      const absolute = os === 'windows' ? /^[A-Za-z]:\\/.test(dir) : dir.startsWith('/');
      if (!absolute) fail(400, 'Choose a full folder path.');
      settings.download_dir = dir;
    }
    if ('receive_mode' in body) {
      if (!['everyone', 'trusted', 'off'].includes(body.receive_mode)) fail(400, 'Unknown receive mode.');
      settings.receive_mode = body.receive_mode;
      self.receive = body.receive_mode;
    }
    for (const k of ['auto_accept_trusted', 'copy_text_to_clipboard', 'open_window_on_request', 'notifications', 'launch_at_login', 'render_enabled']) {
      if (k in body) settings[k] = Boolean(body[k]);
    }
    if ('blender_path' in body) settings.blender_path = String(body.blender_path ?? '');
    emit('settings', settings);
    if ('device_name' in body || 'receive_mode' in body) emit('self', self);
    return clone(settings);
  }

  function addDevice(body) {
    const raw = String(body?.address ?? '').trim();
    if (!raw) fail(400, 'Enter an IP address.');
    const addr = raw.includes(':') ? raw : `${raw}:47474`;
    const known = peers.find((p) => p.address === addr);
    if (!settings.manual_peers.includes(addr)) {
      settings.manual_peers.push(addr);
      emit('settings', settings);
    }
    if (known) return clone(known);
    fail(502, `No ChimeraLink device answered at ${addr}. Check that ChimeraLink is open there and that its firewall allows connections.`);
    return {};
  }

  function removeManual(body) {
    const raw = String(body?.address ?? '').trim();
    const addr = raw.includes(':') ? raw : `${raw}:47474`;
    settings.manual_peers = settings.manual_peers.filter((a) => a !== addr);
    emit('settings', settings);
    return {};
  }

  function setShare(body) {
    if (body?.enabled) {
      share = {
        enabled: true,
        urls: ['http://203.0.113.23:47476/'],
        expires_at: iso(Date.now() + 30 * 60e3),
        files: installers,
      };
    } else {
      share = { enabled: false, urls: [], expires_at: '', files: installers };
    }
    emit('share', share);
    return clone(share);
  }

  function integrations(body) {
    if (body?.action === 'remove') return { installed: [], notes: ['The right-click menu entries were removed.'] };
    if (body?.action !== 'install') fail(400, 'action must be "install" or "remove".');
    const result = {
      macos: {
        installed: ['Finder Quick Action "Send with ChimeraLink"'],
        notes: ['Right-click files in Finder and choose Quick Actions → Send with ChimeraLink. It may take a minute to appear.'],
      },
      windows: {
        installed: ['"Send to → ChimeraLink" in File Explorer', 'chimeralink:// links'],
        notes: ['Right-click files in File Explorer and choose Send to → ChimeraLink (on Windows 11: Show more options first).'],
      },
      linux: {
        installed: ['Nautilus script "Send with ChimeraLink"', 'Dolphin service menu', 'Application menu entry'],
        notes: ['You may need to restart your file manager before the new menu entry appears.'],
      },
    };
    return result[os] ?? result.linux;
  }

  function diagnostics() {
    const home2 = os === 'windows' ? `${home}\\AppData\\Roaming\\ChimeraLink` : os === 'linux' ? `${home}/.config/chimeralink` : `${home}/Library/Application Support/ChimeraLink`;
    return {
      config_dir: home2,
      log_file: `${home2}${sep}chimeralink.log`,
      peer_port: 47474,
      ui_port: 47475,
      udp_port: 47474,
      interfaces: [
        { name: os === 'windows' ? 'Wi-Fi' : os === 'linux' ? 'wlp2s0' : 'en0', ip: '203.0.113.23', prefix: 24, broadcast: '203.0.113.255' },
      ],
      discovery: {
        sent: 214,
        received: 371,
        invalid: 2,
        send_errors: 0,
        udp_port: 47474,
        multicast: true,
        interfaces: [os === 'windows' ? 'Wi-Fi' : os === 'linux' ? 'wlp2s0' : 'en0'],
        last_scan: iso(Date.now() - 4 * 60e3),
        scan_found: 1,
        scan_running: false,
      },
      warnings: env.warnings,
      version: env.version,
      os,
    };
  }

  function firstRunDone(body) {
    const name = String(body?.device_name ?? '').trim();
    if (name) {
      settings.device_name = name;
      self.name = name;
    }
    settings.launch_at_login = Boolean(body?.launch_at_login);
    const relaunching = Boolean(body?.self_install) && env.can_self_install;
    const finish = () => {
      env.first_run = false;
      env.networking = true;
      env.installed = true;
      env.can_self_install = false;
    };
    if (relaunching) {
      // Like the real core: setup is saved first, so this (old) process already
      // reports first_run:false before it answers and keeps serving for a moment.
      // Then the installed copy takes over: the stream drops and comes back from a
      // "new process" (a new env.instance) that has finished setup.
      env.first_run = false;
      emit('env', env);
      setTimeout(() => {
        server.up = false;
        for (const s of server.sources) s.drop();
        setTimeout(() => {
          finish();
          env.instance = randomHex(16);
          if (linux) {
            // On Linux that process is the background service the install set up.
            env.shell = 'headless';
            env.native_pick = false;
            env.service = true;
          }
          server.up = true;
        }, 2500);
      }, 500);
    } else {
      const wasOffline = offline();
      finish();
      emit('settings', settings);
      emit('self', self);
      emit('env', env);
      if (wasOffline) {
        // Networking just started: everything nearby appears.
        emit('peers', peers);
        emit('staged', staged);
        for (const t of [...transfers.values()]) emitTransfer(t);
      }
    }
    return { relaunching };
  }

  function quit() {
    setTimeout(() => {
      server.up = false;
      server.quit = true;
      for (const s of server.sources) s.drop();
    }, 100);
    return {};
  }

  // ---- rendering Blender files (docs/SPEC.md §9.9): a finished render and one that
  // renders on this computer and the Linux PC (the trusted buddy), frames arriving.
  const blenderPC = makePeer('3c8a5d21', 'Linux PC', 'linux', 'laptop', { trusted: true, address: '203.0.113.44:47474' });
  if (!empty) {
    peers.push(blenderPC);
    settings.trusted_devices.push({ id: blenderPC.id, name: blenderPC.name, platform: blenderPC.platform, added_at: iso(now - 3 * 86400e3) });
  }
  const renders = new Map();
  const hereLane = (extra) => ({
    id: self.id, name: self.name, platform: os, here: true, state: 'rendering', reason: '',
    blender: '5.2.2', device: linux ? 'NVIDIA GeForce RTX 4080 with OptiX' : 'Apple M3 Max (GPU - 30 cores) with Metal',
    frames_rendered: 0, frames_saved: 0, frame_progress: 0, bytes_sent: 0, bytes_per_sec: 0, sec_per_frame: 0,
    saved: '', chunk: '', ...extra,
  });
  const pcLane = (extra) => ({
    id: blenderPC.id, name: blenderPC.name, platform: 'linux', here: false, state: 'rendering', reason: '',
    blender: '5.2.5', device: 'NVIDIA GeForce RTX 4080 with OptiX',
    frames_rendered: 0, frames_saved: 0, frame_progress: 0, bytes_sent: 0, bytes_per_sec: 0, sec_per_frame: 0,
    saved: '', chunk: '', ...extra,
  });
  function newRender(fields) {
    const job = {
      id: randomHex(32), file: 'orbit.blend', path: `${home}${sep}Projects${sep}orbit.blend`, frames: '1-120',
      state: 'rendering', reason: '', frames_total: 120, frames_rendered: 0, frames_saved: 0, bytes_total: 184 * MB,
      out_dir: `${downloads}${sep}orbit frames`, local_blender: '5.2.2', engine: 'CYCLES', notes: [],
      lanes: [hereLane(), pcLane()], started_at: iso(Date.now()), rev: 1, ...fields,
    };
    renders.set(job.id, job);
    return job;
  }
  function emitRender(job) {
    job.rev += 1;
    emit('render', job);
  }
  const ranges = (frames) => {
    const sorted = [...frames].sort((a, b) => a - b);
    const out = [];
    for (let i = 0; i < sorted.length; ) {
      let j = i;
      while (j + 1 < sorted.length && sorted[j + 1] === sorted[j] + 1) j++;
      out.push(i === j ? String(sorted[i]) : `${sorted[i]}-${sorted[j]}`);
      i = j + 1;
    }
    return out.join(',');
  };
  /** Moves a job along: each lane renders a few frames at a time at its own pace. */
  function runRender(job, first, last) {
    const pending = [];
    for (let f = first; f <= last; f++) pending.push(f);
    const saved = job.lanes.map(() => []);
    const paces = job.lanes.map((l) => (l.here ? 900 : 650));
    job.lanes.forEach((lane, i) => {
      let chunk = [];
      const step = () => {
        if (job.state !== 'rendering') return;
        if (!chunk.length) {
          chunk = pending.splice(0, i === 0 ? 3 : 4);
          if (!chunk.length) {
            lane.state = 'done';
            lane.chunk = '';
            lane.current_frame = undefined;
            if (job.lanes.every((l) => l.state === 'done')) {
              job.state = 'done';
              job.finished_at = iso(Date.now());
            }
            emitRender(job);
            return;
          }
          lane.chunk = ranges(chunk);
        }
        const f = chunk.shift();
        saved[i].push(f);
        lane.frames_saved = saved[i].length;
        lane.frames_rendered = saved[i].length;
        lane.saved = ranges(saved[i]);
        lane.chunk = ranges(chunk);
        lane.current_frame = chunk.length ? chunk[0] : undefined;
        lane.frame_progress = 0.35;
        job.frames_saved = saved.reduce((n, s) => n + s.length, 0);
        job.frames_rendered = job.frames_saved;
        emitRender(job);
        setTimeout(step, paces[i] * (0.8 + Math.random() * 0.4));
      };
      setTimeout(step, 400 + i * 200);
    });
  }
  if (!empty) {
    newRender({
      file: 'turntable.blend', frames: '1-48', frames_total: 48, frames_rendered: 48, frames_saved: 48, state: 'done',
      out_dir: `${downloads}${sep}turntable frames`, started_at: iso(now - 26 * 60e3), finished_at: iso(now - 19 * 60e3),
      lanes: [hereLane({ state: 'done', frames_saved: 20, frames_rendered: 20, saved: '1-8,17-28' }), pcLane({ state: 'done', frames_saved: 28, frames_rendered: 28, saved: '9-16,29-48' })],
    });
    const running = newRender({ started_at: iso(now - 40e3) });
    setTimeout(() => runRender(running, 1, 120), 800);
  }
  function renderCandidates() {
    const list = [
      { id: self.id, name: self.name, platform: os, self: true, enabled: true, reason: '', blenders: [{ version: '5.2.2', path: '/Applications/Blender.app/Contents/MacOS/Blender' }], devices: [hereLane().device], busy: false },
    ];
    if (!offline()) {
      list.push({ id: blenderPC.id, name: blenderPC.name, platform: 'linux', self: false, enabled: true, reason: '', blenders: [{ version: '5.2.5' }], devices: ['NVIDIA GeForce RTX 4080 with OptiX'], busy: false });
      list.push({ id: buddy.id, name: buddy.name, platform: buddy.platform, self: false, enabled: false, reason: `${buddy.name} doesn't render for other devices. Turn on rendering there with: chimeralink config set render_enabled on`, blenders: [], devices: [], busy: false });
    }
    return list;
  }
  function startRender(body) {
    const path = String(body?.path ?? '');
    if (!/\.blend$/i.test(path)) fail(400, 'Choose a Blender file (its name ends in .blend).');
    const ids = Array.isArray(body?.peer_ids) ? body.peer_ids : [];
    const lanes = [];
    if (body?.here) lanes.push(hereLane({ state: 'starting' }));
    if (ids.includes(blenderPC.id)) lanes.push(pcLane({ state: 'starting' }));
    if (!lanes.length) fail(400, 'Choose at least one computer to render on.');
    const file = path.split(/[\\/]/).pop();
    const frames = String(body?.frames || '1-60');
    const m = /^(\d+)-(\d+)$/.exec(frames);
    const first = m ? Number(m[1]) : 1;
    const last = m ? Number(m[2]) : 60;
    const job = newRender({
      file, path, frames: `${first}-${last}`, frames_total: last - first + 1, state: 'preparing', lanes,
      out_dir: '', started_at: iso(Date.now()),
    });
    emitRender(job);
    setTimeout(() => {
      job.state = 'rendering';
      job.out_dir = body?.out_dir || `${downloads}${sep}${file.replace(/\.blend$/i, '')} frames`;
      for (const l of job.lanes) l.state = 'rendering';
      emitRender(job);
      runRender(job, first, last);
    }, 1200);
    return { job_id: job.id };
  }

  const routes = [
    ['GET', /^\/api\/local\/ping$/, () => ({ ok: true, pid: 4242, version: env.version })],
    ['GET', /^\/api\/local\/state$/, () => fullState()],
    ['POST', /^\/api\/local\/send$/, ({ body }) => send(body ?? {})],
    ['POST', /^\/api\/local\/send-browser$/, ({ body }) => sendBrowser(body)],
    ['POST', /^\/api\/local\/transfers\/([0-9a-f]{32})\/files\/(\d+)$/, ({ m, signal }) => supplyFile(m[1], Number(m[2]), signal)],
    ['POST', /^\/api\/local\/transfers\/([0-9a-f]{32})\/accept$/, ({ m, body }) => accept(m[1], Boolean(body?.trust))],
    ['POST', /^\/api\/local\/transfers\/([0-9a-f]{32})\/decline$/, ({ m }) => decline(m[1])],
    ['POST', /^\/api\/local\/transfers\/([0-9a-f]{32})\/cancel$/, ({ m }) => cancel(m[1])],
    ['POST', /^\/api\/local\/transfers\/([0-9a-f]{32})\/(reveal|open)$/, ({ m }) => requireDone(m[1])],
    ['POST', /^\/api\/local\/transfers\/([0-9a-f]{32})\/copy$/, ({ m }) => (findTransfer(m[1]).kind === 'text' ? {} : fail(400, 'Only text can be copied.'))],
    ['DELETE', /^\/api\/local\/transfers$/, () => {
      for (const [id, t] of transfers) if (isTerminal(t.state)) transfers.delete(id);
      emit('transfers_cleared', {});
      return {};
    }],
    ['PATCH', /^\/api\/local\/settings$/, ({ body }) => patchSettings(body)],
    ['POST', /^\/api\/local\/devices\/([0-9a-f]{64})\/trust$/, ({ m, body }) => {
      const peer = peers.find((p) => p.id === m[1]);
      const trusted = Boolean(body?.trusted);
      if (peer) {
        trustDevice(peer, trusted);
      } else if (!trusted) {
        settings.trusted_devices = settings.trusted_devices.filter((d) => d.id !== m[1]);
        emit('settings', settings);
      } else {
        fail(409, 'That device must be online to trust it.');
      }
      return {};
    }],
    ['POST', /^\/api\/local\/devices\/add$/, ({ body }) => addDevice(body)],
    ['POST', /^\/api\/local\/devices\/remove-manual$/, ({ body }) => removeManual(body)],
    ['POST', /^\/api\/local\/refresh$/, () => ({})],
    ['POST', /^\/api\/local\/stage$/, ({ body }) => {
      const paths = Array.isArray(body?.paths) ? body.paths.filter((p) => typeof p === 'string' && p) : [];
      if (!paths.length) fail(400, 'Nothing to stage.');
      staged = stagedFromPaths(paths);
      emit('staged', staged);
      emit('attention', { reason: 'staged' });
      return clone(staged);
    }],
    ['DELETE', /^\/api\/local\/stage$/, () => {
      staged = null;
      emit('staged', null);
      return {};
    }],
    ['POST', /^\/api\/local\/pick$/, () => fail(501, 'unsupported')],
    ['POST', /^\/api\/local\/pick-download-dir$/, () => fail(501, 'unsupported')],
    ['POST', /^\/api\/local\/open-download-dir$/, () => ({})],
    ['POST', /^\/api\/local\/open-url$/, ({ body }) => (/^https?:\/\//i.test(String(body?.url ?? '')) ? {} : fail(400, 'Only web links can be opened.'))],
    ['POST', /^\/api\/local\/share-app$/, ({ body }) => setShare(body)],
    ['POST', /^\/api\/local\/integrations$/, ({ body }) => integrations(body)],
    ['POST', /^\/api\/local\/repair-firewall$/, () => (os === 'windows' ? {} : fail(501, 'Repairing the firewall is only available on Windows.'))],
    ['GET', /^\/api\/local\/diagnostics$/, () => diagnostics()],
    ['POST', /^\/api\/local\/first-run$/, ({ body }) => firstRunDone(body)],
    ['POST', /^\/api\/local\/show$/, () => ({})],
    ['POST', /^\/api\/local\/quit$/, () => quit()],
    ['POST', /^\/api\/local\/render$/, ({ body }) => startRender(body)],
    ['POST', /^\/api\/local\/render\/candidates$/, () => renderCandidates()],
    ['POST', /^\/api\/local\/render\/check$/, () => renderCandidates()[0]],
    ['POST', /^\/api\/local\/render\/inspect$/, ({ body }) => {
      const path = String(body?.path ?? '');
      if (!/\.blend$/i.test(path)) fail(400, 'Choose a Blender file (its name ends in .blend).');
      return {
        file: path.split(/[\\/]/).pop(), path, version: '5.2', scene: 'Scene', frame_start: 1, frame_end: 120, frame_step: 1,
        engine: 'CYCLES', format: 'PNG', media_type: 'IMAGE', resolution_x: 1920, resolution_y: 1080, fps: 24,
        unpacked: [`${home}${sep}Projects${sep}cache${sep}smoke_0001.vdb`], blender: '5.2.2',
      };
    }],
    ['POST', /^\/api\/local\/render\/([0-9a-f]{32})\/cancel$/, ({ m }) => {
      const job = renders.get(m[1]);
      if (!job) fail(400, "That render doesn't exist any more.");
      if (!['done', 'failed', 'cancelled'].includes(job.state)) {
        job.state = 'cancelled';
        job.finished_at = iso(Date.now());
        for (const l of job.lanes) if (l.state !== 'done') l.state = 'failed';
        emitRender(job);
      }
      return {};
    }],
    ['POST', /^\/api\/local\/render\/addon$/, () => ({ path: `${settings.download_dir}${sep}chimeralink-blender.zip` })],
    ['POST', /^\/api\/local\/render\/([0-9a-f]{32})\/reveal$/, ({ m }) => (renders.get(m[1])?.out_dir ? {} : fail(409, 'No frames have arrived yet.'))],
  ];

  if (empty) {
    // A first look on a quiet network: no devices, no history, nothing ready to send.
    peers.length = 0;
    transfers.clear();
    extra.clear();
    staged = null;
    settings.trusted_devices = [];
    settings.manual_peers = [];
  } else {
    // Keep the demo lively: the outgoing transfer moves from the start.
    setTimeout(() => runProgress(active, 38 * MB), 600);
  }
  void pendingRequest;

  return {
    demo: true,

    /**
     * Mirrors HttpApi.request: resolves with the decoded JSON body, rejects with
     * ApiError (status, server message) or an AbortError. opts.json is an already
     * encoded JSON body.
     */
    async request(method, path, body, { signal, json } = {}) {
      if (body === undefined && typeof json === 'string') body = JSON.parse(json);
      await delay(60 + Math.random() * 120, signal);
      if (!server.up) throw new ApiError(0, "ChimeraLink isn't responding. It may have been closed.");
      const url = String(path).split('?')[0];
      if (offline() && /\/api\/local\/(send|send-browser|refresh|devices\/add)$/.test(url)) {
        throw new ApiError(409, 'ChimeraLink is still being set up. Finish the setup first.');
      }
      for (const [m, re, handler] of routes) {
        if (m !== method) continue;
        const match = re.exec(url);
        if (!match) continue;
        const result = await handler({ m: match, body: body === undefined ? undefined : clone(body), signal });
        return clone(result) ?? {};
      }
      throw new ApiError(404, 'Not found');
    },

    /** Returns an EventSource-like stream of the mock's events. */
    openEvents() {
      return new MockEventSource(server);
    },
  };
}
