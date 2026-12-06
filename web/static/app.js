// ChimeraLink web UI — plain ES module, no build step, no external resources.
//
// The page mirrors the core's state (docs/SPEC.md §4): the SSE stream delivers a
// full "hello" snapshot, then incremental events. User actions call the local API
// with the X-ChimeraLink-Token header. Inside the macOS shell the native bridge
// (§5.1) provides pickers, dropped file paths and launch-at-login.
//
// Windows opened by another program (desktop companion, launcher, browser mode)
// get "#code=<single-use code>" instead of the token, so the token never appears
// on a command line: the page trades the code for the token (POST
// /api/local/redeem) and keeps it in sessionStorage. In a browser, only the newest
// ChimeraLink window stays: the windows talk over a BroadcastChannel and older ones go
// idle and close themselves.
//
// The token goes only to a core that proved it knows it (GET /api/local/proof): first
// thing after the page gets the token, and again after every disconnect, because
// another program could take ChimeraLink's address while ChimeraLink restarts. A browser
// window that finds something else there, or that quit ChimeraLink, swaps its page for a
// standalone blob: copy of its notice, so a reload can't load that program's page.
//
// Security: device names, file names, text and reasons come from other computers
// and are untrusted. They are only ever rendered with textContent / attributes —
// this file never assigns innerHTML.

import {
  ApiError,
  FLASH_MS,
  LANE_COLOURS,
  MAX_FILES,
  MAX_PATH_DEPTH,
  MAX_TEXT_BYTES,
  MAX_WINDOW_MANIFEST_BYTES,
  addChild,
  cleanLabel,
  countEntries,
  countLabel,
  dirNode,
  dotDepth,
  dotsPath,
  dotTurn,
  fileNode,
  flattenRoots,
  formatBytes,
  formatETA,
  formatSpeed,
  frameGrid,
  glyphFor,
  hmacSha256Hex,
  insertPath,
  installLabel,
  isJunk,
  isNewerClaim,
  isStaleSnapshot,
  isTerminal,
  itemCount,
  itemDetail,
  laneHardware,
  ledPanel,
  markDots,
  normalizePlatform,
  pagePort,
  parseFrameList,
  parseHash,
  parseTime,
  peerStatus,
  pick,
  platformLabel,
  proofMatches,
  proofMessage,
  receiveLabel,
  relativeTime,
  relaunchProgress,
  renderFinal,
  renderStateLabel,
  renderTimeLeft,
  reopenHint,
  revealLabel,
  sceneFrames,
  sha256Lines,
  shareGuide,
  singleURL,
  sortShareFiles,
  sourceLabel,
  standalonePage,
  summarizeRoots,
  textBytes,
  textPreview,
  timeUntil,
  toHex,
  tooBigForWindow,
  transferETA,
  transferFraction,
  transferTitle,
  UI_EVENTS,
  validToken,
  validateDeviceName,
  verifyCodeOf,
  waitingCodes,
  welcomeNote,
  WINDOW_CHANNEL,
} from './lib.js';

// ------------------------------------------------------------------ constants

const SVG_NS = 'http://www.w3.org/2000/svg';
const TOKEN_KEY = 'chimeralink.token';
const WARNINGS_KEY = 'chimeralink.dismissedWarnings';
// Only these are subscribed. The desktop-companion events (notify, show, badge —
// DESKTOP_EVENTS in lib.js, docs/SPEC.md §8.2) are left out on purpose, so the
// browser drops them silently: requests and texts arrive as transfer/attention.
const EVENT_NAMES = UI_EVENTS;
const RECEIVE_MODES = ['everyone', 'trusted', 'off'];
const VIEWS = ['devices', 'activity', 'render', 'settings'];
const ACTIVITY_LIMIT = 30;
// How long the device list searches before it shows the "Don't see your other computer?" help.
const HELP_DELAY_MS = 6000;
// Browser sends running at once, across all ChimeraLink windows of this origin: each holds
// an HTTP/1.1 connection while it waits for the receiver, and browsers allow only ~6
// per host, which the API calls share. The windows share the budget through the Web
// Locks API (one of these names per send); without it, each window keeps its own.
const SEND_LOCKS = ['chimeralink-send-0', 'chimeralink-send-1', 'chimeralink-send-2'];
const MAX_PARALLEL_BROWSER_SENDS = SEND_LOCKS.length;
const ES_CLOSED = 2; // EventSource.CLOSED
const NARROW = '(max-width: 560px)';
const CLOSE_CHECK_MS = 300; // window.close() may be refused (a Firefox tab): then show the notice
const REDEEM_TIMEOUT_MS = 10000;
const PROOF_TIMEOUT_MS = 10000;
const REOPEN_TEXT = 'Open ChimeraLink again from the app menu or the tray icon.';
const NOT_RESPONDING = "ChimeraLink isn't responding. It may have been closed.";
const FOREIGN_TITLE = "Something else is answering on ChimeraLink's address.";
const FOREIGN_TEXT = 'Close this window and open ChimeraLink again from the app menu or the tray icon.';
const QUIT_TITLE = 'ChimeraLink has quit';
const QUIT_TEXT = 'You can close this window.';

const STAGE_CAPTIONS = {
  loading: 'Connecting to ChimeraLink…',
  setup: 'Finish setting up ChimeraLink to start finding devices.',
  empty: 'Looking for other computers running ChimeraLink…',
  peers: '',
};

// The 8-bit device icons of the Chimera UI set, by lib.js glyphFor().
const DEVICE_ICONS = { laptop: 'laptop', desktop: 'computer', server: 'server', terminal: 'terminal', device: 'computer' };

// The tone of a device's status text, by peerStatus() tone: Chimera's ice, amber and brick
// (no green: what went well reads in ice, like what is live).
const STATUS_TONES = { active: 'ice', success: 'ice', danger: 'brick', accent: 'amber', muted: 'lead' };

const INTEGRATION_TEXT = {
  macos: 'Adds “Send with ChimeraLink” to Finder’s right-click menu (under Quick Actions).',
  windows: 'Adds ChimeraLink to the “Send to” menu when you right-click files in File Explorer.',
  linux: 'Adds “Send with ChimeraLink” to your file manager’s right-click menu (Files, Nemo, Caja and Dolphin).',
};

/** The macOS shell's WKScriptMessageHandlerWithReply, when hosted there. */
const bridge = window.webkit?.messageHandlers?.chimeralink ?? null;

// ---------------------------------------------------------------------- state

/** Data mirrored from the core. */
const state = {
  hydrated: false,
  self: null,
  settings: null,
  peers: [],
  transfers: new Map(),
  renders: new Map(), // render jobs this computer started, by id
  staged: null,
  share: null,
  env: null,
  diag: null,
};

/** UI-only state. */
const ui = {
  connected: false,
  everConnected: false,
  offlineSince: 0, // when the stream last dropped (ms)
  outdated: false,
  quitting: false,
  foreign: false, // something that couldn't prove it knows the token answers on ChimeraLink's address
  leaving: false, // the window is trading its page for a standalone copy of its notice (leaveForGood)
  idle: false, // a newer ChimeraLink window took over; this one stays disconnected
  freshHello: false, // the next "hello" starts over (after being idle) instead of catching up
  pendingMode: null,
  flash: new Map(), // peerId -> {state, direction, until}: last live result on the avatar
  localWork: new Map(), // peerId -> sends this window is still preparing
  browserStaged: [], // root nodes of files picked/dropped in this window, not yet sent
  stagingReads: 0, // drops being read before they are staged
  snoozed: new Set(), // incoming requests put off with Esc / ×
  decided: new Set(), // incoming requests answered from this window
  forcedRequest: null,
  currentRequest: null,
  textQueue: [],
  textShown: new Set(),
  currentText: null,
  showAllActivity: false,
  view: 'devices', // the view shown: devices | activity | settings
  lastOnMode: 'everyone', // the receive mode the mark switch turns back on
  showOffline: false, // the stream has been down long enough to say so
  emptySince: 0, // when the device list started searching with nothing found (ms)
  stagedShown: false, // the ready-to-send bar showed items at the last render
  renaming: false,
  popover: null, // {peerId, el, anchor, scrim}
  sendTextPeer: null,
  pickTarget: null,
  picking: false,
  shareBusy: false,
  dismissedWarnings: loadDismissedWarnings(),
  openWarnings: new Set(), // warnings whose detail is shown in a small window ("Details")
  // relaunch: while a first-run self-install restarts ChimeraLink, {from: env.instance
  // of the core that was asked, reconnected: a "hello" came after the stream dropped}.
  welcome: { dismissed: false, busy: false, relaunching: false, relaunch: null },
  launch: { enabled: false, supported: true, loaded: false, failed: false }, // the macOS shell's login item
  // The Render view's new render: the file, its scene, the computers and the choices.
  render: { file: '', scene: null, inspecting: false, framesTouched: false, outDir: '', pcs: null, pcsAt: 0, loadingPcs: false, picked: null, starting: false },
};

/** AbortControllers of browser uploads running in this window, by transfer id. */
const uploads = new Map();
/** Browser sends of this window from the manifest POST until their last file is supplied. */
let browserSendsActive = 0;
/** Dropped files and folders being read before they are sent or staged. */
let dropReads = 0;

let api = null;
let token = '';
let demoMode = false;

// ------------------------------------------------------------- small helpers

const $ = (sel) => document.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));
const isObj = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);
const isStr = (v) => typeof v === 'string' && v !== '';
const str = (v) => (typeof v === 'string' ? v : '');
const enc = encodeURIComponent;

/** This window can't be used any more: its notice says why (link expired, out of date, quit, something else answers). */
function unusable() {
  return ui.outdated || ui.quitting || ui.foreign;
}

/**
 * A notice covers this window (it is unusable, or idle because a newer window is in
 * use): handlers of user actions return early, so nothing behind the notice acts.
 */
function inactive() {
  return ui.idle || unusable();
}

/** Rejection of an action asked of a window a notice covers (toastError stays quiet about it). */
function inactiveError() {
  return new DOMException('This window isn’t in use.', 'AbortError');
}

function randomHex(bytes) {
  const buf = new Uint8Array(bytes);
  crypto.getRandomValues(buf);
  return toHex(buf);
}

function timeoutSignal(ms) {
  return typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function' ? AbortSignal.timeout(ms) : undefined;
}

/**
 * Creates an element. props: class, text, dataset, on<event> handlers and plain
 * attributes (true → empty attribute; null/false → skipped). Children are nodes
 * or strings; strings always become text nodes.
 */
function h(tag, props, ...children) {
  const el = document.createElement(tag);
  if (props) {
    for (const [key, value] of Object.entries(props)) {
      if (value == null || value === false) continue;
      if (key === 'class') el.className = value;
      else if (key === 'text') el.textContent = value;
      else if (key === 'dataset') Object.assign(el.dataset, value);
      else if (key.startsWith('on') && typeof value === 'function') el.addEventListener(key.slice(2), value);
      else el.setAttribute(key, value === true ? '' : String(value));
    }
  }
  for (const child of children.flat(Infinity)) {
    if (child == null || child === false) continue;
    el.append(child instanceof Node ? child : String(child));
  }
  return el;
}

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, String(v));
  return el;
}

/**
 * An icon of the Chimera UI set (index.html holds the ones this page uses): 8-bit
 * "chi-NAME" for content and status, smooth "chi-hd-NAME" for plain controls.
 */
function chi(name, extra = '') {
  const el = svgEl('svg', { class: `chi${extra ? ` ${extra}` : ''}`, 'aria-hidden': 'true', focusable: 'false' });
  el.append(svgEl('use', { href: `#chi-${name}` }));
  return el;
}

/** A Chimera status light (.chi-led); the state is said in text next to it. */
function led(stateName, extra = '') {
  return h('span', { class: `chi-led${extra ? ` ${extra}` : ''}`, 'aria-hidden': 'true', dataset: { state: stateName } });
}

/** Points a status light at a state (and a colour class: amber, lead or none). */
function setLed(el, stateName, tone = '') {
  if (el.dataset.state !== stateName) el.dataset.state = stateName;
  const cls = `chi-led${tone ? ` ${tone}` : ''}`;
  if (el.className !== cls) el.className = cls;
}

const bdi = (text) => h('bdi', null, text);

function setText(el, text) {
  if (el.textContent !== text) el.textContent = text;
}

/**
 * dt/dd pairs for a <dl class="kv">; values are rendered as text. A third item gives
 * the dd's attributes (class "mono" for paths, addresses and ports; a title).
 */
function kvRows(pairs) {
  return pairs.flatMap(([k, v, attrs]) => [h('dt', null, k), h('dd', attrs ?? null, v instanceof Node || Array.isArray(v) ? v : String(v ?? '—'))]);
}

function findPeer(id) {
  return id ? (state.peers.find((p) => p.id === id) ?? null) : null;
}

/** Display name of a device (untrusted: bidi controls removed). */
function nameOf(peer, fallback = 'Unnamed device') {
  return cleanLabel(str(peer?.name)) || fallback;
}

function peerName(t) {
  return cleanLabel(str(findPeer(t?.peer?.id)?.name)) || cleanLabel(str(t?.peer?.name)) || 'Unknown device';
}

function selfName() {
  return cleanLabel(str(state.self?.name) || str(state.settings?.device_name)) || 'This device';
}

function osName() {
  return state.env?.os || state.self?.platform || 'other';
}

function currentMode() {
  const m = ui.pendingMode ?? state.settings?.receive_mode ?? state.self?.receive;
  return RECEIVE_MODES.includes(m) ? m : 'everyone';
}

/** Shows a device's 8-bit icon (laptop, computer, server or terminal) in el. */
function setAvatar(el, platform, kind) {
  if (!el) return;
  const p = normalizePlatform(platform);
  const g = glyphFor(p, kind);
  if (el.dataset.platform !== p) el.dataset.platform = p;
  if (el.dataset.glyph !== g) {
    el.dataset.glyph = g;
    el.replaceChildren(chi(pick(DEVICE_ICONS, g) ?? 'computer'));
  }
}

function loadDismissedWarnings() {
  try {
    const list = JSON.parse(sessionStorage.getItem(WARNINGS_KEY) || '[]');
    return new Set(Array.isArray(list) ? list.filter(isStr) : []);
  } catch {
    return new Set();
  }
}

// ------------------------------------------------------------- local API client

/** HTTP client for the local API. */
class HttpApi {
  constructor(getToken) {
    this.getToken = getToken;
  }

  /**
   * Performs a request. body is sent as JSON; opts.json is an already encoded JSON
   * body; opts.raw (a Blob/File) is sent as the raw request body. Resolves with the
   * decoded JSON ({} when empty); rejects with ApiError carrying the server's
   * {"error"} message, or an AbortError. Nothing is sent before the server proved it
   * knows the token (serverReady).
   */
  async request(method, path, body, { raw, json, signal } = {}) {
    await serverReady(signal);
    const headers = { 'X-ChimeraLink-Token': this.getToken(), Accept: 'application/json' };
    let payload;
    if (raw !== undefined) {
      payload = raw;
      headers['Content-Type'] = 'application/octet-stream';
    } else if (typeof json === 'string') {
      payload = json;
      headers['Content-Type'] = 'application/json';
    } else if (body !== undefined) {
      payload = JSON.stringify(body);
      headers['Content-Type'] = 'application/json';
    }
    let res;
    try {
      res = await fetch(path, { method, headers, body: payload, signal, cache: 'no-store', credentials: 'omit' });
    } catch (err) {
      if (err?.name === 'AbortError') throw err;
      lostServer(); // the connection broke: whatever answers next proves itself before it gets the token
      throw new ApiError(0, NOT_RESPONDING);
    }
    const text = await res.text().catch(() => '');
    let data = null;
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = null;
      }
    }
    if (!res.ok) {
      const message = isObj(data) && isStr(data.error) ? data.error : `ChimeraLink couldn't do that (error ${res.status}).`;
      throw new ApiError(res.status, message);
    }
    return data ?? {};
  }

  openEvents() {
    return new EventSource(`/api/local/events?token=${enc(this.getToken())}`);
  }
}

// The helpers of user actions. A backstop: while a notice covers the window nothing
// that changes anything is sent (the page behind it is inert and its handlers return
// early anyway). A send that started before the window went idle carries on through
// api.request directly.
const get = (path) => api.request('GET', path);
const post = (path, body) => (inactive() ? Promise.reject(inactiveError()) : api.request('POST', path, body));
const patch = (path, body) => (inactive() ? Promise.reject(inactiveError()) : api.request('PATCH', path, body));
const del = (path) => (inactive() ? Promise.reject(inactiveError()) : api.request('DELETE', path));

async function callBridge(action, extra = {}) {
  if (!bridge) throw new Error('The ChimeraLink app bridge is not available.');
  const reply = await bridge.postMessage({ action, ...extra });
  return isObj(reply) ? reply : {};
}

function pathsOf(reply) {
  return Array.isArray(reply?.paths) ? reply.paths.filter(isStr) : [];
}

// ------------------------------------------------------------------- token

function storeToken(value) {
  try {
    sessionStorage.setItem(TOKEN_KEY, value);
  } catch {
    // Storage may be unavailable; the token still lives in memory.
  }
}

/** The token this tab kept (e.g. before a reload), or ''. */
function storedToken() {
  try {
    const value = sessionStorage.getItem(TOKEN_KEY) || '';
    return validToken(value) ? value : '';
  } catch {
    return '';
  }
}

/** This tab stops keeping the token (its window can't be used again). */
function forgetToken() {
  try {
    sessionStorage.removeItem(TOKEN_KEY);
  } catch {
    // Storage may be unavailable; then nothing was kept either.
  }
}

/** Removes the token and the launch code from the address (the history entry is replaced). */
function stripCredentials(info) {
  const url = `${location.pathname}${location.search}${info.rest ? `#${info.rest}` : ''}`;
  try {
    history.replaceState(history.state, '', url);
  } catch {
    // Not fatal: the credential just stays visible in the address.
  }
}

/**
 * Trades a single-use launch code for the UI token with POST /api/local/redeem —
 * the one local-API call made without the token. Resolves with the token, or ''
 * when the code is unknown, used or expired (403) or ChimeraLink can't be reached.
 */
async function redeemCode(code) {
  try {
    const res = await fetch('/api/local/redeem', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ code }),
      cache: 'no-store',
      credentials: 'omit',
      signal: timeoutSignal(REDEEM_TIMEOUT_MS),
    });
    const data = await res.json().catch(() => null);
    return res.ok && isObj(data) && validToken(data.token) ? data.token : '';
  } catch {
    return '';
  }
}

/**
 * The token for this page: from "#token=" (the macOS shell, the terminal banner),
 * from a "#code=" launch code, or the one this tab kept. Both are removed from the
 * address at once and the token is never put back. Resolves with '' and shows a
 * notice when the launch code no longer works and the tab has no token of its own.
 */
async function obtainToken(info) {
  if (info.token || info.code) stripCredentials(info);
  if (info.token) {
    storeToken(info.token);
    return info.token;
  }
  if (!info.code) return storedToken();
  const redeemed = await redeemCode(info.code);
  if (redeemed) {
    storeToken(redeemed);
    return redeemed;
  }
  const kept = storedToken();
  if (!kept) showLinkExpired();
  return kept;
}

/** The launch code didn't work and there is no token: nothing to connect with. */
function showLinkExpired() {
  ui.outdated = true; // a new "#code=" or "#token=" in the address recovers (onHashChange)
  clearTimeout(reconnectTimer);
  closeStream();
  setConnected(false);
  closeAllOverlays();
  showNotice('This link has expired', REOPEN_TEXT);
}

/** A launcher put a new "#token=" or "#code=" into this tab's address. */
async function onHashChange() {
  if (demoMode || ui.leaving) return; // leaving: the page is being replaced (leaveForGood)
  const info = parseHash(location.hash);
  if (!info.token && !info.code) return;
  stripCredentials(info);
  const next = info.token || (await redeemCode(info.code));
  if (!next) {
    if (!token) showLinkExpired(); // otherwise keep the token this window already has
    return;
  }
  storeToken(next);
  const changed = next !== token;
  token = next;
  if (changed) lostServer(); // the server proves it knows the new token before it gets it
  if (changed || inactive()) activateWindow();
}

// --------------------------------------------------------------- the server
//
// When ChimeraLink stops (a crash, an update, a restart), another program could take
// its address before it comes back, and every ChimeraLink window would hand it the token
// on its next request. So the page sends the token only to a server that proved it
// knows it: GET /api/local/proof?nonce=<32 random hex> — sent without the token —
// answers HMAC-SHA256(key = the token, "chimeralink-proof-v1\n<port>\n<nonce>") in hex,
// which the page computes too and compares. That check runs before the token is first
// used (also right after a launch code was redeemed) and again after every disconnect:
// the event stream breaking or ending, a request failing on the network, the window
// going idle. Until it succeeds nothing carrying the token is sent — no event stream,
// no API call. A wrong or missing proof, or any status but 200, means something else
// is answering: the window stops for good and says so (showForeignServer), in a
// browser on a page of its own (leaveForGood).

/** verified: the server proved it knows the token since the connection last broke; epoch counts the breaks. */
const link = { verified: false, epoch: 0, check: null };

/** The connection broke, or the window can't watch it any more: the server proves itself again first. */
function lostServer() {
  link.verified = false;
  link.epoch++;
}

/**
 * Resolves with "ok" once the server proved it knows the token, "down" when nothing
 * answered (ChimeraLink may be restarting: try again later) or "foreign" (something else
 * answers: the window now says so and stops). Concurrent callers share one check.
 */
function verifyServer() {
  if (ui.foreign) return Promise.resolve('foreign');
  if (!token) return Promise.resolve('down'); // nothing to protect, and nothing to prove it with
  if (link.verified) return Promise.resolve('ok');
  if (!link.check) {
    const epoch = link.epoch;
    link.check = proveServer(token)
      .catch((err) => {
        console.error('ChimeraLink: checking the server failed', err);
        return 'foreign'; // never send the token unchecked
      })
      .then((result) => {
        link.check = null;
        // The connection broke again, or the token changed, while the check ran: its answer
        // says nothing about what answers now.
        if (epoch !== link.epoch && result !== 'down') return verifyServer();
        if (result === 'ok') link.verified = true;
        else if (result === 'foreign') showForeignServer();
        return result;
      });
  }
  return link.check;
}

/** One proof check (docs/SPEC.md §4, GET /api/local/proof). */
async function proveServer(forToken) {
  const nonce = randomHex(16);
  let res;
  let text;
  try {
    res = await fetch(`/api/local/proof?nonce=${nonce}`, {
      headers: { Accept: 'application/json' },
      cache: 'no-store',
      credentials: 'omit',
      signal: timeoutSignal(PROOF_TIMEOUT_MS),
    });
    text = await res.text();
  } catch {
    return 'down'; // nothing answers (yet)
  }
  if (res.status !== 200) return 'foreign';
  let data = null;
  try {
    data = JSON.parse(text);
  } catch {
    data = null;
  }
  if (!isObj(data) || !isStr(data.proof)) return 'foreign';
  try {
    const expected = await computeProof(forToken, pagePort(location.port), nonce);
    return proofMatches(data.proof, expected) ? 'ok' : 'foreign';
  } catch (err) {
    console.error('ChimeraLink: cannot check who answers on ChimeraLink’s address', err);
    return 'foreign'; // never send the token unchecked
  }
}

/** HMAC-SHA256(key = the token's UTF-8 bytes, proofMessage) in lowercase hex, with WebCrypto. */
async function computeProof(forToken, port, nonce) {
  const message = proofMessage(port, nonce);
  const subtle = globalThis.crypto?.subtle;
  if (!subtle) return hmacSha256Hex(forToken, message); // not a secure context: the same HMAC in plain JavaScript
  const utf8 = new TextEncoder();
  const key = await subtle.importKey('raw', utf8.encode(forToken), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
  return toHex(new Uint8Array(await subtle.sign('HMAC', key, utf8.encode(message))));
}

/**
 * Waits until the server proved it knows the token (HttpApi.request calls it before
 * every request). Rejects with ApiError(0) when nothing answers, or quietly (an
 * AbortError) when something else answers, so the token is not sent.
 */
async function serverReady(signal) {
  for (;;) {
    const result = await verifyServer();
    if (signal?.aborted) throw signal.reason ?? new DOMException('The request was aborted.', 'AbortError');
    if (result === 'foreign') throw new DOMException(FOREIGN_TITLE, 'AbortError');
    if (result !== 'ok') throw new ApiError(0, NOT_RESPONDING);
    if (link.verified) return; // nothing broke since the check (else: check again)
  }
}

/**
 * Something that can't prove it knows the token answers on ChimeraLink's address: stop
 * for good (no reconnecting, the token is never sent there) and say so. In a browser
 * the window then trades its page for a standalone copy of the notice (leaveForGood),
 * which a newer working window closes. The macOS shell keeps the notice until a new
 * token or launch code is put into the window's address.
 */
function showForeignServer() {
  if (ui.foreign) return;
  ui.foreign = true;
  ui.idle = false; // not merely "open in another window": this one can't be used at all
  clearTimeout(reconnectTimer);
  clearTimeout(closeCheckTimer);
  closeStream();
  setConnected(false);
  for (const ctrl of uploads.values()) ctrl.abort();
  closeAllOverlays();
  showNotice(FOREIGN_TITLE, FOREIGN_TEXT, { close: true });
  leaveForGood(FOREIGN_TITLE, FOREIGN_TEXT);
}

// ------------------------------------------------------------ leaving for good
//
// A browser window that says ChimeraLink has quit, or that something else answers on
// ChimeraLink's address, can't be used again. It then trades its page for a copy of that
// message held in a blob: URL (standalonePage: the two texts and nothing else — no
// token, no code, nothing loaded from anywhere), and the tab forgets its token. A
// reload — by the user, or by the browser bringing back a discarded tab — then asks
// the browser for that blob, never ChimeraLink's port. (The blob lives only as long as the
// page that made it, so after a reload the browser shows its own "file couldn't be
// accessed" page instead.) Otherwise a reload would load whatever program answers on
// the port next: its page would run at ChimeraLink's address, could read this tab's
// storage and could install a service worker that takes over every later ChimeraLink
// window of that address. The macOS shell manages its own window and the demo has
// nothing to protect: both keep the notice.

/** Replaces this window's page with a standalone copy of its notice (once; not in the macOS shell or the demo). */
function leaveForGood(title, text) {
  if (bridge || demoMode || ui.leaving) return;
  ui.leaving = true;
  forgetToken();
  try {
    const page = new Blob([standalonePage(title, text)], { type: 'text/html' });
    // replace: no history entry is left that leads back to ChimeraLink's address.
    location.replace(URL.createObjectURL(page));
  } catch (err) {
    console.error('ChimeraLink: cannot replace this window’s page', err); // the notice stays
  }
}

// --------------------------------------------------------------- connection

let es = null;
let reconnectTimer = 0;
let backoff = 1000;
let offlineTimer = 0;
let probing = false;
let connectSeq = 0;

/** Opens (or re-opens) the event stream, once the server proved it knows the token. */
function connect() {
  clearTimeout(reconnectTimer);
  if (inactive() || !api) return;
  if (!demoMode && !token) {
    markOutdated();
    return;
  }
  closeStream();
  const attempt = ++connectSeq;
  if (demoMode) {
    openStream();
    return;
  }
  verifyServer().then((result) => {
    if (attempt !== connectSeq || inactive()) return;
    if (result === 'ok') openStream();
    else if (result === 'down') {
      setConnected(false);
      reconnectSoon();
    }
    // "foreign": showForeignServer() covered the window and stopped everything.
  });
}

function closeStream() {
  if (es) {
    es.close();
    es = null;
  }
}

function openStream() {
  let source;
  try {
    source = api.openEvents();
  } catch (err) {
    console.error('ChimeraLink: cannot open the event stream', err);
    setConnected(false);
    reconnectSoon();
    return;
  }
  es = source;
  source.addEventListener('open', () => {
    if (es === source) setConnected(true);
  });
  source.addEventListener('error', () => {
    if (es === source) onStreamError(source);
  });
  for (const name of EVENT_NAMES) {
    source.addEventListener(name, (ev) => {
      if (es === source) dispatch(name, ev.data);
    });
  }
}

function onStreamError(source) {
  // An HTTP error status (e.g. a refused token) leaves the stream CLOSED. A dropped
  // connection leaves it CONNECTING, and the browser would reconnect by itself — with
  // the token, to whatever answers on ChimeraLink's address by then. Never let it: close
  // the stream and reconnect once the server proved itself again.
  const refused = source.readyState === ES_CLOSED;
  source.close();
  es = null;
  lostServer();
  setConnected(false);
  reconnectSoon();
  if (refused) probeAuth();
}

function reconnectSoon(delay) {
  clearTimeout(reconnectTimer);
  if (inactive()) return;
  const wait = delay ?? backoff;
  backoff = Math.min(backoff * 2, 10000);
  reconnectTimer = setTimeout(() => {
    if (!es || es.readyState === ES_CLOSED) connect();
  }, wait);
}

/** Tells "token rejected" from other stream failures (the ping waits for the server's proof). */
async function probeAuth() {
  if (probing || inactive()) return;
  probing = true;
  try {
    await get('/api/local/ping');
  } catch (err) {
    if (err instanceof ApiError && (err.status === 401 || err.status === 403)) markOutdated();
  } finally {
    probing = false;
  }
}

/**
 * The header (status light and the deck) says "Reconnecting…" only once the stream
 * has been down for a moment, so a quick reconnect doesn't flicker.
 */
function setConnected(on) {
  if (!on && ui.connected) ui.offlineSince = Date.now();
  ui.connected = on;
  document.documentElement.classList.toggle('offline', !on);
  clearTimeout(offlineTimer);
  if (on) {
    ui.showOffline = false;
    setReconnecting(false);
    invalidate('welcome', 'header');
    return;
  }
  if (ui.welcome.relaunch) ui.welcome.relaunch.dropped = true;
  offlineTimer = setTimeout(() => {
    if (ui.connected || inactive()) return;
    ui.showOffline = true;
    setReconnecting(true);
    invalidate('header');
    announce(ui.everConnected ? 'Reconnecting to ChimeraLink…' : 'Connecting to ChimeraLink…');
  }, ui.everConnected ? 700 : 1500);
}

/** "Reconnecting…" shows: the stream has been down for a moment (or never came up). */
function reconnecting() {
  return ui.showOffline && !ui.connected;
}

const OFFLINE_REFUSED = 'ChimeraLink isn’t answering right now. This window reconnects by itself.';

/**
 * While reconnecting, what needs ChimeraLink is dimmed and takes no clicks
 * (html.reconnecting in style.css) and says so to assistive technology
 * (aria-disabled); keyboard presses are refused by wireReconnecting.
 */
function setReconnecting(on) {
  const root = document.documentElement;
  if (root.classList.contains('reconnecting') === on) return;
  root.classList.toggle('reconnecting', on);
  if (on) {
    for (const el of $$('#main :is(button, input, textarea, select)')) {
      if (el.hasAttribute('aria-disabled')) continue;
      el.setAttribute('aria-disabled', 'true');
      el.dataset.offlineDisabled = '';
    }
    if (ui.popover) closePopover(ui.popover.el.contains(document.activeElement));
  } else {
    for (const el of $$('[data-offline-disabled]')) {
      el.removeAttribute('aria-disabled');
      el.removeAttribute('data-offline-disabled');
    }
  }
  invalidate('stage');
}

/** Keyboard (and other real) presses on the views do nothing while reconnecting, and say why. */
function wireReconnecting() {
  const main = $('#main');
  const refuse = (e) => {
    if (!e.isTrusted || !reconnecting()) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    announce(OFFLINE_REFUSED);
  };
  main.addEventListener('click', refuse, true);
  main.addEventListener('submit', refuse, true);
  main.addEventListener(
    'keydown',
    (e) => {
      // Arrow keys change a radio group's choice (the receive mode) without a click.
      if (!/^(Arrow(Up|Down|Left|Right)|Home|End)$/.test(e.key)) return;
      if (e.target instanceof Element && e.target.closest('[role="radiogroup"], input[type="radio"]')) refuse(e);
    },
    true,
  );
}

function markOutdated() {
  ui.outdated = true;
  clearTimeout(reconnectTimer);
  closeStream();
  lostServer();
  setConnected(false);
  for (const ctrl of uploads.values()) ctrl.abort();
  closeAllOverlays();
  showNotice('This window is out of date', 'Close it and open ChimeraLink again.', { close: true });
}

/** Elements made inert while the notice covers the window. */
const coveredByNotice = new Set();

/**
 * Covers the window with a modal notice: everything else on the page (but the toasts
 * and the live region) becomes inert, so neither the keyboard nor assistive
 * technology reaches the controls behind it. close: offer "Close window" (macOS shell
 * only); use: offer "Use this window" (an idle window, see yieldToNewerWindow).
 */
function showNotice(title, text, { close = false, use = false } = {}) {
  document.title = 'ChimeraLink';
  closeAllOverlays();
  setText($('#notice-title'), title);
  setText($('#notice-text'), text);
  const closeButton = $('#notice-close');
  closeButton.hidden = !(close && bridge);
  const useButton = $('#notice-use');
  useButton.hidden = !use;
  const notice = $('#notice');
  const appearing = notice.hidden;
  notice.hidden = false;
  coverPage(notice);
  if (appearing) {
    if (use) useButton.focus();
    else if (!closeButton.hidden) closeButton.focus();
    else notice.focus({ preventScroll: true });
  }
}

function coverPage(notice) {
  const toasts = $('#toasts');
  if (toasts.parentElement !== document.body) document.body.append(toasts); // out of a dialog
  const live = $('#live');
  for (const el of document.body.children) {
    if (el === notice || el === toasts || el === live || el.hasAttribute('inert')) continue;
    el.toggleAttribute('inert', true);
    coveredByNotice.add(el);
  }
}

function hideNotice() {
  $('#notice').hidden = true;
  $('#notice-use').hidden = true;
  for (const el of coveredByNotice) el.toggleAttribute('inert', false);
  coveredByNotice.clear();
}

function closeAllOverlays() {
  closePopover(false);
  for (const dlg of $$('dialog')) closeDialog(dlg);
  endDrag();
}

// --------------------------------------------------------------- one window
//
// Only the newest ChimeraLink window of a browser stays in use. A window with a token
// claims that role over a BroadcastChannel ({type:"claim", id, at}; at = when it
// started or resumed) once its event stream works. A window that hears a newer
// claim goes idle: it closes its event stream, stops reconnecting and closes
// itself — unless it is still uploading files or holds files picked or dropped in
// it that were not sent yet. Then, or when the browser refuses window.close() (a
// Firefox tab), it says "ChimeraLink is open in another window." and offers "Use this
// window", which makes it the newest again. An active window that hears an older
// claim answers with its own, so a window that missed a claim still learns about
// it. The macOS shell's single window and the demo never take part.

const windowId = randomId();
let windowChannel = null;
let claim = null; // {id, at}: this window's claim, once it has a token
let announced = false; // the claim was broadcast since the window (re)started
let closeCheckTimer = 0;

function randomId() {
  return randomHex(8);
}

function openWindowChannel() {
  if (bridge || demoMode || typeof BroadcastChannel !== 'function') return;
  try {
    windowChannel = new BroadcastChannel(WINDOW_CHANNEL);
  } catch {
    windowChannel = null;
    return;
  }
  windowChannel.addEventListener('message', (e) => onWindowMessage(e.data));
}

/** This window starts (or resumes) being the one in use; announced with the next "hello". */
function beginClaim() {
  claim = { id: windowId, at: Math.max(Date.now(), (claim?.at ?? 0) + 1) };
  announced = false;
}

function broadcastClaim() {
  if (!windowChannel || !claim) return;
  announced = true;
  try {
    windowChannel.postMessage({ type: 'claim', id: claim.id, at: claim.at });
  } catch {
    // The page is going away; there is nothing left to coordinate.
  }
}

function onWindowMessage(msg) {
  if (!isObj(msg) || msg.type !== 'claim' || !isStr(msg.id) || msg.id === windowId) return;
  if (unusable()) {
    // This window can't be used any more (its notice says why) and another one works.
    closeWindowQuietly();
    return;
  }
  if (!claim || ui.idle) return;
  if (isNewerClaim(msg, claim)) yieldToNewerWindow();
  else if (announced) broadcastClaim(); // the other window is older: let it go idle
}

/** Files of this window that only it can send: uploads running, drops being read, or staged here. */
function hasLocalWork() {
  return browserSendsActive > 0 || dropReads > 0 || ui.browserStaged.length > 0;
}

function yieldToNewerWindow() {
  ui.idle = true;
  ui.freshHello = true;
  announced = false;
  clearTimeout(reconnectTimer);
  closeStream();
  lostServer(); // without its event stream this window can't tell when ChimeraLink restarts
  setConnected(false);
  // Closing the request sheet here is not the user putting the request off.
  ui.currentRequest = null;
  ui.forcedRequest = null;
  closeAllOverlays();
  settleIdleWindow();
}

/** An idle window closes itself once nothing of its own is left; until then it says why it stays. */
function settleIdleWindow() {
  if (!ui.idle || unusable()) return;
  if (hasLocalWork()) {
    clearTimeout(closeCheckTimer);
    showIdleNotice();
    return;
  }
  closeWindowQuietly();
  clearTimeout(closeCheckTimer);
  closeCheckTimer = setTimeout(() => {
    if (ui.idle && !window.closed) showIdleNotice(); // not allowed to close (e.g. a Firefox tab)
  }, CLOSE_CHECK_MS);
}

function showIdleNotice() {
  if (unusable()) return; // a notice that says the window can't be used at all stays
  let text = 'You can close this window, or keep using ChimeraLink here.';
  if (browserSendsActive > 0 || dropReads > 0) text = 'This window is still sending files. It closes by itself when they’re done.';
  else if (ui.browserStaged.length) text = 'Items you added in this window haven’t been sent yet.';
  showNotice('ChimeraLink is open in another window.', text, { use: true });
}

function closeWindowQuietly() {
  try {
    window.close();
  } catch {
    // Not allowed here; the notice stays.
  }
}

/**
 * This window becomes the one in use (again): "Use this window", or a launcher put
 * a new token or code into its address. It reconnects and makes the others idle.
 */
function activateWindow() {
  ui.outdated = false;
  ui.quitting = false;
  ui.foreign = false;
  ui.idle = false;
  clearTimeout(closeCheckTimer);
  hideNotice();
  backoff = 1000;
  lostServer(); // back after a break: the server proves itself again before it gets the token
  if (windowChannel) beginClaim();
  connect();
}

// ------------------------------------------------------------- event intake

const HANDLERS = {
  hello: applyHello,
  peers(list) {
    state.peers = sanitizePeers(list);
    invalidate('peers', 'stage', 'staged', 'popover', 'settings', 'activity');
  },
  transfer: upsertTransfer,
  transfers_cleared() {
    clearFinishedLocal();
  },
  settings: applySettings,
  staged(view) {
    state.staged = normalizeStaged(view);
    invalidate('staged', 'peers', 'popover');
  },
  self(view) {
    if (!isObj(view)) return;
    state.self = view;
    invalidate('header', 'stage', 'settings', 'activity');
  },
  share(view) {
    if (!isObj(view)) return;
    state.share = view;
    invalidate('share');
  },
  env(view) {
    if (!isObj(view)) return;
    state.env = view;
    invalidate('header', 'banners', 'stage', 'settings', 'welcome', 'rendertab');
  },
  attention: handleAttention,
  render: upsertRender,
};

function dispatch(name, raw) {
  const handler = pick(HANDLERS, name);
  if (!handler) return; // not an event this window applies (e.g. a desktop-companion event)
  let data = null;
  if (typeof raw === 'string' && raw !== '') {
    try {
      data = JSON.parse(raw);
    } catch {
      console.warn(`ChimeraLink: ignoring a malformed "${name}" event`);
      return;
    }
  }
  try {
    handler(data);
  } catch (err) {
    console.error(`ChimeraLink: failed to apply "${name}"`, err);
  }
}

function sanitizePeers(list) {
  const seen = new Set();
  const out = [];
  for (const p of Array.isArray(list) ? list : []) {
    if (!isObj(p) || !isStr(p.id) || seen.has(p.id)) continue;
    seen.add(p.id);
    out.push(p);
  }
  return out;
}

function validTransfer(t) {
  if (!isObj(t) || !isStr(t.id) || !isStr(t.state) || !isObj(t.peer)) return false;
  if (t.direction !== 'in' && t.direction !== 'out') return false;
  if (!Array.isArray(t.items)) t.items = [];
  return true;
}

function normalizeStaged(view) {
  return isObj(view) && Array.isArray(view.items) && view.items.length ? view : null;
}

function applyHello(s) {
  if (!isObj(s)) return;
  const previous = state.transfers;
  // After a reconnect, catch up on what changed while away — but not after this
  // window was idle: the window in use meanwhile already showed all that.
  const resync = state.hydrated && !ui.freshHello;
  ui.freshHello = false;
  if (ui.welcome.relaunch?.dropped) ui.welcome.relaunch.reconnected = true;
  state.self = isObj(s.self) ? s.self : null;
  state.settings = isObj(s.settings) ? s.settings : null;
  state.peers = sanitizePeers(s.peers);
  state.transfers = new Map();
  for (const t of Array.isArray(s.transfers) ? s.transfers : []) {
    if (validTransfer(t)) state.transfers.set(t.id, t);
  }
  state.staged = normalizeStaged(s.staged);
  state.renders = new Map();
  for (const v of Array.isArray(s.renders) ? s.renders : []) {
    if (isObj(v) && isStr(v.id)) state.renders.set(v.id, v);
  }
  state.share = isObj(s.share) ? s.share : null;
  state.env = isObj(s.env) ? s.env : null;
  state.hydrated = true;
  ui.everConnected = true;
  backoff = 1000;
  for (const t of state.transfers.values()) {
    const before = previous.get(t.id);
    // After a reconnect, catch up on what changed while we were away; history
    // (including a restarted core's) never pops up or flashes.
    if (resync && (before || changedSince(t, ui.offlineSince - 5000))) noteTransition(before, t);
    else if (t.direction === 'in' && t.kind === 'text') ui.textShown.add(t.id);
  }
  for (const [id, ctrl] of uploads) {
    const t = state.transfers.get(id);
    if (!t || isTerminal(t.state)) ctrl.abort();
  }
  // The stream works: tell the other windows (the first time since this window
  // started or resumed), so older ones go idle.
  if (claim && !announced) broadcastClaim();
  invalidate('all');
}

/** Reports whether a transfer last changed at or after `since` (ms). */
function changedSince(t, since) {
  const at = parseTime(t.finished_at) || parseTime(t.updated_at) || parseTime(t.created_at) || 0;
  return at >= since;
}

function upsertTransfer(t) {
  if (!validTransfer(t)) return;
  const prev = state.transfers.get(t.id);
  // An event queued before the "hello" (or reordered) must not take a row back.
  if (isStaleSnapshot(prev, t)) return;
  state.transfers.set(t.id, t);
  if (state.hydrated) {
    noteTransition(prev, t);
    // A send's code arrives while it waits for the other device's answer.
    const code = t.direction === 'out' && t.state === 'waiting' ? verifyCodeOf(t) : '';
    if (code && code !== verifyCodeOf(prev)) announce(`Code ${code}. Check that ${peerName(t)} shows the same code.`);
  }
  invalidate('header', 'peers', 'activity', 'requests', 'title', 'texts');
}

/** Side effects of a state change seen live: avatar flash, text popup, announcements. */
function noteTransition(prev, t) {
  if (prev?.state === t.state) return;
  const name = peerName(t);
  if (isTerminal(t.state)) {
    const peerId = t.peer?.id;
    if (peerId) {
      ui.flash.set(peerId, { state: t.state, direction: t.direction, until: Date.now() + FLASH_MS });
      setTimeout(() => invalidate('peers'), FLASH_MS + 80);
    }
    uploads.get(t.id)?.abort();
    if (t.direction === 'in' && t.kind === 'text' && t.state === 'done') queueText(t.id);
    announce(terminalMessage(t, name));
  } else if (t.direction === 'in' && t.state === 'pending') {
    announce(`${name} wants to send you ${t.kind === 'text' ? 'a text' : transferTitle(t)}.`);
  } else if (t.state === 'transferring') {
    announce(t.direction === 'out' ? `Sending to ${name}.` : `Receiving from ${name}.`);
  }
}

function terminalMessage(t, name) {
  const reason = isStr(t.reason) ? ` ${t.reason}` : '';
  switch (t.state) {
    case 'done':
      return t.direction === 'out' ? `Sent to ${name}.` : `Received ${transferTitle(t)} from ${name}.`;
    case 'declined':
      return t.direction === 'out' ? `${name} declined.${reason}` : `Declined.${reason}`;
    case 'failed':
      return `Transfer with ${name} failed.${reason}`;
    default:
      return `Transfer with ${name} cancelled.`;
  }
}

function clearFinishedLocal() {
  for (const [id, t] of state.transfers) if (isTerminal(t.state)) state.transfers.delete(id);
  invalidate('activity', 'peers', 'texts', 'title');
}

function applySettings(s) {
  invalidate('rendertab', 'render');
  if (!isObj(s)) return;
  state.settings = s;
  invalidate('header', 'stage', 'settings');
}

function handleAttention(a) {
  if (!isObj(a)) return;
  const id = isStr(a.transfer_id) ? a.transfer_id : null;
  switch (a.reason) {
    case 'request':
      // Queue it (oldest first); never swap out a request the user is reading.
      if (id) ui.snoozed.delete(id);
      invalidate('requests');
      focusWindow();
      break;
    case 'staged':
      focusWindow();
      if (!inactive()) showView('devices'); // the items wait on the Devices view
      setTimeout(flashStagedBar, 80);
      break;
    case 'text':
      if (id) queueText(id);
      focusWindow();
      break;
    case 'show':
      focusWindow();
      break;
    default:
      break;
  }
}

function focusWindow() {
  try {
    window.focus();
  } catch {
    // Some hosts do not allow it; the core also asks the shell / OS.
  }
}

// --------------------------------------------------------------- rendering

const RENDERERS = {
  header: renderHeader,
  banners: renderBanners,
  stage: renderStage,
  staged: renderStaged,
  peers: renderPeers,
  popover: renderPopover,
  activity: renderActivity,
  requests: renderRequests,
  texts: renderTexts,
  welcome: renderWelcome,
  title: renderTitle,
  settings: renderSettings,
  share: renderShare,
  rendertab: renderRenderTab,
  render: renderRenderView,
};

const dirty = new Set();
let frame = 0;
let frameTimer = 0;

/**
 * Schedules parts of the UI to re-render on the next animation frame. A timer
 * backs the frame up: hidden windows get no animation frames, but the title
 * ("(1) ChimeraLink" in the taskbar) and pending prompts should still update.
 */
function invalidate(...parts) {
  for (const part of parts) {
    if (part === 'all') Object.keys(RENDERERS).forEach((k) => dirty.add(k));
    else dirty.add(part);
  }
  if (frame || frameTimer) return;
  frame = requestAnimationFrame(flush);
  frameTimer = setTimeout(flush, 250);
}

function flush() {
  cancelAnimationFrame(frame);
  clearTimeout(frameTimer);
  frame = 0;
  frameTimer = 0;
  const parts = Object.keys(RENDERERS).filter((k) => dirty.has(k));
  dirty.clear();
  for (const part of parts) {
    try {
      RENDERERS[part]();
    } catch (err) {
      console.error(`ChimeraLink: rendering "${part}" failed`, err);
    }
  }
}

// ---- header bar, views and the deck

/** Shows one of the views (Devices, Activity, Settings); the mode buttons say which. */
function showView(view) {
  if (!VIEWS.includes(view)) return;
  const changed = ui.view !== view;
  ui.view = view;
  for (const v of VIEWS) {
    $(`#view-${v}`).hidden = v !== view;
    const btn = $(`#mode-${v}`);
    if (v === view) btn.setAttribute('aria-current', 'page');
    else btn.removeAttribute('aria-current');
  }
  if (!changed) return;
  closePopover(false);
  window.scrollTo(0, 0);
  if (view === 'settings') {
    renderSettings();
    loadLaunchAtLogin();
    loadRenderSettings();
    if (!state.diag) loadDiagnostics();
  }
  if (view === 'render') {
    renderRenderView();
    loadRenderCandidates();
  }
}

/** Settings (the Settings button, and "Settings…" in the macOS app menu: window.chimeralinkUI.openSettings). */
function openSettings() {
  if (inactive()) return;
  showView('settings');
}

/** The mark switch: receiving off, or back on to the mode it had before (everyone at first). */
function toggleReceiving() {
  if (!state.hydrated || inactive()) return;
  setReceiveMode(currentMode() === 'off' ? ui.lastOnMode : 'off');
}

/** The transfers moving now, for the deck: "Sending" (or "Receiving"), to or from whom, how far. */
function movingSummary() {
  const moving = [...state.transfers.values()].filter((t) => t.state === 'transferring');
  if (!moving.length) return null;
  const out = moving.filter((t) => t.direction === 'out');
  const sending = out.length > 0;
  const list = sending ? out : moving;
  let done = 0;
  let total = 0;
  for (const t of list) {
    done += Math.max(0, Number(t.done_bytes) || 0);
    total += Math.max(0, Number(t.total_bytes) || 0);
  }
  const pct = total > 0 ? Math.floor(Math.min(1, done / total) * 100) : 0;
  const names = [...new Set(list.map((t) => peerName(t)))];
  const who = names.length === 1 ? bdi(names[0]) : countLabel(names.length, 'device', 'devices');
  const many = list.length > 1 ? ` of ${countLabel(list.length, 'transfer', 'transfers')}` : '';
  const rest = [who, ` · ${pct}%${many}`];
  return {
    word: sending ? 'Sending' : 'Receiving',
    line: [sending ? 'To ' : 'From ', ...rest],
    // Receiving turned off while this runs: it still finishes.
    still: [sending ? 'Still sending to ' : 'Still receiving from ', ...rest],
  };
}

/**
 * The deck's line while sends wait for the other device's answer: the code the other
 * screen must show (worked out for each transfer), or where to find the codes.
 */
function waitingLine(coded) {
  if (coded.length === 1) {
    const t = coded[0];
    return ['Waiting for “', bdi(peerName(t)), '” to accept. Check that its screen shows the code ', h('span', { class: 'code' }, verifyCodeOf(t)), '.'];
  }
  return [`${countLabel(coded.length, 'transfer is', 'transfers are')} waiting to be accepted. Check each code in Activity.`];
}

/**
 * What the deck and the header's status light say, most pressing first: connecting,
 * setup to finish, a send waiting for the other device (its code), a transfer moving,
 * then the receive mode.
 * mark: the mark switch's data-state; led/ledTone: the status light; status: its text.
 */
function deckState() {
  if (!state.hydrated || (!ui.connected && ui.showOffline)) {
    const again = state.hydrated || ui.everConnected;
    return {
      word: again ? 'Reconnecting…' : 'Connecting…',
      line: [again ? 'ChimeraLink isn’t answering right now. This window reconnects by itself.' : 'Starting ChimeraLink.'],
      mark: 'connecting',
      led: 'loading',
      status: again ? 'Reconnecting…' : 'Connecting…',
    };
  }
  if (state.env?.networking === false) {
    return {
      word: 'Finish setup',
      line: ['Finish setting up ChimeraLink to start finding devices.'],
      mark: 'disconnected',
      led: 'warning',
      status: 'Finish setup',
      attn: true,
    };
  }
  const mode = currentMode();
  const name = bdi(selfName());
  let d;
  if (mode === 'off') {
    d = { word: 'Not receiving', line: ['Nobody can send to “', name, '” right now. You can still send.'], mark: 'disconnected', led: 'disconnected', ledTone: 'lead', status: 'Not receiving' };
  } else if (mode === 'trusted') {
    d = { word: 'Trusted only', line: ['Visible as “', name, '”. Only devices you trust can send to it.'], mark: 'trusted', led: 'idle', status: 'Trusted devices only' };
  } else {
    d = { word: 'Ready', line: ['Visible as “', name, '” to everyone on your network.'], mark: 'connected', led: 'connected', status: 'Receiving from everyone' };
  }
  const moving = movingSummary();
  const coded = waitingCodes(state.transfers.values());
  if (coded.length) {
    // The other device asks its user now: the code to compare comes first. Turned off,
    // the word still confirms the switch.
    d.line = waitingLine(coded);
    if (mode !== 'off') d.word = 'Waiting';
    if (moving) d.mark = mode === 'off' ? 'draining' : 'busy';
  } else if (moving && mode === 'off') {
    // The word confirms the switch; the mark draws Chimera's "draining": off, still finishing.
    d.line = moving.still;
    d.mark = 'draining';
  } else if (moving) {
    d.word = moving.word;
    d.line = moving.line;
    d.mark = 'busy';
  }
  return d;
}

/** A folder as people say it: the home folder as "~". */
function shortPath(p) {
  const m = /^(\/Users\/[^/]+|\/home\/[^/]+|[A-Za-z]:\\Users\\[^\\]+)(?=[/\\]|$)/.exec(p);
  return m ? `~${p.slice(m[1].length)}` : p;
}

function renderHeader() {
  setText($('#brand-ver'), str(state.env?.version) || str(state.self?.version));
  if (!ui.renaming) setText($('#device-name-text'), selfName());
  const platform = normalizePlatform(state.self?.platform ?? state.env?.os);
  setAvatar($('#self-avatar-mini'), platform, state.self?.kind);
  const mode = currentMode();
  if (mode !== 'off') ui.lastOnMode = mode;
  const group = $('#receive-mode');
  group.dataset.value = mode;
  for (const btn of $$('button[data-mode]', group)) {
    const on = btn.dataset.mode === mode;
    btn.setAttribute('aria-checked', String(on));
    btn.tabIndex = on ? 0 : -1;
  }

  const d = deckState();
  setText($('#state-word'), d.word);
  const line = $('#state-line');
  line.replaceChildren(...d.line);
  line.classList.toggle('attn', Boolean(d.attn));
  const sw = $('#mark-switch');
  if (sw.dataset.state !== d.mark) sw.dataset.state = d.mark;
  sw.setAttribute('aria-pressed', String(mode !== 'off'));
  sw.title = mode === 'off' ? `Turn receiving on (${receiveLabel(ui.lastOnMode)})` : 'Turn receiving off';
  setLed($('#bar-led'), d.led, d.ledTone);
  setText($('#bar-status-text'), d.status);
  $('#bar-status').classList.toggle('attn', Boolean(d.attn));

  // This device: what it is, where it saves, where it listens.
  const id = str(state.self?.short_id);
  setText($('#self-meta'), state.self || state.env ? `${platformLabel(platform)}${id ? ` · ID ${id}` : ''}` : '');
  const dir = str(state.settings?.download_dir);
  const dirEl = $('#self-dir');
  setText(dirEl, dir ? shortPath(dir) : '—');
  dirEl.title = dir;
  const addrs = Array.isArray(state.self?.addresses) ? state.self.addresses.filter(isStr) : [];
  const port = Number(state.self?.port) || Number(state.env?.peer_port) || 0;
  // "203.0.113.23 · port 47474": the numbers in pewter, the rest in lead
  const sep = () => h('span', { class: 'sep' }, ' · ');
  const addrLine = addrs.flatMap((a, i) => (i ? [sep(), a] : [a]));
  if (addrLine.length && port) addrLine.push(h('span', { class: 'sep' }, ' · port '), String(port));
  $('#self-addr').replaceChildren(...addrLine);

  // The same in one line, for small windows (the well is hidden there): name · address · folder.
  const oneLine = state.self || state.settings ? [h('span', { dir: 'auto' }, selfName())] : [];
  if (oneLine.length && addrs.length) oneLine.push(sep(), h('span', { class: 'mono' }, addrs.length > 1 ? `${addrs[0]} +${addrs.length - 1}` : addrs[0]));
  if (oneLine.length && dir) oneLine.push(sep(), 'Saves to ', h('span', { class: 'mono', dir: 'auto', title: dir }, shortPath(dir)));
  $('#deck-self').replaceChildren(...oneLine);
}

/**
 * A short title for a warning from the core (its text is the detail under it), and
 * whether it is an error (networking didn't start) rather than a warning.
 */
function warningTitle(text) {
  if (/couldn.t start networking/i.test(text)) return ['Networking didn’t start', true];
  if (/firewall/i.test(text)) return ['Incoming connections are blocked', false];
  if (/set to Public/i.test(text)) return ['This network is set to Public', false];
  if (/discovery isn.t working/i.test(text)) return ['Automatic discovery isn’t working', false];
  return ['Check your network settings', false];
}

let warningSeq = 0;
let bannersKey = null;

/** The core's warnings as Chimera help items: light · title over the detail · Details (small windows) and Dismiss. */
function renderBanners() {
  const warnings = (Array.isArray(state.env?.warnings) ? state.env.warnings : []).filter(
    (w) => isStr(w) && !ui.dismissedWarnings.has(w),
  );
  // Rebuilt only when the warnings change: no lost focus, no repeated announcements.
  const key = JSON.stringify(warnings);
  if (key === bannersKey) return;
  bannersKey = key;
  const item = (w) => {
    const [title, bad] = warningTitle(w);
    const open = ui.openWarnings.has(w);
    const id = `warning-${++warningSeq}`;
    const more = h(
      'button',
      { type: 'button', class: 'btn quiet small help-more', 'aria-expanded': String(open), 'aria-controls': id },
      open ? 'Hide' : 'Details',
    );
    const el = h(
      'div',
      { class: `help-item${open ? ' open' : ''}`, role: 'status' },
      bad ? led('error', 'brick') : led('warning', 'amber'),
      h('div', null, h('b', null, title), h('p', { id }, w)),
      h(
        'div',
        { class: 'help-btns' },
        more,
        h('button', { type: 'button', class: 'btn small', 'aria-label': `Dismiss – ${title}`, onclick: () => dismissWarning(w) }, 'Dismiss'),
      ),
    );
    more.addEventListener('click', () => {
      const now = !ui.openWarnings.has(w);
      if (now) ui.openWarnings.add(w);
      else ui.openWarnings.delete(w);
      el.classList.toggle('open', now);
      more.setAttribute('aria-expanded', String(now));
      setText(more, now ? 'Hide' : 'Details');
    });
    return [el, bad];
  };
  const items = warnings.map(item);
  const errors = items.filter(([, bad]) => bad).map(([el]) => el);
  const others = items.filter(([, bad]) => !bad).map(([el]) => el);
  $('#banner-warnings').replaceChildren(
    ...(errors.length ? [h('div', { class: 'help bad' }, errors)] : []),
    ...(others.length ? [h('div', { class: 'help' }, others)] : []),
  );
}

function dismissWarning(text) {
  if (inactive()) return;
  ui.dismissedWarnings.add(text);
  try {
    sessionStorage.setItem(WARNINGS_KEY, JSON.stringify([...ui.dismissedWarnings]));
  } catch {
    // Only remembered for this page then.
  }
  const box = $('#banner-warnings');
  const hadFocus = box.contains(document.activeElement);
  renderBanners();
  // The focus doesn't fall back to the top of the page: the next warning, else the switch.
  if (hadFocus) (box.querySelector('.help-btns .btn:not(.help-more)') ?? $('#mark-switch')).focus();
}

function renderTitle() {
  const n = pendingRequests().length;
  document.title = n ? `(${n}) ChimeraLink` : 'ChimeraLink';
  renderActivityCount(n);
}

/** The count on the Activity button: requests waiting for an answer and transfers running. */
function renderActivityCount(requests) {
  let running = 0;
  for (const t of state.transfers.values()) {
    if (!isTerminal(t.state) && !(t.direction === 'in' && t.state === 'pending')) running++;
  }
  const n = requests + running;
  const badge = $('#activity-count');
  badge.hidden = n === 0;
  setText(badge, n ? n.toLocaleString('en-US') : '');
  badge.classList.toggle('attn', requests > 0);
  const parts = [];
  if (requests) parts.push(countLabel(requests, 'request waiting', 'requests waiting'));
  if (running) parts.push(countLabel(running, 'transfer running', 'transfers running'));
  const btn = $('#mode-activity');
  if (parts.length) btn.setAttribute('aria-label', `Activity, ${parts.join(', ')}`);
  else btn.removeAttribute('aria-label');
}

// ---- nearby devices

let helpTimer = 0;

function renderStage() {
  const count = state.peers.length;
  const setup = state.hydrated && state.env?.networking === false;
  const mode = !state.hydrated ? 'loading' : setup ? 'setup' : count ? 'peers' : 'empty';
  const away = reconnecting() && mode !== 'loading'; // nothing is searched for meanwhile
  $('#stage').dataset.mode = mode;
  setText($('#stage-caption'), away ? 'Waiting for ChimeraLink to come back…' : (pick(STAGE_CAPTIONS, mode) ?? ''));
  setLed($('#stage-led'), mode === 'setup' && !away ? 'warning' : 'loading');
  $('#stage-setup-btn').hidden = mode !== 'setup';
  // The help appears once the search has gone on for a while without finding anything.
  if (mode !== 'empty') {
    ui.emptySince = 0;
    clearTimeout(helpTimer);
  } else if (!ui.emptySince) {
    ui.emptySince = Date.now();
    clearTimeout(helpTimer);
    helpTimer = setTimeout(() => invalidate('stage'), HELP_DELAY_MS);
  }
  $('#empty-help').hidden = away || !(mode === 'empty' && Date.now() - ui.emptySince >= HELP_DELAY_MS);
  $('#help-windows').hidden = osName() !== 'windows'; // Windows is no longer a main target
  const trusted = state.peers.filter((p) => p.trusted).length;
  const note = count ? `${count.toLocaleString('en-US')} online${trusted ? ` · ${trusted.toLocaleString('en-US')} trusted` : ''}` : '';
  setText($('#nearby-note'), note);
}

// ---- device rows (the rack)

const tiles = new Map(); // peerId -> row parts

function renderPeers() {
  const grid = $('#peer-grid');
  const now = Date.now();
  const staged = hasStaged();
  const requests = new Map(); // peerId -> its oldest request waiting for an answer
  for (const t of pendingRequests()) if (t.peer?.id && !requests.has(t.peer.id)) requests.set(t.peer.id, t);
  const keep = new Set();
  state.peers.forEach((peer, index) => {
    let tile = tiles.get(peer.id);
    if (!tile) {
      tile = createTile(peer.id);
      tiles.set(peer.id, tile);
    }
    updateTile(tile, peer, now, staged, requests.get(peer.id) ?? null);
    if (grid.children[index] !== tile.el) grid.insertBefore(tile.el, grid.children[index] ?? null);
    keep.add(peer.id);
  });
  for (const [id, tile] of tiles) {
    if (!keep.has(id)) {
      tile.el.remove();
      tiles.delete(id);
    }
  }
  if (dragHoverId && !tiles.has(dragHoverId)) dragHoverId = null;
}

/**
 * A device row (Chimera's rack unit): status light · 8-bit device icon · name over
 * "Linux · Trusted" · address and short ID · status (with Review under "Wants to
 * send" when a request waits) · Send… (the device menu; with items ready to send, it
 * sends them). Every row has the same columns. The row is a drop target, and a click
 * anywhere on it does what Send does.
 */
function createTile(peerId) {
  const light = led('connected');
  const avatar = h('span', { class: 'dev-glyph', 'aria-hidden': 'true' });
  const name = h('div', { class: 'name', dir: 'auto' });
  const owner = h('div', { class: 'owner' });
  const hw = h('div', { class: 'hw' });
  const statusText = h('span', { class: 'status-text' });
  const fill = h('span');
  const bar = h('div', { class: 'pull-bar', 'aria-hidden': 'true', hidden: true }, fill);
  const review = h('button', { type: 'button', class: 'review', hidden: true }, 'Review');
  const status = h('div', { class: 'status' }, statusText, bar, review);
  const btn = h('button', { type: 'button', class: 'btn small peer-btn', 'aria-expanded': 'false' }, 'Send…');
  const el = h(
    'div',
    { class: 'unit peer', role: 'listitem', dataset: { peerId } },
    h('span', { class: 'led-cell' }, light),
    avatar,
    h('div', { class: 'who' }, name, owner),
    hw,
    status,
    h('div', { class: 'acts' }, btn),
  );
  btn.addEventListener('click', () => onPeerClick(peerId, btn));
  review.addEventListener('click', () => {
    const t = pendingRequests().find((r) => r.peer?.id === peerId);
    if (t) runAction('review', t.id);
  });
  el.addEventListener('click', (e) => {
    if (e.target instanceof Element && e.target.closest('button')) return; // the buttons do their own
    if (String(window.getSelection?.() ?? '')) return; // selecting the address, not choosing the device
    onPeerClick(peerId, btn);
  });
  return { el, btn, review, light, avatar, name, owner, hw, status, statusText, bar, fill, keys: {} };
}

/** A device's address without the usual device port ("203.0.113.20" for "203.0.113.20:47474"). */
function hostOf(address) {
  const a = str(address);
  const suffix = `:${Number(state.env?.peer_port) || 47474}`;
  return a.endsWith(suffix) ? a.slice(0, -suffix.length) : a;
}

/** The status light of a device row: a send's code to check, what moves, the last result, a request, then whether it receives. */
function rowLight(peer, st) {
  if (st.code) return ['waiting', 'amber'];
  switch (st.ring) {
    case 'progress':
      return ['busy', ''];
    case 'spin':
      return st.waiting ? ['waiting', 'amber'] : ['loading', ''];
    case 'full':
      return ['ok', ''];
    case 'error':
      return ['error', ''];
    default:
      break;
  }
  if (st.tone === 'accent') return ['waiting', 'amber']; // wants to send
  if (peer.receive === 'off') return ['disconnected', 'lead'];
  if (peer.receive === 'trusted') return ['idle', ''];
  return ['connected', ''];
}

function updateTile(tile, peer, now, staged, request) {
  const platform = normalizePlatform(peer.platform);
  const off = peer.receive === 'off';
  const busy = (ui.localWork.get(peer.id) ?? 0) > 0;
  const st = peerStatus(peer.id, state.transfers.values(), ui.flash.get(peer.id), now, busy);
  const name = nameOf(peer);
  setAvatar(tile.avatar, platform, peer.kind);
  tile.el.classList.toggle('off', off);
  setText(tile.name, name);
  tile.name.title = name;
  const ownerKey = `${platform}\u0000${peer.trusted ? 1 : 0}`;
  if (tile.keys.owner !== ownerKey) {
    tile.keys.owner = ownerKey;
    tile.owner.replaceChildren(platformLabel(platform), ...(peer.trusted ? [' · ', h('span', { class: 'trusted' }, 'Trusted')] : []));
  }
  const hwParts = [hostOf(peer.address), str(peer.short_id)].filter(Boolean);
  const hw = hwParts.join(' · ');
  if (tile.keys.hw !== hw) {
    // address and ID in pewter, the separator in lead (the text reads "203.0.113.20 · B2B2-B2B2")
    tile.keys.hw = hw;
    tile.hw.replaceChildren(...hwParts.flatMap((part, i) => (i ? [h('span', { class: 'sep' }, ' · '), part] : [part])));
    tile.hw.title = hw;
  }

  let label = st.label;
  let tone = pick(STATUS_TONES, st.tone) ?? '';
  if (!label) {
    if (off) [label, tone] = ['Not receiving', 'lead'];
    else if (peer.receive === 'trusted') [label, tone] = ['Trusted only', ''];
    else [label, tone] = ['Ready', ''];
  }
  // Waiting for the other device's answer: the code its screen must show, in mono.
  const statusKey = `${label}\u0000${st.code}`;
  if (tile.keys.status !== statusKey) {
    tile.keys.status = statusKey;
    if (st.code) tile.statusText.replaceChildren('Waiting · ', h('span', { class: 'code' }, st.code));
    else tile.statusText.textContent = label;
  }
  tile.status.title = st.code ? `Check that ${name} shows the code ${st.code}.` : '';
  if (tile.status.dataset.tone !== tone) tile.status.dataset.tone = tone;
  const moving = st.ring === 'progress';
  tile.bar.hidden = !moving;
  if (moving) tile.fill.style.setProperty('--p', Math.min(1, Math.max(0, Number(st.fraction) || 0)).toFixed(4));
  const [lightState, lightTone] = rowLight(peer, st);
  setLed(tile.light, lightState, lightTone);

  // Answered (the request dialog gives the focus back to Review): the focus stays on the row.
  if (!request && document.activeElement === tile.review) tile.btn.focus();
  tile.review.hidden = !request;
  if (request) tile.review.setAttribute('aria-label', `Review – ${name} wants to send you ${request.kind === 'text' ? 'a text' : transferTitle(request)}`);

  const text = staged ? 'Send' : 'Send…';
  setText(tile.btn, text);
  tile.btn.classList.toggle('primary', staged && !off);
  const parts = [name, platformLabel(platform)];
  if (peer.trusted) parts.push('trusted');
  parts.push(st.code ? `waiting for an answer, code ${st.code}` : label);
  if (staged && !off) parts.push('sends the items that are ready');
  tile.btn.setAttribute('aria-label', `${text} – ${parts.join(', ')}`);
  tile.btn.setAttribute('aria-haspopup', staged ? 'false' : 'dialog');
  tile.btn.title = staged && !off ? `Send the items that are ready to ${name}` : '';
}

function bumpLocalWork(peerId, delta) {
  const n = Math.max(0, (ui.localWork.get(peerId) ?? 0) + delta);
  if (n) ui.localWork.set(peerId, n);
  else ui.localWork.delete(peerId);
  invalidate('peers');
}

function onPeerClick(peerId, anchor) {
  if (inactive()) return;
  const peer = findPeer(peerId);
  if (!peer) return;
  if (hasStaged()) {
    sendStagedTo(peer);
    return;
  }
  if (ui.popover?.peerId === peerId) {
    closePopover(true);
    return;
  }
  openPopover(peer, anchor);
}

// ---- the device menu (a popover; a sheet in narrow windows)

function openPopover(peer, anchor) {
  closePopover(false);
  const el = h('div', { class: 'popover', role: 'dialog', 'aria-label': `${nameOf(peer, 'Device')} options` });
  const narrow = window.matchMedia(NARROW).matches;
  const scrim = narrow ? h('div', { class: 'popover-scrim', onclick: () => closePopover(true) }) : null;
  ui.popover = { peerId: peer.id, el, anchor, scrim, key: popoverKey(peer) };
  fillPopover(el, peer);
  if (scrim) document.body.append(scrim);
  document.body.append(el);
  el.addEventListener('focusout', (e) => {
    const next = e.relatedTarget;
    if (next instanceof Node && !el.contains(next) && next !== anchor) closePopover(false);
  });
  el.addEventListener('keydown', onPopoverKey);
  anchor.setAttribute('aria-expanded', 'true');
  positionPopover();
  el.querySelector('button:not(:disabled)')?.focus();
}

function fillPopover(el, peer) {
  const name = nameOf(peer);
  const platform = normalizePlatform(peer.platform);
  const off = peer.receive === 'off';
  const head = h(
    'div',
    { class: 'menu-head' },
    h('div', { class: 'menu-name', dir: 'auto', title: name }, name),
    h('div', { class: 'menu-sub' }, platformLabel(platform), ...(peer.trusted ? [' · ', h('span', { class: 'trusted' }, 'Trusted')] : [])),
  );
  let note = null;
  if (off) note = h('p', { class: 'menu-note' }, 'This device isn’t receiving files right now.');
  else if (peer.receive === 'trusted') note = h('p', { class: 'menu-note' }, 'This device only accepts files from devices it trusts.');
  const item = (label, action, disabled = false) =>
    h(
      'button',
      {
        type: 'button',
        class: 'menu-item',
        disabled,
        onclick: () => {
          closePopover(true);
          action();
        },
      },
      label,
    );
  const sep = () => h('div', { class: 'menu-sep', role: 'separator' });
  const id = peer.id;
  const menu = h(
    'div',
    { class: 'menu-items', role: 'group', 'aria-label': 'Actions' },
    item('Send Files…', () => pickAndSend('files', id), off),
    item('Send Folder…', () => pickAndSend('folder', id), off),
    item('Send Text…', () => openSendText(id), off),
    item('Send Clipboard', () => sendClipboard(id), off),
    sep(),
    item(peer.trusted ? 'Stop trusting' : 'Trust this device', () => setTrust(id, !peer.trusted)),
  );
  const details = h(
    'dl',
    { class: 'kv menu-details', 'aria-label': 'Details' },
    kvRows([
      ['Address', str(peer.address) || '—'],
      // The full ID in the tooltip, as Settings → About does for this device.
      ['Device ID', str(peer.short_id) || '—', { title: str(peer.id) || null }],
      // The device's key, to compare with its Settings → About before trusting it.
      ['Fingerprint', str(peer.fingerprint) || '—', { title: `Check that ${name} shows this fingerprint under Settings → About.` }],
      ['Version', str(peer.version) || '—'],
      ['Found', sourceLabel(peer.source)],
    ]),
  );
  el.replaceChildren(...[head, note, sep(), menu, sep(), details].filter(Boolean));
}

/**
 * Up and Down (Home, End) move between the menu's actions. Tab leaves the menu as if
 * it sat right after its button (the menu itself is at the end of the page): Tab goes
 * on to what follows the button, Shift+Tab back to the button.
 */
function onPopoverKey(e) {
  const pop = ui.popover;
  if (!pop) return;
  if (e.key === 'Tab') {
    if (e.shiftKey) e.preventDefault();
    // From the button, the browser's own Tab (not prevented) moves on to the next control.
    closePopover(true);
    return;
  }
  const items = $$('.menu-item:not(:disabled)', pop.el);
  if (!items.length) return;
  const i = items.indexOf(document.activeElement);
  let next;
  if (e.key === 'ArrowDown') next = i < 0 ? 0 : (i + 1) % items.length;
  else if (e.key === 'ArrowUp') next = i < 0 ? items.length - 1 : (i - 1 + items.length) % items.length;
  else if (e.key === 'Home') next = 0;
  else if (e.key === 'End') next = items.length - 1;
  else return;
  e.preventDefault();
  items[next].focus();
}

function positionPopover() {
  const pop = ui.popover;
  if (!pop) return;
  if (!pop.anchor.isConnected) {
    closePopover(false);
    return;
  }
  const narrow = window.matchMedia(NARROW).matches;
  pop.el.classList.toggle('sheet', narrow);
  if (narrow) {
    pop.el.style.left = '';
    pop.el.style.top = '';
    pop.el.style.maxHeight = '';
    return;
  }
  // Never over the header bar (it stays on top of the page), and in the macOS app never
  // in the title-bar strip, which takes the clicks in the top 28 px. A menu taller than
  // the room left scrolls inside.
  const minTop = Math.max(Math.round($('#topbar').getBoundingClientRect().bottom) + 8, document.documentElement.classList.contains('shell-mac') ? 36 : 12);
  pop.el.style.maxHeight = `${Math.max(120, window.innerHeight - minTop - 12)}px`;
  const { left, top } = popoverPlacement(
    pop.anchor.getBoundingClientRect(),
    pop.el.offsetWidth,
    pop.el.offsetHeight,
    document.documentElement.clientWidth,
    window.innerHeight,
    minTop,
  );
  pop.el.style.left = `${Math.round(left)}px`;
  pop.el.style.top = `${Math.round(top)}px`;
}

/**
 * Below the button with the right edges lined up, else above it, else beside it (left,
 * then right), else clamped; never above minTop.
 */
function popoverPlacement(r, w, ht, vw, vh, minTop = 12) {
  const m = 12;
  const gap = 6;
  const clamp = (v, lo, hi) => Math.max(lo, Math.min(v, hi));
  const alignedLeft = clamp(r.right - w, m, Math.max(m, vw - w - m));
  if (r.bottom + gap + ht <= vh - m) return { left: alignedLeft, top: Math.max(minTop, r.bottom + gap) };
  if (r.top - gap - ht >= minTop) return { left: alignedLeft, top: r.top - gap - ht };
  const sideTop = clamp(r.top + r.height / 2 - ht / 2, minTop, Math.max(minTop, vh - ht - m));
  if (r.left - gap - w >= m) return { left: r.left - gap - w, top: sideTop };
  if (r.right + gap + w <= vw - m) return { left: r.right + gap, top: sideTop };
  return { left: alignedLeft, top: Math.max(minTop, vh - ht - m) };
}

function closePopover(restoreFocus) {
  const pop = ui.popover;
  if (!pop) return;
  ui.popover = null;
  pop.el.remove();
  pop.scrim?.remove();
  pop.anchor.setAttribute('aria-expanded', 'false');
  if (restoreFocus && pop.anchor.isConnected) pop.anchor.focus();
}

function popoverKey(peer) {
  return JSON.stringify(['name', 'platform', 'kind', 'trusted', 'receive', 'address', 'short_id', 'fingerprint', 'version', 'source'].map((k) => peer[k] ?? null));
}

function renderPopover() {
  const pop = ui.popover;
  if (!pop) return;
  const peer = findPeer(pop.peerId);
  if (!peer || hasStaged()) {
    closePopover(false);
    return;
  }
  const key = popoverKey(peer);
  if (pop.key !== key) {
    pop.key = key;
    const focusIndex = $$('button', pop.el).indexOf(document.activeElement);
    fillPopover(pop.el, peer);
    if (focusIndex >= 0) $$('button', pop.el)[focusIndex]?.focus();
  }
  positionPopover();
}

// ---- staged items

function hasStaged() {
  return (state.staged?.items?.length ?? 0) > 0 || ui.browserStaged.length > 0;
}

function renderStaged() {
  const bar = $('#staged-bar');
  const server = Array.isArray(state.staged?.items) ? state.staged.items.filter(isObj) : [];
  const local = summarizeRoots(ui.browserStaged);
  const items = [...server, ...local];
  document.body.classList.toggle('has-staged', items.length > 0);
  // Items to send (or being read to be) bring the Devices view forward: they wait for a device there.
  const showing = items.length > 0 || ui.stagingReads > 0;
  if (showing && !ui.stagedShown && !inactive()) showView('devices');
  ui.stagedShown = showing;
  if (!showing) {
    bar.hidden = true;
    return;
  }
  const chips = $('#staged-chips');
  if (!items.length) {
    setText($('#staged-summary'), 'Adding items…');
    setText($('#staged-hint'), '');
    chips.replaceChildren();
    bar.hidden = false;
    return;
  }
  const total = (Number(state.staged?.total_bytes) || 0) + local.reduce((sum, i) => sum + i.size, 0);
  setText($('#staged-summary'), `${countLabel(items.length, 'item', 'items')} – ${formatBytes(total)} ready to send.`);
  setText($('#staged-hint'), state.peers.length ? 'Choose a device.' : 'Waiting for a device to appear…');
  const shown = items.slice(0, 6).map((item) =>
    h(
      'li',
      { class: 'chip', title: cleanLabel(item.name) },
      chi(item.dir ? 'folder' : 'file'),
      h('span', { class: 'chip-name', dir: 'auto' }, cleanLabel(item.name) || 'Untitled'),
      h('span', { class: 'chip-size' }, formatBytes(item.size)),
    ),
  );
  if (items.length > 6) shown.push(h('li', { class: 'chip chip-more' }, `+${items.length - 6} more`));
  chips.replaceChildren(...shown);
  bar.hidden = false;
}

function flashStagedBar() {
  const bar = $('#staged-bar');
  if (bar.hidden) return;
  bar.classList.remove('flash');
  void bar.offsetWidth; // restart the animation
  bar.classList.add('flash');
  bar.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}

async function clearStaged() {
  if (inactive()) return;
  const hadServer = (state.staged?.items?.length ?? 0) > 0;
  ui.browserStaged = [];
  invalidate('staged', 'peers');
  if (!hadServer) return;
  try {
    await del('/api/local/stage');
    state.staged = null;
  } catch (err) {
    toastError(err);
  }
  invalidate('staged', 'peers');
}

// ---- activity (Chimera's ledger)

const rows = new Map(); // transfer id -> row parts

// The status light of a transfer row (.chi-led state and colour), by transfer state.
const ROW_LIGHTS = {
  pending: ['waiting', 'amber'],
  waiting: ['waiting', 'amber'],
  preparing: ['loading', ''],
  transferring: ['busy', ''],
  done: ['ok', 'lead'], // finished: quiet, not as loud as what waits for the user
  declined: ['error', 'brick'],
  failed: ['error', 'brick'],
  cancelled: ['disconnected', 'lead'],
};

/** Requests waiting for an answer first, then transfers still running, then finished ones; newest first in each. */
function sortedTransfers() {
  const time = (t) => parseTime(t.created_at) || 0;
  const rank = (t) => (t.direction === 'in' && t.state === 'pending' ? 0 : isTerminal(t.state) ? 2 : 1);
  return [...state.transfers.values()].sort((a, b) => rank(a) - rank(b) || time(b) - time(a) || (a.id < b.id ? -1 : 1));
}

function renderActivity() {
  const all = sortedTransfers();
  const shown = ui.showAllActivity ? all : all.slice(0, ACTIVITY_LIMIT);
  const list = $('#activity-list');
  const keep = new Set();
  const now = Date.now();
  shown.forEach((t, index) => {
    let row = rows.get(t.id);
    if (!row) {
      row = createRow(t.id);
      rows.set(t.id, row);
    }
    updateRow(row, t, now);
    if (list.children[index] !== row.el) list.insertBefore(row.el, list.children[index] ?? null);
    keep.add(t.id);
  });
  for (const [id, row] of rows) {
    if (!keep.has(id)) {
      row.el.remove();
      rows.delete(id);
    }
  }
  list.hidden = shown.length === 0;
  $('#activity-empty').hidden = all.length > 0 || !state.hydrated;
  $('#activity-clear').hidden = !all.some((t) => isTerminal(t.state));
  const waiting = all.filter((t) => t.direction === 'in' && t.state === 'pending').length;
  const running = all.filter((t) => !isTerminal(t.state)).length - waiting;
  const note = [waiting ? `${waiting.toLocaleString('en-US')} waiting for you` : '', running ? `${running.toLocaleString('en-US')} running` : '']
    .filter(Boolean)
    .join(' · ');
  setText($('#activity-note'), note || (all.length ? 'Sent and received on this device' : ''));
  const more = $('#activity-more');
  more.hidden = all.length <= ACTIVITY_LIMIT;
  setText(more, ui.showAllActivity ? 'Show less' : `Show all ${all.length}`);
}

/**
 * A ledger row (Chimera's .ledger): status light · what it is (8-bit icon) · the title
 * over who, size and when · the state and the actions on the right. A third line only
 * for the code of a send waiting for the other device's answer, progress, a reason
 * (failed, declined, cancelled) or the upload hint.
 */
function createRow(id) {
  const light = led('idle');
  const iconWrap = h('span', { class: 'act-icon', 'aria-hidden': 'true' });
  const titleBox = h('div', { class: 'act-title-box' });
  const sub = h('div', { class: 'act-sub' });
  const code = h('div', { class: 'act-code', hidden: true });
  const fill = h('span');
  const bar = h('div', { class: 'pull-bar', role: 'progressbar', 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-label': 'Progress' }, fill);
  const stats = h('span', { class: 'act-stats' });
  const progress = h('div', { class: 'act-progress' }, bar, stats);
  const reason = h('div', { class: 'act-reason' });
  const hint = h('div', { class: 'act-hint' }, 'Keep this window open until sending finishes.');
  const stateLine = h('div', { class: 'act-state' });
  const actions = h('div', { class: 'act-actions' });
  const el = h(
    'li',
    { class: 'act', dataset: { id } },
    h('span', { class: 'act-led' }, light),
    iconWrap,
    h('div', { class: 'act-main' }, titleBox, sub, code, progress, reason, hint),
    h('div', { class: 'act-side' }, stateLine, actions),
  );
  return { id, el, light, iconWrap, titleBox, title: null, sub, code, bar, fill, stats, progress, reason, stateLine, hint, actions, keys: {} };
}

/** The 8-bit icon of what a transfer carries: a text, a link, folders (any of its items), or files. */
function contentIcon(t) {
  if (t.kind === 'text') return singleURL(t.text) ? 'link' : 'file-text';
  return t.items.some((item) => item?.dir) ? 'folder' : 'file';
}

function updateRow(row, t, now) {
  row.el.dataset.dir = t.direction;
  row.el.dataset.state = t.state;
  const [lightState, lightTone] = pick(ROW_LIGHTS, t.state) ?? ['idle', ''];
  setLed(row.light, lightState, lightTone);
  const iconName = contentIcon(t);
  if (row.keys.icon !== iconName) {
    row.keys.icon = iconName;
    row.iconWrap.replaceChildren(chi(iconName));
  }
  updateRowTitle(row, t);
  updateRowSub(row, t, now);
  // A send waiting for the other device's answer: the code its screen must show.
  const code = t.direction === 'out' && t.state === 'waiting' ? verifyCodeOf(t) : '';
  const codeKey = code ? `${code}\u0000${peerName(t)}` : '';
  if (row.keys.code !== codeKey) {
    row.keys.code = codeKey;
    row.code.replaceChildren(...(code ? ['Code ', h('span', { class: 'code' }, code), ' · Check that ', bdi(peerName(t)), ' shows the same code.'] : []));
  }
  row.code.hidden = !code;
  const moving = t.state === 'transferring';
  row.progress.hidden = !moving;
  if (moving) {
    const f = transferFraction(t);
    row.fill.style.setProperty('--p', f.toFixed(4));
    row.bar.setAttribute('aria-valuenow', String(Math.floor(f * 100)));
    setText(row.stats, progressStats(t, f));
  }
  const [label, tone, why] = stateLabel(t);
  setText(row.stateLine, label);
  row.stateLine.dataset.tone = tone;
  row.reason.hidden = !why;
  setText(row.reason, why);
  row.reason.dataset.tone = tone;
  row.hint.hidden = !(uploads.has(t.id) && !isTerminal(t.state));
  const actions = actionsFor(t);
  const context = transferTitle(t);
  const key = `${actions.map((a) => `${a.id}:${a.label}`).join('|')}\u0000${context}`;
  if (row.keys.actions !== key) {
    row.keys.actions = key;
    const hadFocus = row.actions.contains(document.activeElement);
    row.actions.replaceChildren(...actions.map((a) => actionButton(a, t.id, context)));
    // The answered request's buttons are gone: the focus goes to what the row offers now.
    if (hadFocus) row.actions.querySelector('button')?.focus();
  }
}

function updateRowTitle(row, t) {
  const isText = t.kind === 'text';
  if (row.keys.textTitle !== isText || !row.title) {
    row.keys.textTitle = isText;
    row.title = isText
      ? h('button', { type: 'button', class: 'act-title', dir: 'auto', onclick: () => showTextNow(row.id) })
      : h('span', { class: 'act-title', dir: 'auto' });
    row.titleBox.replaceChildren(row.title);
  }
  setText(row.title, transferTitle(t));
  row.title.title = isText ? textPreview(t.text, 300) : itemNamesTooltip(t);
}

/** The first item names of a transfer, one per line, and how many more there are. */
function itemNamesTooltip(t) {
  const names = t.items.map((i) => cleanLabel(i?.name)).filter(Boolean).slice(0, 20);
  const more = itemCount(t) - names.length;
  if (names.length && more > 0) names.push(`and ${more.toLocaleString('en-US')} more`);
  return names.join('\n');
}

function updateRowSub(row, t, now) {
  const name = peerName(t);
  let size;
  if (t.kind === 'text') size = singleURL(t.text) ? 'Link' : 'Text';
  else {
    size = formatBytes(t.total_bytes);
    if (Number(t.file_count) > 1) size += ` · ${countLabel(t.file_count, 'file', 'files')}`;
  }
  const when = relativeTime(t.finished_at || t.created_at, now);
  const key = `${t.direction}\u0000${name}\u0000${size}\u0000${when}`;
  if (row.keys.sub === key) return;
  row.keys.sub = key;
  row.sub.replaceChildren(t.direction === 'out' ? 'To ' : 'From ', bdi(name), ` · ${size}`, when ? ` · ${when}` : '');
}

function progressStats(t, f) {
  const parts = [`${Math.floor(f * 100)}%`, `${formatBytes(t.done_bytes)} of ${formatBytes(t.total_bytes)}`];
  const speed = formatSpeed(t.bytes_per_sec);
  if (speed) parts.push(speed);
  const eta = formatETA(transferETA(t));
  if (eta) parts.push(eta);
  return parts.join(' · ');
}

/** A transfer's state for its row: [label (the right column), tone, reason (a line of its own)]. */
function stateLabel(t) {
  const reason = isStr(t.reason) ? t.reason : '';
  switch (t.state) {
    case 'preparing':
      return ['Preparing…', '', ''];
    case 'waiting':
      return ['Waiting for the other device to accept…', 'accent', ''];
    case 'pending':
      return ['Waiting for you to accept', 'accent', ''];
    case 'transferring':
      return [t.direction === 'out' ? 'Sending…' : 'Receiving…', 'active', ''];
    case 'done':
      if (t.direction === 'out') return ['Sent', 'success', ''];
      return [t.auto_accepted ? 'Received automatically' : 'Received', 'success', ''];
    case 'declined':
      return ['Declined', 'danger', reason];
    case 'failed':
      return ['Failed', 'danger', reason];
    case 'cancelled':
      return ['Cancelled', '', reason];
    default:
      return [str(t.state), '', ''];
  }
}

function actionsFor(t) {
  const out = [];
  if (t.direction === 'in' && t.state === 'pending') {
    out.push({ id: 'review', label: 'Review', primary: true });
    out.push({ id: 'decline', label: 'Decline' });
  } else if (!isTerminal(t.state)) {
    out.push({ id: 'cancel', label: 'Cancel', danger: true });
  }
  if (t.kind === 'text') {
    if (t.state === 'done' || t.direction === 'out') {
      if (singleURL(t.text)) out.push({ id: 'openlink', label: 'Open link' });
      if (isStr(t.text)) out.push({ id: 'copy', label: 'Copy' });
    }
  } else if (t.direction === 'in' && t.state === 'done') {
    out.push({ id: 'reveal', label: revealLabel(osName()) });
    // "Open" opens the first saved item: only offered when that is all there is.
    if (itemCount(t) === 1) out.push({ id: 'open', label: 'Open' });
  }
  return out;
}

/** A row action; the accessible name says which item it acts on ("Open – Photos"). */
function actionButton(a, transferId, context) {
  const cls = `btn small${a.primary ? ' primary' : ''}${a.danger ? ' danger' : ''}`;
  return h(
    'button',
    { type: 'button', class: cls, 'aria-label': `${a.label} – ${context}`, onclick: () => runAction(a.id, transferId) },
    h('span', null, a.label),
  );
}

async function runAction(action, id) {
  const t = state.transfers.get(id);
  if (!t || inactive()) return;
  const base = `/api/local/transfers/${enc(id)}`;
  try {
    switch (action) {
      case 'review':
        ui.snoozed.delete(id);
        ui.forcedRequest = id;
        renderRequests();
        break;
      case 'decline':
        await post(`${base}/decline`);
        break;
      case 'cancel':
        await post(`${base}/cancel`);
        break;
      case 'reveal':
        await post(`${base}/reveal`);
        break;
      case 'open':
        await post(`${base}/open`);
        break;
      case 'copy':
        await copyTransferText(t);
        break;
      case 'openlink':
        await openLink(singleURL(t.text));
        break;
      default:
        break;
    }
  } catch (err) {
    toastError(err);
  }
}

async function clearActivity() {
  if (inactive()) return;
  try {
    await del('/api/local/transfers');
    clearFinishedLocal();
  } catch (err) {
    toastError(err);
  }
}

// ---- incoming requests

function pendingRequests() {
  const time = (t) => parseTime(t.created_at) || 0;
  return [...state.transfers.values()]
    .filter((t) => t.direction === 'in' && t.state === 'pending' && !ui.decided.has(t.id))
    .sort((a, b) => time(a) - time(b));
}

function renderRequests() {
  const dlg = $('#dlg-request');
  const all = pendingRequests();
  const pendingIds = new Set(all.map((t) => t.id));
  for (const set of [ui.snoozed, ui.decided]) {
    for (const id of set) {
      const t = state.transfers.get(id);
      if (!t || t.state !== 'pending') set.delete(id);
    }
  }
  if (ui.forcedRequest && !pendingIds.has(ui.forcedRequest)) ui.forcedRequest = null;
  const queue = all.filter((t) => !ui.snoozed.has(t.id));
  let current = null;
  if (ui.forcedRequest) current = all.find((t) => t.id === ui.forcedRequest) ?? null;
  if (!current) current = queue.find((t) => t.id === ui.currentRequest) ?? queue[0] ?? null;
  renderTitle();
  if (!current || inactive()) {
    ui.currentRequest = null;
    closeDialog(dlg);
    return;
  }
  if (ui.currentRequest !== current.id) {
    ui.currentRequest = current.id;
    fillRequest(current);
  }
  const others = queue.filter((t) => t.id !== current.id).length;
  const queueNote = $('#req-queue');
  queueNote.hidden = others === 0;
  setText(queueNote, `${countLabel(others, 'more request', 'more requests')} waiting`);
  openDialog(dlg);
}

function fillRequest(t) {
  const name = peerName(t);
  setAvatar($('#req-avatar'), t.peer?.platform, t.peer?.kind);
  setText($('#req-name'), name);
  $('#req-trusted').hidden = !t.trusted;
  const isText = t.kind === 'text';
  const url = isText ? singleURL(t.text) : null;
  setText($('#req-desc'), isText ? (url ? 'wants to send you a link' : 'wants to send you a text') : 'wants to send you');
  const items = t.items.filter(isObj);
  // The snapshot lists only the first items; item_count says how many there are.
  const count = Math.max(itemCount(t), items.length);
  const shown = items.slice(0, 5);
  const list = $('#req-items');
  list.hidden = isText || items.length === 0;
  list.replaceChildren(
    ...shown.map((item) =>
      h(
        'li',
        null,
        chi(item.dir ? 'folder' : 'file'),
        h('span', { class: 'req-item-name', dir: 'auto', title: cleanLabel(item.name) }, cleanLabel(item.name) || 'Untitled'),
        h('span', { class: 'req-item-size' }, itemDetail(item)),
      ),
    ),
  );
  if (count > shown.length && shown.length) list.append(h('li', { class: 'more' }, `+${(count - shown.length).toLocaleString('en-US')} more`));
  const textBox = $('#req-text');
  textBox.hidden = !isText;
  setText(textBox, isText ? str(t.text).slice(0, 4000) : '');
  const total = $('#req-total');
  total.hidden = isText;
  let line = countLabel(count, 'item', 'items');
  if (Number(t.file_count) > count) line += ` · ${countLabel(t.file_count, 'file', 'files')}`;
  setText(total, `${line} · ${formatBytes(t.total_bytes)} in total`);
  setText($('#req-code'), verifyCodeOf(t) || '— —'); // this transfer's code (both screens show it)
  $('#req-code-hint').replaceChildren('Check that it matches the code shown on ', bdi(name), '.');
  $('#req-trust-row').hidden = Boolean(t.trusted);
  $('#req-trust').checked = false;
  $('#req-trust-label').replaceChildren('Always accept from ', bdi(name));
  setRequestButtons(true);
}

function setRequestButtons(enabled) {
  $('#req-accept').disabled = !enabled;
  $('#req-decline').disabled = !enabled;
}

function snoozeRequest() {
  const id = ui.currentRequest;
  if (id) {
    ui.snoozed.add(id);
    if (ui.forcedRequest === id) ui.forcedRequest = null;
  }
  ui.currentRequest = null;
  renderRequests();
}

async function decideRequest(accept) {
  const id = ui.currentRequest;
  if (!id || inactive()) return;
  const trust = accept && !$('#req-trust-row').hidden && $('#req-trust').checked;
  setRequestButtons(false);
  try {
    const base = `/api/local/transfers/${enc(id)}`;
    if (accept) await post(`${base}/accept`, { trust });
    else await post(`${base}/decline`);
    ui.decided.add(id);
  } catch (err) {
    toastError(err);
  } finally {
    if (ui.forcedRequest === id) ui.forcedRequest = null;
    if (ui.currentRequest === id) ui.currentRequest = null;
    renderRequests();
  }
}

// ---- received text

function queueText(id) {
  const t = state.transfers.get(id);
  if (!t || ui.textShown.has(id) || t.direction !== 'in' || t.kind !== 'text' || t.state !== 'done') return;
  ui.textShown.add(id);
  ui.textQueue.push(id);
  invalidate('texts');
}

/** Shows a text transfer's full text (from the activity list). */
function showTextNow(id) {
  if (!state.transfers.has(id)) return;
  ui.textQueue = [id, ...ui.textQueue.filter((x) => x !== id)];
  ui.textShown.add(id);
  const dlg = $('#dlg-text');
  ui.currentText = null;
  closeDialog(dlg);
  renderTexts();
}

function renderTexts() {
  const dlg = $('#dlg-text');
  if (ui.currentText && dlg.open && state.transfers.has(ui.currentText)) return;
  ui.textQueue = ui.textQueue.filter((id) => state.transfers.has(id));
  const next = inactive() ? undefined : ui.textQueue.shift();
  if (!next) {
    ui.currentText = null;
    closeDialog(dlg);
    return;
  }
  ui.currentText = next;
  fillText(state.transfers.get(next));
  openDialog(dlg);
}

function fillText(t) {
  const name = peerName(t);
  const incoming = t.direction === 'in';
  const url = singleURL(t.text);
  setAvatar($('#txt-avatar'), t.peer?.platform, t.peer?.kind);
  setText($('#txt-name'), incoming ? name : `To ${name}`);
  setText($('#txt-sub'), incoming ? (url ? 'sent you a link' : 'sent you a text') : url ? 'You sent a link' : 'You sent a text');
  setText($('#txt-body'), str(t.text));
  $('#txt-open').hidden = !url;
  $('#txt-copied').hidden = !(incoming && state.settings?.copy_text_to_clipboard);
}

async function copyTransferText(t) {
  const text = str(t?.text);
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    await post(`/api/local/transfers/${enc(t.id)}/copy`);
  }
  toast('Copied to clipboard.', 'success');
}

async function openLink(url) {
  if (!url) return;
  try {
    await post('/api/local/open-url', { url });
  } catch (err) {
    if (!bridge) throw err;
    await callBridge('openExternal', { url });
  }
}

// ---- render: Blender files on your computers (docs/SPEC.md §9.9)

/** Whether the Render mode button shows. */
function renderAvailable() {
  return Boolean(state.env?.blender) || state.renders.size > 0 || Boolean(state.settings?.render_enabled);
}

/** Shows or hides the Render mode button (and the Rendering settings panel). */
function renderRenderTab() {
  const on = renderAvailable();
  $('#mode-render').hidden = !on;
  $('#set-render').hidden = !on;
  if (!on && ui.view === 'render') showView('devices');
}

/** Applies a "render" event: a job this computer started. */
function upsertRender(v) {
  if (!isObj(v) || !isStr(v.id)) return;
  const held = state.renders.get(v.id);
  if (held && isStaleSnapshot(held, v)) return;
  state.renders.set(v.id, v);
  invalidate('render', 'rendertab');
}

/** The renders newest first. */
function sortedRenders() {
  return [...state.renders.values()].sort((a, b) => (parseTime(b.started_at) || 0) - (parseTime(a.started_at) || 0));
}

function fileBase(path) {
  const name = str(path).split(/[\\/]/).pop() ?? '';
  return name.replace(/\.blend$/i, '');
}

/** Where the frames go: the folder chosen, or "<download dir>/<name> frames". */
function renderOutText() {
  if (ui.render.outDir) return ui.render.outDir;
  const dir = str(state.settings?.download_dir);
  if (!ui.render.file) return dir ? `${dir}/<file name> frames` : '—';
  return dir ? `${dir}/${fileBase(ui.render.file)} frames` : '—';
}

/** Loads the computers a render can use (at most once a minute unless forced). */
async function loadRenderCandidates(force = false) {
  const r = ui.render;
  if (r.loadingPcs || (!force && r.pcsAt && Date.now() - r.pcsAt < 60000)) return;
  r.loadingPcs = true;
  invalidate('render');
  try {
    const list = await post('/api/local/render/candidates');
    r.pcs = Array.isArray(list) ? list.filter((c) => isObj(c) && isStr(c.id)) : [];
    r.pcsAt = Date.now();
    if (!r.picked) {
      // At first every computer that can render is ticked.
      r.picked = new Set(r.pcs.filter((c) => c.enabled).map((c) => c.id));
    }
  } catch (err) {
    toastError(err, 'Couldn’t list the computers.');
  } finally {
    r.loadingPcs = false;
    invalidate('render');
  }
}

/** Chooses the .blend file: the app's picker, the core's, or a typed path. */
async function chooseRenderFile() {
  if (ui.picking || inactive()) return;
  ui.picking = true;
  try {
    let paths = null;
    if (bridge) {
      try {
        paths = pathsOf(await callBridge('pickFiles'));
      } catch (err) {
        console.warn('ChimeraLink: the app picker failed', err);
      }
    }
    if (paths === null && state.env?.native_pick !== false) {
      try {
        paths = pathsOf(await post('/api/local/pick', { mode: 'render-file' }));
      } catch (err) {
        if (!(err instanceof ApiError && err.status === 501)) {
          toastError(err);
          return;
        }
      }
    }
    if (paths === null) {
      // No picker here: type the path.
      $('#rn-path-form').hidden = false;
      $('#rn-path-input').focus();
      return;
    }
    if (paths.length) await setRenderFile(paths[0]);
  } finally {
    ui.picking = false;
  }
}

/** Uses path as the file to render and reads its scene. */
async function setRenderFile(path) {
  const r = ui.render;
  if (!/\.blend$/i.test(path)) {
    setRenderError('Choose a Blender file (its name ends in .blend).');
    return;
  }
  r.file = path;
  r.scene = null;
  r.inspecting = true;
  setRenderError('');
  invalidate('render');
  try {
    const scene = await post('/api/local/render/inspect', { path });
    if (r.file !== path) return; // another file was chosen meanwhile
    r.scene = isObj(scene) ? scene : null;
    if (r.scene && !r.framesTouched) $('#rn-frames').value = sceneFrames(r.scene);
  } catch (err) {
    if (r.file !== path) return;
    // Without Blender here the file can still go as it is, with the frames typed in.
    setRenderError(err instanceof ApiError ? err.message : 'Couldn’t read the file.');
  } finally {
    if (r.file === path) r.inspecting = false;
    invalidate('render');
  }
}

function setRenderError(text) {
  const el = $('#rn-error');
  setText(el, text);
  el.hidden = !text;
}

/** "Change…" of the output folder. */
async function chooseRenderOut() {
  if (ui.picking || inactive()) return;
  ui.picking = true;
  try {
    let paths = null;
    if (bridge) {
      try {
        paths = pathsOf(await callBridge('pickFolder'));
      } catch (err) {
        console.warn('ChimeraLink: the app picker failed', err);
      }
    }
    if (paths === null) {
      try {
        paths = pathsOf(await post('/api/local/pick', { mode: 'render-folder' }));
      } catch (err) {
        toastError(err, err instanceof ApiError && err.status === 501 ? 'This computer has no folder picker. The frames go to your download folder.' : undefined);
        return;
      }
    }
    if (paths.length) {
      ui.render.outDir = paths[0];
      invalidate('render');
    }
  } finally {
    ui.picking = false;
  }
}

/** Starts the render with the choices of the panel. */
async function startRender() {
  const r = ui.render;
  if (r.starting || inactive() || !r.file) return;
  const frames = $('#rn-frames').value.trim();
  if (frames && !parseFrameList(frames)) {
    setRenderError('The frames aren’t a frame list like 1-250, 1-250x2 or 1,5,10-20.');
    return;
  }
  const chosen = (r.pcs ?? []).filter((c) => c.enabled && r.picked?.has(c.id));
  if (!chosen.length) {
    setRenderError('Tick at least one computer to render on.');
    return;
  }
  const body = {
    path: r.file,
    peer_ids: chosen.filter((c) => !c.self).map((c) => c.id),
    here: chosen.some((c) => c.self),
    frames,
    format: $('#rn-format').value,
  };
  if (r.outDir) body.out_dir = r.outDir;
  r.starting = true;
  setRenderError('');
  invalidate('render');
  try {
    await post('/api/local/render', body);
    toast(`Rendering ${fileBase(r.file)}.blend`, 'success');
  } catch (err) {
    setRenderError(err instanceof ApiError ? err.message : 'The render couldn’t start.');
  } finally {
    r.starting = false;
    invalidate('render');
  }
}

/** Draws the Render view: the new render panel and the renders. */
function renderRenderView() {
  if (ui.view !== 'render') return;
  const r = ui.render;
  setText($('#rn-file'), r.file || 'No file chosen');
  $('#rn-file').title = r.file || '';
  $('#rn-drop-hint').hidden = !bridge;
  const sceneEl = $('#rn-scene');
  const scene = r.scene;
  if (r.inspecting) {
    setText(sceneEl, 'Reading the file with Blender…');
    sceneEl.hidden = false;
  } else if (scene) {
    const bits = [];
    if (isStr(scene.scene)) bits.push(`Scene “${cleanLabel(scene.scene)}”`);
    if (isStr(scene.engine)) bits.push(engineLabel(scene.engine));
    if (scene.resolution_x > 0 && scene.resolution_y > 0) bits.push(`${scene.resolution_x}×${scene.resolution_y}`);
    if (scene.fps > 0) bits.push(`${Math.round(scene.fps * 100) / 100} fps`);
    bits.push(`frames ${sceneFrames(scene)}`);
    if (isStr(scene.format)) bits.push(scene.media_type === 'VIDEO' ? 'a video (sent back as PNG frames)' : scene.format);
    if (isStr(scene.version)) bits.push(`saved by Blender ${scene.version}`);
    setText(sceneEl, bits.join(' · '));
    sceneEl.hidden = false;
  } else {
    sceneEl.hidden = true;
  }
  const unpacked = Array.isArray(scene?.unpacked) ? scene.unpacked.filter(isStr) : [];
  $('#rn-unpacked').hidden = !unpacked.length;
  if (listChanged('rn-unpacked', unpacked)) {
    const items = unpacked.slice(0, 5).map((p) => h('li', { class: 'mono', dir: 'auto' }, p));
    if (unpacked.length > 5) items.push(h('li', null, `and ${unpacked.length - 5} more`));
    $('#rn-unpacked-list').replaceChildren(...items);
  }
  const out = renderOutText();
  setText($('#rn-out'), out);
  $('#rn-out').title = out;
  $('#rn-out-reset').hidden = !r.outDir;
  renderPcs();
  const ready = Boolean(r.file) && !r.inspecting && !r.starting && (r.pcs ?? []).some((c) => c.enabled && r.picked?.has(c.id));
  $('#rn-start').disabled = !ready;
  setText($('#rn-start'), r.starting ? 'Starting…' : 'Render');
  $('#rn-refresh').disabled = r.loadingPcs;
  renderJobs();
}

function engineLabel(engine) {
  return pick({ CYCLES: 'Cycles', BLENDER_EEVEE: 'EEVEE', BLENDER_EEVEE_NEXT: 'EEVEE', BLENDER_WORKBENCH: 'Workbench' }, engine) ?? cleanLabel(engine);
}

/** The computers of the new render panel. */
function renderPcs() {
  const r = ui.render;
  const list = $('#rn-pcs');
  const note = $('#rn-pcs-note');
  if (!r.pcs) {
    list.replaceChildren();
    setText(note, r.loadingPcs ? 'Looking for computers that can render…' : '');
    note.hidden = !r.loadingPcs;
    return;
  }
  const others = r.pcs.filter((c) => !c.self);
  setText(note, others.length ? '' : 'Trusted computers that are online show here too. Trust a computer in its menu under Devices.');
  note.hidden = Boolean(others.length);
  const key = r.pcs.map((c) => [c.id, c.enabled, c.reason, c.busy, r.picked?.has(c.id), c.blenders?.[0]?.version, (c.devices ?? []).join()]);
  if (!listChanged('rn-pcs', key)) return;
  list.replaceChildren(
    ...r.pcs.map((c) => {
      const box = h('input', { type: 'checkbox', 'aria-label': `Render on ${cleanLabel(str(c.name))}` });
      box.checked = Boolean(c.enabled && r.picked?.has(c.id));
      box.disabled = !c.enabled;
      box.addEventListener('change', () => {
        if (!r.picked) r.picked = new Set();
        if (box.checked) r.picked.add(c.id);
        else r.picked.delete(c.id);
        invalidate('render');
      });
      const hw = [];
      if (Array.isArray(c.blenders) && isObj(c.blenders[0]) && isStr(c.blenders[0].version)) hw.push(`Blender ${c.blenders[0].version}`);
      if (Array.isArray(c.devices) && c.devices.length) hw.push(c.devices.filter(isStr).join(', '));
      else if (c.enabled) hw.push('CPU');
      if (c.busy) hw.push('busy now');
      const sub = c.enabled ? hw.join(' · ') : str(c.reason) || 'Can’t render.';
      const name = cleanLabel(str(c.name)) || 'Unnamed device';
      const li = h(
        'li',
        { class: c.enabled ? 'rn-pc' : 'rn-pc off', dataset: { id: c.id } },
        box,
        led(c.enabled ? 'connected' : 'disconnected', c.enabled ? 'ice' : 'lead'),
        h('span', { class: 'item-main' }, h('span', { class: 'item-title' }, h('bdi', null, name), c.self ? ' (this computer)' : ''), h('span', { class: 'item-sub' }, sub))
      );
      li.addEventListener('click', (e) => {
        if (e.target !== box && !box.disabled) box.click();
      });
      return li;
    })
  );
}

/** The renders this computer started. */
function renderJobs() {
  const jobs = sortedRenders();
  const list = $('#rj-list');
  list.hidden = !jobs.length;
  $('#rj-empty').hidden = jobs.length > 0;
  const existing = new Map($$('li.rj', list).map((li) => [li.dataset.id, li]));
  const rows = jobs.map((job) => {
    const li = existing.get(job.id) ?? createJobRow(job.id);
    updateJobRow(li, job);
    return li;
  });
  // Keep the order without rebuilding rows (focus stays on their buttons).
  rows.forEach((row, i) => {
    if (list.children[i] !== row) list.insertBefore(row, list.children[i] ?? null);
  });
  for (const [id, li] of existing) if (!state.renders.has(id)) li.remove();
}

function createJobRow(id) {
  const li = h(
    'li',
    { class: 'rj', dataset: { id } },
    h(
      'div',
      { class: 'rj-head' },
      led('loading'),
      h('div', { class: 'rj-title' }, h('span', { class: 'act-title' }), h('span', { class: 'act-sub' })),
      h(
        'div',
        { class: 'rj-side' },
        h('span', { class: 'rj-state' }),
        h('button', { class: 'btn small rj-cancel', type: 'button', onclick: () => cancelRender(id) }, 'Cancel'),
        h('button', { class: 'btn small quiet rj-show', type: 'button', onclick: () => revealRender(id) }, revealLabel(normalizePlatform(state.self?.platform ?? state.env?.os)))
      )
    ),
    h('div', { class: 'act-progress' }, h('div', { class: 'pull-bar' }, h('span')), h('span', { class: 'act-stats' })),
    h('ul', { class: 'rj-lanes' }),
    h('div', { class: 'rj-grid', role: 'img' }),
    h('p', { class: 'rj-reason', hidden: true }),
    h('ul', { class: 'rj-notes' })
  );
  return li;
}

function updateJobRow(li, job) {
  const final = renderFinal(job.state);
  const tone = job.state === 'failed' ? 'danger' : final ? '' : 'active';
  const ledState = job.state === 'done' ? 'ok' : job.state === 'failed' ? 'error' : job.state === 'cancelled' ? 'disconnected' : job.state === 'rendering' ? 'busy' : 'loading';
  setLed(li.querySelector('.chi-led'), ledState, job.state === 'cancelled' ? 'lead' : '');
  setText(li.querySelector('.act-title'), cleanLabel(str(job.file)) || 'A render');
  const sub = [];
  if (isStr(job.frames)) sub.push(`frames ${job.frames}`);
  if (isStr(job.engine)) sub.push(engineLabel(job.engine));
  const started = parseTime(job.started_at);
  if (started) sub.push(`started ${relativeTime(job.started_at)}`);
  setText(li.querySelector('.act-sub'), sub.join(' · '));
  const stateEl = li.querySelector('.rj-state');
  stateEl.dataset.tone = tone;
  let label = renderStateLabel(job.state);
  if (job.state === 'rendering' || job.state === 'done') label += ` · ${job.frames_saved ?? 0} of ${job.frames_total ?? 0}`;
  setText(stateEl, label);
  li.querySelector('.rj-cancel').hidden = final;
  li.querySelector('.rj-show').hidden = !isStr(job.out_dir);

  const total = Number(job.frames_total) || 0;
  const saved = Number(job.frames_saved) || 0;
  li.querySelector('.pull-bar > span').style.setProperty('--p', String(total ? Math.min(1, saved / total) : 0));
  const stats = [];
  if (total) stats.push(`${saved} of ${total} frames saved`);
  const left = renderTimeLeft(job);
  if (left > 0) stats.push(formatETA(left));
  if (job.state === 'sending') {
    const sent = (job.lanes ?? []).filter((l) => !l.here).reduce((n, l) => n + (Number(l.bytes_sent) || 0), 0);
    const remote = (job.lanes ?? []).filter((l) => !l.here).length;
    if (remote && job.bytes_total) stats.push(`sending ${Math.min(100, Math.round((sent * 100) / (job.bytes_total * remote)))}% of ${formatBytes(job.bytes_total)}`);
  }
  if (isStr(job.out_dir) && final) stats.push(`in ${shortPath(job.out_dir)}`);
  setText(li.querySelector('.act-stats'), stats.join(' · '));
  li.querySelector('.act-progress').hidden = !total;

  const lanes = Array.isArray(job.lanes) ? job.lanes.filter(isObj) : [];
  const laneList = li.querySelector('.rj-lanes');
  if (listChanged(`rj-lanes-${job.id}`, lanes.map((l) => [l.id, l.state, l.reason, l.blender, l.device, l.frames_saved, l.current_frame, Math.round((l.frame_progress ?? 0) * 20)]))) {
    laneList.replaceChildren(
      ...lanes.map((l, i) => {
        const bits = [];
        const hw = laneHardware(l);
        // A lane that a cancel stopped didn't fail: it shows its frames.
        const failed = l.state === 'failed' && (str(l.reason) !== '' || job.state !== 'cancelled');
        if (failed) {
          bits.push(str(l.reason) || 'Stopped.');
        } else {
          if (hw) bits.push(hw);
          bits.push(countLabel(Number(l.frames_saved) || 0, 'frame', 'frames'));
          if (l.state === 'rendering' && Number.isInteger(l.current_frame)) {
            bits.push(`rendering frame ${l.current_frame}${l.frame_progress > 0 ? ` (${Math.round(l.frame_progress * 100)}%)` : ''}`);
          } else if (l.state === 'sending') bits.push('getting the file');
          else if (l.state === 'starting') bits.push('starting');
          else if (l.state === 'idle' && !final) bits.push('waiting for frames');
        }
        const swatch = h('span', { class: 'rj-swatch' });
        swatch.style.setProperty('--lane-c', LANE_COLOURS[i % LANE_COLOURS.length]);
        return h(
          'li',
          { class: 'rj-lane', dataset: { state: failed || l.state !== 'failed' ? str(l.state) : 'stopped' } },
          swatch,
          h('span', { class: 'rj-lane-name' }, h('bdi', null, cleanLabel(str(l.name)) || 'A computer'), l.here ? ' (this computer)' : ''),
          h('span', { class: 'rj-lane-sub' }, bits.join(' · '))
        );
      })
    );
  }
  drawFrameGrid(li.querySelector('.rj-grid'), job);
  const reason = li.querySelector('.rj-reason');
  setText(reason, job.state === 'failed' ? str(job.reason) || 'The render stopped.' : '');
  reason.hidden = job.state !== 'failed';
  const notes = Array.isArray(job.notes) ? job.notes.filter(isStr) : [];
  if (listChanged(`rj-notes-${job.id}`, notes)) li.querySelector('.rj-notes').replaceChildren(...notes.map((n) => h('li', null, n)));
}

/** The frame grid of a job: LED dots lit in the colour of the computer that rendered them. */
function drawFrameGrid(grid, job) {
  const dots = frameGrid(job);
  grid.hidden = !dots.length;
  if (grid.childElementCount !== dots.length) {
    grid.replaceChildren(...dots.map(() => h('span', { class: 'rj-dot' })));
  }
  dots.forEach((d, i) => {
    const el = grid.children[i];
    const cls = `rj-dot${d.state === 'waiting' ? '' : ` ${d.state}`}`;
    if (el.className !== cls) el.className = cls;
    const colour = d.state === 'saved' ? LANE_COLOURS[Math.max(0, d.lane) % LANE_COLOURS.length] : '';
    if (el.style.getPropertyValue('--lane-c') !== colour) el.style.setProperty('--lane-c', colour);
  });
  grid.setAttribute('aria-label', `${job.frames_saved ?? 0} of ${job.frames_total ?? 0} frames saved`);
}

async function cancelRender(id) {
  try {
    await post(`/api/local/render/${enc(id)}/cancel`);
  } catch (err) {
    toastError(err);
  }
}

async function revealRender(id) {
  try {
    await post(`/api/local/render/${enc(id)}/reveal`);
  } catch (err) {
    toastError(err);
  }
}

/** Saves the Blender add-on in the download folder and shows it there. */
async function getBlenderAddon() {
  const btn = $('#rn-addon');
  const note = $('#rn-addon-note');
  btn.disabled = true;
  try {
    const res = await post('/api/local/render/addon', {});
    const path = str(res?.path);
    const cut = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'));
    const where = cut > 0 ? ` in ${path.slice(0, cut)}` : '';
    setText(note, `Saved ${path.slice(cut + 1) || 'the add-on'}${where}. To install it, drag it onto Blender’s window (or in Blender: Edit › Preferences › Get Extensions › Install from Disk).`);
    note.hidden = false;
  } catch (err) {
    toastError(err);
  } finally {
    btn.disabled = false;
  }
}

/** The Rendering panel of Settings: which Blender this computer has. */
async function loadRenderSettings() {
  if (!renderAvailable()) return;
  try {
    const c = await post('/api/local/render/check', {});
    const el = $('#set-render-blender');
    const versions = Array.isArray(c?.blenders) ? c.blenders.filter(isObj).map((b) => str(b.version)).filter(Boolean) : [];
    if (!versions.length) {
      setText(el, 'Blender isn’t installed on this computer.');
      return;
    }
    const gpu = Array.isArray(c.devices) && c.devices.length ? c.devices.filter(isStr).join(', ') : 'the CPU';
    setText(el, `Blender ${versions.join(', ')} · renders with ${gpu}`);
  } catch {
    // The panel keeps its last text.
  }
}

/** A .blend dropped on the window while the Render view shows (the macOS app gives paths). */
async function dropForRender(e) {
  if (!bridge) {
    toast('Choose the .blend file with “Choose file…”: the browser doesn’t tell ChimeraLink where a dropped file is.');
    return;
  }
  try {
    const paths = pathsOf(await callBridge('takeDroppedPaths'));
    const blend = paths.find((p) => /\.blend$/i.test(p));
    if (blend) await setRenderFile(blend);
    else toast('Drop a Blender file (its name ends in .blend).');
  } catch (err) {
    console.warn('ChimeraLink: takeDroppedPaths failed', err);
  }
}

function wireRender() {
  $('#rn-choose').addEventListener('click', chooseRenderFile);
  $('#rn-path-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const path = $('#rn-path-input').value.trim();
    if (path) {
      $('#rn-path-form').hidden = true;
      setRenderFile(path);
    }
  });
  $('#rn-frames').addEventListener('input', () => {
    ui.render.framesTouched = $('#rn-frames').value.trim() !== '';
  });
  $('#rn-out-change').addEventListener('click', chooseRenderOut);
  $('#rn-out-reset').addEventListener('click', () => {
    ui.render.outDir = '';
    invalidate('render');
  });
  $('#rn-refresh').addEventListener('click', () => loadRenderCandidates(true));
  $('#rn-start').addEventListener('click', startRender);
  $('#rn-addon').addEventListener('click', getBlenderAddon);
}

// ---- dialogs plumbing

/** Modal dialogs in the order they were opened (the last one is on top). */
const dialogStack = [];

function openDialog(dlg) {
  if (dlg.open) return;
  closePopover(false);
  endDrag();
  try {
    dlg.showModal();
  } catch {
    dlg.setAttribute('open', '');
  }
  const i = dialogStack.indexOf(dlg);
  if (i >= 0) dialogStack.splice(i, 1);
  dialogStack.push(dlg);
  placeToasts();
}

function closeDialog(dlg) {
  if (!dlg.open) return;
  dlg.close(); // removes [open] now; the "close" event follows in a later task
  placeToasts();
}

/** Toasts must live in the top-most open modal dialog to be visible above it. */
function placeToasts() {
  const host = [...dialogStack].reverse().find((d) => d.open) ?? document.body;
  const box = $('#toasts');
  if (box.parentElement !== host) host.append(box);
}

function isModalOpen() {
  return dialogStack.some((d) => d.open);
}

function wireDialogs() {
  for (const dlg of $$('dialog')) {
    dlg.addEventListener('close', () => {
      if (dlg.open) return; // reopened before this (async) event arrived
      const i = dialogStack.indexOf(dlg);
      if (i >= 0) dialogStack.splice(i, 1);
      placeToasts();
    });
    dlg.addEventListener('click', (e) => {
      const btn = e.target instanceof Element ? e.target.closest('[data-close]') : null;
      if (btn && dlg.contains(btn)) {
        closeDialog(dlg);
        return;
      }
      if (e.target !== dlg || dlg.id === 'dlg-request' || dlg.id === 'dlg-welcome') return;
      const r = dlg.getBoundingClientRect();
      const inside = e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom;
      if (!inside) closeDialog(dlg); // click on the backdrop
    });
  }

  const req = $('#dlg-request');
  req.addEventListener('cancel', (e) => {
    e.preventDefault();
    snoozeRequest();
  });
  req.addEventListener('close', () => {
    // Closed by the browser itself (the event is async: ignore it if reopened since).
    if (!req.open && ui.currentRequest) snoozeRequest();
  });
  $('#req-later').addEventListener('click', snoozeRequest);
  $('#req-accept').addEventListener('click', () => decideRequest(true));
  $('#req-decline').addEventListener('click', () => decideRequest(false));

  const txt = $('#dlg-text');
  txt.addEventListener('close', () => {
    if (txt.open) return; // reopened for another text before this (async) event
    ui.currentText = null;
    invalidate('texts');
  });
  $('#txt-close').addEventListener('click', () => closeDialog(txt));
  $('#txt-copy').addEventListener('click', () => {
    const t = state.transfers.get(ui.currentText);
    if (t) copyTransferText(t).catch(toastError);
  });
  $('#txt-open').addEventListener('click', () => {
    const t = state.transfers.get(ui.currentText);
    if (t) openLink(singleURL(t.text)).catch(toastError);
  });
}

// ---- send text

function openSendText(peerId) {
  const peer = findPeer(peerId);
  if (!peer || inactive()) return;
  ui.sendTextPeer = peerId;
  setText($('#st-name'), nameOf(peer, 'this device'));
  const area = $('#st-text');
  area.value = '';
  updateSendTextCount();
  openDialog($('#dlg-send-text'));
  area.focus();
}

function updateSendTextCount() {
  const area = $('#st-text');
  const bytes = textBytes(area.value);
  const over = bytes > MAX_TEXT_BYTES;
  const count = $('#st-count');
  setText(count, over ? `Too long: ${formatBytes(bytes)} of 1 MB` : bytes > 4096 ? `${formatBytes(bytes)} of 1 MB` : '');
  count.classList.toggle('over', over);
  $('#st-send').disabled = over || !area.value.trim();
}

let sendingText = false;

async function sendTextFromDialog() {
  const text = $('#st-text').value;
  if (sendingText || inactive() || !text.trim() || textBytes(text) > MAX_TEXT_BYTES) return;
  const peer = findPeer(ui.sendTextPeer);
  if (!peer) {
    toast('That device is no longer available.', 'error');
    return;
  }
  const button = $('#st-send');
  sendingText = true;
  button.disabled = true;
  try {
    const id = await startSend(peer, { text });
    if (id) closeDialog($('#dlg-send-text'));
  } finally {
    sendingText = false;
    updateSendTextCount();
  }
}

function wireSendText() {
  const area = $('#st-text');
  area.addEventListener('input', updateSendTextCount);
  area.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
      e.preventDefault();
      sendTextFromDialog();
    }
  });
  $('#send-text-form').addEventListener('submit', (e) => {
    e.preventDefault();
    sendTextFromDialog();
  });
  const mac = osName() === 'macos' || /Mac/i.test(navigator.platform || '');
  setText($('#st-shortcut'), mac ? '⌘↩ to send' : 'Ctrl+Enter to send');
}

// ---- welcome (first run)

function renderWelcome() {
  const dlg = $('#dlg-welcome');
  const env = state.env;
  if (!state.hydrated || !env) return;
  if (ui.welcome.relaunching) {
    // Finished only once a new core process answers (docs: Env.instance), not when
    // the old one — still serving for a moment — reports first_run:false.
    const progress = relaunchProgress(ui.welcome.relaunch, env, ui.connected);
    if (progress === 'wait') return;
    ui.welcome.relaunching = false;
    ui.welcome.relaunch = null;
    if (progress === 'done') {
      ui.welcome.dismissed = true;
      closeDialog(dlg);
      toast('ChimeraLink is ready.', 'success');
      return;
    }
    // The restarted ChimeraLink still asks for setup: show the sheet again.
    showWelcomeFinishing(false);
    if (dlg.open) fillWelcome();
  }
  if (env.first_run && !ui.welcome.dismissed && !inactive()) {
    if (!dlg.open) {
      fillWelcome();
      openDialog(dlg);
    }
  } else if (dlg.open && !ui.welcome.busy) {
    closeDialog(dlg);
  }
}

function fillWelcome() {
  const env = state.env ?? {};
  $('#welcome-name').value = state.settings?.device_name || state.self?.name || '';
  $('#welcome-login').checked = true;
  $('#welcome-integrations').checked = true;
  $('#welcome-install-row').hidden = !env.can_self_install;
  $('#welcome-install').checked = true;
  setText($('#welcome-install-label'), installLabel(osName()));
  updateWelcomeNote();
  $('#welcome-error').hidden = true;
  showWelcomeFinishing(false);
}

/** The OS note; on Linux it depends on whether ChimeraLink runs or will run as a service. */
function updateWelcomeNote() {
  const env = { ...(state.env ?? {}), os: osName() };
  const installing = !$('#welcome-install-row').hidden && $('#welcome-install').checked;
  const note = welcomeNote(env, installing);
  const noteEl = $('#welcome-os-note');
  noteEl.hidden = !note;
  setText(noteEl, note);
}

function showWelcomeFinishing(on) {
  $('#welcome-fields').hidden = on;
  $('#welcome-actions').hidden = on;
  $('#welcome-finishing').hidden = !on;
  setText($('#welcome-finishing-note'), 'ChimeraLink is restarting from its new location. This window will reconnect by itself.');
}

async function submitWelcome(e) {
  e.preventDefault();
  if (ui.welcome.busy || inactive()) return;
  const nameInput = $('#welcome-name');
  const errorEl = $('#welcome-error');
  const name = nameInput.value.trim();
  const problem = validateDeviceName(name);
  if (problem) {
    setText(errorEl, problem);
    errorEl.hidden = false;
    nameInput.focus();
    return;
  }
  errorEl.hidden = true;
  const launch = $('#welcome-login').checked;
  const body = {
    device_name: name,
    launch_at_login: launch,
    integrations: $('#welcome-integrations').checked,
    self_install: Boolean(state.env?.can_self_install) && $('#welcome-install').checked,
  };
  ui.welcome.busy = true;
  $('#welcome-submit').disabled = true;
  // The core this window talks to now is the one that may answer "relaunching";
  // from here on, note when the stream drops and comes back (setConnected, applyHello).
  ui.welcome.relaunch = { from: str(state.env?.instance), dropped: false, reconnected: false };
  try {
    if (bridge) {
      // On macOS the shell owns the login item (SMAppService); keep the core out of it.
      body.launch_at_login = false;
      await callBridge('setLaunchAtLogin', { enabled: launch }).catch((err) => console.warn('ChimeraLink: setLaunchAtLogin failed', err));
    }
    const result = await post('/api/local/first-run', body);
    // The core may report problems that did not stop the setup.
    for (const note of Array.isArray(result?.notes) ? result.notes.filter(isStr) : []) toast(note, 'info', 9000);
    if (result?.relaunching) {
      ui.welcome.relaunching = true;
      showWelcomeFinishing(true);
      setTimeout(() => {
        if (ui.welcome.relaunching) {
          setText($('#welcome-finishing-note'), `This is taking longer than expected. ${reopenHint(osName())}`);
        }
      }, 60000);
    } else {
      ui.welcome.dismissed = true;
      closeDialog($('#dlg-welcome'));
      toast('You’re all set.', 'success');
    }
  } catch (err) {
    setText(errorEl, err?.message || 'Setup failed.');
    errorEl.hidden = false;
  } finally {
    ui.welcome.busy = false;
    if (!ui.welcome.relaunching) ui.welcome.relaunch = null;
    $('#welcome-submit').disabled = false;
  }
}

function wireWelcome() {
  const dlg = $('#dlg-welcome');
  dlg.addEventListener('cancel', (e) => {
    if (ui.welcome.busy || ui.welcome.relaunching || state.env?.networking === false) {
      e.preventDefault();
      return;
    }
    ui.welcome.dismissed = true;
  });
  dlg.addEventListener('close', () => {
    // A forced close during mandatory setup re-opens on the next render.
    if (state.env?.first_run && !ui.welcome.dismissed) invalidate('welcome');
  });
  $('#welcome-form').addEventListener('submit', submitWelcome);
  $('#welcome-install').addEventListener('change', updateWelcomeNote);
}

// ---- share installers

function openShare() {
  if (inactive()) return;
  closePopover(false);
  renderShare();
  openDialog($('#dlg-share'));
}

function renderShare() {
  const s = isObj(state.share) ? state.share : {};
  const on = Boolean(s.enabled);
  const toggle = $('#share-toggle');
  if (!ui.shareBusy) toggle.checked = on;
  $('#share-on').hidden = !on;
  const until = on && s.expires_at ? timeUntil(s.expires_at) : '';
  setText($('#share-expiry'), on ? (until ? `Turns off by itself ${until}` : 'On') : 'Off');
  const urls = Array.isArray(s.urls) ? s.urls.filter(isStr) : [];
  if (listChanged('share-urls', urls)) {
    $('#share-urls').replaceChildren(
      ...urls.map((url) =>
        h(
          'li',
          null,
          h('span', { class: 'url-text' }, url),
          h('button', { type: 'button', class: 'btn small', 'aria-label': `Copy ${url}`, onclick: () => copyPlain(url) }, chi('hd-copy'), h('span', null, 'Copy')),
        ),
      ),
    );
  }
  const files = sortShareFiles(s.files); // Linux first, like the download page (docs/SPEC.md §8.5)
  if (listChanged('share-files', files.map((f) => [f.name, f.label, f.size, f.sha256]))) {
    $('#share-files').replaceChildren(...files.map(shareFileItem));
  }
  $('#share-nofiles').hidden = !on || files.length > 0;
  $('#share-sums-note').hidden = !files.some((f) => sha256Lines(f.sha256));
  renderShareGuide(files);
}

/**
 * A shared build: its name and size, and its SHA-256 (the download page shows the same
 * value, so the other computer can check what it got against this one), with Copy.
 */
function shareFileItem(f) {
  const label = str(f.label) || str(f.name);
  const lines = sha256Lines(f.sha256);
  return h(
    'li',
    null,
    chi('file'),
    h(
      'div',
      { class: 'file-main' },
      h('span', { class: 'file-name', title: str(f.name) }, `${label} · ${formatBytes(f.size)}`),
      lines && h('span', { class: 'file-sum' }, h('span', { class: 'sum-label' }, 'SHA-256'), h('code', { class: 'sum-value' }, lines.map((l) => h('span', null, l)))),
    ),
    lines &&
      h(
        'button',
        { type: 'button', class: 'btn quiet small', 'aria-label': `Copy the SHA-256 of ${label}`, title: 'Copy the SHA-256', onclick: () => copyPlain(f.sha256.toLowerCase()) },
        chi('hd-copy'),
        h('span', null, 'Copy'),
      ),
  );
}

/** The per-OS instructions: Linux, then Mac; Windows only when a Windows build is offered. */
function renderShareGuide(files) {
  const g = shareGuide(files);
  setText($('#share-linux-label'), g.linuxLabel);
  setText($('#share-linux-cmd'), g.linuxCommand);
  $('#share-linux-alt').hidden = !g.linuxAlt;
  $('#share-linux-arm').hidden = !g.linuxAlt;
  $('#share-mac-get').hidden = !g.mac;
  $('#share-mac-none').hidden = g.mac;
  $('#share-howto-windows').hidden = !g.windows;
}

async function onShareToggle() {
  const toggle = $('#share-toggle');
  if (inactive()) {
    renderShare(); // puts the switch back
    return;
  }
  const want = toggle.checked;
  ui.shareBusy = true;
  toggle.disabled = true;
  try {
    const view = await post('/api/local/share-app', { enabled: want });
    if (isObj(view)) state.share = view;
  } catch (err) {
    toastError(err);
  } finally {
    ui.shareBusy = false;
    toggle.disabled = false;
    renderShare();
  }
}

async function copyPlain(text) {
  let copied = false;
  try {
    await navigator.clipboard.writeText(text);
    copied = true;
  } catch {
    copied = legacyCopy(text); // e.g. embedded browsers that refuse the Clipboard API
  }
  if (copied) toast('Copied to clipboard.', 'success');
  else toast('Couldn’t copy. Select the text and copy it instead.', 'error');
}

/** Copies through a temporary selection and the legacy copy command. */
function legacyCopy(text) {
  // Inside the top-most modal dialog: everything outside it is inert while it is open.
  const host = [...dialogStack].reverse().find((d) => d.open) ?? document.body;
  const area = h('textarea', { class: 'clip-buffer', readonly: true, tabindex: '-1', 'aria-hidden': 'true' });
  area.value = text;
  const before = document.activeElement;
  host.append(area);
  let ok = false;
  try {
    area.select();
    ok = document.execCommand('copy');
  } catch {
    ok = false;
  } finally {
    area.remove();
    if (before instanceof HTMLElement && before.isConnected) before.focus({ preventScroll: true });
  }
  return ok;
}

// ---- settings (a view: openSettings and showView are with the header)

function renderSettings() {
  if (ui.view !== 'settings') return;
  const s = state.settings;
  if (s) {
    const nameInput = $('#set-name');
    if (document.activeElement !== nameInput) {
      nameInput.value = str(s.device_name);
      $('#set-name-save').disabled = true;
    }
    const mode = currentMode();
    for (const radio of $$('input[name="set-receive"]')) radio.checked = radio.value === mode;
    setText($('#set-dir'), str(s.download_dir) || '—');
    for (const input of $$('input[data-setting]')) {
      if (!input.disabled) input.checked = Boolean(s[input.dataset.setting]);
    }
    renderTrustedList(s);
    renderManualList(s);
  }
  renderLaunchAtLogin();
  setText($('#set-integ-desc'), pick(INTEGRATION_TEXT, osName()) ?? INTEGRATION_TEXT.linux);
  const windows = osName() === 'windows';
  $('#diag-firewall').hidden = !windows;
  $('#diag-firewall-note').hidden = !windows;
  // A systemd background service (Linux) would stay stopped after Quit: offer the
  // service command instead of the button.
  const service = Boolean(state.env && state.env.service);
  $('#set-quit').hidden = service;
  $('#set-service-note').hidden = !service;
  renderAbout();
}

/**
 * Rebuilds a list only when what it shows changed, so frequent "peers" events do
 * not throw away keyboard focus. Returns false when nothing needed doing.
 */
const listKeys = new Map();
function listChanged(name, data) {
  const key = JSON.stringify(data);
  if (listKeys.get(name) === key) return false;
  listKeys.set(name, key);
  return true;
}

function renderTrustedList(s) {
  const devices = Array.isArray(s.trusted_devices) ? s.trusted_devices.filter((d) => isObj(d) && isStr(d.id)) : [];
  $('#set-trusted-empty').hidden = devices.length > 0;
  if (!listChanged('trusted', devices.map((d) => [d.id, d.name, d.platform, d.added_at, findPeer(d.id)?.kind ?? '']))) return;
  $('#set-trusted').replaceChildren(
    ...devices.map((d) => {
      const avatar = h('span', { class: 'dev-glyph', 'aria-hidden': 'true' });
      setAvatar(avatar, d.platform, findPeer(d.id)?.kind);
      const since = relativeTime(d.added_at);
      const sub = [platformLabel(normalizePlatform(d.platform)), since ? `trusted ${since}` : ''].filter(Boolean).join(' · ');
      const name = cleanLabel(d.name) || d.id.slice(0, 8).toUpperCase();
      return h(
        'li',
        null,
        avatar,
        h('div', { class: 'item-main' }, h('div', { class: 'item-title', dir: 'auto', title: name }, name), h('div', { class: 'item-sub' }, sub)),
        h('button', { type: 'button', class: 'btn small', 'aria-label': `Stop trusting ${name}`, onclick: () => setTrust(d.id, false) }, 'Remove'),
      );
    }),
  );
}

function renderManualList(s) {
  const addrs = Array.isArray(s.manual_peers) ? s.manual_peers.filter(isStr) : [];
  const onlineName = (addr) => cleanLabel(state.peers.find((p) => p.address === addr)?.name);
  if (!listChanged('manual', addrs.map((a) => [a, onlineName(a)]))) return;
  $('#set-manual').replaceChildren(
    ...addrs.map((addr) => {
      const online = onlineName(addr);
      return h(
        'li',
        null,
        h(
          'div',
          { class: 'item-main' },
          h('div', { class: 'item-title mono' }, addr),
          h('div', { class: 'item-sub' }, online ? `Online · ${online}` : 'Not reachable right now'),
        ),
        h('button', { type: 'button', class: 'btn small', 'aria-label': `Remove ${addr}`, onclick: () => removeManual(addr) }, 'Remove'),
      );
    }),
  );
}

function renderAbout() {
  setText($('#about-version'), str(state.env?.version) || str(state.self?.version) || '—');
  const idEl = $('#about-id');
  setText(idEl, str(state.self?.short_id) || '—');
  idEl.title = str(state.self?.id);
  setText($('#about-fp'), str(state.self?.fingerprint) || '—');
  setText($('#about-config'), str(state.diag?.config_dir) || '—');
}

async function patchSettings(partial) {
  const s = await patch('/api/local/settings', partial);
  if (isObj(s) && Object.keys(s).length) applySettings(s);
  return s;
}

let modeRun = null;

/**
 * Sets the receive mode. Presses while a change is on its way don't race it: the
 * newest wish is sent when that change is done, and the switch and the control show
 * it meanwhile (not the older answer in between); only the final mode is announced.
 */
function setReceiveMode(mode) {
  if (!RECEIVE_MODES.includes(mode) || mode === currentMode() || !state.hydrated || inactive()) return modeRun;
  ui.pendingMode = mode;
  invalidate('header', 'settings', 'stage');
  if (modeRun) return modeRun;
  modeRun = (async () => {
    let sent = null;
    try {
      while (ui.pendingMode && ui.pendingMode !== sent && !inactive()) {
        const want = ui.pendingMode;
        await patchSettings({ receive_mode: want });
        sent = want;
      }
      if (sent && sent === ui.pendingMode) announce(`Receiving: ${receiveLabel(sent)}.`);
    } catch (err) {
      toastError(err);
    } finally {
      ui.pendingMode = null;
      modeRun = null;
      invalidate('header', 'settings', 'stage');
    }
  })();
  return modeRun;
}

async function saveSettingsName(e) {
  e.preventDefault();
  if (inactive()) return;
  const input = $('#set-name');
  const value = input.value.trim();
  const problem = validateDeviceName(value);
  if (problem) {
    toast(problem, 'error');
    return;
  }
  $('#set-name-save').disabled = true;
  try {
    await patchSettings({ device_name: value });
    input.blur();
    toast('Device name saved.', 'success');
  } catch (err) {
    $('#set-name-save').disabled = false;
    toastError(err);
  }
}

async function toggleSetting(input) {
  const key = input.dataset.setting;
  const value = input.checked;
  if (inactive()) {
    input.checked = !value; // nothing was saved
    return;
  }
  input.disabled = true;
  try {
    await patchSettings({ [key]: value });
  } catch (err) {
    input.checked = !value;
    toastError(err);
  } finally {
    input.disabled = false;
  }
}

async function changeDownloadDir() {
  if (inactive()) return;
  if (bridge) {
    try {
      const reply = await callBridge('pickDirectory');
      if (isStr(reply.path)) await patchSettings({ download_dir: reply.path });
      return;
    } catch (err) {
      if (err instanceof ApiError) {
        toastError(err);
        return;
      }
      console.warn('ChimeraLink: pickDirectory failed, trying the core picker', err);
    }
  }
  try {
    const reply = await post('/api/local/pick-download-dir');
    if (isStr(reply.path)) toast('Download folder changed.', 'success');
    return;
  } catch (err) {
    if (!(err instanceof ApiError && err.status === 501)) {
      toastError(err);
      return;
    }
  }
  const form = $('#set-dir-form');
  form.hidden = false;
  const input = $('#set-dir-input');
  input.value = str(state.settings?.download_dir);
  input.focus();
  input.select();
}

async function saveDirFromForm(e) {
  e.preventDefault();
  const value = $('#set-dir-input').value.trim();
  if (!value || inactive()) return;
  try {
    await patchSettings({ download_dir: value });
    $('#set-dir-form').hidden = true;
    toast('Download folder changed.', 'success');
  } catch (err) {
    toastError(err);
  }
}

async function loadLaunchAtLogin() {
  if (bridge) {
    try {
      const reply = await callBridge('getLaunchAtLogin');
      ui.launch = { enabled: Boolean(reply.enabled), supported: reply.supported !== false, loaded: true, failed: false };
    } catch (err) {
      console.warn('ChimeraLink: getLaunchAtLogin failed', err);
      ui.launch = { enabled: false, supported: false, loaded: true, failed: true };
    }
  }
  renderLaunchAtLogin();
}

function renderLaunchAtLogin() {
  const input = $('#set-login');
  if (bridge) {
    input.checked = ui.launch.enabled;
    input.disabled = !ui.launch.loaded || !ui.launch.supported;
  } else {
    input.checked = Boolean(state.settings?.launch_at_login);
    input.disabled = !state.settings;
  }
  const note = $('#set-login-note');
  note.hidden = !(bridge && ui.launch.loaded && !ui.launch.supported);
  // The shell answers "not supported" only before macOS 13; mostly the bridge call failed.
  setText(note, ui.launch.failed ? "Couldn't check whether ChimeraLink opens at login." : 'Opening at login isn’t available on this version of macOS.');
}

async function onLaunchToggle() {
  const input = $('#set-login');
  if (inactive()) {
    renderLaunchAtLogin(); // puts the switch back
    return;
  }
  const want = input.checked;
  input.disabled = true;
  try {
    if (bridge) {
      const reply = await callBridge('setLaunchAtLogin', { enabled: want });
      ui.launch.enabled = Boolean(reply.enabled);
      if (ui.launch.enabled !== want) toast('macOS didn’t allow that. Check System Settings → General → Login Items.', 'error');
    } else {
      await patchSettings({ launch_at_login: want });
    }
  } catch (err) {
    toastError(err);
  } finally {
    input.disabled = false;
    renderLaunchAtLogin();
  }
}

async function setTrust(peerId, trusted) {
  if (inactive()) return;
  const known = Array.isArray(state.settings?.trusted_devices) ? state.settings.trusted_devices : [];
  const peer = findPeer(peerId);
  const name = nameOf(peer ?? known.find((d) => d?.id === peerId), 'The device');
  try {
    await post(`/api/local/devices/${enc(peerId)}/trust`, { trusted });
    // Trusted without a transfer's code: its fingerprint is what proves it is the device it says.
    const fp = str(peer?.fingerprint);
    if (trusted && fp) toast([`${name} is now trusted. Check that it shows the fingerprint `, h('span', { class: 'code' }, fp), ' under Settings → About.'], 'success', 12000);
    else toast(trusted ? `${name} is now trusted.` : `${name} is no longer trusted.`, 'success');
  } catch (err) {
    toastError(err);
  }
}

/** Adds a device by its IP address; resolves true once it was added. */
async function addByAddress(input, errorEl) {
  if (inactive()) return false;
  const address = input.value.trim();
  errorEl.hidden = true;
  if (!address) {
    input.focus();
    return false;
  }
  if (/\s/.test(address) || address.length > 255) {
    setText(errorEl, 'Enter an IP address such as 203.0.113.40 (optionally with :port).');
    errorEl.hidden = false;
    return false;
  }
  const button = input.form?.querySelector('button[type="submit"]');
  if (button) button.disabled = true;
  try {
    const peer = await post('/api/local/devices/add', { address });
    input.value = '';
    toast(isStr(peer?.name) ? `Found ${nameOf(peer)}.` : 'Device added.', 'success');
    return true;
  } catch (err) {
    setText(errorEl, err?.message || 'That device could not be reached.');
    errorEl.hidden = false;
    return false;
  } finally {
    if (button) button.disabled = false;
  }
}

async function removeManual(address) {
  if (inactive()) return;
  try {
    await post('/api/local/devices/remove-manual', { address });
  } catch (err) {
    toastError(err);
  }
}

async function runIntegrations(action) {
  if (inactive()) return;
  const out = $('#set-integ-result');
  const buttons = [$('#set-integ-install'), $('#set-integ-remove')];
  buttons.forEach((b) => {
    b.disabled = true;
  });
  try {
    const result = await post('/api/local/integrations', { action });
    const installed = Array.isArray(result?.installed) ? result.installed.filter(isStr) : [];
    const notes = Array.isArray(result?.notes) ? result.notes.filter(isStr) : [];
    const items = [...installed.map((s) => h('li', { class: 'ok' }, `Added: ${s}`)), ...notes.map((s) => h('li', null, s))];
    if (!items.length) items.push(h('li', { class: 'ok' }, action === 'install' ? 'Done.' : 'Removed.'));
    out.replaceChildren(...items);
    out.hidden = false;
  } catch (err) {
    toastError(err);
  } finally {
    buttons.forEach((b) => {
      b.disabled = false;
    });
  }
}

async function loadDiagnostics() {
  try {
    const d = await get('/api/local/diagnostics');
    state.diag = isObj(d) ? d : null;
  } catch (err) {
    $('#diag-body').replaceChildren(h('p', { class: 'form-error' }, err?.message || 'Diagnostics are unavailable.'));
    return;
  }
  renderDiagnostics();
  renderAbout();
}

function renderDiagnostics() {
  const d = state.diag;
  if (!d) return;
  const disc = isObj(d.discovery) ? d.discovery : {};
  const ifaces = Array.isArray(d.interfaces) ? d.interfaces.filter(isObj) : [];
  const warnings = Array.isArray(d.warnings) ? d.warnings.filter(isStr) : [];
  const n = (v) => (Number.isFinite(Number(v)) ? Number(v).toLocaleString('en-US') : '—');
  // Ports (and prefix lengths) are numbers to type, not amounts: 47474, not 47,474.
  const port = (v) => (v != null && Number.isInteger(Number(v)) && Number(v) > 0 ? String(Number(v)) : '—');
  let scan = 'Not yet';
  if (disc.scan_running) scan = 'Running now…';
  else if (relativeTime(disc.last_scan)) scan = `${relativeTime(disc.last_scan)}, found ${n(disc.scan_found)}`;
  const addresses = ifaces.length
    ? ifaces.map((i) => `${str(i.ip)}/${port(i.prefix)} on ${str(i.name)}${isStr(i.broadcast) ? ` (broadcast ${i.broadcast})` : ''}`).join('\n')
    : 'No network connection found';
  // Paths, addresses, ports and interface names are values to type or compare: mono, like About.
  const mono = { class: 'mono' };
  const nodes = [
    h('h4', null, 'Network'),
    h(
      'dl',
      { class: 'kv kv-multiline' },
      kvRows([
        ['Addresses', addresses, ifaces.length ? mono : null],
        ['Device port', `TCP ${port(d.peer_port)}`, mono],
        ['Discovery port', `UDP ${port(d.udp_port ?? disc.udp_port)}`, mono],
        ['Window port', [h('span', { class: 'mono' }, `TCP ${port(d.ui_port)}`), ' (this computer only)']],
      ]),
    ),
    h('h4', null, 'Discovery'),
    h(
      'dl',
      { class: 'kv' },
      kvRows([
        ['Announcements sent', n(disc.sent)],
        ['Announcements heard', n(disc.received)],
        ['Ignored packets', n(disc.invalid)],
        ['Send errors', n(disc.send_errors)],
        ['Multicast', disc.multicast ? 'Joined' : 'Not joined'],
        ['Interfaces', Array.isArray(disc.interfaces) && disc.interfaces.length ? disc.interfaces.filter(isStr).join(', ') : '—', mono],
        ['Last network scan', scan],
        ['Last error', str(disc.last_error) || 'None'],
      ]),
    ),
    h('h4', null, 'Files'),
    h('dl', { class: 'kv' }, kvRows([['Settings folder', str(d.config_dir) || '—', mono], ['Log file', str(d.log_file) || '—', mono]])),
  ];
  if (warnings.length) {
    nodes.push(h('h4', null, 'Warnings'), h('ul', { class: 'note-list diag-warn' }, ...warnings.map((w) => h('li', null, w))));
  }
  $('#diag-body').replaceChildren(...nodes);
}

async function copyDiagnostics() {
  if (!state.diag) await loadDiagnostics();
  if (state.diag) copyPlain(JSON.stringify(state.diag, null, 2));
}

async function repairFirewall() {
  if (inactive()) return;
  const button = $('#diag-firewall');
  button.disabled = true;
  try {
    await post('/api/local/repair-firewall');
    toast('Firewall rules for ChimeraLink were repaired.', 'success');
  } catch (err) {
    toastError(err);
  } finally {
    button.disabled = false;
  }
}

async function quitApp() {
  if (inactive()) return;
  try {
    await post('/api/local/quit');
  } catch (err) {
    toastError(err);
    return;
  }
  ui.quitting = true;
  clearTimeout(reconnectTimer);
  closeStream();
  lostServer();
  closeAllOverlays();
  showNotice(QUIT_TITLE, QUIT_TEXT, { close: true });
  // Another program may take ChimeraLink's address now: a reload must not load it.
  leaveForGood(QUIT_TITLE, QUIT_TEXT);
}

function wireSettings() {
  $('#set-name-form').addEventListener('submit', saveSettingsName);
  $('#set-name').addEventListener('input', () => {
    const value = $('#set-name').value.trim();
    $('#set-name-save').disabled = !value || value === str(state.settings?.device_name);
  });
  for (const radio of $$('input[name="set-receive"]')) {
    radio.addEventListener('change', () => {
      if (radio.checked) setReceiveMode(radio.value);
    });
  }
  $('#set-dir-change').addEventListener('click', changeDownloadDir);
  $('#set-dir-open').addEventListener('click', () => post('/api/local/open-download-dir').catch(toastError));
  $('#set-dir-form').addEventListener('submit', saveDirFromForm);
  for (const input of $$('input[data-setting]')) input.addEventListener('change', () => toggleSetting(input));
  $('#set-login').addEventListener('change', onLaunchToggle);
  $('#set-manual-form').addEventListener('submit', (e) => {
    e.preventDefault();
    addByAddress($('#set-manual-input'), $('#set-manual-error'));
  });
  $('#set-integ-install').addEventListener('click', () => runIntegrations('install'));
  $('#set-integ-remove').addEventListener('click', () => runIntegrations('remove'));
  $('#set-share').addEventListener('click', openShare);
  $('#set-diag').addEventListener('toggle', () => {
    if ($('#set-diag').open) loadDiagnostics();
  });
  $('#diag-refresh').addEventListener('click', loadDiagnostics);
  $('#diag-copy').addEventListener('click', copyDiagnostics);
  $('#diag-firewall').addEventListener('click', repairFirewall);
  $('#set-quit').addEventListener('click', quitApp);
  $('#share-toggle').addEventListener('change', onShareToggle);
  $('#share-linux-copy').addEventListener('click', () => copyPlain($('#share-linux-cmd').textContent));
}

// --------------------------------------------------------------- sending

/** Starts a transfer through POST /api/local/send; returns its id or null. */
async function startSend(peer, payload) {
  bumpLocalWork(peer.id, 1);
  try {
    const reply = await post('/api/local/send', { peer_id: peer.id, ...payload });
    return isStr(reply?.transfer_id) ? reply.transfer_id : null;
  } catch (err) {
    toastError(err, `Couldn’t send to ${nameOf(peer, 'that device')}.`);
    return null;
  } finally {
    bumpLocalWork(peer.id, -1);
  }
}

function notReceivingToast(peer) {
  toast(`${nameOf(peer, 'That device')} isn’t receiving right now, so your items are ready to send to another device.`);
}

async function sendStagedTo(peer) {
  if (inactive()) return;
  if (peer.receive === 'off') {
    toast(`${nameOf(peer, 'That device')} isn’t receiving right now.`);
    return;
  }
  const saved = normalizeStaged(state.staged);
  const roots = ui.browserStaged.splice(0);
  // Optimistically empty the staged bar so a second click cannot send twice.
  state.staged = null;
  invalidate('staged', 'peers');
  const jobs = [];
  if (saved) {
    jobs.push(
      startSend(peer, { staged: true }).then((id) => {
        if (!id && !state.staged) state.staged = saved; // failed: the items are still staged
        invalidate('staged', 'peers');
      }),
    );
  }
  if (roots.length) jobs.push(sendBrowserRoots(peer, roots, { staged: true }));
  await Promise.all(jobs);
}

async function sendClipboard(peerId) {
  const peer = findPeer(peerId);
  if (peer && !inactive()) await startSend(peer, { clipboard: true });
}

async function sendTextTo(peer, text) {
  if (!text.trim()) return;
  if (textBytes(text) > MAX_TEXT_BYTES) {
    toast('That text is larger than 1 MB.', 'error');
    return;
  }
  await startSend(peer, { text });
}

/** Paths from the macOS shell: send to a device, or stage them in the core. */
async function sendOrStagePaths(paths, peer) {
  if (peer && peer.receive !== 'off') {
    await startSend(peer, { paths });
    return;
  }
  if (peer) notReceivingToast(peer);
  try {
    const view = await post('/api/local/stage', { paths });
    state.staged = normalizeStaged(view);
    invalidate('staged', 'peers', 'popover');
  } catch (err) {
    toastError(err);
  }
}

/** Files read by the browser: send to a device, or keep them staged in this window. */
function deliverBrowserRoots(roots, peer) {
  if (!roots.length) {
    toast('There’s nothing to send in what you chose.');
    return;
  }
  if (countEntries(roots) > MAX_FILES) {
    toast(`That’s too many files. ChimeraLink can send up to ${MAX_FILES.toLocaleString('en-US')} at once.`, 'error');
    return;
  }
  if (peer && peer.receive !== 'off') {
    sendBrowserRoots(peer, roots);
    return;
  }
  if (peer) notReceivingToast(peer);
  ui.browserStaged.push(...roots);
  invalidate('staged', 'peers', 'popover');
  announce(`${countLabel(roots.length, 'item', 'items')} ready to send. Choose a device.`);
  settleIdleWindow(); // picked while another window took over: this one stays for them
}

// Send slots. Each browser send holds an HTTP connection while its upload waits for
// the receiver, and browsers allow only ~6 per host, shared with the API calls of every
// ChimeraLink window of this origin. So all those windows share one budget of
// MAX_PARALLEL_BROWSER_SENDS: a send holds one of the Web Locks SEND_LOCKS from before
// its manifest is posted until its last file is supplied (an idle window's remaining
// uploads count too; a window that closes gives its locks back). Without the Web
// Locks API, each window keeps its own budget of the same size.

/** Waits for a send slot; resolves with the function that gives it back (calling it twice is harmless). */
function acquireSendSlot() {
  const locks = typeof navigator === 'undefined' ? null : navigator.locks;
  // The demo's sends hold no connections: they never take a slot from real windows.
  if (!demoMode && locks && typeof locks.request === 'function') return acquireSharedSlot(locks);
  return acquireLocalSlot();
}

/** Holds whichever of the SEND_LOCKS is granted first and withdraws the other requests. */
function acquireSharedSlot(locks) {
  return new Promise((resolve) => {
    const withdraw = new AbortController();
    let held = false;
    let failed = 0;
    const fail = () => {
      // Not even one could be asked for (e.g. the page may not use locks): this window's own budget.
      if (!held && ++failed === SEND_LOCKS.length) acquireLocalSlot().then(resolve);
    };
    for (const name of SEND_LOCKS) {
      let request;
      try {
        request = locks.request(name, { signal: withdraw.signal }, () => {
          if (held) return undefined; // another slot came first: give this one back at once
          held = true;
          withdraw.abort();
          return new Promise((release) => resolve(once(release)));
        });
      } catch {
        fail();
        continue;
      }
      request.catch((err) => {
        if (err?.name !== 'AbortError') fail(); // AbortError: withdrawn because another slot came first
      });
    }
  });
}

let localSends = 0;
const localWaiters = [];

/** This window's own budget (no Web Locks API). */
function acquireLocalSlot() {
  return new Promise((resolve) => {
    const grant = () => resolve(once(releaseLocalSlot));
    if (localSends < MAX_PARALLEL_BROWSER_SENDS) {
      localSends++;
      grant();
    } else {
      localWaiters.push(grant);
    }
  });
}

function releaseLocalSlot() {
  const next = localWaiters.shift();
  if (next) next();
  else localSends = Math.max(0, localSends - 1);
}

function once(fn) {
  let done = false;
  return () => {
    if (done) return;
    done = true;
    fn();
  };
}

/**
 * POST /send-browser with the manifest, then stream each file's bytes. staged: the
 * roots come from the items staged in this window, which stay staged when the window
 * refuses to send them (they are too big for one manifest).
 */
async function sendBrowserRoots(peer, roots, { staged = false } = {}) {
  const { entries, payloads } = flattenRoots(roots);
  if (!entries.length) return;
  // The whole manifest is one request: say so up front when it is too big for it.
  const manifest = JSON.stringify({ peer_id: peer.id, files: entries });
  if (textBytes(manifest) > MAX_WINDOW_MANIFEST_BYTES) {
    if (staged) {
      ui.browserStaged.unshift(...roots); // nothing is lost: the items stay ready (they can be cleared)
      invalidate('staged', 'peers');
    }
    toast(tooBigForWindow(osName(), roots.length === 1 && roots[0].dir), 'error', 15000);
    return;
  }
  browserSendsActive++;
  try {
    await sendManifest(peer, roots, manifest, entries, payloads);
  } finally {
    browserSendsActive--;
    settleIdleWindow();
  }
}

async function sendManifest(peer, roots, manifest, entries, payloads) {
  bumpLocalWork(peer.id, 1);
  const releaseSlot = await acquireSendSlot();
  let transferId = '';
  try {
    const reply = await api.request('POST', '/api/local/send-browser', undefined, { json: manifest });
    transferId = isStr(reply?.transfer_id) ? reply.transfer_id : '';
    if (!transferId) throw new ApiError(500, 'ChimeraLink didn’t start the transfer.');
  } catch (err) {
    releaseSlot();
    bumpLocalWork(peer.id, -1);
    ui.browserStaged.push(...roots); // nothing is lost: the items stay ready to send
    invalidate('staged', 'peers');
    toastError(err, `Couldn’t send to ${nameOf(peer, 'that device')}.`);
    return;
  }
  bumpLocalWork(peer.id, -1);
  try {
    await uploadEntries(transferId, entries, payloads);
  } finally {
    releaseSlot();
  }
}

/** Uploads manifest entries with data, one at a time, in manifest order. */
async function uploadEntries(id, entries, payloads) {
  const ctrl = new AbortController();
  uploads.set(id, ctrl);
  invalidate('activity');
  let index = -1;
  try {
    for (index = 0; index < entries.length; index++) {
      const entry = entries[index];
      if (entry.dir || !(entry.size > 0)) continue;
      const t = state.transfers.get(id);
      if (ctrl.signal.aborted || (t && isTerminal(t.state))) return;
      await api.request('POST', `/api/local/transfers/${enc(id)}/files/${index}`, undefined, { raw: payloads[index], signal: ctrl.signal });
    }
  } catch (err) {
    const t = state.transfers.get(id);
    if (ctrl.signal.aborted || err?.name === 'AbortError' || (t && isTerminal(t.state))) return;
    if (err instanceof ApiError && err.status === 409) return; // the transfer ended on its own
    const name = entries[index]?.path ?? 'a file';
    let message = isStr(err?.message) ? err.message : 'Sending failed.';
    if (err instanceof ApiError && err.status === 0 && ui.connected) {
      message = `Couldn’t read “${name}”. It may have been moved or changed.`;
    }
    toast(message, 'error');
    // Directly, not through post(): an idle window still ends its own failed send.
    api.request('POST', `/api/local/transfers/${enc(id)}/cancel`).catch(() => {});
  } finally {
    uploads.delete(id);
    invalidate('activity');
  }
}

// --------------------------------------------------------------- pickers

/** "Send Files…" / "Send Folder…": shell picker, core picker, or <input type=file>. */
async function pickAndSend(mode, peerId) {
  if (ui.picking || inactive()) return;
  const peer = peerId ? findPeer(peerId) : null;
  if (peerId && !peer) {
    toast('That device is no longer available.', 'error');
    return;
  }
  ui.picking = true;
  try {
    if (bridge && (await pickWithBridge(mode, peer))) return;
    if (state.env?.native_pick !== false && (await pickWithCore(mode, peer))) return;
    openBrowserPicker(mode, peer);
  } finally {
    ui.picking = false;
  }
}

/** Returns true when the shell handled the request (including a cancel). */
async function pickWithBridge(mode, peer) {
  let reply;
  try {
    reply = await callBridge(mode === 'folder' ? 'pickFolder' : 'pickFiles');
  } catch (err) {
    console.warn('ChimeraLink: the app picker failed', err);
    return false;
  }
  const paths = pathsOf(reply);
  if (paths.length) await sendOrStagePaths(paths, peer);
  return true;
}

/** Returns false only when the core has no native picker (501). */
async function pickWithCore(mode, peer) {
  try {
    await post('/api/local/pick', peer ? { mode, peer_id: peer.id } : { mode });
    return true; // sent, staged (the core emits "staged") or cancelled
  } catch (err) {
    if (err instanceof ApiError && err.status === 501) return false;
    toastError(err);
    return true;
  }
}

function openBrowserPicker(mode, peer) {
  ui.pickTarget = peer?.id ?? null;
  const input = mode === 'folder' ? $('#pick-folder') : $('#pick-files');
  input.value = '';
  try {
    input.click();
  } catch (err) {
    toastError(err, 'Couldn’t open the file picker.');
  }
}

function onBrowserFilesPicked(input) {
  const files = Array.from(input.files ?? []);
  const folder = input.id === 'pick-folder';
  input.value = '';
  const targetId = ui.pickTarget;
  ui.pickTarget = null;
  if (!files.length) {
    if (folder) toast('That folder is empty.');
    return;
  }
  const roots = [];
  for (const f of files) insertPath(roots, f.webkitRelativePath || f.name, f.size, f.lastModified, f);
  const peer = targetId ? findPeer(targetId) : null;
  if (targetId && !peer) toast('That device is no longer available, so your items are ready to send to another device.');
  deliverBrowserRoots(roots, peer);
}

/** "Choose files…" / "Choose folder…" (and "Send Files…" in the macOS app menu): pick items to send, then a device. */
function pickAndStage(mode = 'files') {
  if (!state.hydrated || inactive()) return;
  pickAndSend(mode === 'folder' ? 'folder' : 'files', null);
}

// ------------------------------------------------------------- drag & drop

let dragTimer = 0;
let dragHoverId = null;

function dragTypes(dt) {
  return Array.from(dt?.types ?? []);
}

function peerIdAt(target) {
  const el = target instanceof Element ? target : target?.parentElement;
  return el?.closest?.('.peer')?.dataset.peerId ?? null;
}

function canAcceptDrops() {
  return state.hydrated && ui.connected && !inactive() && !isModalOpen();
}

function setDropHover(peerId) {
  if (dragHoverId === peerId) return;
  if (dragHoverId) tiles.get(dragHoverId)?.el.classList.remove('drop-hover');
  dragHoverId = peerId;
  if (peerId) tiles.get(peerId)?.el.classList.add('drop-hover');
}

function onDragOver(e) {
  const dt = e.dataTransfer;
  if (!dt) return;
  e.preventDefault(); // never let the web view navigate to a dropped file
  const types = dragTypes(dt);
  const files = types.includes('Files');
  const peerId = peerIdAt(e.target);
  const peer = findPeer(peerId);
  const text = !files && peer && (types.includes('text/plain') || types.includes('text/uri-list'));
  if (!canAcceptDrops() || (!files && !text)) {
    dt.dropEffect = 'none';
    endDrag();
    return;
  }
  dt.dropEffect = 'copy';
  // The devices are the drop targets, except on the Render view, where a .blend file
  // dropped becomes the file to render.
  const rendering = files && ui.view === 'render';
  if (files && !rendering && ui.view !== 'devices') showView('devices');
  setDropHover(peer ? peer.id : null);
  if (files) {
    document.body.classList.add('dragging');
    $('#drop-overlay').hidden = false;
    let label = 'Drop to choose a device';
    if (rendering) label = 'Drop a .blend file to render it';
    else if (peer && peer.receive !== 'off') label = `Send to ${nameOf(peer, 'this device')}`;
    setText($('#drop-label-text'), label);
  }
  clearTimeout(dragTimer);
  dragTimer = setTimeout(endDrag, 1200); // the pointer left without a dragleave
}

function onDragLeave(e) {
  const outside = e.clientX <= 0 || e.clientY <= 0 || e.clientX >= window.innerWidth || e.clientY >= window.innerHeight;
  if (!outside) return;
  clearTimeout(dragTimer);
  dragTimer = setTimeout(endDrag, 60);
}

function endDrag() {
  clearTimeout(dragTimer);
  document.body.classList.remove('dragging');
  $('#drop-overlay').hidden = true;
  setDropHover(null);
}

/** Reads everything needed from a DataTransfer synchronously (it expires after the event). */
function captureDrop(dt) {
  const entries = [];
  let fileItems = 0;
  for (const item of Array.from(dt.items ?? [])) {
    if (item.kind !== 'file') continue;
    fileItems++;
    const entry = typeof item.webkitGetAsEntry === 'function' ? item.webkitGetAsEntry() : null;
    if (entry) entries.push(entry);
  }
  const files = Array.from(dt.files ?? []);
  const hasFiles = fileItems > 0 || files.length > 0;
  let text = '';
  if (!hasFiles) {
    try {
      text = dt.getData('text/plain') || dt.getData('text/uri-list') || '';
    } catch {
      text = '';
    }
  }
  // If some items had no file-system entry, use the flat file list for all of them.
  const useEntries = entries.length > 0 && entries.length >= files.length;
  return { entries: useEntries ? entries : [], files, hasFiles, text };
}

async function onDrop(e) {
  e.preventDefault();
  const peerId = peerIdAt(e.target);
  endDrag();
  const dt = e.dataTransfer;
  if (!dt || !canAcceptDrops()) return;
  if (ui.view === 'render') {
    await dropForRender(e);
    return;
  }
  const captured = captureDrop(dt);
  const peer = findPeer(peerId);
  if (!captured.hasFiles) {
    if (peer && captured.text) {
      if (peer.receive === 'off') toast(`${nameOf(peer, 'That device')} isn’t receiving right now.`);
      else sendTextTo(peer, captured.text);
    }
    return;
  }
  if (bridge) {
    try {
      const paths = pathsOf(await callBridge('takeDroppedPaths'));
      if (paths.length) {
        await sendOrStagePaths(paths, peer);
        return;
      }
    } catch (err) {
      console.warn('ChimeraLink: takeDroppedPaths failed; reading the drop in the page', err);
    }
  }
  await readAndDeliverDrop(captured, peer);
}

async function readAndDeliverDrop(captured, peer) {
  if (peer) bumpLocalWork(peer.id, 1);
  else ui.stagingReads++;
  dropReads++;
  invalidate('staged');
  try {
    let roots;
    try {
      roots = await readDropped(captured);
    } catch (err) {
      toastError(err, 'Couldn’t read what you dropped.');
      return;
    } finally {
      if (peer) bumpLocalWork(peer.id, -1);
      else ui.stagingReads--;
      invalidate('staged');
    }
    deliverBrowserRoots(roots, peer); // starts a browser send or stages the items here
  } finally {
    dropReads--;
    settleIdleWindow();
  }
}

async function readDropped(captured) {
  const roots = [];
  if (captured.entries.length) {
    const counter = { n: 0 };
    for (const entry of captured.entries) {
      const node = await walkEntry(entry, 1, counter);
      if (node) roots.push(node);
    }
    return roots;
  }
  for (const f of captured.files) insertPath(roots, f.name, f.size, f.lastModified, f);
  return roots;
}

function entryFile(entry) {
  return new Promise((resolve, reject) => entry.file(resolve, reject));
}

function readBatch(reader) {
  return new Promise((resolve, reject) => reader.readEntries(resolve, reject));
}

/** Walks a dropped FileSystemEntry into a tree (folders kept, even empty ones). */
async function walkEntry(entry, depth, counter) {
  if (depth > MAX_PATH_DEPTH) throw new Error(`“${entry.name}” is inside too many folders to send.`);
  if (++counter.n > MAX_FILES) throw new Error(`That’s too many files. ChimeraLink can send up to ${MAX_FILES.toLocaleString('en-US')} at once.`);
  if (entry.isFile) {
    if (isJunk(entry.name)) return null;
    let file;
    try {
      file = await entryFile(entry);
    } catch {
      throw new Error(`Couldn’t read “${entry.name}”.`);
    }
    return fileNode(entry.name, file.size, file.lastModified, file);
  }
  if (!entry.isDirectory) return null;
  const dir = dirNode(entry.name);
  const reader = entry.createReader();
  for (;;) {
    let batch;
    try {
      batch = await readBatch(reader); // at most ~100 per call in Chrome: repeat until empty
    } catch {
      throw new Error(`Couldn’t open the folder “${entry.name}”.`);
    }
    if (!batch.length) break;
    const fileNodes = await Promise.all(batch.filter((c) => c.isFile).map((c) => walkEntry(c, depth + 1, counter)));
    for (const node of fileNodes) if (node) addChild(dir, node);
    for (const child of batch.filter((c) => c.isDirectory)) {
      const node = await walkEntry(child, depth + 1, counter);
      if (node) addChild(dir, node);
    }
  }
  return dir;
}

function wireDragAndDrop() {
  window.addEventListener('dragenter', onDragOver);
  window.addEventListener('dragover', onDragOver);
  window.addEventListener('dragleave', onDragLeave);
  window.addEventListener('drop', onDrop);
  window.addEventListener('dragend', endDrag);
}

// ------------------------------------------------------- toasts & live region

/** Shows a toast; message is text, or a list of strings and nodes (e.g. a value in .code). */
function toast(message, kind = 'info', ms) {
  const box = $('#toasts');
  let timer = 0;
  const el = h('div', { class: `toast toast-${kind}${kind === 'error' ? ' bad' : ''}` });
  const dismiss = () => {
    clearTimeout(timer);
    el.classList.add('leaving');
    setTimeout(() => el.remove(), 220);
  };
  el.append(
    chi(kind === 'error' ? 'error' : kind === 'success' ? 'success' : 'info', 'toast-icon'),
    h('span', { class: 'toast-msg' }, Array.isArray(message) ? message : String(message)),
    h('button', { type: 'button', class: 'btn quiet small icon', 'aria-label': 'Dismiss', title: 'Dismiss', onclick: dismiss }, chi('hd-close')),
  );
  box.append(el);
  while (box.children.length > 4) box.firstElementChild.remove();
  const life = ms ?? (kind === 'error' ? 7000 : 4000);
  timer = setTimeout(dismiss, life);
  el.addEventListener('mouseenter', () => clearTimeout(timer));
  el.addEventListener('mouseleave', () => {
    timer = setTimeout(dismiss, 2500);
  });
}

function toastError(err, fallback = 'Something went wrong.') {
  if (err?.name === 'AbortError') return;
  const message = isStr(err?.message) ? err.message : fallback;
  toast(message, 'error');
}

let announceTimer = 0;

/** Announces a status change to screen readers (polite). */
function announce(message) {
  const live = $('#live');
  clearTimeout(announceTimer);
  live.textContent = '';
  announceTimer = setTimeout(() => {
    live.textContent = message;
  }, 80);
}

// ------------------------------------------------------------ header wiring

function startRename() {
  if (!state.hydrated || inactive()) return;
  ui.renaming = true;
  const input = $('#device-name-input');
  input.value = state.settings?.device_name || state.self?.name || '';
  $('#device-name').hidden = true;
  input.hidden = false;
  input.focus();
  input.select();
}

async function finishRename(save) {
  if (!ui.renaming) return;
  ui.renaming = false;
  const input = $('#device-name-input');
  const button = $('#device-name');
  const value = input.value.trim();
  const before = state.settings?.device_name || state.self?.name || '';
  const hadFocus = document.activeElement === input;
  input.hidden = true;
  button.hidden = false;
  if (hadFocus) button.focus();
  // A notice covering the window (it took the focus away) ends the rename unsaved.
  if (!save || value === before || inactive()) {
    renderHeader();
    return;
  }
  const problem = validateDeviceName(value);
  if (problem) {
    toast(problem, 'error');
    renderHeader();
    return;
  }
  setText($('#device-name-text'), value);
  try {
    await patchSettings({ device_name: value });
    announce(`This device is now called ${value}.`);
  } catch (err) {
    toastError(err);
    renderHeader();
  }
}

/** "Add by address" in the Nearby heading: shows (or hides) its form. */
function toggleAddForm(open) {
  const form = $('#add-addr-form');
  const button = $('#add-addr-btn');
  const show = open ?? form.hidden;
  if (show && inactive()) return;
  const hadFocus = form.contains(document.activeElement);
  form.hidden = !show;
  button.setAttribute('aria-expanded', String(show));
  if (show) {
    $('#add-addr-error').hidden = true;
    $('#add-addr-input').focus();
  } else if (hadFocus) {
    button.focus();
  }
}

function onModeKey(e) {
  const keys = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 };
  const step = pick(keys, e.key);
  if (!step || inactive()) return;
  e.preventDefault();
  const i = RECEIVE_MODES.indexOf(currentMode());
  const next = RECEIVE_MODES[(i + step + RECEIVE_MODES.length) % RECEIVE_MODES.length];
  setReceiveMode(next);
  $(`#receive-mode [data-mode="${next}"]`)?.focus();
}

async function refreshDiscovery(button) {
  if (inactive()) return;
  button.classList.add('spinning');
  button.disabled = true;
  try {
    await post('/api/local/refresh');
    announce('Searching for nearby devices…');
  } catch (err) {
    toastError(err);
  } finally {
    setTimeout(() => {
      button.classList.remove('spinning');
      button.disabled = false;
    }, 2000);
  }
}

function wireMain() {
  $('#device-name').addEventListener('click', startRename);
  const nameInput = $('#device-name-input');
  nameInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      finishRename(true);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      finishRename(false);
    }
  });
  nameInput.addEventListener('blur', () => finishRename(true));

  const group = $('#receive-mode');
  group.addEventListener('click', (e) => {
    const btn = e.target instanceof Element ? e.target.closest('button[data-mode]') : null;
    if (btn) setReceiveMode(btn.dataset.mode);
  });
  group.addEventListener('keydown', onModeKey);
  $('#mark-switch').addEventListener('click', toggleReceiving);

  for (const btn of $$('#modes .mode')) {
    btn.addEventListener('click', () => {
      if (!inactive()) showView(btn.dataset.view);
    });
  }
  $('#choose-files').addEventListener('click', () => pickAndStage('files'));
  $('#choose-folder').addEventListener('click', () => pickAndStage('folder'));
  $('#self-open-dir').addEventListener('click', () => post('/api/local/open-download-dir').catch(toastError));

  $('#add-addr-btn').addEventListener('click', () => toggleAddForm());
  $('#add-addr-cancel').addEventListener('click', () => toggleAddForm(false));
  $('#add-addr-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    if (await addByAddress($('#add-addr-input'), $('#add-addr-error'))) toggleAddForm(false);
  });
  $('#add-addr-input').addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    e.preventDefault();
    e.stopPropagation();
    toggleAddForm(false);
  });

  $('#refresh-btn').addEventListener('click', (e) => refreshDiscovery(e.currentTarget));
  $('#empty-refresh').addEventListener('click', (e) => refreshDiscovery(e.currentTarget));
  $('#add-ip-form').addEventListener('submit', (e) => {
    e.preventDefault();
    addByAddress($('#add-ip-input'), $('#add-ip-error'));
  });
  $('#empty-share').addEventListener('click', openShare);
  $('#stage-setup-btn').addEventListener('click', () => {
    ui.welcome.dismissed = false;
    renderWelcome();
  });
  $('#staged-clear').addEventListener('click', clearStaged);
  $('#activity-clear').addEventListener('click', clearActivity);
  $('#activity-more').addEventListener('click', () => {
    ui.showAllActivity = !ui.showAllActivity;
    invalidate('activity');
  });
  $('#notice-close').addEventListener('click', () => callBridge('hideWindow').catch(() => {}));
  $('#notice-use').addEventListener('click', () => {
    if (ui.idle) activateWindow();
  });

  for (const input of [$('#pick-files'), $('#pick-folder')]) {
    input.addEventListener('change', () => onBrowserFilesPicked(input));
    input.addEventListener('cancel', () => {
      ui.pickTarget = null;
    });
  }

  // Device menu dismissal (its own row toggles it, like its button).
  document.addEventListener(
    'pointerdown',
    (e) => {
      const pop = ui.popover;
      if (!pop || !(e.target instanceof Node)) return;
      if (pop.el.contains(e.target) || pop.anchor.contains(e.target) || pop.anchor.closest('.peer')?.contains(e.target)) return;
      closePopover(false);
    },
    true,
  );
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && ui.popover) {
      e.preventDefault();
      closePopover(true);
    }
  });
  window.addEventListener('resize', positionPopover);
  window.addEventListener('scroll', positionPopover, true);

  window.addEventListener('beforeunload', (e) => {
    // A window leaving for good (leaveForGood) is done with its uploads (ChimeraLink quit, or
    // something else answers): they end with the page, without a "Leave site?" question.
    if (uploads.size && !ui.leaving) {
      e.preventDefault();
      e.returnValue = '';
    }
  });
  window.addEventListener('hashchange', onHashChange);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) return;
    if (!ui.connected) reconnectSoon(0);
    // A window that was frozen in the background may have missed a newer window's
    // claim: repeat ours; a newer window answers and this one goes idle.
    if (announced && !inactive()) broadcastClaim();
  });
}

function tick() {
  const now = Date.now();
  for (const [id, f] of ui.flash) if (f.until <= now) ui.flash.delete(id);
  invalidate('activity', 'share'); // relative times and the share expiry
}

// ----------------------------------------------------------------- the marks

/**
 * Draws the LED marks of the receive switch and of the welcome sheet from the mark's rows
 * (lib.js), once. The switch is a round panel of unlit dots with the mark on it: each
 * triangle's dots switched off (.dim) under its lit dots (.lit), and the node's dim dots
 * under its lit ones and their glow. Every lit dot of a triangle is an element of its own
 * with two numbers style.css animates it by: --turn, where it lies around the node, and
 * --depth, how far it is from its triangle's base. In the welcome sheet the triangles and
 * the node are a path each (they gather in).
 */
function drawMarks() {
  const dots = markDots();
  const partOf = (part) => dots.filter((d) => d.part === part);
  const dotsEl = (list, attrs) => svgEl('path', { ...attrs, d: dotsPath(list) });

  const panel = ledPanel();
  const led = $('#mark-switch .led');
  led.setAttribute('viewBox', `0 0 ${panel.size} ${panel.size}`);
  const mark = svgEl('g', { transform: `translate(${panel.markX} ${panel.markY})` });
  for (const part of ['top', 'left', 'right']) {
    const lit = svgEl('g', { class: 'lit' });
    for (const d of partOf(part)) {
      const dot = svgEl('circle', { cx: d.x + 0.5, cy: d.y + 0.5, r: 0.39 });
      dot.style.setProperty('--turn', dotTurn(d).toFixed(3));
      dot.style.setProperty('--depth', dotDepth(d).toFixed(3));
      lit.append(dot);
    }
    const tri = svgEl('g', { class: `tri tri-${part}` });
    tri.append(dotsEl(partOf(part), { class: 'dim' }), lit);
    mark.append(tri);
  }
  const nodeLit = svgEl('g', { class: 'lit' });
  nodeLit.append(dotsEl(partOf('node'), { filter: 'url(#mark-glow)' }));
  const node = svgEl('g', { class: 'node' });
  node.append(dotsEl(partOf('node'), { class: 'dim' }), nodeLit);
  mark.append(node);
  led.append(dotsEl(panel.blocks, { class: 'off' }), mark);

  const setup = $('.setup-mark');
  for (const part of ['top', 'left', 'right']) setup.append(dotsEl(partOf(part), { class: `s-${part}` }));
  setup.append(dotsEl(partOf('node'), { class: 's-node', filter: 'url(#mark-glow)' }));
}

// --------------------------------------------------------------------- boot

function boot() {
  if (bridge) document.documentElement.classList.add('shell-mac');
  const info = parseHash(location.hash);
  demoMode = info.demo;
  drawMarks();
  wireMain();
  wireReconnecting();
  wireDialogs();
  wireSendText();
  wireWelcome();
  wireSettings();
  wireRender();
  wireDragAndDrop();
  window.chimeralinkUI = Object.freeze({ openSettings, pickAndStage });
  setInterval(tick, 30000);
  invalidate('all');
  if (demoMode) {
    $('#demo-badge').hidden = false;
    import('./demo.js')
      .then(({ createMockApi }) => {
        // #demo-empty: nothing nearby yet, nothing sent (the searching box, then its help).
        const empty = info.rest.split('&').some((p) => p.startsWith('demo-empty'));
        api = createMockApi({ firstRun: info.firstRun, os: info.demoOS, empty });
        connect();
      })
      .catch((err) => {
        console.error('ChimeraLink: demo mode failed to load', err);
        toast('Demo mode could not be loaded.', 'error');
      });
    return;
  }
  api = new HttpApi(() => token);
  openWindowChannel();
  start(info).catch((err) => console.error('ChimeraLink: starting failed', err));
}

/** Gets the token (redeeming a launch code first), then connects. */
async function start(info) {
  token = await obtainToken(info);
  if (token && windowChannel) beginClaim();
  connect(); // without a token this shows why (unless obtainToken already did)
}

boot();
