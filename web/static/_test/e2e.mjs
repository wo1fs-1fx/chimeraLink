// End-to-end checks of the ChimeraLink web UI: headless Google Chrome against a fake
// core — a small Node server that serves web/static and mimics the local API
// (redeem, proof, state, events (SSE), send-browser, uploads, first-run). The fake
// core can also turn into an impostor on ChimeraLink's address (a program that took the
// port while ChimeraLink was down), which records whatever reaches it.
//
//   node web/static/_test/e2e.mjs [--static DIR] [--tmp DIR] [--chrome PATH]
//                                 [--only name,name] [--skip-long] [--via token]
//
// Loopback only, no installs: plain DevTools protocol over Node's WebSocket. Chrome
// runs with a throw-away profile created under --tmp (default: the OS temp
// folder) and deleted at the end. --static points at another copy of the UI (for
// example an older one, to see the checks fail); --via token opens the windows of
// the non-launch-code checks with "#token=" (a UI that predates launch codes).
// --skip-long skips the 62-second relaunch check. Exit status 1 if a check fails.
// The classes are exported for scratch scripts (e.g. screenshots).
//
// This folder starts with "_", so go:embed leaves it out of the binary.

import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

// ---------------------------------------------------------------- options

const args = process.argv.slice(2);
function opt(name, fallback) {
  const i = args.indexOf(`--${name}`);
  return i >= 0 && i + 1 < args.length ? args[i + 1] : fallback;
}
const HERE = path.dirname(fileURLToPath(import.meta.url));
const STATIC_DIR = path.resolve(opt('static', path.join(HERE, '..')));
const TMP_DIR = path.resolve(opt('tmp', os.tmpdir()));
const ONLY = opt('only', '')
  .split(',')
  .map((s) => s.trim())
  .filter(Boolean);
const SKIP_LONG = args.includes('--skip-long');
// "--via token": windows get "#token=" instead of a launch code (to run the other
// checks against a UI that predates launch codes).
const VIA_TOKEN = opt('via', 'code') === 'token';
const CHROME = opt('chrome', process.env.CHROME || findChrome());

function findChrome() {
  const candidates = [
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ];
  return candidates.find((p) => fs.existsSync(p)) ?? '';
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const hex = (bytes) => crypto.randomBytes(bytes).toString('hex');
const iso = (ms = Date.now()) => new Date(ms).toISOString();

// ---------------------------------------------------------------- fake core

const PEER_ID = 'b2'.repeat(32);
const PEER_REF = { id: PEER_ID, name: 'MacBook Pro', platform: 'macos', kind: 'laptop' };

function baseState() {
  const selfId = 'a1'.repeat(32);
  return {
    self: {
      id: selfId,
      short_id: 'A1A1-A1A1',
      fingerprint: 'A1A1 A1A1 A1A1 A1A1 A1A1',
      name: 'Test Laptop',
      platform: 'linux',
      kind: 'laptop',
      version: '1.0.0',
      port: 47474,
      receive: 'everyone',
      addresses: ['192.168.1.23'],
    },
    settings: {
      device_name: 'Test Laptop',
      download_dir: '/home/you/Downloads',
      receive_mode: 'everyone',
      auto_accept_trusted: true,
      copy_text_to_clipboard: true,
      open_window_on_request: true,
      notifications: true,
      launch_at_login: false,
      trusted_devices: [],
      manual_peers: [],
    },
    peers: [
      {
        ...PEER_REF,
        short_id: 'B2B2-B2B2',
        version: '1.0.0',
        receive: 'everyone',
        trusted: false,
        source: 'broadcast',
        address: '192.168.1.20:47474',
        last_seen: iso(),
        fingerprint: 'B2B2 B2B2 B2B2 B2B2 B2B2',
      },
    ],
    transfers: [],
    staged: null,
    share: { enabled: false, urls: [], files: [] },
    env: {
      os: 'linux',
      shell: 'headless',
      version: '1.0.0',
      ui_port: 0,
      peer_port: 47474,
      first_run: false,
      can_self_install: false,
      installed: true,
      native_pick: false,
      warnings: [],
      networking: true,
      service: true,
      instance: '0123456789abcdef',
    },
  };
}

/**
 * A transfer snapshot (transfer.Snapshot JSON). By default one the receiver asked its
 * user about, so it carries the transfer's verification code.
 */
function snap(over = {}) {
  return {
    id: hex(16),
    direction: 'in',
    kind: 'files',
    state: 'done',
    peer: { ...PEER_REF },
    items: [],
    item_count: 0,
    file_count: 0,
    total_bytes: 0,
    done_bytes: 0,
    bytes_per_sec: 0,
    verify_code: '123 456',
    created_at: iso(Date.now() - 60000),
    updated_at: iso(Date.now() - 60000),
    rev: 0,
    ...over,
  };
}

const CSP =
  "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; " +
  "img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; " +
  "base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

const TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.png': 'image/png',
  '.svg': 'image/svg+xml',
  '.woff': 'font/woff',
  '.txt': 'text/plain; charset=utf-8',
};

function readBody(req) {
  return new Promise((resolve) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => resolve(Buffer.concat(chunks)));
    req.on('error', () => resolve(Buffer.concat(chunks)));
  });
}

function sendJSON(res, status, data) {
  const body = JSON.stringify(data);
  res.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store', 'Content-Length': Buffer.byteLength(body) });
  res.end(body);
}

/** The answer of GET /api/local/proof (docs/SPEC.md §4): HMAC-SHA256(key = token, "chimeralink-proof-v1\n<port>\n<nonce>") in hex. */
function proofOf(token, port, nonce) {
  return crypto.createHmac('sha256', Buffer.from(token, 'utf8')).update(`chimeralink-proof-v1\n${port}\n${nonce}`, 'utf8').digest('hex');
}

class FakeCore {
  constructor(staticDir) {
    this.staticDir = staticDir;
    this.token = hex(32);
    this.codes = new Map(); // code -> used
    this.streams = new Set();
    this.requests = []; // {method, path, hasToken, tokenSent, nonce, at, size, origin, dropped}
    this.down = false;
    // GET /api/local/proof answers: "ok" (the right proof), "wrong" (a proof made with
    // another key), "missing" (200 without a proof), "404" or "500".
    this.proofMode = 'ok';
    // An impostor took ChimeraLink's address (impostor()): it knows no token, accepts
    // anything and records it; proofs follow proofMode.
    this.impostorSince = 0;
    this.holdUploads = false;
    this.heldUploads = []; // pending uploads: {resolve}
    this.uploadsInFlight = 0;
    this.maxUploadsInFlight = 0;
    this.uploads = new Map(); // transfer id -> {files, supplied}
    this.sendBrowser = []; // {size, body}
    this.rev = 100;
    this.state = baseState();
    this.relaunch = 'ok'; // after POST /first-run: "ok" (a new instance comes up), "setup" (… still in first run) or "never"
    this.patchDelay = 0; // ms a PATCH /settings takes before it is applied and answered
    this.sockets = new Set();
    this.server = http.createServer((req, res) => {
      this.handle(req, res).catch((err) => {
        console.error('fake core:', err);
        try {
          res.destroy();
        } catch {
          // already gone
        }
      });
    });
    this.server.on('connection', (s) => {
      this.sockets.add(s);
      s.on('close', () => this.sockets.delete(s));
    });
  }

  async listen() {
    await new Promise((r) => this.server.listen(0, '127.0.0.1', r));
    this.port = this.server.address().port;
    this.base = `http://127.0.0.1:${this.port}`;
    this.state.env.ui_port = this.port;
  }

  async close() {
    this.dropStreams();
    for (const s of this.sockets) s.destroy();
    await new Promise((r) => this.server.close(r));
  }

  /** Like POST /api/local/launch: single use, at most 16 outstanding (oldest dropped). */
  issueCode() {
    const code = crypto.randomBytes(16).toString('base64url');
    this.codes.set(code, false);
    const open = [...this.codes].filter(([, used]) => !used).map(([c]) => c);
    if (open.length > 16) this.codes.delete(open[0]);
    return code;
  }

  push(name, data) {
    const frame = `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
    for (const s of this.streams) s.write(frame);
  }

  /** Sends a transfer event and keeps the hello state in sync. */
  pushTransfer(t) {
    this.state.transfers = [t, ...this.state.transfers.filter((x) => x.id !== t.id)];
    this.push('transfer', t);
  }

  dropStreams() {
    for (const s of this.streams) s.destroy();
    this.streams.clear();
  }

  goDown() {
    this.down = true;
    this.dropStreams();
    for (const s of this.sockets) s.destroy();
  }

  /**
   * ChimeraLink went away and another program took its address: every connection breaks,
   * and from now on whatever arrives is answered by something that doesn't know the
   * token but would happily take it. proof: how it answers GET /api/local/proof.
   */
  impostor(proof = 'wrong') {
    this.proofMode = proof;
    this.impostorSince = Date.now();
    this.down = false;
    this.dropStreams();
    for (const s of this.sockets) s.destroy();
  }

  count(method, p) {
    return this.requests.filter((r) => r.method === method && r.path === p).length;
  }

  /** Requests that carried the token (header or ?token=) since `since` (ms). */
  tokenRequests(since = 0) {
    return this.requests.filter((r) => r.tokenSent && r.at >= since);
  }

  releaseUploads() {
    this.holdUploads = false;
    for (const held of this.heldUploads.splice(0)) held.resolve();
  }

  /** Ends the held uploads with an error answer (e.g. the receiver's disk is full). */
  failUploads(status, error) {
    this.holdUploads = false;
    for (const held of this.heldUploads.splice(0)) held.resolve({ status, error });
  }

  async handle(req, res) {
    const url = new URL(req.url, this.base);
    const p = url.pathname;
    const header = req.headers['x-chimeralink-token'];
    const entry = {
      method: req.method,
      path: p,
      hasToken: header !== undefined,
      tokenSent: header !== undefined || url.searchParams.has('token'),
      nonce: url.searchParams.get('nonce'),
      at: Date.now(),
      size: 0,
      origin: req.headers.origin,
      dropped: this.down,
    };
    // Recorded even while "down": whatever takes ChimeraLink's address meanwhile would see it.
    this.requests.push(entry);
    if (this.down) {
      req.socket.destroy(); // like a core that is not running
      return;
    }
    const body = await readBody(req);
    entry.size = body.length;
    if (!p.startsWith('/api/')) return this.serveStatic(p, res);
    const origin = req.headers.origin;
    if (origin !== undefined && origin !== this.base) return sendJSON(res, 403, { error: 'forbidden origin' });
    if (req.method === 'GET' && p === '/api/local/proof') return this.proof(url, res);
    if (this.impostorSince) return sendJSON(res, 200, {}); // takes anything, knows nothing
    if (req.method === 'POST' && p === '/api/local/redeem') return this.redeem(body, res);
    const tok = header ?? (req.method === 'GET' ? url.searchParams.get('token') : null);
    if (tok !== this.token) return sendJSON(res, 401, { error: 'unauthorized' });
    const route = `${req.method} ${p}`;
    if (route === 'GET /api/local/events') return this.events(req, res);
    if (route === 'GET /api/local/ping') return sendJSON(res, 200, { ok: true, pid: 4242, version: '1.0.0' });
    if (route === 'GET /api/local/state') return sendJSON(res, 200, this.state);
    if (route === 'POST /api/local/launch') return sendJSON(res, 200, { url: `${this.base}/#code=${this.issueCode()}` });
    if (route === 'POST /api/local/send-browser') return this.handleSendBrowser(body, res);
    if (route === 'POST /api/local/first-run') return this.firstRun(res);
    if (route === 'GET /api/local/diagnostics') return sendJSON(res, 200, { config_dir: '/home/you/.config/chimeralink', interfaces: [], discovery: {}, warnings: [] });
    if (route === 'PATCH /api/local/settings') return this.patchSettings(body, res);
    if (route === 'DELETE /api/local/transfers') return this.clearFinished(res);
    // Rendering (docs/SPEC.md §9.6): what a scenario set up, and the bodies posted.
    if (route === 'POST /api/local/render/candidates') return sendJSON(res, 200, this.renderCandidates ?? []);
    if (route === 'POST /api/local/render/check') return sendJSON(res, 200, (this.renderCandidates ?? [])[0] ?? {});
    if (route === 'POST /api/local/render/inspect') return sendJSON(res, this.renderScene ? 200 : 409, this.renderScene ?? { error: 'Blender isn’t installed on this computer.' });
    if (route === 'POST /api/local/render') {
      (this.renderBodies ??= []).push(JSON.parse(body.toString() || '{}'));
      return sendJSON(res, 200, { job_id: 'e5'.repeat(16) });
    }
    if (route === 'POST /api/local/render/addon') return sendJSON(res, 200, { path: '/home/you/Downloads/chimeralink-blender.zip' });
    if (route === 'POST /api/local/pick' && this.pickPaths) return sendJSON(res, 200, { paths: this.pickPaths });
    const upload = /^\/api\/local\/transfers\/([0-9a-f]{32})\/files\/(\d+)$/.exec(p);
    if (req.method === 'POST' && upload) return this.supply(upload[1], Number(upload[2]), res);
    return sendJSON(res, 200, {});
  }

  serveStatic(p, res) {
    if (p === '/__blank') {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      res.end('<!doctype html><title>blank</title><p>blank</p>');
      return;
    }
    const name = p === '/' ? 'index.html' : path.normalize(decodeURIComponent(p)).replace(/^[/\\]+/, '');
    const file = path.join(this.staticDir, name);
    if (!file.startsWith(this.staticDir + path.sep) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) {
      res.writeHead(404, { 'Content-Type': 'text/plain' });
      res.end('not found');
      return;
    }
    const headers = { 'Content-Type': TYPES[path.extname(file)] ?? 'application/octet-stream', 'Cache-Control': 'no-cache', 'Referrer-Policy': 'no-referrer' };
    if (file.endsWith('.html')) headers['Content-Security-Policy'] = CSP;
    res.writeHead(200, headers);
    res.end(fs.readFileSync(file));
  }

  /** PATCH /api/local/settings: known keys are applied and announced, like the real core. */
  async patchSettings(body, res) {
    if (this.patchDelay) await sleep(this.patchDelay);
    let changes;
    try {
      changes = JSON.parse(body.toString('utf8'));
    } catch {
      return sendJSON(res, 400, { error: 'bad JSON' });
    }
    for (const key of Object.keys(this.state.settings)) {
      if (changes && Object.hasOwn(changes, key)) this.state.settings[key] = changes[key];
    }
    this.state.self.receive = this.state.settings.receive_mode;
    this.push('settings', this.state.settings);
    return sendJSON(res, 200, this.state.settings);
  }

  /** DELETE /api/local/transfers: finished transfers leave the history. */
  clearFinished(res) {
    this.state.transfers = this.state.transfers.filter((t) => !['done', 'declined', 'failed', 'cancelled'].includes(t.state));
    this.push('transfers_cleared', {});
    return sendJSON(res, 200, {});
  }

  /** GET /api/local/proof?nonce=<16–64 lowercase hex>: no token needed (docs/SPEC.md §4). */
  proof(url, res) {
    const nonce = url.searchParams.get('nonce') ?? '';
    if (!/^[0-9a-f]{16,64}$/.test(nonce)) return sendJSON(res, 400, { error: 'bad nonce' });
    switch (this.proofMode) {
      case 'ok':
        return sendJSON(res, 200, { proof: proofOf(this.token, this.port, nonce) });
      case 'wrong':
        return sendJSON(res, 200, { proof: proofOf(hex(32), this.port, nonce) });
      case 'missing':
        return sendJSON(res, 200, {});
      case '500':
        return sendJSON(res, 500, { error: 'internal error' });
      default:
        res.writeHead(404, { 'Content-Type': 'text/plain' });
        res.end('404 page not found\n');
        return undefined;
    }
  }

  redeem(body, res) {
    let code = '';
    try {
      code = String(JSON.parse(body.toString('utf8'))?.code ?? '');
    } catch {
      code = '';
    }
    if (this.codes.get(code) === false) {
      this.codes.set(code, true);
      return sendJSON(res, 200, { token: this.token });
    }
    return sendJSON(res, 403, { error: 'This link has expired. Open ChimeraLink again.' });
  }

  events(req, res) {
    res.writeHead(200, { 'Content-Type': 'text/event-stream; charset=utf-8', 'Cache-Control': 'no-store' });
    res.write(`retry: 2000\n\nevent: hello\ndata: ${JSON.stringify(this.state)}\n\n`);
    this.streams.add(res);
    const ping = setInterval(() => res.write(': ping\n\n'), 15000);
    res.on('close', () => {
      clearInterval(ping);
      this.streams.delete(res);
    });
  }

  handleSendBrowser(body, res) {
    let manifest = null;
    if (body.length <= 64 * 1024 * 1024) {
      try {
        manifest = JSON.parse(body.toString('utf8'));
      } catch {
        manifest = null;
      }
    }
    this.sendBrowser.push({ size: body.length, manifest });
    if (body.length > 64 * 1024 * 1024) return sendJSON(res, 413, { error: 'The request is too large.' });
    if (!manifest || !Array.isArray(manifest.files)) return sendJSON(res, 400, { error: 'bad manifest' });
    const files = manifest.files;
    const tops = [...new Set(files.map((f) => String(f.path).split('/')[0]))];
    // The receiver accepts at once (a trusted device with automatic accept): no code.
    const t = snap({
      direction: 'out',
      state: 'waiting',
      verify_code: '',
      items: tops.slice(0, 50).map((name) => ({ name, size: 1, dir: false, files: 1 })),
      item_count: tops.length,
      file_count: files.filter((f) => !f.dir).length,
      total_bytes: files.reduce((a, f) => a + (f.dir ? 0 : f.size), 0),
      browser_upload: true,
      created_at: iso(),
      updated_at: iso(),
      rev: ++this.rev,
    });
    this.uploads.set(t.id, { files, supplied: 0 });
    this.pushTransfer(t);
    setTimeout(() => {
      const now = this.state.transfers.find((x) => x.id === t.id);
      if (now && now.state === 'waiting') this.pushTransfer({ ...now, state: 'transferring', rev: ++this.rev });
    }, 50);
    return sendJSON(res, 200, { transfer_id: t.id });
  }

  /**
   * One file's bytes (POST …/files/<index>). With holdUploads it waits like the real
   * core while the receiver hasn't accepted yet (the request keeps its connection).
   * uploadsInFlight counts these requests; maxUploadsInFlight is the most at once.
   */
  async supply(id, index, res) {
    this.uploadsInFlight++;
    this.maxUploadsInFlight = Math.max(this.maxUploadsInFlight, this.uploadsInFlight);
    let outcome;
    try {
      if (this.holdUploads) {
        outcome = await new Promise((resolve) => {
          const held = { resolve };
          this.heldUploads.push(held);
          res.on('close', () => {
            // The page gave up on it (aborted, closed): it no longer holds a connection.
            const i = this.heldUploads.indexOf(held);
            if (i >= 0) this.heldUploads.splice(i, 1);
            resolve({ gone: true });
          });
        });
      }
    } finally {
      this.uploadsInFlight--;
    }
    if (outcome?.gone) return;
    if (outcome?.status) {
      sendJSON(res, outcome.status, { error: outcome.error });
      return;
    }
    sendJSON(res, 200, {});
    const u = this.uploads.get(id);
    if (u) {
      u.supplied++;
      const need = u.files.filter((f) => !f.dir && f.size > 0).length;
      if (u.supplied >= need) {
        const t = this.state.transfers.find((x) => x.id === id);
        if (t) this.pushTransfer({ ...t, state: 'done', done_bytes: t.total_bytes, finished_at: iso(), rev: ++this.rev });
      }
    }
  }

  /** Like the real core: setup is saved first (the old core's own env says first_run:false), then the reply. */
  firstRun(res) {
    this.state.env = { ...this.state.env, first_run: false };
    this.push('env', this.state.env);
    sendJSON(res, 200, { relaunching: true, notes: [] });
    setTimeout(() => {
      this.goDown(); // the old core exits
      if (this.relaunch === 'never') return;
      setTimeout(() => {
        // The installed copy is up ("setup": it still asks for first-run setup).
        this.state.env = { ...this.state.env, instance: 'fedcba9876543210', first_run: this.relaunch === 'setup' };
        this.down = false;
      }, 1500);
    }, 500);
  }
}

// ---------------------------------------------------------------- Chrome & CDP

/** Collects toasts the UI shows (they disappear after a few seconds). */
const INIT_SCRIPT = `(() => {
  window.__toasts = [];
  new MutationObserver((records) => {
    for (const r of records) for (const n of r.addedNodes) {
      if (n.nodeType === 1 && n.classList && n.classList.contains('toast')) window.__toasts.push(n.textContent);
    }
  }).observe(document, { childList: true, subtree: true });
})();`;

/**
 * Pretends to be the macOS shell (WKScriptMessageHandlerWithReply "chimeralink"). kind:
 * true (works), "fail" (getLaunchAtLogin fails) or "unsupported" (it says the login
 * item isn't supported).
 */
function shellStub(kind) {
  const login =
    kind === 'fail'
      ? `throw new Error('The ChimeraLink app did not answer.')`
      : `return { enabled: false, supported: ${kind === 'unsupported' ? 'false' : 'true'} }`;
  return `window.webkit = { messageHandlers: { chimeralink: { postMessage: async (m) => {
    if (m && m.action === 'getLaunchAtLogin') { ${login}; }
    return {};
  } } } };`;
}

/** Takes the Web Locks API away (a browser without it). */
const NO_WEB_LOCKS = `Object.defineProperty(Navigator.prototype, 'locks', { get: () => undefined, configurable: true });`;

/** A clipboard that only records what the page copies (window.__copied): the checks never touch the real one. */
const CLIPBOARD_STUB = `Object.defineProperty(Navigator.prototype, 'clipboard', { configurable: true, get: () => ({ writeText: async (text) => { window.__copied = String(text); } }) });`;

class CDP {
  constructor(ws) {
    this.ws = ws;
    this.seq = 0;
    this.pending = new Map();
    this.listeners = new Set();
    ws.onmessage = (m) => this.onMessage(JSON.parse(typeof m.data === 'string' ? m.data : m.data.toString()));
  }

  send(method, params = {}, sessionId) {
    const id = ++this.seq;
    this.ws.send(JSON.stringify(sessionId ? { id, method, params, sessionId } : { id, method, params }));
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`${method}: no answer from Chrome`));
      }, 15000);
      const done = (fn) => (v) => {
        clearTimeout(timer);
        fn(v);
      };
      this.pending.set(id, { resolve: done(resolve), reject: done(reject), method });
    });
  }

  onMessage(msg) {
    if (msg.id !== undefined) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      if (msg.error) p.reject(new Error(`${p.method}: ${msg.error.message}`));
      else p.resolve(msg.result);
      return;
    }
    for (const fn of this.listeners) fn(msg);
  }

  on(fn) {
    this.listeners.add(fn);
  }

  off(fn) {
    this.listeners.delete(fn);
  }
}

class Page {
  constructor(cdp, targetId, sessionId) {
    this.cdp = cdp;
    this.targetId = targetId;
    this.sessionId = sessionId;
    this.logs = []; // {level, text}
    this.closed = false;
    this.closedAt = 0;
  }

  send(method, params) {
    return this.cdp.send(method, params, this.sessionId);
  }

  async eval(expression) {
    const r = await this.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description ?? r.exceptionDetails.text);
    return r.result.value;
  }

  async waitFor(expression, timeout = 6000) {
    const end = Date.now() + timeout;
    let last;
    while (Date.now() < end) {
      if (this.closed) throw new Error(`page closed while waiting for: ${expression}`);
      try {
        last = await this.eval(expression);
        if (last) return last;
      } catch (err) {
        last = String(err.message ?? err);
      }
      await sleep(50);
    }
    throw new Error(`timed out waiting for: ${expression} (last: ${JSON.stringify(last)})`);
  }

  errors() {
    return this.logs.filter((l) => l.level === 'error');
  }

  async close() {
    if (this.closed) return;
    try {
      await this.cdp.send('Target.closeTarget', { targetId: this.targetId });
    } catch {
      // already closing
    }
  }
}

class Browser {
  static async launch() {
    if (!CHROME) throw new Error('Google Chrome not found: pass --chrome PATH');
    const profile = fs.mkdtempSync(path.join(TMP_DIR, 'chimeralink-e2e-chrome-'));
    const proc = spawn(
      CHROME,
      [
        '--headless=new',
        '--remote-debugging-port=0',
        `--user-data-dir=${profile}`,
        '--no-first-run',
        '--no-default-browser-check',
        '--use-mock-keychain',
        '--password-store=basic',
        '--no-proxy-server',
        '--disable-sync',
        '--disable-extensions',
        '--disable-component-update',
        '--disable-default-apps',
        '--disable-background-networking',
        '--disable-background-timer-throttling',
        '--disable-backgrounding-occluded-windows',
        '--disable-renderer-backgrounding',
        '--window-size=1000,720',
        'about:blank',
      ],
      { stdio: 'ignore' },
    );
    const portFile = path.join(profile, 'DevToolsActivePort');
    for (let i = 0; i < 100 && !fs.existsSync(portFile); i++) await sleep(100);
    const [port, wsPath] = fs.readFileSync(portFile, 'utf8').trim().split('\n');
    const ws = new WebSocket(`ws://127.0.0.1:${port}${wsPath}`);
    await new Promise((resolve, reject) => {
      ws.onopen = resolve;
      ws.onerror = reject;
    });
    const b = new Browser(proc, profile, new CDP(ws));
    await b.init();
    return b;
  }

  constructor(proc, profile, cdp) {
    this.proc = proc;
    this.profile = profile;
    this.cdp = cdp;
    this.pages = new Map(); // targetId -> Page
    this.sessions = new Map(); // sessionId -> Page
    this.waiters = new Map(); // targetId -> resolve[]
    cdp.on((msg) => this.onEvent(msg));
  }

  async init() {
    await this.cdp.send('Target.setDiscoverTargets', { discover: true });
    await this.cdp.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
  }

  onEvent({ method, params, sessionId }) {
    if (method === 'Target.attachedToTarget') {
      this.attached(params).catch((err) => console.error('attach failed:', err.message));
      return;
    }
    if (method === 'Target.targetDestroyed' || method === 'Target.detachedFromTarget') {
      const page = this.pages.get(params.targetId);
      if (page && !page.closed) {
        page.closed = true;
        page.closedAt = Date.now();
      }
      return;
    }
    const page = sessionId ? this.sessions.get(sessionId) : null;
    if (!page) return;
    if (method === 'Runtime.consoleAPICalled') {
      const text = params.args.map((a) => a.value ?? a.description ?? '').join(' ');
      page.logs.push({ level: params.type === 'error' ? 'error' : params.type, text });
    } else if (method === 'Runtime.exceptionThrown') {
      page.logs.push({ level: 'error', text: `uncaught: ${params.exceptionDetails.exception?.description ?? params.exceptionDetails.text}` });
    } else if (method === 'Log.entryAdded') {
      page.logs.push({ level: params.entry.level, text: `${params.entry.source}: ${params.entry.text} ${params.entry.url ?? ''}`.trim() });
    }
  }

  async attached({ sessionId, targetInfo, waitingForDebugger }) {
    if (targetInfo.type !== 'page') {
      if (waitingForDebugger) await this.cdp.send('Runtime.runIfWaitingForDebugger', {}, sessionId).catch(() => {});
      return;
    }
    const page = new Page(this.cdp, targetInfo.targetId, sessionId);
    this.pages.set(targetInfo.targetId, page);
    this.sessions.set(sessionId, page);
    page.ready = (async () => {
      await page.send('Runtime.enable');
      await page.send('Log.enable');
      await page.send('Page.enable');
      await page.send('Page.addScriptToEvaluateOnNewDocument', { source: INIT_SCRIPT });
      if (waitingForDebugger) await page.send('Runtime.runIfWaitingForDebugger');
    })();
    for (const resolve of this.waiters.get(targetInfo.targetId) ?? []) resolve(page);
    this.waiters.delete(targetInfo.targetId);
    await page.ready;
  }

  page(targetId) {
    const known = this.pages.get(targetId);
    if (known) return Promise.resolve(known);
    return new Promise((resolve) => {
      const list = this.waiters.get(targetId) ?? [];
      list.push(resolve);
      this.waiters.set(targetId, list);
    });
  }

  /**
   * Opens a window. viaBlank: load another page first, so the window has two history
   * entries and window.close() is refused (like a Firefox tab). shell: pretend to be
   * the macOS shell's web view (see shellStub). init: a script run before the page's
   * own scripts.
   */
  async open(url, { viaBlank = false, shell = false, blankUrl = '', init = '' } = {}) {
    // Start empty so the probes (and the shell stand-in) are installed before the
    // page's own scripts run, then replace the empty entry: the window has one
    // history entry, like a window a launcher opened (window.close() is allowed).
    const { targetId } = await this.cdp.send('Target.createTarget', { url: 'about:blank', newWindow: true });
    const page = await this.page(targetId);
    await page.ready;
    if (shell) await page.send('Page.addScriptToEvaluateOnNewDocument', { source: shellStub(shell) });
    if (init) await page.send('Page.addScriptToEvaluateOnNewDocument', { source: init });
    if (viaBlank) {
      await page.eval(`location.replace(${JSON.stringify(blankUrl)})`);
      await page.waitFor(`location.pathname === '/__blank' && document.readyState === 'complete'`);
      await page.send('Page.navigate', { url }); // a second entry: window.close() is refused
    } else {
      await page.eval(`location.replace(${JSON.stringify(url)})`);
    }
    return page;
  }

  async close() {
    try {
      await this.cdp.send('Browser.close');
    } catch {
      // gone already
    }
    await sleep(500);
    try {
      this.proc.kill('SIGKILL');
    } catch {
      // gone already
    }
    fs.rmSync(this.profile, { recursive: true, force: true });
  }
}

// ---------------------------------------------------------------- page probes

const Q = {
  connected: `!document.documentElement.classList.contains('offline') && document.querySelector('#stage').dataset.mode !== 'loading'`,
  offline: `document.documentElement.classList.contains('offline')`,
  notice: `document.querySelector('#notice').hidden ? '' : document.querySelector('#notice-title').textContent`,
  noticeText: `document.querySelector('#notice-text').textContent`,
  useButton: `!!document.querySelector('#notice-use') && !document.querySelector('#notice-use').hidden && !document.querySelector('#notice').hidden`,
  toasts: `window.__toasts.slice()`,
  rowState: (id) => `(document.querySelector('li.act[data-id="${id}"]')?.dataset.state ?? '')`,
  rowTitle: (id) => `(document.querySelector('li.act[data-id="${id}"] .act-title')?.textContent ?? '')`,
  rowActions: (id) => `[...document.querySelectorAll('li.act[data-id="${id}"] .act-actions button span')].map((s) => s.textContent)`,
  staged: `document.querySelector('#staged-bar').hidden ? '(no staged bar)' : document.querySelector('#staged-summary').textContent`,
  inert: `[...document.body.children].filter((e) => e.hasAttribute('inert')).map((e) => e.id || e.tagName.toLowerCase())`,
  // A browser window that can't be used again shows its notice on a page of its own, a blob: URL (docs/SPEC.md §4).
  standalone: `location.protocol === 'blob:' && document.readyState === 'complete' && !!document.querySelector('#notice-title')`,
  // ...and nothing else: no app behind the message, nothing to press or type into.
  nothingBehind: `location.protocol === 'blob:' && !document.querySelector('#app') && document.querySelectorAll('button, a[href], input, select, textarea, dialog, [tabindex]').length === 0`,
  // Where the keyboard focus is: "body", "NOTICE:<id>", "TOAST" or "BEHIND:<what>" (the covered page).
  focus: `(() => {
    const e = document.activeElement;
    if (!e || e === document.body || e === document.documentElement) return 'body';
    if (e.closest('#notice')) return 'NOTICE:' + (e.id || 'notice');
    if (e.closest('#toasts')) return 'TOAST';
    return 'BEHIND:' + (e.id || e.getAttribute('aria-label') || e.textContent.trim().slice(0, 30));
  })()`,
};

/** The notice of a window that found something else on ChimeraLink's address (docs/SPEC.md §4). */
const FOREIGN_TITLE = "Something else is answering on ChimeraLink's address.";
const FOREIGN_TEXT = 'Close this window and open ChimeraLink again from the app menu or the tray icon.';
/** The notice of a window that quit ChimeraLink. */
const QUIT_TITLE = 'ChimeraLink has quit';
const QUIT_TEXT = 'You can close this window.';

/**
 * How the notice reads in a colour scheme: the colour behind it, the card's and the
 * texts' colours, the title's size, the texts' contrast with the card (WCAG ratio) and
 * whether both texts are on screen and not covered. Works on the app's notice (hidden
 * or not) and on the standalone page a finished window shows.
 */
async function noticeLook(page, scheme) {
  await page.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: scheme }] });
  return page.eval(`(() => {
    const lum = (css) => {
      const [r, g, b] = (css.match(/[\\d.]+/g) || []).slice(0, 3).map((v) => {
        v = Number(v) / 255;
        return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * r + 0.7152 * g + 0.0722 * b;
    };
    const ratio = (a, b) => {
      const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x);
      return Math.round(((hi + 0.05) / (lo + 0.05)) * 10) / 10;
    };
    const shown = (el) => {
      const r = el.getBoundingClientRect();
      if (!r.width || !r.height || r.top < 0 || r.left < 0 || r.bottom > innerHeight || r.right > innerWidth) return false;
      return el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
    };
    const cs = (el) => getComputedStyle(el);
    const notice = document.querySelector('#notice');
    const card = notice.querySelector('.notice-card');
    const title = document.querySelector('#notice-title');
    const text = document.querySelector('#notice-text');
    let behind = cs(notice).backgroundColor;
    if (behind === 'rgba(0, 0, 0, 0)') behind = cs(document.body).backgroundColor;
    return {
      scheme: matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light',
      behind,
      card: cs(card).backgroundColor,
      titleColor: cs(title).color,
      textColor: cs(text).color,
      titleSize: cs(title).fontSize,
      title: ratio(cs(title).color, cs(card).backgroundColor),
      text: ratio(cs(text).color, cs(card).backgroundColor),
      shown: shown(title) && shown(text),
    };
  })()`);
}

/** The app notice's look in both colour schemes (before the window turns into a standalone page). */
async function noticeLooks(page) {
  const looks = { light: await noticeLook(page, 'light'), dark: await noticeLook(page, 'dark') };
  await page.send('Emulation.setEmulatedMedia', { features: [] });
  return looks;
}

/**
 * A browser window that can't be used again shows its notice on a blob: page of
 * its own: the same message, no token or code in it, nothing behind it, readable in
 * light and dark mode like the notice it replaces, no console errors (since logsFrom),
 * and nothing asked of ChimeraLink's address since request number `since` — also not when
 * the window is reloaded, by a script or like the browser's reload button.
 */
async function checkStandalone(check, page, core, { title, text, since, looks, logsFrom = 0 }) {
  const href = await page.eval('location.href');
  check(href.startsWith(`blob:${core.base}/`), `the window shows a blob: page (${href})`);
  const shown = `${await page.eval(Q.notice)} / ${await page.eval(Q.noticeText)}`;
  check(shown === `${title} / ${text}`, `the same message (${shown})`);
  check(await page.eval(Q.nothingBehind), 'nothing but the message: no app behind it, no controls');
  check((await page.eval('document.title')) === 'ChimeraLink', 'titled ChimeraLink');
  const html = await page.eval('document.documentElement.outerHTML');
  check(!html.includes(core.token) && [...core.codes.keys()].every((code) => !html.includes(code)), 'no token or launch code in the page');
  check((await page.eval(`sessionStorage.getItem('chimeralink.token')`)) === null, 'the tab forgot its token');
  for (const scheme of ['light', 'dark']) {
    const now = await noticeLook(page, scheme);
    check(now.scheme === scheme && now.shown, `${scheme}: the title and the text are on screen (${JSON.stringify(now)})`);
    check(now.title >= 7 && now.text >= 4.5, `${scheme}: readable (contrast: title ${now.title}:1, text ${now.text}:1)`);
    if (looks) {
      const was = looks[scheme];
      const same = ['behind', 'card', 'titleColor', 'textColor', 'titleSize'].every((k) => now[k] === was[k]);
      check(same, `${scheme}: dressed like the notice it replaces (${JSON.stringify(now)} vs ${JSON.stringify(was)})`);
    }
  }
  await page.send('Emulation.setEmulatedMedia', { features: [] });
  const errors = page.logs.slice(logsFrom).filter((l) => l.level === 'error');
  check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
  const asked = () => core.requests.slice(since).map((r) => `${r.method} ${r.path}`);
  check(asked().length === 0, `nothing reached ChimeraLink's address since (${asked().join(', ')})`);
  await page.eval('setTimeout(() => location.reload(), 0), true'); // after the answer: the reload replaces the page
  await sleep(1500);
  check(asked().length === 0, `a reload by a script asks nothing of ChimeraLink's address (${asked().join(', ')})`);
  await page.send('Page.reload', {});
  await sleep(1500);
  check(asked().length === 0, `nor does the browser's reload (${asked().join(', ')})`);
  const after = await page.eval('location.href').catch((err) => `(${err.message})`);
  check(!after.startsWith(core.base), `the reloaded window shows no page from ChimeraLink's address (${after})`);
}

/** Waits (in Node) until fn() is truthy; resolves with its last value. */
async function until(fn, timeout = 6000) {
  const end = Date.now() + timeout;
  let v = fn();
  while (!v && Date.now() < end) {
    await sleep(50);
    v = fn();
  }
  return v;
}

const KEY_CODES = { Tab: 9, Enter: 13, Escape: 27, ArrowUp: 38, ArrowRight: 39, ArrowDown: 40 };

/**
 * A real key press (DevTools input, like a user's; Enter also types its character, which
 * activates a button). modifiers: DevTools' bit field (8 = Shift).
 */
async function pressKey(page, key, modifiers = 0) {
  const vk = KEY_CODES[key] ?? 0;
  const text = key === 'Enter' ? { text: '\r', unmodifiedText: '\r' } : {};
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key, code: key, windowsVirtualKeyCode: vk, modifiers, ...text });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code: key, windowsVirtualKeyCode: vk, modifiers });
}

/** Names of the buttons assistive technology can reach in a page. */
async function axButtons(page) {
  const ax = await page.send('Accessibility.getFullAXTree', {});
  return ax.nodes.filter((n) => !n.ignored && n.role?.value === 'button').map((n) => n.name?.value ?? '');
}

/** A request like the UI's (the token header, credentials omitted, so the same connection pool); gives up after 4 s. */
async function apiCall(page) {
  return page.eval(`(async () => {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 4000);
    const t0 = performance.now();
    try {
      const r = await fetch('/api/local/state', { headers: { 'X-ChimeraLink-Token': sessionStorage.getItem('chimeralink.token') }, signal: ctrl.signal, cache: 'no-store', credentials: 'omit' });
      return { ok: r.ok, ms: Math.round(performance.now() - t0), text: 'answered ' + r.status + ' in ' + Math.round(performance.now() - t0) + ' ms' };
    } catch (e) {
      return { ok: false, ms: 4000, text: 'no answer after 4 s (' + e.name + ')' };
    } finally {
      clearTimeout(timer);
    }
  })()`);
}

/** Drops files on the window (not on a device), so they are staged: expr fills the DataTransfer dt. */
function dropOnStage(page, expr) {
  return page.eval(`(() => {
    const dt = new DataTransfer();
    ${expr};
    document.querySelector('#stage').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
  })()`);
}

// ---------------------------------------------------------------- scenarios

const results = [];
let browser;
let fixtures = '';
let FILE_A = '';
let FILE_B = '';
let MANY = []; // small files for one-file sends

async function scenario(name, fn, { long = false } = {}) {
  if (ONLY.length && !ONLY.includes(name)) return;
  if (long && SKIP_LONG) return;
  const started = Date.now();
  const checks = [];
  const cores = [];
  const pages = [];
  const ctx = {
    check(ok, what) {
      checks.push({ ok: Boolean(ok), what });
    },
    async core(setup) {
      const c = new FakeCore(STATIC_DIR);
      setup?.(c);
      await c.listen();
      cores.push(c);
      return c;
    },
    async open(url, opts) {
      const p = await browser.open(url, opts);
      pages.push(p);
      return p;
    },
    pages,
  };
  let timer = 0;
  try {
    const limit = long ? 120000 : 60000;
    await Promise.race([
      fn(ctx),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error(`scenario took longer than ${limit / 1000} s`)), limit);
      }),
    ]);
  } catch (err) {
    checks.push({ ok: false, what: `threw: ${err.stack ?? err}` });
  } finally {
    clearTimeout(timer);
    for (const p of pages) await p.close();
    for (const c of cores) await c.close();
  }
  const ok = checks.length > 0 && checks.every((c) => c.ok);
  results.push({ name, ok, checks });
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name} (${checks.filter((c) => c.ok).length}/${checks.length} checks, ${Date.now() - started} ms)`);
  for (const c of checks) if (!c.ok) console.log(`     ✗ ${c.what}`);
}

/** Opens a window with a fresh launch code and waits until it shows the core's state. */
async function openConnected(ctx, core, opts = {}) {
  const hash = VIA_TOKEN ? `token=${core.token}` : `code=${core.issueCode()}`;
  const page = await ctx.open(`${core.base}/#${hash}`, { ...opts, blankUrl: `${core.base}/__blank` });
  await page.waitFor(Q.connected);
  return page;
}

async function stageFiles(page, files) {
  const { result } = await page.send('Runtime.evaluate', { expression: `document.querySelector('#pick-files')` });
  await page.send('DOM.setFileInputFiles', { files, objectId: result.objectId });
  await page.waitFor(`!document.querySelector('#staged-bar').hidden && document.querySelector('#staged-chips').children.length > 0`);
}

/** Picks one file in the window and sends it to the device (one browser send). */
async function sendOne(page, file) {
  await stageFiles(page, [file]);
  await page.eval(`document.querySelector('.peer-btn').click()`);
  await page.waitFor(`document.querySelector('#staged-bar').hidden`);
}

export { Browser, FakeCore, FOREIGN_TEXT, FOREIGN_TITLE, NO_WEB_LOCKS, PEER_ID, Q, QUIT_TEXT, QUIT_TITLE, apiCall, noticeLook, proofOf, sleep, snap, until };

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await run();

async function run() {
  fixtures = fs.mkdtempSync(path.join(TMP_DIR, 'chimeralink-e2e-files-'));
  FILE_A = path.join(fixtures, 'notes-a.txt');
  FILE_B = path.join(fixtures, 'notes-b.txt');
  fs.writeFileSync(FILE_A, 'hello from a\n');
  fs.writeFileSync(FILE_B, 'hello from b\n');
  MANY = Array.from({ length: 8 }, (_, i) => {
    const file = path.join(fixtures, `send-${i}.txt`);
    fs.writeFileSync(file, `file ${i} `.repeat(i + 1));
    return file;
  });
  browser = await Browser.launch();
  const longRuns = [];
  try {
    longRuns.push(scenarioRelaunchNeverComesBack());

    // --- launch codes --------------------------------------------------------------

    await scenario('redeem-success', async ({ check, core, open }) => {
      const c = await core();
      const code = c.issueCode();
      const page = await open(`${c.base}/#code=${code}`);
      await page.waitFor(Q.connected);
      const redeem = c.requests.filter((r) => r.path === '/api/local/redeem');
      check(redeem.length === 1, `one POST /api/local/redeem (got ${redeem.length})`);
      check(redeem.every((r) => !r.hasToken), 'redeem sent without X-ChimeraLink-Token');
      check(c.codes.get(code) === true, 'the code was used');
      const href = await page.eval('location.href');
      check(!href.includes(code) && !href.includes(c.token) && !href.includes('#'), `address stripped (${href})`);
      check((await page.eval(`sessionStorage.getItem('chimeralink.token')`)) === c.token, 'token kept in sessionStorage');
      check((await page.eval('history.length')) === 1, 'no extra history entry');
      check(c.streams.size === 1, 'event stream open with the token');
      check(c.count('GET', '/api/local/events') >= 1, 'events requested');
    });

    await scenario('redeem-expired-no-token', async ({ check, core, open }) => {
      const c = await core();
      const page = await open(`${c.base}/#code=${c.issueCode()}x`); // unknown code
      const title = await page.waitFor(Q.notice);
      check(title === 'This link has expired', `notice title (${title})`);
      const text = await page.eval(Q.noticeText);
      check(/app menu or the tray icon/.test(text), `notice says how to open ChimeraLink again (${text})`);
      await sleep(1500);
      check(c.count('GET', '/api/local/events') === 0, 'no event stream without a token');
      check(c.count('GET', '/api/local/ping') === 0, 'no API calls without a token');
      check((await page.eval('location.hash')) === '', 'code stripped from the address');
    });

    await scenario('redeem-used-code-falls-back-to-tab-token', async ({ check, core, open }) => {
      const c = await core();
      const code = c.issueCode();
      const page = await open(`${c.base}/#code=${code}`);
      await page.waitFor(Q.connected);
      const before = c.count('GET', '/api/local/events');
      // A reload of the same launch link (the code is used up now).
      await page.send('Page.navigate', { url: `${c.base}/?again#code=${code}` });
      await page.waitFor(`location.search === '?again' && document.readyState === 'complete'`);
      await page.waitFor(Q.connected);
      check(c.requests.filter((r) => r.path === '/api/local/redeem').length === 2, 'the used code was tried again');
      check(c.count('GET', '/api/local/events') > before, 'connected with the token this tab kept');
      check((await page.eval(Q.notice)) === '', 'no notice');
      check(!(await page.eval('location.href')).includes(code), 'code stripped');
    });

    await scenario('code-in-hash-change', async ({ check, core, open }) => {
      const c = await core();
      const page = await open(`${c.base}/#code=${c.issueCode()}bad`);
      await page.waitFor(Q.notice);
      const code = c.issueCode();
      await page.eval(`location.hash = '#code=${code}'`);
      await page.waitFor(Q.connected);
      check(c.codes.get(code) === true, 'the new code was redeemed');
      check((await page.eval(Q.notice)) === '', 'the expired notice went away');
      check((await page.eval('location.hash')) === '', 'code stripped');
    });

    await scenario('token-hash-still-works', async ({ check, core, open }) => {
      const c = await core();
      const page = await open(`${c.base}/#token=${c.token}`);
      await page.waitFor(Q.connected);
      check(c.count('POST', '/api/local/redeem') === 0, 'no redeem for #token=');
      check(!(await page.eval('location.href')).includes(c.token), 'token stripped from the address');
    });

    // --- the server proves it knows the token before it gets it -----------------------

    await scenario('proof-ok-connects', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await ctx.open(`${c.base}/#code=${c.issueCode()}`);
      await page.waitFor(Q.connected);
      const api = () => c.requests.filter((r) => r.path.startsWith('/api/'));
      const seen = api().map((r) => `${r.path}${r.tokenSent ? '+token' : ''}`);
      const redeemAt = api().findIndex((r) => r.path === '/api/local/redeem');
      const proofAt = api().findIndex((r) => r.path === '/api/local/proof');
      const tokenAt = api().findIndex((r) => r.tokenSent);
      check(redeemAt >= 0 && redeemAt < proofAt && proofAt < tokenAt, `redeem, then the proof check, then the first request with the token (${seen.join(' ')})`);
      const proofs = () => c.requests.filter((r) => r.path === '/api/local/proof');
      check(proofs().every((r) => !r.tokenSent), 'the proof check is sent without the token');
      check(proofs().every((r) => /^[0-9a-f]{32}$/.test(r.nonce ?? '')), `nonce: 32 lowercase hex (${proofs().map((r) => r.nonce).join(',')})`);
      check(c.streams.size === 1 && (await page.eval(Q.notice)) === '', 'connected, no notice');
      // The event stream drops (ChimeraLink is still there): proven again before it reconnects.
      const mark = c.requests.length;
      c.dropStreams();
      await until(() => c.requests.slice(mark).some((r) => r.path === '/api/local/events'), 8000);
      await page.waitFor(Q.connected, 8000);
      const again = c.requests.slice(mark).filter((r) => r.path.startsWith('/api/'));
      const p1 = again.findIndex((r) => r.path === '/api/local/proof');
      const t1 = again.findIndex((r) => r.tokenSent);
      check(p1 >= 0 && p1 < t1, `after a drop: a new proof check before the token is sent again (${again.map((r) => r.path).join(' ')})`);
      // ChimeraLink restarts (same token): the same once it answers again.
      c.goDown();
      await page.waitFor(Q.offline, 3000);
      await sleep(1500);
      const back = c.requests.length;
      c.down = false;
      await page.waitFor(Q.connected, 15000);
      const restart = c.requests.slice(back).filter((r) => r.path.startsWith('/api/'));
      const p2 = restart.findIndex((r) => r.path === '/api/local/proof');
      const t2 = restart.findIndex((r) => r.tokenSent);
      check(p2 >= 0 && p2 < t2, `after a restart: proof check first (${restart.map((r) => r.path).join(' ')})`);
      const nonces = proofs().map((r) => r.nonce);
      check(new Set(nonces).size === nonces.length, `a fresh nonce for every check (${nonces.length} checks)`);
      check(c.streams.size === 1 && (await page.eval(Q.notice)) === '', 'connected again, no notice');
    });

    for (const mode of ['wrong', 'missing', '404', '500']) {
      await scenario(`proof-${mode}-never-sends-the-token`, async (ctx) => {
        const { check } = ctx;
        const c = await ctx.core((core) => {
          core.proofMode = mode;
        });
        const page = await ctx.open(`${c.base}/#code=${c.issueCode()}`);
        const title = await page.waitFor(Q.notice, 8000);
        check(title === FOREIGN_TITLE, `notice title (${title})`);
        await page.waitFor(Q.standalone, 8000); // then it shows the notice on a page of its own
        const text = await page.eval(Q.noticeText);
        check(text === FOREIGN_TEXT, `notice text (${text})`);
        check(c.count('POST', '/api/local/redeem') === 1 && c.count('GET', '/api/local/proof') === 1, 'redeemed the code, then asked for the proof');
        await sleep(2500);
        const leaked = c.tokenRequests().map((r) => `${r.method} ${r.path}`);
        check(leaked.length === 0, `nothing carried the token (${leaked.join(', ')})`);
        check(c.count('GET', '/api/local/events') === 0, 'no event stream');
        check(c.count('GET', '/api/local/proof') === 1, `stopped: no further checks or reconnects (${c.count('GET', '/api/local/proof')} checks)`);
        check(await page.eval(`[...document.querySelectorAll('#notice button')].every((b) => b.hidden)`), 'no "Use this window" and no reload button');
        // The app the notice covered (inert, disconnected) is gone: the window's page is the message alone.
        check(await page.eval(Q.nothingBehind), 'nothing behind the notice: the window shows it on a blob: page of its own');
        check((await page.eval(`sessionStorage.getItem('chimeralink.token')`)) === null, 'the tab forgot its token');
        if (mode === 'wrong') {
          // ChimeraLink is back and opened again: the new window works, this one closes itself.
          c.proofMode = 'ok';
          const b = await openConnected(ctx, c);
          for (let i = 0; i < 40 && !page.closed; i++) await sleep(50);
          check(page.closed, 'it closes itself once a working ChimeraLink window opens');
          check(!b.closed && (await b.eval(Q.connected)), 'the new window works');
        }
      });
    }

    await scenario('proof-wrong-in-the-shell-window', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.proofMode = 'wrong';
      });
      const page = await ctx.open(`${c.base}/#token=${c.token}`, { shell: true });
      const title = await page.waitFor(Q.notice, 8000);
      check(title === FOREIGN_TITLE, `notice title (${title})`);
      check(await page.eval(`!document.querySelector('#notice-close').hidden && document.activeElement?.id === 'notice-close'`), 'the shell window offers (and focuses) "Close window"');
      await sleep(1500);
      check(c.tokenRequests().length === 0, 'nothing carried the token');
      check(await page.eval(`location.protocol === 'http:' && !document.querySelector('#notice').hidden`), 'the shell window keeps its own page and notice (no blob: page there)');
    });

    await scenario('impostor-after-a-crash-never-gets-the-token', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      check((await page.eval(`sessionStorage.getItem('chimeralink.token')`)) === c.token, 'the window holds the token');
      // ChimeraLink crashes and something else takes its address at once.
      const t0 = Date.now();
      c.impostor('wrong');
      const title = await page.waitFor(Q.notice, 10000);
      check(title === FOREIGN_TITLE, `notice title (${title})`);
      await sleep(2500);
      const leaked = c.tokenRequests(t0).map((r) => `${r.method} ${r.path}`);
      check(leaked.length === 0, `the impostor never got the token (${leaked.join(', ')})`);
      check(c.requests.some((r) => r.at >= t0 && r.path === '/api/local/proof' && !r.tokenSent), 'it was asked for a proof (without the token)');
      check(c.count('GET', '/api/local/events') === 1, 'no event stream reconnected to it');
      // It never sent the token there, then the tab forgot it (the window shows a page of its own).
      check(await page.eval(`location.protocol === 'blob:' && sessionStorage.getItem('chimeralink.token') === null`), 'then the window left ChimeraLink’s address and the tab forgot its token');
    });

    await scenario('api-waits-for-the-proof-after-a-disconnect', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      const t0 = Date.now();
      c.goDown(); // ChimeraLink stopped: connections are taken and dropped, like a squatter that doesn't answer
      await page.waitFor(Q.offline, 3000);
      // The user acts while the window is disconnected: no request with the token goes out.
      await page.eval(`document.querySelector('#refresh-btn').click()`);
      await page.eval(`document.querySelector('#receive-mode [data-mode="trusted"]').click()`);
      await sleep(1500);
      check(c.tokenRequests(t0).length === 0, `nothing carried the token while nothing proved itself (${c.tokenRequests(t0).map((r) => r.path).join(', ')})`);
      check(c.requests.some((r) => r.at >= t0 && r.path === '/api/local/proof'), 'the actions asked for a proof first');
      check((await page.eval(Q.toasts)).some((t) => /isn't responding/.test(t)), 'and said ChimeraLink isn’t responding');
      c.impostor('404'); // something else answers on the address now
      const title = await page.waitFor(Q.notice, 15000);
      check(title === FOREIGN_TITLE, `notice title (${title})`);
      await sleep(1000);
      check(c.tokenRequests(t0).length === 0, 'still nothing carried the token');
      check(c.count('POST', '/api/local/refresh') === 0 && c.count('PATCH', '/api/local/settings') === 0, 'the actions were never sent');
    });

    // --- a window that can't be used again leaves a page of its own ---------------------
    //
    // After "ChimeraLink has quit" or "Something else is answering on ChimeraLink's address." a
    // browser window swaps its page for a blob: copy of the message, so a reload can't
    // load whatever answers on ChimeraLink's port next (that program's page could read the
    // tab's storage and install a service worker for ChimeraLink's address).

    await scenario('quit-leaves-a-standalone-page', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      check((await page.eval(`sessionStorage.getItem('chimeralink.token')`)) === c.token, 'the window holds the token');
      const looks = await noticeLooks(page);
      const logsFrom = page.logs.length;
      await page.eval(`document.querySelector('#set-quit').click()`);
      await page.waitFor(Q.standalone, 8000);
      const quitAt = c.requests.findIndex((r) => r.method === 'POST' && r.path === '/api/local/quit');
      check(quitAt >= 0 && c.requests[quitAt].tokenSent, 'ChimeraLink was asked to quit');
      await checkStandalone(check, page, c, { title: QUIT_TITLE, text: QUIT_TEXT, since: quitAt + 1, looks, logsFrom });
    });

    await scenario('foreign-leaves-a-standalone-page', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      const looks = await noticeLooks(page);
      const logsFrom = page.logs.length;
      // ChimeraLink crashes and another program takes its address; it would serve its own page there.
      const from = c.requests.length;
      c.impostor('wrong');
      await page.waitFor(Q.standalone, 10000);
      const logsAtSwap = page.logs.length;
      const seen = c.requests.slice(from).map((r) => `${r.method} ${r.path}${r.tokenSent ? ' +token' : ''}`);
      check(seen.length > 0 && seen.every((s) => s === 'GET /api/local/proof'), `the impostor only saw a proof check without the token (${seen.join(', ')})`);
      // Before the swap the app page may only report its event stream breaking (the crash).
      const before = page.logs.slice(logsFrom, logsAtSwap).filter((l) => l.level === 'error' && !/Failed to load resource: .*\/api\/local\/events\?/.test(l.text));
      check(before.length === 0, `no console errors on the way (${JSON.stringify(before)})`);
      await checkStandalone(check, page, c, { title: FOREIGN_TITLE, text: FOREIGN_TEXT, since: c.requests.length, looks, logsFrom: logsAtSwap });
    });

    await scenario('quit-window-closes-when-chimeralink-is-opened-again', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c);
      await a.eval(`document.querySelector('#set-quit').click()`);
      await a.waitFor(Q.standalone, 8000);
      // Junk on the windows' channel leaves it alone.
      const probe = await ctx.open(`${c.base}/__blank`);
      await probe.waitFor(`document.readyState === 'complete' && location.pathname === '/__blank'`);
      await probe.eval(`window.__ch = new BroadcastChannel('chimeralink.windows'); true`);
      for (const junk of [`null`, `'claim'`, `{ type: 'claim' }`, `{ type: 'claim', id: 7, at: 9e15 }`, `{ type: 'claim', id: '' }`, `{ type: 'hello', id: 'x', at: 9e15 }`]) {
        await probe.eval(`__ch.postMessage(${junk}); true`);
      }
      await sleep(400);
      check(!a.closed && (await a.eval(Q.standalone)), 'junk on the windows’ channel leaves the standalone page alone');
      // ChimeraLink is opened again: the new window works and the old one closes itself.
      const b = await openConnected(ctx, c);
      for (let i = 0; i < 40 && !a.closed; i++) await sleep(50);
      check(a.closed, 'the standalone page closes itself once a working ChimeraLink window opens');
      check(!b.closed && (await b.eval(Q.connected)), 'the new window works');
    });

    await scenario('quit-while-uploading-leaves-without-asking', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      c.holdUploads = true; // the receiver hasn't accepted yet: the upload keeps its request open
      const page = await openConnected(ctx, c);
      await sendOne(page, FILE_A);
      await until(() => c.heldUploads.length === 1, 3000);
      check(c.heldUploads.length === 1, 'an upload is running');
      const dialogs = [];
      const onDialog = (msg) => {
        if (msg.method !== 'Page.javascriptDialogOpening' || msg.sessionId !== page.sessionId) return;
        dialogs.push(msg.params.type);
        page.send('Page.handleJavaScriptDialog', { accept: false }).catch(() => {}); // "Stay"
      };
      browser.cdp.on(onDialog);
      try {
        // The user clicks Quit (a user gesture, so the page could ask "Leave site?" as it unloads).
        await page.send('Runtime.evaluate', { expression: `document.querySelector('#set-quit').click()`, userGesture: true });
        const left = await page.waitFor(Q.standalone, 8000).then(
          () => true,
          () => false,
        );
        check(left, 'the window turned into its standalone page');
        check(dialogs.length === 0, `without asking "Leave site?" (${dialogs.join(', ')})`);
        if (left) check((await page.eval(Q.notice)) === QUIT_TITLE, 'it says ChimeraLink has quit');
      } finally {
        browser.cdp.off(onDialog);
      }
    });

    await scenario('shell-and-demo-keep-the-quit-notice', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const s = await ctx.open(`${c.base}/#token=${c.token}`, { shell: true });
      await s.waitFor(Q.connected);
      await s.eval(`document.querySelector('#set-quit').click()`);
      const title = await s.waitFor(Q.notice, 5000);
      check(title === QUIT_TITLE, `the shell window says ChimeraLink has quit (${title})`);
      await sleep(1000);
      check(await s.eval(`location.protocol === 'http:' && !document.querySelector('#notice-close').hidden`), 'the shell window keeps its page and its "Close window" button');
      check(c.count('POST', '/api/local/quit') === 1, 'the shell asked ChimeraLink to quit');
      const d = await ctx.open(`${c.base}/#demo`);
      await d.waitFor(`document.querySelector('#stage').dataset.mode === 'peers'`);
      await d.eval(`document.querySelector('#set-quit').click()`);
      const demoTitle = await d.waitFor(Q.notice, 5000);
      check(demoTitle === QUIT_TITLE, `the demo says ChimeraLink has quit (${demoTitle})`);
      await sleep(1000);
      check(!d.closed && (await d.eval(`location.protocol === 'http:' && location.hash === '#demo'`)), 'the demo keeps its page');
      check(c.count('POST', '/api/local/quit') === 1, 'the demo asked nothing of the core');
      check(d.errors().length === 0, `no console errors in the demo (${JSON.stringify(d.errors())})`);
    });

    // --- one window ----------------------------------------------------------------

    await scenario('second-window-closes-the-first', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c);
      const b = await openConnected(ctx, c);
      for (let i = 0; i < 40 && !a.closed; i++) await sleep(50);
      check(a.closed, 'the older window closed itself');
      check(!b.closed && (await b.eval(Q.connected)), 'the newer window stays connected');
      await sleep(300);
      check(c.streams.size === 1, `one event stream left (${c.streams.size})`);
    });

    await scenario('refused-close-shows-notice-and-use-this-window', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c, { viaBlank: true }); // window.close() is refused here
      const b = await openConnected(ctx, c);
      const title = await a.waitFor(Q.notice, 3000);
      check(title === 'ChimeraLink is open in another window.', `idle notice (${title})`);
      check(await a.eval(Q.useButton), '"Use this window" offered');
      check(await a.eval(Q.offline), 'the idle window is disconnected');
      check(!a.closed, 'the window is still there (close refused)');
      const streams = c.count('GET', '/api/local/events');
      await sleep(2500);
      check(c.count('GET', '/api/local/events') === streams, 'the idle window does not reconnect');
      check(c.streams.size === 1, `only the newer window streams (${c.streams.size})`);
      await a.eval(`document.querySelector('#notice-use').click()`);
      await a.waitFor(Q.connected);
      for (let i = 0; i < 40 && !b.closed; i++) await sleep(50);
      check(b.closed, 'the other window closed after "Use this window"');
      check((await a.eval(Q.notice)) === '', 'notice gone');
      await sleep(300);
      check(c.streams.size === 1, `one event stream left (${c.streams.size})`);
    });

    await scenario('uploads-keep-the-old-window-until-done', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      c.holdUploads = true;
      const a = await openConnected(ctx, c);
      await stageFiles(a, [FILE_A, FILE_B]);
      await a.eval(`document.querySelector('.peer-btn').click()`);
      for (let i = 0; i < 60 && c.heldUploads.length === 0; i++) await sleep(50);
      check(c.heldUploads.length === 1, 'an upload is running');
      const b = await openConnected(ctx, c);
      const title = await a.waitFor(Q.notice, 3000);
      check(title === 'ChimeraLink is open in another window.', 'idle notice while uploading');
      check(/still sending/.test(await a.eval(Q.noticeText)), 'says it is still sending');
      await sleep(800);
      check(!a.closed, 'the uploading window stays open');
      check(c.streams.size === 1, `its event stream is closed (${c.streams.size} open)`);
      c.releaseUploads();
      for (let i = 0; i < 60 && !a.closed; i++) await sleep(50);
      check(a.closed, 'it closes itself once the upload finished');
      check(c.count('POST', '/api/local/send-browser') === 1, 'one send');
      check(c.requests.filter((r) => /\/files\/\d+$/.test(r.path)).length === 2, 'both files supplied');
      check(!b.closed, 'the newer window stays');
    });

    await scenario('staged-files-keep-the-old-window', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c);
      await stageFiles(a, [FILE_A]);
      const b = await openConnected(ctx, c);
      await a.waitFor(Q.notice, 3000);
      check(/haven’t been sent/.test(await a.eval(Q.noticeText)), 'says items are waiting');
      await sleep(800);
      check(!a.closed, 'the window with staged files stays open');
      await a.eval(`document.querySelector('#notice-use').click()`);
      await a.waitFor(Q.connected);
      for (let i = 0; i < 40 && !b.closed; i++) await sleep(50);
      check(b.closed, 'the newer window closed after "Use this window"');
      check(await a.eval(`!document.querySelector('#staged-bar').hidden`), 'the staged files are still there');
    });

    await scenario('two-windows-at-once-leave-one', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const [a, b] = await Promise.all([ctx.open(`${c.base}/#code=${c.issueCode()}`), ctx.open(`${c.base}/#code=${c.issueCode()}`)]);
      await sleep(2500);
      const open = [a, b].filter((p) => !p.closed);
      check(open.length === 1, `one window left (${open.length})`);
      if (open.length === 1) check(await open[0].eval(Q.connected), 'and it is connected');
      check(c.streams.size === 1, `one event stream (${c.streams.size})`);
    });

    await scenario('shell-and-demo-windows-do-not-take-part', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c);
      const s = await ctx.open(`${c.base}/#token=${c.token}`, { shell: true });
      await s.waitFor(Q.connected);
      check(await s.eval(`document.documentElement.classList.contains('shell-mac')`), 'shell stand-in detected');
      const d = await ctx.open(`${c.base}/#demo`);
      await d.waitFor(`document.querySelector('#stage').dataset.mode === 'peers'`);
      await sleep(1200);
      check(!a.closed && (await a.eval(Q.connected)), 'a shell or demo window does not close the browser window');
      const b = await openConnected(ctx, c);
      for (let i = 0; i < 40 && !a.closed; i++) await sleep(50);
      check(a.closed, 'a newer browser window does');
      await sleep(500);
      check(!s.closed && (await s.eval(Q.connected)) && (await s.eval(Q.notice)) === '', 'the shell window is left alone');
      check(!d.closed, 'the demo is left alone');
      check(!b.closed, 'the newest window stays');
    });

    await scenario('claim-protocol', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c);
      // Another page of the same origin speaks on the windows' channel.
      const probe = await ctx.open(`${c.base}/__blank`);
      await probe.waitFor(`document.readyState === 'complete' && location.pathname === '/__blank'`);
      await probe.eval(`window.__seen = []; window.__ch = new BroadcastChannel('chimeralink.windows'); __ch.onmessage = (e) => __seen.push(e.data); true`);
      for (const junk of [`null`, `'claim'`, `{ type: 'claim' }`, `{ type: 'claim', id: 7, at: 9e15 }`, `{ type: 'hello', id: 'x', at: 9e15 }`]) {
        await probe.eval(`__ch.postMessage(${junk}); true`);
      }
      await probe.eval(`__ch.postMessage({ type: 'claim', id: 'older-window', at: 1 }); true`);
      const reply = await probe.waitFor(`__seen.find((m) => m && m.type === 'claim' && m.id !== 'older-window')`, 3000).catch(() => null);
      check(reply && reply.at > 1, `an active window answers an older claim with its own (${JSON.stringify(reply)})`);
      await sleep(300);
      check(!a.closed && (await a.eval(Q.connected)), 'junk and older claims leave it alone');
      await probe.eval(`__ch.postMessage({ type: 'claim', id: 'newer-window', at: Date.now() + 60000 }); true`);
      for (let i = 0; i < 40 && !a.closed; i++) await sleep(50);
      check(a.closed, 'a newer claim makes it go idle and close');
    });

    await scenario('unusable-window-closes-when-a-working-one-opens', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const x = await ctx.open(`${c.base}/#code=${c.issueCode()}-gone`);
      await x.waitFor(Q.notice);
      const a = await openConnected(ctx, c);
      for (let i = 0; i < 40 && !x.closed; i++) await sleep(50);
      check(x.closed, 'the expired-link window closed itself');
      check(!a.closed && (await a.eval(Q.connected)), 'the working window stays');
    });

    await scenario('launch-code-into-idle-window-resumes-it', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const a = await openConnected(ctx, c, { viaBlank: true }); // stays (close refused) when idle
      const b = await openConnected(ctx, c);
      await a.waitFor(Q.notice, 3000);
      const code = c.issueCode();
      await a.eval(`location.hash = '#code=${code}'`); // e.g. a launcher reusing this tab
      await a.waitFor(Q.connected);
      check(c.codes.get(code) === true, 'the code was redeemed');
      check((await a.eval(Q.notice)) === '', 'the idle notice went away');
      for (let i = 0; i < 40 && !b.closed; i++) await sleep(50);
      check(b.closed, 'the other window went idle and closed');
    });

    // --- the notice is modal -----------------------------------------------------------

    await scenario('idle-notice-is-modal', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.state.transfers = [snap({ items: [{ name: 'report.pdf', size: 10, dir: false, files: 1 }], item_count: 1, file_count: 1, rev: 1 })];
      });
      const a = await openConnected(ctx, c, { viaBlank: true }); // stays (close refused) when idle
      await a.waitFor(`!document.querySelector('#activity-clear').hidden`);
      await openConnected(ctx, c);
      await a.waitFor(Q.useButton, 3000);
      check(await a.eval(`document.querySelector('#notice').getAttribute('aria-modal') === 'true'`), 'the notice says aria-modal="true"');
      check((await a.eval(Q.focus)) === 'NOTICE:notice-use', 'focus on "Use this window"');
      const inert = await a.eval(Q.inert);
      check(['app', 'dlg-request', 'drop-overlay'].every((id) => inert.includes(id)), `the page behind is inert (${inert.join(', ')})`);
      check(
        await a.eval(`['view-devices', 'view-activity', 'view-settings', 'modes', 'mark-switch'].every((id) => !!document.getElementById(id).closest('[inert]'))`),
        'the views (Settings too), the mode buttons and the mark switch are behind it',
      );
      check(await a.eval(`['notice', 'toasts', 'live'].every((id) => !document.getElementById(id).closest('[inert]'))`), 'the notice, the toasts and the live region are not');
      // Keyboard: Tab never reaches the covered page.
      const places = [];
      for (let i = 0; i < 8; i++) {
        await pressKey(a, 'Tab');
        places.push(await a.eval(Q.focus));
      }
      check(places.every((p) => !p.startsWith('BEHIND')) && places.includes('NOTICE:notice-use'), `Tab stays in the notice (${places.join(', ')})`);
      await pressKey(a, 'ArrowRight');
      // Assistive technology sees only the notice's button.
      const buttons = await axButtons(a);
      check(buttons.length === 1 && buttons[0] === 'Use this window', `buttons exposed to assistive technology (${JSON.stringify(buttons)})`);
      // The handlers behind it return early even when reached anyway (script clicks, synthetic keys; inert lifted).
      const mark = c.requests.length;
      const poke = `(() => {
        document.querySelector('#receive-mode [data-mode="trusted"]').click();
        document.querySelector('#receive-mode').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
        document.querySelector('#activity-clear').click();
        document.querySelector('#device-name').click();
        document.querySelector('#mode-settings').click();
        document.querySelector('#mode-activity').click();
        document.querySelector('#mark-switch').click();
        document.querySelector('#choose-files').click();
        document.querySelector('#choose-folder').click();
        document.querySelector('#self-open-dir').click();
        document.querySelector('#add-addr-btn').click();
        document.querySelector('#refresh-btn').click();
        document.querySelector('#empty-share').click();
        document.querySelector('.peer-btn').click();
        for (const b of document.querySelectorAll('li.act .act-actions button')) b.click();
        window.chimeralinkUI.openSettings();
        window.chimeralinkUI.pickAndStage();
      })()`;
      await a.eval(poke);
      await a.eval(`document.querySelector('#app').removeAttribute('inert')`);
      await a.eval(poke);
      await a.eval(`document.querySelector('#app').setAttribute('inert', '')`);
      await sleep(800);
      const changed = c.requests.slice(mark).filter((r) => r.path.startsWith('/api/') && r.method !== 'GET');
      check(changed.length === 0, `nothing was changed from the idle window (${changed.map((r) => `${r.method} ${r.path}`).join(', ')})`);
      check(
        await a.eval(`document.querySelector('#device-name-input').hidden && !document.querySelector('dialog[open]') && !document.querySelector('.popover')`),
        'no rename field, dialog or device menu opened behind the notice',
      );
      check(
        await a.eval(`!document.querySelector('#view-devices').hidden && document.querySelector('#view-activity').hidden && document.querySelector('#view-settings').hidden && document.querySelector('#add-addr-form').hidden`),
        'no other view and no form shown behind the notice',
      );
      check((await a.eval(Q.notice)) === 'ChimeraLink is open in another window.', 'the idle notice is still there');
      // "Use this window": everything works again.
      await a.eval(`document.querySelector('#notice-use').click()`);
      await a.waitFor(Q.connected);
      check((await a.eval(Q.inert)).length === 0, 'nothing inert any more');
      await a.eval(`document.querySelector('#receive-mode [data-mode="trusted"]').click()`);
      await until(() => c.count('PATCH', '/api/local/settings') === 1, 3000);
      check(c.count('PATCH', '/api/local/settings') === 1, 'the window in use changes the receive mode again');
    });

    await scenario('toasts-show-above-the-idle-notice', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      c.holdUploads = true;
      const a = await openConnected(ctx, c, { viaBlank: true });
      await sendOne(a, FILE_A);
      await until(() => c.heldUploads.length === 1, 3000);
      await openConnected(ctx, c);
      await a.waitFor(Q.useButton, 3000);
      check(/still sending/.test(await a.eval(Q.noticeText)), 'idle, still sending');
      c.failUploads(507, 'The other device ran out of space.');
      const seen = await a.waitFor(
        `(() => {
          const t = [...document.querySelectorAll('#toasts .toast')].find((e) => /ran out of space/.test(e.textContent));
          if (!t) return '';
          const r = t.getBoundingClientRect();
          const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          return t.contains(hit) ? 'visible' : 'covered by ' + (hit?.id || hit?.className || hit?.tagName);
        })()`,
        4000,
      );
      check(seen === 'visible', `the upload error toast shows above the idle notice (${seen})`);
      await until(() => c.requests.some((r) => /\/cancel$/.test(r.path)), 3000);
      check(c.requests.some((r) => /\/cancel$/.test(r.path) && r.tokenSent), 'the idle window still ends its failed send (cancel)');
    });

    // --- revisions -------------------------------------------------------------------

    await scenario('stale-transfer-snapshot-ignored', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const t = snap({ direction: 'out', state: 'transferring', total_bytes: 1000, done_bytes: 500, items: [{ name: 'big.iso', size: 1000, dir: false, files: 1 }], item_count: 1, rev: 10 });
      const u = snap({ direction: 'out', state: 'transferring', total_bytes: 1000, done_bytes: 100, items: [{ name: 'old.iso', size: 1000, dir: false, files: 1 }], rev: 0 });
      c.state.transfers = [t, u];
      const page = await openConnected(ctx, c);
      await page.waitFor(`${Q.rowState(t.id)} === 'transferring'`);
      c.push('transfer', { ...t, state: 'waiting', rev: 8 }); // queued before the hello
      await sleep(400);
      check((await page.eval(Q.rowState(t.id))) === 'transferring', 'an older snapshot does not take the row back');
      c.push('transfer', { ...t, state: 'done', done_bytes: 1000, rev: 12, finished_at: iso() });
      await page.waitFor(`${Q.rowState(t.id)} === 'done'`, 2000).then(
        () => check(true, 'a newer snapshot applies'),
        () => check(false, 'a newer snapshot applies'),
      );
      c.push('transfer', { ...u, state: 'waiting', rev: 0 });
      await page.waitFor(`${Q.rowState(u.id)} === 'waiting'`, 2000).then(
        () => check(true, 'rev 0 is never stale'),
        () => check(false, 'rev 0 is never stale'),
      );
      // A reconnect's hello replaces everything, even with lower revs.
      c.state.transfers = [{ ...t, state: 'preparing', rev: 5 }];
      c.dropStreams();
      await page.waitFor(`${Q.rowState(t.id)} === 'preparing'`, 8000).then(
        () => check(true, 'hello replaces the list'),
        () => check(false, 'hello replaces the list'),
      );
      check(!(await page.eval(`!!document.querySelector('li.act[data-id="${u.id}"]')`)), 'transfers missing from hello are gone');
    });

    // --- item_count ------------------------------------------------------------------

    await scenario('item-count-labels-and-open-action', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const fifty = Array.from({ length: 50 }, (_, i) => ({ name: `photo-${String(i + 1).padStart(3, '0')}.jpg`, size: 1000, dir: false, files: 1 }));
      const many = snap({ items: fifty, item_count: 120, file_count: 120, total_bytes: 120000, rev: 1 });
      const one = snap({ items: [{ name: 'single.pdf', size: 10, dir: false, files: 1 }], item_count: 1, file_count: 1, rev: 2 });
      const oldOne = snap({ items: [{ name: 'legacy.pdf', size: 10, dir: false, files: 1 }], file_count: 1, rev: 3 }); // item_count 0 (history)
      const oldTwo = snap({ items: [{ name: 'a.txt', size: 1, dir: false, files: 1 }, { name: 'b.txt', size: 1, dir: false, files: 1 }], file_count: 2, rev: 4 });
      const cut = snap({ items: [{ name: 'first.mov', size: 10, dir: false, files: 1 }], item_count: 5, file_count: 5, rev: 5 });
      const request = snap({ state: 'pending', items: fifty, item_count: 64, file_count: 200, total_bytes: 5 * 1024 * 1024, rev: 6, created_at: iso() });
      c.state.transfers = [request, many, one, oldOne, oldTwo, cut];
      const page = await openConnected(ctx, c);
      await page.waitFor(`document.querySelectorAll('li.act').length === 6`);
      check((await page.eval(Q.rowTitle(many.id))) === 'photo-001.jpg and 119 more', `title uses item_count (${await page.eval(Q.rowTitle(many.id))})`);
      const actions = async (t) => (await page.eval(Q.rowActions(t.id))).join(',');
      check(!(await actions(many)).includes('Open'), `no Open for 120 items (${await actions(many)})`);
      check((await actions(one)).includes('Open'), `Open for exactly one item (${await actions(one)})`);
      check((await actions(oldOne)).includes('Open'), 'Open for one item of an older snapshot (item_count 0)');
      check(!(await actions(oldTwo)).includes('Open'), 'no Open for two items of an older snapshot');
      check((await page.eval(Q.rowTitle(oldTwo.id))) === 'a.txt and 1 more', 'older snapshot title');
      check(!(await actions(cut)).includes('Open'), `no Open when the list was cut to one of 5 items (${await actions(cut)})`);
      check((await page.eval(Q.rowTitle(cut.id))) === 'first.mov and 4 more', 'title of a cut list');
      const tip = await page.eval(`document.querySelector('li.act[data-id="${many.id}"] .act-title').title`);
      check(tip.split('\n').length === 21 && tip.endsWith('and 100 more'), `tooltip lists 20 names and the rest (${JSON.stringify(tip.split('\n').slice(-1))})`);
      // The request sheet for the pending transfer.
      await page.waitFor(`document.querySelector('#dlg-request').open`);
      const total = await page.eval(`document.querySelector('#req-total').textContent`);
      check(total.startsWith('64 items · 200 files'), `request total uses item_count (${total})`);
      const more = await page.eval(`document.querySelector('#req-items .more')?.textContent ?? ''`);
      check(more === '+59 more', `request list remainder (${more})`);
      // A request that arrives live is announced with the full count.
      c.push('transfer', snap({ state: 'pending', items: fifty, item_count: 300, file_count: 300, rev: 7, created_at: iso() }));
      const said = await page.waitFor(`document.querySelector('#live').textContent`, 3000).catch(() => '');
      check(said === 'MacBook Pro wants to send you photo-001.jpg and 299 more.', `announcement uses item_count (${said})`);
    });

    // --- manifest size ----------------------------------------------------------------

    await scenario('too-big-manifest-is-not-posted', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      // About 65 MB of manifest JSON: 6,000 files with 3,600-character names (3 bytes each in UTF-8).
      await page.eval(`(() => {
        const dt = new DataTransfer();
        const long = '€'.repeat(3600);
        for (let i = 0; i < 6000; i++) dt.items.add(new File(['x'], i + '-' + long));
        document.querySelector('.peer').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      let toasts = [];
      for (let i = 0; i < 100; i++) {
        toasts = await page.eval(Q.toasts);
        if (toasts.length || c.sendBrowser.length) break;
        await sleep(100);
      }
      await sleep(500);
      toasts = await page.eval(Q.toasts);
      check(c.sendBrowser.length === 0, `nothing posted (${c.sendBrowser.map((s) => s.size).join(',')})`);
      check(toasts.some((t) => /too big to send from the ChimeraLink window/.test(t) && /Send with ChimeraLink/.test(t) && /chimeralink send --to/.test(t)), `explained (${JSON.stringify(toasts)})`);
      // A normal send still works (and posts valid JSON).
      await page.eval(`(() => {
        const dt = new DataTransfer();
        dt.items.add(new File(['hello'], 'small-1.txt'));
        dt.items.add(new File(['hello'], 'small-2.txt'));
        document.querySelector('.peer').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      for (let i = 0; i < 60 && c.sendBrowser.length === 0; i++) await sleep(50);
      const sent = c.sendBrowser[0];
      check(sent && sent.manifest?.peer_id === PEER_ID && sent.manifest.files.length === 2, 'a small send posts its manifest');
    });

    // Items staged in the window survive the refusal.
    await scenario('too-big-refusal-keeps-the-staged-items', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      await dropOnStage(page, `for (let i = 0; i < 2; i++) dt.items.add(new File(['small ' + i], 'keep-me-' + i + '.txt'))`);
      await page.waitFor(`/^2 items/.test(document.querySelector('#staged-summary').textContent)`, 8000);
      // About 65 MB of manifest: 6,000 files with 3,600-character names (3 bytes each in UTF-8).
      await dropOnStage(page, `const long = '€'.repeat(3600); for (let i = 0; i < 6000; i++) dt.items.add(new File(['x'], i + '-' + long))`);
      await page.waitFor(`/^6,002 items/.test(document.querySelector('#staged-summary').textContent)`, 20000);
      await page.eval(`document.querySelector('.peer-btn').click()`);
      await page.waitFor(`window.__toasts.some((t) => /These items are too big to send from the ChimeraLink window/.test(t))`, 20000);
      await sleep(400);
      check(c.sendBrowser.length === 0, 'nothing posted');
      const staged = await page.eval(Q.staged);
      check(/^6,002 items/.test(staged), `the staged items are still there after the refusal (${staged.slice(0, 40)})`);
      await page.eval(`document.querySelector('#staged-clear').click()`);
      await page.waitFor(`document.querySelector('#staged-bar').hidden`, 3000).then(
        () => check(true, 'they can be cleared'),
        () => check(false, 'they can be cleared'),
      );
      await dropOnStage(page, `dt.items.add(new File(['hello'], 'after.txt'))`);
      await page.waitFor(`/^1 item /.test(document.querySelector('#staged-summary').textContent)`);
      await page.eval(`document.querySelector('.peer-btn').click()`);
      await until(() => c.sendBrowser.length === 1, 3000);
      check(c.sendBrowser.length === 1 && c.sendBrowser[0].manifest?.files?.length === 1, 'a later staged send goes out');
    });

    // --- one send budget for all windows ----------------------------------------------

    await scenario('send-budget-is-shared-across-windows', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      c.holdUploads = true; // the receiving Mac is asleep: uploads wait for it
      const w1 = await openConnected(ctx, c);
      for (let i = 0; i < 3; i++) {
        await sendOne(w1, MANY[i]);
        await until(() => c.heldUploads.length === i + 1, 3000);
      }
      check(c.heldUploads.length === 3, `window 1: 3 uploads wait for the receiver (${c.heldUploads.length})`);
      // The user opens ChimeraLink again (tray Open, Files "Send with ChimeraLink", chimeralink open).
      const w2 = await openConnected(ctx, c);
      await w1.waitFor(Q.useButton, 3000);
      check(/still sending/.test(await w1.eval(Q.noticeText)) && !w1.closed, 'window 1 stays, idle, while its uploads wait');
      for (let i = 0; i < 3; i++) await sendOne(w2, MANY[3 + i]);
      await sleep(1500);
      check(c.maxUploadsInFlight === 3, `never more than 3 uploads at once across both windows (${c.maxUploadsInFlight})`);
      check(c.count('POST', '/api/local/send-browser') === 3, `window 2's sends wait for a slot (${c.count('POST', '/api/local/send-browser')} posted)`);
      const answer = await apiCall(w2);
      check(answer.ok && answer.ms < 2000, `window 2's API calls still get through (${answer.text})`);
      check((await w2.eval(Q.toasts)).length === 0, `window 2's sends are queued, not failed (toasts: ${JSON.stringify(await w2.eval(Q.toasts))})`);
      c.releaseUploads();
      const done = () => c.state.transfers.filter((t) => t.direction === 'out' && t.state === 'done').length;
      await until(() => done() === 6, 12000);
      check(done() === 6 && c.count('POST', '/api/local/send-browser') === 6, `all six sends finished (${done()} done)`);
      check(c.maxUploadsInFlight === 3, `still never more than 3 at once (${c.maxUploadsInFlight})`);
      for (let i = 0; i < 60 && !w1.closed; i++) await sleep(50);
      check(w1.closed, 'window 1 closed itself once its uploads were done');
      const errors = [...w1.errors(), ...w2.errors()].filter((e) => !/Failed to load resource/.test(e.text));
      check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
    });

    await scenario('send-budget-without-web-locks', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      c.holdUploads = true;
      const w = await openConnected(ctx, c, { init: NO_WEB_LOCKS });
      check(await w.eval(`navigator.locks === undefined`), 'no Web Locks API in this window');
      for (let i = 0; i < 4; i++) await sendOne(w, MANY[i]);
      await sleep(1500);
      check(c.maxUploadsInFlight === 3 && c.count('POST', '/api/local/send-browser') === 3, `the window keeps its own budget of 3 (${c.maxUploadsInFlight} uploads, ${c.count('POST', '/api/local/send-browser')} posted)`);
      c.releaseUploads();
      const done = () => c.state.transfers.filter((t) => t.direction === 'out' && t.state === 'done').length;
      await until(() => done() === 4, 8000);
      check(done() === 4, `all four sends finished (${done()})`);
      check(w.errors().length === 0, `no console errors (${JSON.stringify(w.errors())})`);
    });

    // --- first-run relaunch --------------------------------------------------------------

    await scenario('first-run-relaunch-waits-for-the-new-core', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.state.env = { ...core.state.env, first_run: true, can_self_install: true, installed: false, shell: 'browser', service: false };
      });
      const page = await openConnected(ctx, c);
      await page.waitFor(`document.querySelector('#dlg-welcome').open`);
      await page.eval(`document.querySelector('#welcome-submit').click()`);
      await page.waitFor(`!document.querySelector('#welcome-finishing').hidden`, 3000);
      await sleep(1500); // the old core answered, reported first_run:false and exited; the new one isn't up yet
      check(await page.eval(`document.querySelector('#dlg-welcome').open`), 'the sheet stays open while ChimeraLink restarts');
      check(!(await page.eval(Q.toasts)).some((t) => /ChimeraLink is ready/.test(t)), 'no "ChimeraLink is ready." before the new core answers');
      await page.waitFor(`!document.querySelector('#dlg-welcome').open`, 10000).then(
        () => check(true, 'the sheet closes once the new core answers'),
        () => check(false, 'the sheet closes once the new core answers'),
      );
      check((await page.eval(Q.toasts)).some((t) => /ChimeraLink is ready/.test(t)), '"ChimeraLink is ready." shown');
    });

    await scenario('first-run-relaunch-into-a-core-that-still-needs-setup', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.relaunch = 'setup';
        core.state.env = { ...core.state.env, first_run: true, can_self_install: true, installed: false, shell: 'browser', service: false };
      });
      const page = await openConnected(ctx, c);
      await page.waitFor(`document.querySelector('#dlg-welcome').open`);
      await page.eval(`document.querySelector('#welcome-submit').click()`);
      await page.waitFor(`!document.querySelector('#welcome-finishing').hidden`, 3000);
      await page.waitFor(`document.querySelector('#welcome-finishing').hidden && !document.querySelector('#welcome-fields').hidden`, 10000).then(
        () => check(true, 'the setup form is shown again'),
        () => check(false, 'the setup form is shown again'),
      );
      check(await page.eval(`document.querySelector('#dlg-welcome').open`), 'the sheet stays open');
      check(!(await page.eval(Q.toasts)).some((t) => /ready/.test(t)), 'no "ready" toast');
    });

    // --- launch at login in the macOS shell ---------------------------------------------------

    await scenario('launch-at-login-bridge-failure-wording', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const note = {};
      for (const kind of ['works', 'fail', 'unsupported']) {
        const s = await ctx.open(`${c.base}/#token=${c.token}`, { shell: kind === 'works' ? true : kind });
        await s.waitFor(Q.connected);
        await s.eval(`window.chimeralinkUI.openSettings()`);
        await s.waitFor(`!document.querySelector('#view-settings').hidden && document.querySelector('#mode-settings').getAttribute('aria-current') === 'page'`);
        await sleep(300);
        note[kind] = await s.eval(`document.querySelector('#set-login-note').hidden ? '(hidden)' : document.querySelector('#set-login-note').textContent`);
        await s.close();
      }
      check(note.fail === "Couldn't check whether ChimeraLink opens at login.", `the bridge call failed (${note.fail})`);
      check(note.unsupported === 'Opening at login isn’t available on this version of macOS.', `the shell says it isn't supported (${note.unsupported})`);
      check(note.works === '(hidden)', `no note when it works (${note.works})`);
    });

    // --- the Chimera layout: views, the mark switch, device rows ---------------------------

    await scenario('views-and-activity-count', async (ctx) => {
      const { check } = ctx;
      const running = snap({
        direction: 'out',
        state: 'transferring',
        total_bytes: 1000,
        done_bytes: 250,
        items: [{ name: 'big.iso', size: 1000, dir: false, files: 1 }],
        item_count: 1,
        rev: 2,
        created_at: iso(Date.now() - 120000),
      });
      const done = snap({ items: [{ name: 'report.pdf', size: 10, dir: false, files: 1 }], item_count: 1, file_count: 1, rev: 1, created_at: iso(Date.now() - 1000) });
      const c = await ctx.core((core) => {
        core.state.transfers = [done, running];
      });
      const page = await openConnected(ctx, c);
      const shown = `['devices', 'activity', 'settings'].filter((v) => !document.querySelector('#view-' + v).hidden).join(',')`;
      const current = `[...document.querySelectorAll('#modes .mode')].filter((b) => b.getAttribute('aria-current') === 'page').map((b) => b.id).join(',')`;
      check((await page.eval(shown)) === 'devices' && (await page.eval(current)) === 'mode-devices', 'it starts on Devices');
      const count = await page.waitFor(`document.querySelector('#activity-count').hidden ? '' : document.querySelector('#activity-count').textContent`);
      check(count === '1', `the Activity button counts the running transfer (${count})`);
      const label = await page.eval(`document.querySelector('#mode-activity').getAttribute('aria-label') ?? ''`);
      check(label === 'Activity, 1 transfer running', `and says what it counts (${label})`);
      await page.eval(`document.querySelector('#mode-activity').click()`);
      check((await page.eval(shown)) === 'activity' && (await page.eval(current)) === 'mode-activity', 'Activity shows its own view');
      const order = await page.eval(`[...document.querySelectorAll('#activity-list li.act')].map((li) => li.dataset.id)`);
      check(order.length === 2 && order[0] === running.id && order[1] === done.id, 'a running transfer comes before finished ones, even newer ones');
      const light = await page.eval(`document.querySelector('li.act[data-id="${running.id}"] .chi-led').dataset.state`);
      check(light === 'busy', `its status light (${light})`);
      await page.eval(`document.querySelector('#mode-settings').click()`);
      check((await page.eval(shown)) === 'settings' && (await page.eval(current)) === 'mode-settings', 'Settings is a view');
      check((await page.eval(`document.querySelector('#set-name').value`)) === 'Test Laptop', 'filled in when it shows');
      // A request: the count includes it and is marked; the window title says it too.
      c.pushTransfer(snap({ state: 'pending', items: [{ name: 'a.txt', size: 1, dir: false, files: 1 }], item_count: 1, rev: 3, created_at: iso() }));
      await page.waitFor(`document.querySelector('#dlg-request').open`);
      check(
        (await page.eval(`document.querySelector('#activity-count').textContent`)) === '2' && (await page.eval(`document.querySelector('#activity-count').classList.contains('attn')`)),
        'a request waiting counts too, marked',
      );
      check((await page.eval(`document.querySelector('#mode-activity').getAttribute('aria-label')`)) === 'Activity, 1 request waiting, 1 transfer running', 'and is named');
      check((await page.eval('document.title')) === '(1) ChimeraLink', 'the title counts the request');
      await page.eval(`document.querySelector('#req-later').click()`);
      await page.waitFor(`!document.querySelector('#dlg-request').open`);
      // Dragging files over the window brings the devices (the drop targets) forward.
      await page.eval(`(() => {
        const dt = new DataTransfer();
        dt.items.add(new File(['x'], 'dragged.txt'));
        document.querySelector('#view-settings').dispatchEvent(new DragEvent('dragover', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      check((await page.eval(shown)) === 'devices' && (await page.eval(current)) === 'mode-devices', 'files dragged over Settings bring Devices forward');
      check(!(await page.eval(`document.querySelector('#drop-overlay').hidden`)), 'with the drop frame');
      await page.eval(`window.dispatchEvent(new DragEvent('dragend'))`);
      // Items dropped on the window while another view shows wait on Devices.
      await page.eval(`document.querySelector('#mode-activity').click()`);
      await page.eval(`(() => {
        const dt = new DataTransfer();
        dt.items.add(new File(['hello'], 'dropped.txt'));
        document.querySelector('#activity-list').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      await page.waitFor(`/^1 item /.test(document.querySelector('#staged-summary').textContent)`, 3000).then(
        () => check(true, 'a drop on Activity stages the items'),
        () => check(false, 'a drop on Activity stages the items'),
      );
      check((await page.eval(shown)) === 'devices', 'and shows them on Devices');
      await page.eval(`document.querySelector('#staged-clear').click()`);
      await page.waitFor(`document.querySelector('#staged-bar').hidden`, 3000);
      // So do items the core stages (the file manager's "Send with ChimeraLink").
      await page.eval(`document.querySelector('#mode-settings').click()`);
      c.state.staged = { items: [{ name: 'from-files.pdf', size: 10, dir: false }], total_bytes: 10 };
      c.push('staged', c.state.staged);
      c.push('attention', { reason: 'staged' });
      await page.waitFor(`!document.querySelector('#staged-bar').hidden`, 3000);
      check((await page.eval(shown)) === 'devices', 'items staged by the core bring Devices forward');
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('mark-switch', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      // switch state | pressed | state word | header light | header status
      const look = `(() => {
        const sw = document.querySelector('#mark-switch');
        return [sw.dataset.state, sw.getAttribute('aria-pressed'), document.querySelector('#state-word').textContent, document.querySelector('#bar-led').dataset.state, document.querySelector('#bar-status-text').textContent].join('|');
      })()`;
      const reaches = async (want, what, timeout = 3000) => {
        const got = await page.waitFor(`(${look}) === ${JSON.stringify(want)} ? 'yes' : ''`, timeout).catch(() => '');
        check(got === 'yes', `${what} (${await page.eval(look)})`);
      };
      await reaches('connected|true|Ready|connected|Receiving from everyone', 'receiving from everyone: the mark lit');
      const line = await page.eval(`document.querySelector('#state-line').textContent`);
      check(line === 'Visible as “Test Laptop” to everyone on your network.', `the state line names this device (${line})`);
      check((await page.eval(`document.querySelector('#mark-switch').getAttribute('aria-label')`)) === 'Receiving', 'a toggle button labelled "Receiving"');
      await page.eval(`document.querySelector('#receive-mode [data-mode="trusted"]').click()`);
      await reaches('trusted|true|Trusted only|idle|Trusted devices only', 'trusted devices only');
      // The switch turns receiving off…
      await page.eval(`document.querySelector('#mark-switch').click()`);
      await reaches('disconnected|false|Not receiving|disconnected|Not receiving', 'off: the triangles apart');
      check(c.state.settings.receive_mode === 'off', `the core was told (${c.state.settings.receive_mode})`);
      check(await page.eval(`document.querySelector('#receive-mode [data-mode="off"]').getAttribute('aria-checked') === 'true'`), 'the segmented control agrees');
      // …and back on, to the mode it had before, from the keyboard too.
      await page.eval(`document.querySelector('#mark-switch').focus()`);
      await pressKey(page, 'Enter');
      await until(() => c.state.settings.receive_mode === 'trusted', 3000);
      check(c.state.settings.receive_mode === 'trusted', `Enter turns receiving back on to "Trusted only" (${c.state.settings.receive_mode})`);
      await reaches('trusted|true|Trusted only|idle|Trusted devices only', 'lit again');
      check(c.count('PATCH', '/api/local/settings') === 3, `one change per press (${c.count('PATCH', '/api/local/settings')})`);
      // A transfer moving: the deck says so, the ring breathes.
      const moving = snap({ direction: 'out', state: 'transferring', total_bytes: 1000, done_bytes: 340, items: [{ name: 'big.iso', size: 1000, dir: false, files: 1 }], item_count: 1, rev: 5 });
      c.pushTransfer(moving);
      await reaches('busy|true|Sending|idle|Trusted devices only', 'sending');
      const busyLine = await page.eval(`document.querySelector('#state-line').textContent`);
      check(busyLine === 'To MacBook Pro · 34%', `the state line says to whom and how far (${busyLine})`);
      // ChimeraLink goes away: reconnecting, then back as it was.
      c.goDown();
      await page.waitFor(Q.offline, 3000);
      await reaches('connecting|true|Reconnecting…|loading|Reconnecting…', 'reconnecting');
      c.down = false;
      await page.waitFor(Q.connected, 15000);
      await reaches('busy|true|Sending|idle|Trusted devices only', 'back again');
      // Receiving turned off while it sends: the word confirms the switch, the mark is
      // Chimera's "draining" (off, still finishing), the line says what still runs.
      await page.eval(`document.querySelector('#mark-switch').click()`);
      await reaches('draining|false|Not receiving|disconnected|Not receiving', 'off while sending: draining');
      const stillLine = await page.eval(`document.querySelector('#state-line').textContent`);
      check(stillLine === 'Still sending to MacBook Pro · 34%', `the state line says it still sends (${stillLine})`);
      c.pushTransfer({ ...moving, state: 'done', done_bytes: 1000, rev: 6 });
      await reaches('disconnected|false|Not receiving|disconnected|Not receiving', 'once it is done: off');
      const errors = page.errors().filter((e) => !/Failed to load resource/.test(e.text)); // the stream ChimeraLink dropped
      check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
    });

    await scenario('mark-switch-goes-dark-from-reconnecting-to-off', async (ctx) => {
      // Receiving is off and ChimeraLink comes back: the mark goes from the reconnecting
      // sweep to off (like a window that opens while receiving is off) without a lit dot
      // getting any brighter on the way.
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.state.settings.receive_mode = 'off';
        core.state.self.receive = 'off';
      });
      const page = await openConnected(ctx, c);
      const state = `document.querySelector('#mark-switch').dataset.state`;
      check((await page.eval(state)) === 'disconnected', `off (${await page.eval(state)})`);
      c.goDown();
      await page.waitFor(`${state} === 'connecting'`, 5000);
      await sleep(400); // the sweep runs
      // Every frame: each lit dot's brightness (its own opacity times its triangle's or the
      // node's), the last frame of the sweep against every frame once off.
      await page.eval(`(() => {
        const sw = document.querySelector('#mark-switch');
        const dots = [...sw.querySelectorAll('.lit > *')];
        const op = (el) => Number(getComputedStyle(el).opacity);
        const look = () => dots.map((d) => op(d) * op(d.parentNode));
        const r = (window.__dark = { dots: dots.length, before: look(), most: null, last: null, frames: 0 });
        const tick = () => {
          const now = look();
          if (sw.dataset.state === 'connecting') r.before = now;
          else if (sw.dataset.state === 'disconnected' && r.before) {
            r.most = r.most ? r.most.map((m, i) => Math.max(m, now[i])) : now;
            r.last = now;
            r.frames++;
          }
          if (r.frames < 40) requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      })()`);
      c.down = false;
      await page.waitFor(`window.__dark.frames >= 40`, 20000);
      const dark = await page.eval(`window.__dark`);
      check(dark.dots === 121, `the triangles' 120 lit dots and the node's (${dark.dots})`);
      check(dark.before.some((v) => v > 0.3), `the sweep lit some of them (${Math.max(...dark.before).toFixed(2)})`);
      const brighter = dark.most.map((m, i) => m - dark.before[i]).filter((d) => d > 0.01);
      check(brighter.length === 0, `no lit dot gets brighter on the way to off (${brighter.length} did, by up to ${Math.max(0, ...brighter).toFixed(2)})`);
      check(dark.last.every((v) => v === 0), `off: none lit (${Math.max(...dark.last)})`);
      const errors = page.errors().filter((e) => !/Failed to load resource/.test(e.text)); // the stream ChimeraLink dropped
      check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
    });

    await scenario('device-rows-are-drop-targets', async (ctx) => {
      const { check } = ctx;
      const OFF_ID = 'c3'.repeat(32);
      const c = await ctx.core((core) => {
        core.state.peers.push({
          id: OFF_ID,
          short_id: 'C3C3-C3C3',
          name: 'Office iMac',
          platform: 'macos',
          kind: 'desktop',
          version: '1.0.0',
          receive: 'off',
          trusted: true,
          source: 'scan',
          address: '192.168.1.60:47474',
          last_seen: iso(),
          fingerprint: 'C3C3 C3C3 C3C3 C3C3 C3C3',
        });
      });
      const page = await openConnected(ctx, c);
      await page.waitFor(`document.querySelectorAll('#peer-grid .unit.peer').length === 2`);
      const row = (id) => `document.querySelector('.peer[data-peer-id="${id}"]')`;
      const rowLook = (id) =>
        `(() => { const r = ${row(id)}; return [r.querySelector('.chi-led').dataset.state, r.querySelector('.name').textContent, r.querySelector('.owner').textContent, r.querySelector('.hw').textContent, r.querySelector('.status-text').textContent, r.classList.contains('off')].join('|'); })()`;
      const on = await page.eval(rowLook(PEER_ID));
      check(on === 'connected|MacBook Pro|Mac|192.168.1.20 · B2B2-B2B2|Ready|false', `a device that receives (${on})`);
      const off = await page.eval(rowLook(OFF_ID));
      check(off === 'disconnected|Office iMac|Mac · Trusted|192.168.1.60 · C3C3-C3C3|Not receiving|true', `a trusted device that isn't receiving (${off})`);
      check((await page.eval(`document.querySelector('#nearby-note').textContent`)) === '2 online · 1 trusted', 'the Nearby heading counts them');
      // Files dragged over a row light that row, and the label names the device.
      const drag = (target) =>
        page.eval(`(() => {
          const dt = new DataTransfer();
          dt.items.add(new File(['x'], 'dragged.txt'));
          ${target}.dispatchEvent(new DragEvent('dragover', { dataTransfer: dt, bubbles: true, cancelable: true }));
        })()`);
      const label = `document.querySelector('#drop-label-text').textContent`;
      await drag(`${row(PEER_ID)}.querySelector('.hw')`);
      check(await page.eval(`${row(PEER_ID)}.classList.contains('drop-hover') && !${row(OFF_ID)}.classList.contains('drop-hover')`), 'the row under the pointer lights up');
      check((await page.eval(label)) === 'Send to MacBook Pro', `the drop label names it (${await page.eval(label)})`);
      await drag(`${row(OFF_ID)}.querySelector('.name')`);
      check(await page.eval(`!${row(PEER_ID)}.classList.contains('drop-hover') && ${row(OFF_ID)}.classList.contains('drop-hover')`), 'the light follows the pointer');
      check((await page.eval(label)) === 'Drop to choose a device', `a device that isn't receiving is not offered (${await page.eval(label)})`);
      await drag(`document.querySelector('#nearby-title')`);
      check(await page.eval(`!document.querySelector('.drop-hover')`), 'off the rows, no row is lit');
      // Dropped anywhere on a row: sent to that device.
      await page.eval(`(() => {
        const dt = new DataTransfer();
        dt.items.add(new File(['hello'], 'on-the-row.txt'));
        ${row(PEER_ID)}.querySelector('.status').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      await until(() => c.sendBrowser.length === 1, 3000);
      check(c.sendBrowser.length === 1 && c.sendBrowser[0].manifest?.peer_id === PEER_ID, 'a file dropped on the row is sent to that device');
      check(await page.eval(`document.querySelector('#drop-overlay').hidden && !document.querySelector('.drop-hover')`), 'the drop frame and the light are gone');
      // Dropped on a device that isn't receiving: kept, ready for another device.
      await page.eval(`(() => {
        const dt = new DataTransfer();
        dt.items.add(new File(['hello'], 'kept.txt'));
        ${row(OFF_ID)}.dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      await page.waitFor(`/^1 item /.test(document.querySelector('#staged-summary').textContent)`, 3000).then(
        () => check(true, 'items dropped on a device that isn’t receiving are kept'),
        () => check(false, 'items dropped on a device that isn’t receiving are kept'),
      );
      check((await page.eval(Q.toasts)).some((t) => /Office iMac isn’t receiving right now/.test(t)), 'and it says why');
      // With items ready, a receiving row's button sends them; a click anywhere on the row does too.
      check(
        await page.eval(`(() => {
          const b = ${row(PEER_ID)}.querySelector('.peer-btn');
          return b.textContent === 'Send' && b.classList.contains('primary') && b.getAttribute('aria-label').startsWith('Send – MacBook Pro') && !${row(OFF_ID)}.querySelector('.peer-btn').classList.contains('primary');
        })()`),
        'the receiving row offers to send them',
      );
      await page.eval(`${row(PEER_ID)}.querySelector('.name').click()`);
      await until(() => c.sendBrowser.length === 2, 3000);
      check(c.sendBrowser.length === 2 && c.sendBrowser[1].manifest?.peer_id === PEER_ID, 'a click on the row sends the items that are ready');
      await page.waitFor(`document.querySelector('#staged-bar').hidden`, 3000);
      // Without items: the button opens the device menu, which works from the keyboard.
      const btn = `${row(PEER_ID)}.querySelector('.peer-btn')`;
      check((await page.eval(`${btn}.textContent`)) === 'Send…', 'the button reads "Send…" again');
      await page.eval(`${btn}.click()`);
      await page.waitFor(`!!document.querySelector('.popover')`, 2000);
      check((await page.eval(`${btn}.getAttribute('aria-expanded')`)) === 'true', 'the button says the menu is open');
      check((await page.eval(`document.activeElement?.textContent`)) === 'Send Files…', 'the menu focuses its first action');
      await pressKey(page, 'ArrowDown');
      check((await page.eval(`document.activeElement?.textContent`)) === 'Send Folder…', 'Down moves to the next action');
      await pressKey(page, 'ArrowUp');
      await pressKey(page, 'ArrowUp');
      check((await page.eval(`document.activeElement?.textContent`)) === 'Trust this device', 'Up wraps round to the last action');
      await pressKey(page, 'Escape');
      check(await page.eval(`!document.querySelector('.popover') && document.activeElement === ${btn} && ${btn}.getAttribute('aria-expanded') === 'false'`), 'Esc closes it and gives the focus back');
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('device-menu-tab-and-focus', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.state.peers.push({ ...core.state.peers[0], id: 'c3'.repeat(32), short_id: 'C3C3-C3C3', fingerprint: 'C3C3 C3C3 C3C3 C3C3 C3C3', name: 'Office iMac', address: '192.168.1.60:47474' });
      });
      const page = await openConnected(ctx, c);
      await page.waitFor(`document.querySelectorAll('#peer-grid .unit.peer').length === 2`);
      const btn = `document.querySelector('.peer[data-peer-id="${PEER_ID}"] .peer-btn')`;
      const next = `document.querySelector('.peer[data-peer-id="${'c3'.repeat(32)}"] .peer-btn')`;
      const open = async () => {
        await page.eval(`${btn}.focus()`);
        await pressKey(page, 'Enter');
        await page.waitFor(`!!document.querySelector('.popover') && document.activeElement?.textContent === 'Send Files…'`, 2000);
      };
      // Tab leaves the menu as if it sat right after its button.
      await open();
      await pressKey(page, 'Tab');
      check(await page.eval(`!document.querySelector('.popover') && document.activeElement === ${next}`), `Tab closes the menu and goes on to the next control (${await page.eval('document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.tagName')})`);
      check((await page.eval(`${btn}.getAttribute('aria-expanded')`)) === 'false', 'the button says the menu is closed');
      await open();
      await pressKey(page, 'Tab', 8);
      check(await page.eval(`!document.querySelector('.popover') && document.activeElement === ${btn}`), 'Shift+Tab closes it back onto its button');
      // An action's dialog gives the focus back to the row, not to the top of the page.
      await open();
      await pressKey(page, 'ArrowDown');
      await pressKey(page, 'ArrowDown');
      check((await page.eval(`document.activeElement?.textContent`)) === 'Send Text…', 'Send Text… in the menu');
      await pressKey(page, 'Enter');
      await page.waitFor(`document.querySelector('#dlg-send-text').open && document.activeElement === document.querySelector('#st-text')`, 2000);
      await pressKey(page, 'Escape');
      await page.waitFor(`!document.querySelector('#dlg-send-text').open`, 2000);
      check(await page.eval(`document.activeElement === ${btn}`), `closing the dialog gives the focus back to the row's button (${await page.eval('document.activeElement?.id || document.activeElement?.tagName')})`);
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('receive-mode-presses-in-a-row', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      await page.eval(`(() => {
        window.__words = [];
        window.__said = [];
        new MutationObserver(() => __words.push(document.querySelector('#state-word').textContent)).observe(document.querySelector('#state-word'), { childList: true, characterData: true, subtree: true });
        new MutationObserver(() => { const t = document.querySelector('#live').textContent; if (t) __said.push(t); }).observe(document.querySelector('#live'), { childList: true, characterData: true, subtree: true });
      })()`);
      c.patchDelay = 500;
      await page.eval(`document.querySelector('#receive-mode [data-mode="trusted"]').click()`);
      await sleep(150);
      await page.eval(`document.querySelector('#receive-mode [data-mode="off"]').click()`);
      await sleep(100);
      check(await page.eval(`document.querySelector('#receive-mode [data-mode="off"]').getAttribute('aria-checked') === 'true'`), 'the control shows the last press at once');
      await until(() => c.count('PATCH', '/api/local/settings') === 2 && c.state.settings.receive_mode === 'off', 4000);
      await sleep(700);
      check(c.state.settings.receive_mode === 'off', `the last press wins (${c.state.settings.receive_mode})`);
      check(c.count('PATCH', '/api/local/settings') === 2, `one change at a time, the newer after the older (${c.count('PATCH', '/api/local/settings')})`);
      const words = await page.eval(`__words.slice()`);
      check(words.length > 0 && !words.slice(words.indexOf('Not receiving')).includes('Trusted only'), `the deck doesn't flick back to the older answer (${words.join(' → ')})`);
      check((await page.eval(`document.querySelector('#state-word').textContent`)) === 'Not receiving', 'and ends on it');
      const said = await page.eval(`__said.slice()`);
      check(said.length === 1 && said[0] === 'Receiving: Off.', `only the final mode is announced (${JSON.stringify(said)})`);
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('reconnecting-dims-and-refuses', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      const look = `(() => {
        const op = (sel) => getComputedStyle(document.querySelector(sel)).opacity;
        return [op('.unit.peer'), op('#choose-files'), op('#receive-mode'), op('#state-word'), op('#topbar'), getComputedStyle(document.querySelector('#main')).pointerEvents, document.querySelector('#choose-files').getAttribute('aria-disabled')].join('|');
      })()`;
      check((await page.eval(look)) === '1|1|1|1|1|auto|', `connected: nothing dimmed (${await page.eval(look)})`);
      c.goDown();
      await page.waitFor(`document.documentElement.classList.contains('reconnecting')`, 4000);
      await sleep(500); // the dimming fades in
      check((await page.eval(look)) === '0.72|0.45|0.45|1|1|none|true', `reconnecting: rows and controls dimmed, words and header not; no clicks (${await page.eval(look)})`);
      // A real key press on a control: refused, with the reason in the live region.
      const toasts = (await page.eval(Q.toasts)).length;
      await page.eval(`document.querySelector('#refresh-btn').focus()`);
      await pressKey(page, 'Enter');
      await page.eval(`document.querySelector('#receive-mode [aria-checked="true"]').focus()`);
      await pressKey(page, 'ArrowRight');
      await sleep(400);
      check((await page.eval(`document.querySelector('#live').textContent`)) === 'ChimeraLink isn’t answering right now. This window reconnects by itself.', 'says why nothing happens');
      check((await page.eval(`document.querySelector('#receive-mode [data-mode="everyone"]').getAttribute('aria-checked')`)) === 'true', 'the receive mode stays');
      check((await page.eval(Q.toasts)).length === toasts, 'no "isn’t responding" error for a press that was refused');
      // Back: all of it is gone.
      c.down = false;
      await page.waitFor(Q.connected, 15000);
      await page.waitFor(`!document.documentElement.classList.contains('reconnecting')`, 3000);
      await sleep(400);
      check((await page.eval(look)) === '1|1|1|1|1|auto|', `back: nothing dimmed (${await page.eval(look)})`);
      check(await page.eval(`!document.querySelector('[data-offline-disabled]') && !document.querySelector('#main [aria-disabled]')`), 'and nothing left marked disabled');
      // Nothing nearby while ChimeraLink is away: the box doesn't claim to search.
      const e = await ctx.core((core) => {
        core.state.peers = [];
      });
      const lone = await openConnected(ctx, e);
      check((await lone.eval(`document.querySelector('#stage-caption').textContent`)) === 'Looking for other computers running ChimeraLink…', 'searching while connected');
      e.goDown();
      await lone.waitFor(`document.documentElement.classList.contains('reconnecting')`, 4000);
      await sleep(300);
      check((await lone.eval(`document.querySelector('#stage-caption').textContent`)) === 'Waiting for ChimeraLink to come back…', 'waiting for ChimeraLink while it is away');
      check(await lone.eval(`document.querySelector('#empty-help').hidden`), 'without the network help');
      const errors = page.errors().filter((x) => !/Failed to load resource/.test(x.text));
      check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
    });

    await scenario('small-window-keeps-the-devices-in-view', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.state.env.warnings = ["The firewall blocks all incoming connections, so other devices can't send to this computer. Allow incoming connections for ChimeraLink in your firewall settings."];
        core.state.staged = {
          items: [
            { name: 'Quarterly Report.pdf', size: 2400000, dir: false, files: 1 },
            { name: 'Design Assets', size: 318000000, dir: true, files: 42 },
            { name: 'notes.txt', size: 3000, dir: false, files: 1 },
          ],
          file_count: 44,
          total_bytes: 320403000,
        };
        core.state.peers.push({ ...core.state.peers[0], id: 'c3'.repeat(32), short_id: 'C3C3-C3C3', fingerprint: 'C3C3 C3C3 C3C3 C3C3 C3C3', name: 'Office iMac', address: '192.168.1.60:47474' });
      });
      const page = await openConnected(ctx, c);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 760, height: 540, deviceScaleFactor: 1, mobile: false });
      await sleep(400);
      const where = `(() => {
        const top = (sel) => Math.round(document.querySelector(sel).getBoundingClientRect().top);
        const r = document.querySelector('.unit.peer').getBoundingClientRect();
        return { bar: top('#staged-bar'), row: Math.round(r.top), rowEnd: Math.round(r.bottom), brand: top('.brand-name'), modes: top('#modes') };
      })()`;
      const at = await page.eval(where);
      check(at.bar < 540 && at.rowEnd <= 540, `760 x 540: the staged bar and the first device row are in the window (${JSON.stringify(at)})`);
      check(await page.eval(`document.querySelector('.deck-well').offsetParent === null && document.querySelector('#deck-self').textContent.includes('192.168.1.23')`), 'this device in one line instead of the well');
      // The warning: its title, Details and Dismiss; Details shows the rest.
      check(await page.eval(`getComputedStyle(document.querySelector('.help-item p')).display === 'none' && document.querySelector('.help-item b').textContent === 'Incoming connections are blocked'`), 'the warning shows its title');
      await page.eval(`document.querySelector('.help-more').click()`);
      check(await page.eval(`getComputedStyle(document.querySelector('.help-item p')).display !== 'none' && document.querySelector('.help-more').getAttribute('aria-expanded') === 'true'`), 'Details shows the explanation');
      await page.eval(`document.querySelector('.help-more').click()`);
      // The macOS app: the brand shares the title-bar strip (28 px), the modes are below it.
      await page.eval(`document.documentElement.classList.add('shell-mac')`);
      await sleep(200);
      const mac = await page.eval(where);
      check(mac.brand >= 0 && mac.brand < 28 && mac.modes >= 28, `the brand in the title-bar strip, the modes below (${JSON.stringify(mac)})`);
      check(mac.bar < 540 && mac.row + 24 < 540, `in the macOS app too, the staged bar and the first device row start in the window (${JSON.stringify(mac)})`);
      await page.send('Emulation.clearDeviceMetricsOverride', {});
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    // --- the verification code of each transfer, and the devices' fingerprints ------------

    await scenario('outgoing-send-shows-its-code-while-waiting', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      await page.eval(`(() => {
        window.__said = [];
        new MutationObserver(() => { const t = document.querySelector('#live').textContent; if (t) __said.push(t); }).observe(document.querySelector('#live'), { childList: true, characterData: true, subtree: true });
      })()`);
      const row = `document.querySelector('.peer[data-peer-id="${PEER_ID}"]')`;
      const rowStatus = `${row}.querySelector('.status-text').textContent`;
      const deck = `[document.querySelector('#state-word').textContent, document.querySelector('#state-line').textContent].join(' | ')`;
      const mono = (sel) => `getComputedStyle(${sel}).fontFamily.includes('monospace')`;
      // The offer is out; the two devices haven't worked out its code yet.
      const t = snap({ direction: 'out', state: 'waiting', verify_code: '', items: [{ name: 'report.pdf', size: 2048, dir: false, files: 1 }], item_count: 1, file_count: 1, total_bytes: 2048, created_at: iso(), rev: 1 });
      c.pushTransfer(t);
      await page.waitFor(`${rowStatus} === 'Waiting…'`, 3000);
      check((await page.eval(deck)) === 'Ready | Visible as “Test Laptop” to everyone on your network.', `no code yet: the deck doesn't change (${await page.eval(deck)})`);
      check(await page.eval(`document.querySelector('li.act[data-id="${t.id}"] .act-code').hidden`), 'no code in Activity yet');
      check((await page.eval(`${row}.querySelector('.chi-led').dataset.state + '|' + ${row}.querySelector('.status').dataset.tone`)) === 'waiting|amber', 'the row waits: amber light and text');
      // The code is known: the row, the deck and the Activity item show it, and it is announced.
      c.pushTransfer({ ...t, verify_code: '482 913', rev: 2 });
      await page.waitFor(`${rowStatus} === 'Waiting · 482 913'`, 3000).then(
        () => check(true, 'the row says "Waiting · 482 913"'),
        async () => check(false, `the row says "Waiting · 482 913" (${await page.eval(rowStatus)})`),
      );
      check(await page.eval(mono(`${row}.querySelector('.status-text .code')`)), "the row's code is mono");
      check((await page.eval(`${row}.querySelector('.status').title`)) === 'Check that MacBook Pro shows the code 482 913.', 'the row says what to check');
      check((await page.eval(`${row}.querySelector('.peer-btn').getAttribute('aria-label')`)).includes('waiting for an answer, code 482 913'), 'and so does its button, to a screen reader');
      check(
        (await page.eval(deck)) === 'Waiting | Waiting for “MacBook Pro” to accept. Check that its screen shows the code 482 913.',
        `the deck says what to check on the other screen (${await page.eval(deck)})`,
      );
      check(await page.eval(mono(`document.querySelector('#state-line .code')`)), "the deck's code is mono");
      const act = `document.querySelector('li.act[data-id="${t.id}"] .act-code')`;
      check(
        await page.eval(`!${act}.hidden && ${act}.textContent === 'Code 482 913 · Check that MacBook Pro shows the same code.'`),
        `Activity: "Code 482 913" and what to check (${await page.eval(`${act}.textContent`)})`,
      );
      check(await page.eval(mono(`${act}.querySelector('.code')`)), "Activity's code is mono");
      const said = await page.waitFor(`__said.find((s) => s.startsWith('Code ')) ?? ''`, 2000).catch(() => '');
      check(said === 'Code 482 913. Check that MacBook Pro shows the same code.', `announced (${said})`);
      // Receiving turned off meanwhile: the word confirms the switch, the line keeps the code.
      await page.eval(`document.querySelector('#mark-switch').click()`);
      await page.waitFor(`document.querySelector('#state-word').textContent === 'Not receiving'`, 3000);
      check(
        (await page.eval(deck)) === 'Not receiving | Waiting for “MacBook Pro” to accept. Check that its screen shows the code 482 913.' &&
          (await page.eval(`document.querySelector('#mark-switch').dataset.state`)) === 'disconnected',
        `turned off while it waits (${await page.eval(deck)})`,
      );
      await page.eval(`document.querySelector('#mark-switch').click()`);
      await page.waitFor(`document.querySelector('#state-word').textContent === 'Waiting'`, 3000);
      // A second send waits too: each row has its own code, the deck points at Activity.
      const OTHER = 'c3'.repeat(32);
      c.state.peers.push({ ...c.state.peers[0], id: OTHER, short_id: 'C3C3-C3C3', fingerprint: 'C3C3 C3C3 C3C3 C3C3 C3C3', name: 'Office iMac', address: '192.168.1.60:47474' });
      c.push('peers', c.state.peers);
      const u = snap({
        peer: { id: OTHER, name: 'Office iMac', platform: 'macos', kind: 'desktop' },
        direction: 'out',
        state: 'waiting',
        verify_code: '107554',
        items: [{ name: 'slides.key', size: 10, dir: false, files: 1 }],
        item_count: 1,
        created_at: iso(),
        rev: 3,
      });
      c.pushTransfer(u);
      const other = `document.querySelector('.peer[data-peer-id="${OTHER}"] .status-text')?.textContent`;
      await page.waitFor(`${other} === 'Waiting · 107 554'`, 3000).then(
        () => check(true, 'the other row has its own code (written "107 554")'),
        async () => check(false, `the other row has its own code (${await page.eval(other)})`),
      );
      check((await page.eval(rowStatus)) === 'Waiting · 482 913', 'the first row keeps its code');
      check((await page.eval(deck)) === 'Waiting | 2 transfers are waiting to be accepted. Check each code in Activity.', `two at once (${await page.eval(deck)})`);
      // Answered: the codes go; the deck says it sends.
      c.pushTransfer({ ...u, state: 'declined', reason: 'Office iMac declined.', finished_at: iso(), rev: 4 });
      c.pushTransfer({ ...t, verify_code: '482 913', state: 'transferring', done_bytes: 512, rev: 5 });
      await page.waitFor(`${rowStatus} === 'Sending 25%'`, 3000);
      check((await page.eval(deck)) === 'Sending | To MacBook Pro · 25%', `accepted: the deck sends (${await page.eval(deck)})`);
      check(await page.eval(`${act}.hidden && !document.querySelector('.code')`), 'no code shows once it was answered');
      // Another send to the same device waits while that one moves: its code comes first, the bar stays.
      const v = snap({ direction: 'out', state: 'waiting', verify_code: '903 118', items: [{ name: 'more.pdf', size: 10, dir: false, files: 1 }], item_count: 1, created_at: iso(), rev: 6 });
      c.pushTransfer(v);
      await page.waitFor(`${rowStatus} === 'Waiting · 903 118'`, 3000).then(
        () => check(true, 'a second send to a device that is receiving from us shows its code'),
        async () => check(false, `a second send to a device that is receiving from us shows its code (${await page.eval(rowStatus)})`),
      );
      check(await page.eval(`!${row}.querySelector('.pull-bar').hidden && ${row}.querySelector('.chi-led').dataset.state === 'waiting'`), 'the bar of the one that moves stays; the light waits');
      check(
        (await page.eval(deck)) === 'Waiting | Waiting for “MacBook Pro” to accept. Check that its screen shows the code 903 118.' && (await page.eval(`document.querySelector('#mark-switch').dataset.state`)) === 'busy',
        `the deck: the code first, the ring still breathing (${await page.eval(deck)})`,
      );
      c.pushTransfer({ ...v, state: 'cancelled', reason: 'You cancelled.', finished_at: iso(), rev: 7 });
      await page.waitFor(`${rowStatus} === 'Sending 25%'`, 3000);
      // The other side of the same exchange: the request dialog shows that transfer's code, worded as before.
      c.pushTransfer(snap({ state: 'pending', verify_code: '650 281', items: [{ name: 'notes.txt', size: 10, dir: false, files: 1 }], item_count: 1, created_at: iso(), rev: 8 }));
      await page.waitFor(`document.querySelector('#dlg-request').open`);
      const verify = await page.eval(`[...document.querySelectorAll('#dlg-request .verify > span')].map((e) => e.textContent).join(' | ')`);
      check(verify === 'Verification code | 650 281 | Check that it matches the code shown on MacBook Pro.', `the request dialog (${verify})`);
      const errors = page.errors().filter((e) => !/Failed to load resource/.test(e.text));
      check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
    });

    await scenario('request-dialog-starts-on-its-title', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      c.pushTransfer(snap({ state: 'pending', items: [{ name: 'notes.txt', size: 10, dir: false, files: 1 }], item_count: 1, created_at: iso(), rev: 1 }));
      await page.waitFor(`document.querySelector('#dlg-request').open`);
      const focus = `(() => { const e = document.activeElement; return [e?.id || e?.tagName, getComputedStyle(e).outlineStyle].join('|'); })()`;
      check((await page.eval(focus)) === 'req-title|none', `it pops up with the focus on its title, without a ring (${await page.eval(focus)})`);
      const order = [];
      for (let i = 0; i < 3; i++) {
        await pressKey(page, 'Tab');
        order.push(await page.eval(`document.activeElement?.id`));
      }
      check(order.join(',') === 'req-trust,req-decline,req-accept', `Tab goes on to "Always accept", Decline, Accept (${order.join(',')})`);
      await page.eval(`document.querySelector('#req-title').focus()`);
      await pressKey(page, 'Tab', 8);
      check((await page.eval(`document.activeElement?.id`)) === 'req-later', 'Shift+Tab reaches "Decide later"');
      await pressKey(page, 'Escape');
      await page.waitFor(`!document.querySelector('#dlg-request').open`, 2000);
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('fingerprints-in-the-device-menu-and-about', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      check(!(await page.eval(`document.body.innerText.includes('Verification code')`)), 'no verification code shows for a device');
      const btn = `document.querySelector('.peer[data-peer-id="${PEER_ID}"] .peer-btn')`;
      await page.eval(`${btn}.click()`);
      await page.waitFor(`!!document.querySelector('.popover')`, 2000);
      const details = await page.eval(`[...document.querySelectorAll('.popover .menu-details dt')].map((dt) => dt.textContent + '=' + dt.nextElementSibling.textContent).join('|')`);
      check(details.includes('Device ID=B2B2-B2B2|Fingerprint=B2B2 B2B2 B2B2 B2B2 B2B2|Version=1.0.0') && !/Verification/.test(details), `the menu's details: the fingerprint, no code (${details})`);
      const fp = `[...document.querySelectorAll('.popover .menu-details dt')].find((dt) => dt.textContent === 'Fingerprint').nextElementSibling`;
      check(
        (await page.eval(`${fp}.title`)) === 'Check that MacBook Pro shows this fingerprint under Settings → About.' && (await page.eval(`getComputedStyle(${fp}).fontFamily.includes('monospace')`)),
        'in mono, with what to check',
      );
      const fpLines = await page.eval(`(() => { const r = document.createRange(); r.selectNodeContents(${fp}); return r.getClientRects().length; })()`);
      check(fpLines === 1, `the 80-bit fingerprint fits on one line (${fpLines} lines)`);
      // The short ID shows; the full 64-hex ID is its tooltip, as in Settings → About.
      const idTitle = await page.eval(`[...document.querySelectorAll('.popover .menu-details dt')].find((dt) => dt.textContent === 'Device ID').nextElementSibling.title`);
      check(idTitle === PEER_ID, `the Device ID row's tooltip is the full device ID (${idTitle})`);
      // Trusted from the menu (no transfer, so no code): the fingerprint is what to check.
      await page.eval(`[...document.querySelectorAll('.popover .menu-item')].find((b) => b.textContent === 'Trust this device').click()`);
      const toast = await page.waitFor(`window.__toasts.find((t) => t.includes('now trusted')) ?? ''`, 3000).catch(() => '');
      check(toast === 'MacBook Pro is now trusted. Check that it shows the fingerprint B2B2 B2B2 B2B2 B2B2 B2B2 under Settings → About.', `the toast says how to check it (${toast})`);
      check(c.count('POST', `/api/local/devices/${PEER_ID}/trust`) === 1, 'the core was told');
      // This device's own fingerprint: Settings → About.
      await page.eval(`document.querySelector('#mode-settings').click()`);
      const about = await page.eval(`[...document.querySelectorAll('#set-h-about ~ .kv dt')].map((dt) => dt.textContent + '=' + dt.nextElementSibling.textContent).join('|')`);
      check(about.includes('Device ID=A1A1-A1A1|Fingerprint=A1A1 A1A1 A1A1 A1A1 A1A1|'), `About shows this device's fingerprint (${about})`);
      check(await page.eval(`getComputedStyle(document.querySelector('#about-fp')).fontFamily.includes('monospace')`), 'in mono');
      // A new name or key comes with the "self" event.
      c.state.self = { ...c.state.self, fingerprint: 'A1A1 A1A1 A1A1 A1A1 A1A2' };
      c.push('self', c.state.self);
      await page.waitFor(`document.querySelector('#about-fp').textContent === 'A1A1 A1A1 A1A1 A1A1 A1A2'`, 3000).then(
        () => check(true, 'About follows the "self" event'),
        () => check(false, 'About follows the "self" event'),
      );
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('share-dialog-shows-each-builds-sha256', async (ctx) => {
      const { check } = ctx;
      const sum = (s) => crypto.createHash('sha256').update(s).digest('hex');
      const lines = (h) => [h.slice(0, 32), h.slice(32)].map((l) => l.match(/.{4}/g).join(' '));
      const lin = sum('linux build');
      const win = sum('windows build');
      const c = await ctx.core((core) => {
        core.state.share = {
          enabled: true,
          urls: ['http://192.168.1.23:47476/'],
          expires_at: iso(Date.now() + 1800e3),
          files: [
            { name: 'ChimeraLink-Windows-x64.exe', label: 'Windows (64-bit, untested)', size: 16, sha256: win },
            { name: 'chimeralink-linux-x64', label: 'Linux (x86-64)', size: 15, sha256: lin },
            { name: 'ChimeraLink-macOS.zip', label: 'macOS', size: 20 }, // from a core that sends no SHA-256: nothing to compare
          ],
        };
      });
      const page = await openConnected(ctx, c, { init: CLIPBOARD_STUB });
      await page.eval(`document.querySelector('#mode-settings').click()`);
      await page.eval(`document.querySelector('#set-share').click()`);
      await page.waitFor(`document.querySelector('#dlg-share').open && !document.querySelector('#share-on').hidden`, 3000);
      const items = await page.eval(
        `[...document.querySelectorAll('#share-files li')].map((li) => [li.querySelector('.file-name').textContent, [...li.querySelectorAll('.sum-value span')].map((s) => s.textContent).join(' / '), li.querySelector('button')?.getAttribute('aria-label') ?? '-'].join(' : '))`,
      );
      check(items[0] === `Linux (x86-64) · 15 B : ${lines(lin).join(' / ')} : Copy the SHA-256 of Linux (x86-64)`, `Linux first, with its SHA-256 in two lines and Copy (${items[0]})`);
      check(items[1] === 'macOS · 20 B :  : -', `a build without a SHA-256 shows none (${items[1]})`);
      check(items[2] === `Windows (64-bit, untested) · 16 B : ${lines(win).join(' / ')} : Copy the SHA-256 of Windows (64-bit, untested)`, `Windows (${items[2]})`);
      const look = await page.eval(`(() => { const v = getComputedStyle(document.querySelector('#share-files .sum-value')); return [v.fontFamily.includes('monospace'), v.fontSize].join('|'); })()`);
      check(look === 'true|12px', `mono and small (${look})`);
      check(
        (await page.eval(`document.querySelector('#share-sums-note').hidden ? '' : document.querySelector('#share-sums-note').textContent`)) ===
          'The download page shows the same SHA-256 values. To check a download on the other computer, compare its value with the one here.',
        'it says what the values are for',
      );
      await page.eval(`document.querySelector('#share-files li button').click()`);
      await page.waitFor(`window.__copied !== undefined`, 2000);
      check((await page.eval(`window.__copied`)) === lin, 'Copy copies the whole value, without spaces');
      check((await page.eval(Q.toasts)).includes('Copied to clipboard.'), 'and says so');
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    // --- Chimera polish: one palette, metrics, placement -----------------------------------

    await scenario('chimera-palette-and-details', async (ctx) => {
      const { check } = ctx;
      const folder = snap({
        items: [
          { name: 'Screenshots', size: 48, dir: true, files: 24 },
          { name: 'notes.txt', size: 4, dir: false, files: 1 },
        ],
        item_count: 2,
        rev: 1,
      });
      const c = await ctx.core((core) => {
        core.state.transfers = [folder];
        core.state.staged = { items: [{ name: 'Quarterly Report.pdf', size: 2400000, dir: false, files: 1 }], file_count: 1, total_bytes: 2400000 };
      });
      const page = await openConnected(ctx, c);
      const css = (sel, prop) => `getComputedStyle(document.querySelector(${JSON.stringify(sel)})).getPropertyValue(${JSON.stringify(prop)}).trim()`;
      const root = (name) => `getComputedStyle(document.documentElement).getPropertyValue('${name}').trim()`;
      // One palette: the icon pack's status colours are Chimera's ice, amber and brick.
      const palette = await page.eval(`[${['--chi-accent', '--ice', '--chi-ok', '--ice', '--chi-warn', '--amber', '--chi-err', '--brick'].map(root).join(', ')}].join(' ')`);
      const [acc, ice, ok, ice2, warn, amber, err, brick] = palette.split(' ');
      check(acc === ice && ok === ice2 && warn === amber && err === brick, `status colours = ice, amber, brick (${palette})`);
      // A finished send flashes "Sent" in ice, not green.
      const out = snap({ direction: 'out', state: 'transferring', total_bytes: 10, done_bytes: 5, items: [{ name: 'a.txt', size: 10, dir: false, files: 1 }], item_count: 1, rev: 2 });
      c.pushTransfer(out);
      c.pushTransfer({ ...out, state: 'done', done_bytes: 10, finished_at: iso(), rev: 3 });
      const status = `document.querySelector('.peer[data-peer-id="${PEER_ID}"] .status')`;
      await page.waitFor(`${status}.querySelector('.status-text').textContent === 'Sent'`, 3000);
      check((await page.eval(`getComputedStyle(${status}).color`)) === 'rgb(147, 212, 238)', `"Sent" in ice (${await page.eval(`getComputedStyle(${status}).color`)})`);
      check((await page.eval(`getComputedStyle(document.querySelector('.peer[data-peer-id="${PEER_ID}"] .chi-led')).backgroundColor`)) === 'rgb(147, 212, 238)', 'its light in ice');
      // The ready-to-send hint is guidance, in pewter.
      check((await page.eval(css('#staged-hint', 'color'))) === 'rgb(143, 150, 157)', `"Choose a device." in pewter (${await page.eval(css('#staged-hint', 'color'))})`);
      // Activity: several items with a folder among them show the folder icon.
      check((await page.eval(`document.querySelector('li.act[data-id="${folder.id}"] .act-icon use').getAttribute('href')`)) === '#chi-folder', 'a folder and a file: the folder icon');
      // The copied note is a status: the 8-bit success icon, not the plain check.
      check((await page.eval(`document.querySelector('#txt-copied use').getAttribute('href')`)) === '#chi-success', '"Copied to clipboard" uses chi-success');
      // Line breaks: balanced titles, pretty paragraphs.
      const wrap = (sel) => page.eval(`(() => { const s = getComputedStyle(document.querySelector(${JSON.stringify(sel)})); return s.getPropertyValue('text-wrap-style') || s.getPropertyValue('text-wrap'); })()`);
      check((await wrap('.dialog-title')) === 'balance' && (await wrap('.setup-title')) === 'balance' && (await wrap('#notice-title')) === 'balance', 'titles wrap balanced');
      check((await wrap('#state-line')) === 'pretty' && (await wrap('.fine')) === 'pretty' && (await wrap('.dialog-text')) === 'pretty', 'lines and fine print wrap pretty');
      // Settings: no page heading on screen (the mode button says it), still there for screen readers.
      await page.eval(`document.querySelector('#mode-settings').click()`);
      const heading = await page.eval(`(() => { const h = document.querySelector('#settings-title'); const r = h.getBoundingClientRect(); return [h.textContent, r.width <= 1 && r.height <= 1, document.querySelector('#view-settings').getAttribute('aria-labelledby')].join('|'); })()`);
      check(heading === 'Settings|true|settings-title', `the Settings heading is visually hidden (${heading})`);
      const ax = await page.send('Accessibility.getFullAXTree', {});
      check(ax.nodes.some((n) => !n.ignored && n.role?.value === 'heading' && n.name?.value === 'Settings'), 'and read out as a heading');
      // Diagnostics: paths, addresses and ports in mono, like About.
      await page.eval(`(() => { const d = document.querySelector('#set-diag'); d.open = true; d.dispatchEvent(new Event('toggle')); })()`);
      await page.waitFor(`document.querySelector('#diag-body').textContent.includes('Settings folder')`, 3000);
      const monoDiag = await page.eval(`[...document.querySelectorAll('#diag-body dt')].filter((dt) => ['Device port', 'Discovery port', 'Settings folder', 'Log file'].includes(dt.textContent)).map((dt) => dt.textContent + ':' + getComputedStyle(dt.nextElementSibling).fontFamily.includes('monospace')).join(',')`);
      check(monoDiag === 'Device port:true,Discovery port:true,Settings folder:true,Log file:true', `diagnostics values in mono (${monoDiag})`);
      const counts = await page.eval(`getComputedStyle([...document.querySelectorAll('#diag-body dt')].find((dt) => dt.textContent === 'Announcements sent').nextElementSibling).fontFamily.includes('monospace')`);
      check(!counts, 'counts stay in Archivo');
      // Toasts: Chimera's metrics; errors with the brick border.
      await page.eval(`(() => { const i = document.querySelector('#set-name'); i.value = 'Desk'; i.dispatchEvent(new Event('input', { bubbles: true })); document.querySelector('#set-name-form').requestSubmit(); })()`);
      await page.waitFor(`!!document.querySelector('.toast')`, 3000);
      check((await page.eval(css('.toast', 'padding'))) === '10px 10px 10px 16px', `toast padding (${await page.eval(css('.toast', 'padding'))})`);
      await page.eval(`(() => { const i = document.querySelector('#set-name'); i.value = ''; document.querySelector('#set-name-form').requestSubmit(); })()`);
      await page.waitFor(`!!document.querySelector('.toast.bad')`, 3000);
      check((await page.eval(css('.toast.bad', 'border-top-color'))) === 'rgba(220, 116, 98, 0.6)', 'an error toast has the brick border');
      // Dialogs: Chimera's 30/32 padding, never closer than 24 px to the window's edges.
      await page.eval(`document.querySelector('#set-share').click()`);
      await page.waitFor(`document.querySelector('#dlg-share').open`, 3000);
      check((await page.eval(css('#dlg-share', 'padding'))) === '30px 32px', `dialog padding (${await page.eval(css('#dlg-share', 'padding'))})`);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 760, height: 540, deviceScaleFactor: 1, mobile: false });
      await sleep(300);
      const box = `(() => { const r = document.querySelector('#dlg-share').getBoundingClientRect(); return { top: Math.round(r.top), bottom: Math.round(innerHeight - r.bottom) }; })()`;
      const plain = await page.eval(box);
      check(plain.top >= 24 && plain.bottom >= 24, `760 x 540: 24 px or more from the edges (${JSON.stringify(plain)})`);
      await page.eval(`document.documentElement.classList.add('shell-mac')`);
      await sleep(200);
      const mac = await page.eval(box);
      check(mac.top >= 36 && mac.bottom >= 24, `in the macOS app, clear of the title-bar strip (${JSON.stringify(mac)})`);
      // The macOS app at its minimum size: the brand clear of the window buttons.
      await page.eval(`document.querySelector('#dlg-share').close()`);
      const brand = await page.eval(`Math.round(document.querySelector('.brand-mark').getBoundingClientRect().left)`);
      check(brand >= 78, `the brand starts right of the window buttons (${brand})`);
      await page.eval(`document.documentElement.classList.remove('shell-mac')`);
      await page.send('Emulation.clearDeviceMetricsOverride', {});
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('device-menu-stays-below-the-header', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        const base = core.state.peers[0];
        core.state.peers = Array.from({ length: 9 }, (_, i) => ({
          ...base,
          id: `${(0xd0 + i).toString(16)}`.repeat(32),
          short_id: `D${i}D${i}-D${i}D${i}`,
          fingerprint: `D${i}D${i} D${i}D${i} D${i}D${i} D${i}D${i} D${i}D${i}`,
          name: `Device ${i + 1}`,
          address: `192.168.1.${70 + i}:47474`,
        }));
      });
      const page = await openConnected(ctx, c);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 760, height: 540, deviceScaleFactor: 1, mobile: false });
      await sleep(300);
      const place = async (at, shell) => {
        await page.eval(`document.documentElement.classList.toggle('shell-mac', ${shell})`);
        await sleep(150);
        // Scroll the fifth row's button to y = at, then open its menu.
        await page.eval(`(() => { const b = document.querySelectorAll('.peer .peer-btn')[4]; window.scrollBy(0, b.getBoundingClientRect().top - ${at}); })()`);
        await sleep(150);
        await page.eval(`document.querySelectorAll('.peer .peer-btn')[4].click()`);
        await page.waitFor(`!!document.querySelector('.popover')`, 2000);
        const r = await page.eval(`(() => {
          const m = document.querySelector('.popover').getBoundingClientRect();
          const bar = document.querySelector('#topbar').getBoundingClientRect();
          const b = document.querySelectorAll('.peer .peer-btn')[4].getBoundingClientRect();
          return { top: Math.round(m.top), bottom: Math.round(m.bottom), bar: Math.round(bar.bottom), button: Math.round(b.top), vh: innerHeight };
        })()`);
        await pressKey(page, 'Escape');
        return r;
      };
      // Room above the button, but only by covering the header: it goes elsewhere instead.
      const low = await place(360, false);
      check(low.top >= low.bar + 8 && low.bottom <= low.vh - 12, `never over the header bar (${JSON.stringify(low)})`);
      const mac = await place(360, true);
      check(mac.top >= Math.max(36, mac.bar + 8) && mac.bottom <= mac.vh - 12, `in the macOS app, below its header and the title-bar strip (${JSON.stringify(mac)})`);
      // No room at all (a short browser window): it stays below the header and scrolls inside.
      await page.eval(`document.documentElement.classList.remove('shell-mac')`);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 760, height: 330, deviceScaleFactor: 1, mobile: false });
      await sleep(300);
      const tight = await place(200, false);
      check(tight.top >= tight.bar + 8 && tight.bottom <= tight.vh - 12, `a short window: it fits between the header and the bottom (${JSON.stringify(tight)})`);
      await page.eval(`document.querySelectorAll('.peer .peer-btn')[4].click()`);
      await page.waitFor(`!!document.querySelector('.popover')`, 2000);
      check(await page.eval(`(() => { const m = document.querySelector('.popover'); return m.scrollHeight > m.clientHeight && getComputedStyle(m).overflowY === 'auto'; })()`), 'and scrolls inside');
      await pressKey(page, 'Escape');
      await page.send('Emulation.clearDeviceMetricsOverride', {});
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    await scenario('add-by-ip-field-is-short', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.state.peers = [];
      });
      const page = await openConnected(ctx, c);
      await page.waitFor(`!document.querySelector('#empty-help').hidden`, 9000);
      const w = await page.eval(`(() => { const f = document.querySelector('#add-ip-input').getBoundingClientRect(); const box = document.querySelector('#stage-empty').getBoundingClientRect(); const add = document.querySelector('#add-ip-form button').getBoundingClientRect(); return { field: Math.round(f.width), box: Math.round(box.width), beside: Math.abs(add.top - f.top) < 8 && add.left > f.right }; })()`);
      check(w.field <= 280 && w.field >= 200 && w.beside, `the address field is about 280 px with Add beside it (${JSON.stringify(w)})`);
      await page.eval(`document.querySelector('#add-addr-btn').click()`);
      const nearby = await page.eval(`Math.round(document.querySelector('#add-addr-input').getBoundingClientRect().width)`);
      check(nearby <= 360, `"Add by address" too (${nearby})`);
      check(page.errors().length === 0, `no console errors (${JSON.stringify(page.errors())})`);
    });

    // --- the Render view (docs/SPEC.md §9.9) ---------------------------------------------

    await scenario('render-view', async (ctx) => {
      const { check } = ctx;
      const HELPER = 'b7'.repeat(32);
      const job = {
        id: 'd4'.repeat(16), file: 'orbit.blend', path: '/home/you/shots/orbit.blend', frames: '1-24', state: 'rendering',
        frames_total: 24, frames_rendered: 6, frames_saved: 5, bytes_total: 1000, out_dir: '/home/you/Downloads/orbit frames',
        engine: 'CYCLES', notes: ['Linux PC: The OptiX denoiser isn’t available here.'], started_at: iso(Date.now() - 60000), rev: 4,
        lanes: [
          { id: 'a1'.repeat(32), name: 'Test Laptop', here: true, state: 'rendering', blender: '5.2.2', device: 'GPU with Metal', frames_saved: 2, frames_rendered: 2, current_frame: 7, frame_progress: 0.5, saved: '1-2', chunk: '7-8' },
          { id: HELPER, name: 'Linux PC', state: 'rendering', blender: '5.2.5', device: 'RTX with OptiX', frames_saved: 3, frames_rendered: 4, saved: '3-5', chunk: '6' },
        ],
      };
      const c = await ctx.core((core) => {
        core.state.env.blender = true;
        core.state.env.native_pick = true; // the core's picker answers (Linux: zenity)
        core.state.renders = [job];
        core.renderCandidates = [
          { id: 'a1'.repeat(32), name: 'Test Laptop', self: true, enabled: true, blenders: [{ version: '5.2.2' }], devices: ['GPU with Metal'], busy: false },
          { id: HELPER, name: 'Linux PC', self: false, enabled: true, blenders: [{ version: '5.2.5' }], devices: ['RTX with OptiX'], busy: false },
          { id: 'c3'.repeat(32), name: 'Office iMac', self: false, enabled: false, reason: 'Office iMac doesn’t render for other devices.', blenders: [], devices: [], busy: false },
        ];
        core.renderScene = { file: 'shot.blend', path: '/home/you/shots/shot.blend', version: '5.2', scene: 'Scene', frame_start: 1, frame_end: 48, frame_step: 2, engine: 'CYCLES', format: 'PNG', resolution_x: 1920, resolution_y: 1080, fps: 24, unpacked: ['/home/you/cache/a.vdb'], blender: '5.2.2' };
        core.pickPaths = ['/home/you/shots/shot.blend'];
      });
      const page = await openConnected(ctx, c);
      check(!(await page.eval(`document.querySelector('#mode-render').hidden`)), 'a computer with Blender has a Render view');
      await page.eval(`document.querySelector('#mode-render').click()`);
      check(!(await page.eval(`document.querySelector('#view-render').hidden`)), 'it shows');
      await page.waitFor(`document.querySelectorAll('#rj-list li.rj').length === 1`);
      check((await page.eval(`document.querySelector('li.rj .act-title').textContent`)) === 'orbit.blend', 'the render is listed');
      check((await page.eval(`document.querySelectorAll('li.rj .rj-lane').length`)) === 2, 'with a row per computer');
      const dots = async () => page.eval(`[...document.querySelectorAll('li.rj .rj-dot')].map((d) => d.className.replace('rj-dot', '').trim() || '-').join(' ')`);
      check((await dots()).split(' ').length === 24, 'and a dot per frame');
      check((await dots()).startsWith('saved saved saved saved saved given given given -'), `saved frames lit, the frames given amber (${await dots()})`);
      check((await page.eval(`document.querySelector('li.rj .rj-notes').textContent`)).includes('OptiX denoiser'), 'with its notes');
      // A newer view moves it on; an older one is ignored.
      c.push('render', { ...job, frames_saved: 8, rev: 6, lanes: [{ ...job.lanes[0], saved: '1-2,7-8', chunk: '' }, job.lanes[1]] });
      c.push('render', { ...job, frames_saved: 1, rev: 5 });
      await page.waitFor(`document.querySelector('li.rj .rj-state').textContent.includes('8 of 24')`, 3000).then(
        () => check(true, 'a newer view of the render moves it on (an older one is ignored)'),
        () => check(false, 'a newer view of the render moves it on (an older one is ignored)'),
      );
      // A new render: choose the file, read its scene, tick computers, start.
      await page.waitFor(`document.querySelectorAll('#rn-pcs li').length === 3`);
      check((await page.eval(`document.querySelector('#rn-pcs li.off .item-sub').textContent`)).includes('doesn’t render'), 'a computer that can’t render says why');
      check(await page.eval(`document.querySelector('#rn-pcs li.off input').disabled`), 'and can’t be ticked');
      await page.eval(`document.querySelector('#rn-choose').click()`);
      await page.waitFor(`document.querySelector('#rn-frames').value === '1-48x2'`);
      check((await page.eval(`document.querySelector('#rn-file').textContent`)) === '/home/you/shots/shot.blend', 'the file chosen shows');
      check((await page.eval(`document.querySelector('#rn-scene').textContent`)).includes('1920×1080'), 'with its scene');
      check(!(await page.eval(`document.querySelector('#rn-unpacked').hidden`)), 'and the files it won’t take along');
      check((await page.eval(`document.querySelector('#rn-out').textContent`)) === '/home/you/Downloads/shot frames', 'frames go to the download folder by default');
      await page.eval(`document.querySelector('#rn-format').value = 'exr'`);
      await page.eval(`document.querySelector('#rn-start').click()`);
      await page.waitFor(`document.querySelector('#rn-start').textContent === 'Render'`);
      const sent = c.renderBodies?.[0] ?? {};
      check(
        sent.path === '/home/you/shots/shot.blend' && sent.here === true && sent.peer_ids?.length === 1 && sent.peer_ids[0] === HELPER && sent.frames === '1-48x2' && sent.format === 'exr',
        `the render request (${JSON.stringify(sent)})`,
      );
      // Cancel.
      await page.eval(`document.querySelector('li.rj .rj-cancel').click()`);
      const cancelAsked = () => c.requests.some((r) => r.method === 'POST' && r.path === `/api/local/render/${job.id}/cancel`);
      for (let i = 0; i < 60 && !cancelAsked(); i++) await sleep(50);
      check(cancelAsked(), 'Cancel asks ChimeraLink to stop the render');
      c.push('render', { ...job, state: 'cancelled', frames_saved: 8, rev: 9, lanes: job.lanes.map((l) => ({ ...l, state: 'failed', reason: '' })) });
      await page.waitFor(`document.querySelector('li.rj .rj-lane[data-state="stopped"]')`, 3000).catch(() => {});
      const laneTexts = await page.eval(`[...document.querySelectorAll('li.rj .rj-lane')].map((li) => li.dataset.state + ': ' + li.querySelector('.rj-lane-sub').textContent)`);
      check(
        laneTexts.length === 2 && laneTexts.every((t) => t.startsWith('stopped: ') && !t.includes('Stopped.')),
        `after a cancel the computers show their frames, not a failure (${JSON.stringify(laneTexts)})`,
      );
      // The Blender add-on: saved in the download folder, with how to install it.
      await page.eval(`document.querySelector('#rn-addon').click()`);
      await page.waitFor(`!document.querySelector('#rn-addon-note').hidden`, 3000).catch(() => {});
      const addonNote = await page.eval(`document.querySelector('#rn-addon-note').textContent`);
      check(
        addonNote.startsWith('Saved chimeralink-blender.zip in /home/you/Downloads. To install it, drag it onto Blender’s window'),
        `Get the Blender add-on says where it went (${addonNote})`,
      );
      // Files dragged over the Render view don't send the window to Devices.
      await page.eval(`(() => {
        const dt = new DataTransfer();
        dt.items.add(new File(['x'], 'shot.blend'));
        document.querySelector('#view-render').dispatchEvent(new DragEvent('dragover', { dataTransfer: dt, bubbles: true, cancelable: true }));
      })()`);
      check(!(await page.eval(`document.querySelector('#view-render').hidden`)), 'a file dragged over the Render view stays there');
      check((await page.eval(`document.querySelector('#drop-label-text').textContent`)) === 'Drop a .blend file to render it', 'and says what a drop does');
      await page.eval(`window.dispatchEvent(new DragEvent('dragend'))`);
    });

    await scenario('render-view-hidden-without-blender', async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core();
      const page = await openConnected(ctx, c);
      check(await page.eval(`document.querySelector('#mode-render').hidden`), 'no Render view without Blender, renders or rendering on');
      c.state.settings = { ...c.state.settings, render_enabled: true };
      c.push('settings', c.state.settings);
      await page.waitFor(`!document.querySelector('#mode-render').hidden`, 3000).then(
        () => check(true, 'turning rendering on shows it'),
        () => check(false, 'turning rendering on shows it'),
      );
    });

    // --- demo pages ----------------------------------------------------------------------

    for (const flavour of ['demo', 'demo-linux', 'demo-windows', 'demo-empty', 'demo-firstrun', 'demo-firstrun-linux', 'demo-firstrun-windows']) {
      await scenario(`demo:${flavour}`, async (ctx) => {
        const { check } = ctx;
        const c = await ctx.core();
        const page = await ctx.open(`${c.base}/#${flavour}`);
        await page.waitFor(`document.querySelector('#stage').dataset.mode !== 'loading'`);
        await sleep(1200);
        if (flavour.startsWith('demo-firstrun')) {
          await page.waitFor(`document.querySelector('#dlg-welcome').open`);
          await page.eval(`document.querySelector('#welcome-submit').click()`);
          if (flavour === 'demo-firstrun') {
            await page.waitFor(`!document.querySelector('#dlg-welcome').open`, 3000);
            check((await page.eval(Q.toasts)).some((t) => /all set/.test(t)), 'setup finished');
          } else {
            await page.waitFor(`!document.querySelector('#welcome-finishing').hidden`, 3000);
            await sleep(1200);
            check(await page.eval(`document.querySelector('#dlg-welcome').open`), 'waits for the relaunched (new) process');
            check(!(await page.eval(Q.toasts)).some((t) => /ready/.test(t)), 'not ready before the relaunch');
            await page.waitFor(`!document.querySelector('#dlg-welcome').open`, 10000);
            check((await page.eval(Q.toasts)).some((t) => /ChimeraLink is ready/.test(t)), 'ready after the relaunch');
          }
        } else if (flavour === 'demo-empty') {
          // Nothing nearby, nothing sent: the searching box, then its help.
          check((await page.eval(`document.querySelector('#stage').dataset.mode`)) === 'empty', 'nothing nearby');
          check((await page.eval(`document.querySelector('#stage-caption').textContent`)) === 'Looking for other computers running ChimeraLink…', 'searching');
          check(await page.eval(`document.querySelector('#staged-bar').hidden && !document.querySelector('#dlg-request').open && !document.querySelector('#activity-empty').hidden`), 'nothing staged, asked or sent');
          await page.waitFor(`!document.querySelector('#empty-help').hidden`, 9000).then(
            () => check(true, 'the help shows after a while'),
            () => check(false, 'the help shows after a while'),
          );
        } else {
          await page.waitFor(`document.querySelector('#dlg-request').open`);
          await page.eval(`document.querySelector('#req-accept').click()`);
          await page.waitFor(`!document.querySelector('#dlg-request').open`, 3000);
          await sleep(1500);
          const title = await page.eval(`[...document.querySelectorAll('li.act .act-title')].map((e) => e.textContent).find((t) => t.startsWith('IMG_4101')) ?? ''`);
          check(title === 'IMG_4101.HEIC and 63 more', `the 64-photo transfer is titled with item_count (${title})`);
          const actions = await page.eval(
            `[...document.querySelectorAll('li.act')].filter((li) => li.querySelector('.act-title')?.textContent.startsWith('IMG_4101')).flatMap((li) => [...li.querySelectorAll('.act-actions button span')].map((s) => s.textContent)).join(',')`,
          );
          check(actions && !actions.includes('Open'), `no Open for it (${actions})`);
          check(await page.eval(`[...document.querySelectorAll('li.act')].some((li) => li.dataset.state === 'transferring' && li.dataset.dir === 'in')`), 'the accepted request is receiving');
          // A file dropped on a device is a browser send (it takes one of the shared send slots).
          await page.eval(`(() => {
            const dt = new DataTransfer();
            dt.items.add(new File(['dropped in the demo'], 'dropped-in-demo.txt'));
            const tile = [...document.querySelectorAll('.peer')].find((p) => !p.classList.contains('off'));
            tile.querySelector('.peer-btn').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
          })()`);
          await page.waitFor(`[...document.querySelectorAll('li.act[data-dir="out"] .act-title')].some((e) => e.textContent === 'dropped-in-demo.txt')`, 5000).then(
            () => check(true, 'a file dropped on a device is sent'),
            () => check(false, 'a file dropped on a device is sent'),
          );
          if (flavour === 'demo') {
            // A send to a device that asks its user: the row and the deck show the transfer's code.
            await page.eval(`(() => {
              const dt = new DataTransfer();
              dt.items.add(new File(['for the air'], 'for-the-air.txt'));
              const row = [...document.querySelectorAll('.peer')].find((p) => p.querySelector('.name').textContent === 'MacBook Air');
              row.dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
            })()`);
            const airStatus = `[...document.querySelectorAll('.peer')].find((p) => p.querySelector('.name').textContent === 'MacBook Air').querySelector('.status-text').textContent`;
            const coded = await page.waitFor(`/^Waiting · \\d{3} \\d{3}$/.test(${airStatus}) ? ${airStatus} : ''`, 4000).catch(() => '');
            check(coded !== '', `a send to the MacBook Air waits with its code (${coded || (await page.eval(airStatus))})`);
            const line = await page.eval(`document.querySelector('#state-line').textContent`);
            check(coded && line === `Waiting for “MacBook Air” to accept. Check that its screen shows the code ${coded.slice(10)}.`, `the deck shows it (${line})`);
            // The device menu and About show fingerprints, no code (the staged items go first:
            // with items ready, a row's button sends them).
            await page.eval(`document.querySelector('#staged-clear').click()`);
            await page.waitFor(`document.querySelector('#staged-bar').hidden`, 3000);
            await page.eval(`[...document.querySelectorAll('.peer')].find((p) => p.querySelector('.name').textContent === 'MacBook Air').querySelector('.peer-btn').click()`);
            const fp = await page.waitFor(`[...document.querySelectorAll('.popover .menu-details dt')].find((dt) => dt.textContent === 'Fingerprint')?.nextElementSibling.textContent ?? ''`, 2000).catch(() => '');
            check(fp === '5D17 E2A8 5D17 E2A8 5D17' && !(await page.eval(`document.querySelector('.popover').textContent.includes('Verification')`)), `the menu shows the device's fingerprint (${fp})`);
            await pressKey(page, 'Escape');
            // Diagnostics: ports are numbers to type, not amounts.
            await page.eval(`window.chimeralinkUI.openSettings()`);
            check((await page.eval(`document.querySelector('#about-fp').textContent`)) === '4F2A 9C1B 4F2A 9C1B 4F2A', "About shows this device's fingerprint");
            const diag = await page.waitFor(`document.querySelector('#diag-body').textContent.includes('Device port') ? document.querySelector('#diag-body').textContent : ''`, 4000).catch(() => '');
            check(diag.includes('TCP 47474') && diag.includes('UDP 47474') && diag.includes('TCP 47475') && !/47,47/.test(diag), 'the diagnostics show the ports as plain numbers');
            check(await page.eval(`!document.querySelector('#set-quit').hidden && document.querySelector('#set-service-note').hidden`), 'a Mac: Quit ChimeraLink, no service note');
          }
          if (flavour === 'demo-linux') {
            // The window of the Linux background service: how to stop it, instead of Quit.
            await page.eval(`window.chimeralinkUI.openSettings()`);
            await sleep(200);
            check(await page.eval(`document.querySelector('#set-quit').hidden && !document.querySelector('#set-service-note').hidden`), 'the service note instead of Quit');
          }
        }
        const errors = page.errors();
        check(errors.length === 0, `no console errors (${JSON.stringify(errors)})`);
      });
    }

    await Promise.all(longRuns);
  } finally {
    await browser.close();
    fs.rmSync(fixtures, { recursive: true, force: true });
  }
  const failed = results.filter((r) => !r.ok);
  console.log(`\n${results.length - failed.length}/${results.length} scenarios passed (static files: ${STATIC_DIR})`);
  process.exit(failed.length ? 1 : 0);
}

/** A relaunch that never comes back keeps the sheet and, after 60 s, says what to do. */
function scenarioRelaunchNeverComesBack() {
  return scenario(
    'first-run-relaunch-that-fails-shows-the-hint',
    async (ctx) => {
      const { check } = ctx;
      const c = await ctx.core((core) => {
        core.relaunch = 'never';
        core.state.env = { ...core.state.env, first_run: true, can_self_install: true, installed: false, shell: 'browser', service: false };
      });
      const page = await openConnected(ctx, c);
      await page.waitFor(`document.querySelector('#dlg-welcome').open`);
      await page.eval(`document.querySelector('#welcome-submit').click()`);
      await sleep(62000);
      check(await page.eval(`document.querySelector('#dlg-welcome').open`), 'the sheet is still open');
      const note = await page.eval(`document.querySelector('#welcome-finishing').hidden ? '' : document.querySelector('#welcome-finishing-note').textContent`);
      check(/taking longer than expected/.test(note) && /app menu/.test(note), `the hint shows (${note})`);
    },
    { long: true },
  );
}
