// ChimeraLink UI — pure helpers shared by app.js, demo.js and the tests.
//
// Nothing in this module touches the DOM or the network, so it can be imported
// by Node for unit tests. Every function accepts untrusted input (values decoded
// from the local API) and never throws on odd shapes.

/** Maximum UTF-8 bytes of a text transfer (protocol.MaxTextBytes). */
export const MAX_TEXT_BYTES = 1 << 20;
/** Maximum manifest entries per transfer (protocol.MaxFiles). */
export const MAX_FILES = 200000;
/** Maximum components of a manifest path (protocol.MaxPathDepth). */
export const MAX_PATH_DEPTH = 64;
/** Maximum device-name length in Unicode code points (protocol.MaxDeviceNameRunes). */
export const MAX_NAME_RUNES = 64;
/** How long "Sent" / "Declined" / "Failed" stays under a device avatar. */
export const FLASH_MS = 4000;
/**
 * Largest POST /api/local/send-browser body the window sends (UTF-8 bytes of the
 * JSON). The core accepts up to protocol.MaxOfferBytes (64 MiB) there and wraps the
 * manifest into an offer of about the same size, so the window stays a little below.
 */
export const MAX_WINDOW_MANIFEST_BYTES = 60 * 1024 * 1024;

/** Error thrown by the API clients; `status` is the HTTP status (0 = no response). */
export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

const TERMINAL = new Set(['done', 'declined', 'failed', 'cancelled']);

/** Reports whether a transfer state is final. */
export function isTerminal(state) {
  return TERMINAL.has(state);
}

/** Reports whether an outgoing transfer state still moves or waits on the network. */
export function isActive(state) {
  return state === 'preparing' || state === 'waiting' || state === 'transferring';
}

function num(v) {
  const n = Number(v);
  return Number.isFinite(n) ? n : 0;
}

/**
 * Looks up an own property of a constant table. Keys from the API are untrusted,
 * so "constructor" or "__proto__" must not reach Object.prototype.
 */
export function pick(table, key) {
  return typeof key === 'string' && Object.hasOwn(table, key) ? table[key] : undefined;
}

// ---------------------------------------------------------------------------
// Formatting
// ---------------------------------------------------------------------------

const UNITS = ['B', 'KB', 'MB', 'GB', 'TB'];

/**
 * Formats a byte count with a 1024 base and at most one decimal:
 * 512 → "512 B", 1536 → "1.5 KB", 1288490188 → "1.2 GB".
 */
export function formatBytes(bytes) {
  let n = num(bytes);
  if (n < 0) n = 0;
  if (n < 1024) return `${Math.round(n)} B`;
  let unit = 0;
  while (n >= 1024 && unit < UNITS.length - 1) {
    n /= 1024;
    unit++;
  }
  let text = n.toFixed(1);
  if (text === '1024.0' && unit < UNITS.length - 1) {
    unit++;
    text = '1.0';
  }
  if (text.endsWith('.0')) text = text.slice(0, -2);
  return `${text} ${UNITS[unit]}`;
}

/** Formats a transfer speed ("12.5 MB/s"); "" for unknown or zero speeds. */
export function formatSpeed(bytesPerSec) {
  const n = num(bytesPerSec);
  return n > 0 ? `${formatBytes(n)}/s` : '';
}

/** Formats a remaining-time estimate in seconds ("about 3 min left"). */
export function formatETA(seconds) {
  const s = Number(seconds);
  if (!Number.isFinite(s) || s < 0) return '';
  if (s < 10) return 'a few seconds left';
  if (s < 55) return `${Math.ceil(s / 5) * 5} s left`;
  const totalMin = Math.max(1, Math.round(s / 60));
  if (totalMin < 60) return `about ${totalMin} min left`;
  const h = Math.floor(totalMin / 60);
  const m = totalMin % 60;
  return m ? `about ${h} h ${m} min left` : `about ${h} h left`;
}

/** Formats a count with a singular/plural noun: (1,"item","items") → "1 item". */
export function countLabel(n, one, many) {
  const v = Math.max(0, Math.trunc(num(n)));
  return `${v.toLocaleString('en-US')} ${v === 1 ? one : many}`;
}

/**
 * Parses an RFC 3339 timestamp from Go (nanosecond fractions, any offset) or a
 * millisecond number. Returns NaN for invalid values and Go's zero time.
 */
export function parseTime(value) {
  if (typeof value === 'number') return Number.isFinite(value) && value > 86400000 ? value : NaN;
  if (typeof value !== 'string' || value === '') return NaN;
  const t = Date.parse(value.replace(/(\.\d{3})\d+/, '$1'));
  return Number.isFinite(t) && t > 86400000 ? t : NaN;
}

/** Formats how long ago a timestamp was ("just now", "5 min ago", "yesterday"). */
export function relativeTime(value, now = Date.now()) {
  const t = parseTime(value);
  if (Number.isNaN(t)) return '';
  const s = Math.max(0, (now - t) / 1000);
  if (s < 45) return 'just now';
  if (s < 3600) return `${Math.max(1, Math.floor(s / 60))} min ago`;
  if (s < 86400) return `${Math.max(1, Math.floor(s / 3600))} h ago`;
  const days = Math.floor(s / 86400);
  if (days === 1) return 'yesterday';
  if (days < 7) return `${days} days ago`;
  return new Date(t).toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
}

/** Formats how long until a future timestamp ("in 28 min"); "" if unknown. */
export function timeUntil(value, now = Date.now()) {
  const t = parseTime(value);
  if (Number.isNaN(t)) return '';
  const s = (t - now) / 1000;
  if (s <= 30) return 'in a moment';
  if (s < 3600) return `in ${Math.max(1, Math.round(s / 60))} min`;
  const h = Math.round(s / 3600);
  return `in ${h} h`;
}

// ---------------------------------------------------------------------------
// Labels
// ---------------------------------------------------------------------------

const PLATFORM_LABELS = { macos: 'Mac', windows: 'Windows PC', linux: 'Linux' };
const FILE_MANAGERS = { macos: 'Finder', windows: 'Explorer', linux: 'Files' };
const RECEIVE_LABELS = { everyone: 'Everyone', trusted: 'Trusted only', off: 'Off' };
const SOURCE_LABELS = {
  broadcast: 'Found automatically',
  scan: 'Found by network scan',
  manual: 'Added by address',
  learned: 'Contacted this device',
};

/** Normalises a platform string to macos | windows | linux | other. */
export function normalizePlatform(p) {
  return p === 'macos' || p === 'windows' || p === 'linux' ? p : 'other';
}

/** User-facing platform name: "Mac", "Windows PC", "Linux" or "Device". */
export function platformLabel(p) {
  return pick(PLATFORM_LABELS, p) ?? 'Device';
}

/** Label of the "reveal" action for this device's OS ("Show in Finder"). */
export function revealLabel(selfPlatform) {
  const fm = pick(FILE_MANAGERS, selfPlatform);
  return fm ? `Show in ${fm}` : 'Show in folder';
}

const SEND_WITH_CHIMERALINK = {
  macos: 'in Finder and choose Quick Actions → Send with ChimeraLink',
  windows: 'in File Explorer and choose Send to → ChimeraLink',
  linux: 'in Files and choose Scripts → Send with ChimeraLink',
};

/**
 * What to say when a send picked or dropped in the window is too big for one
 * POST /api/local/send-browser (more than MAX_WINDOW_MANIFEST_BYTES of manifest):
 * send it with the file manager's "Send with ChimeraLink" or the command line instead,
 * which read the files directly.
 *
 * @param {string} os  this computer's OS (Env.os)
 * @param {boolean} folder  the send is one folder (else several items)
 */
export function tooBigForWindow(os, folder) {
  const what = folder ? 'This folder is' : 'These items are';
  const how = pick(SEND_WITH_CHIMERALINK, os) ?? SEND_WITH_CHIMERALINK.linux;
  return `${what} too big to send from the ChimeraLink window. Right-click ${folder ? 'it' : 'them'} ${how}, or run “chimeralink send --to DEVICE PATH” in a terminal.`;
}

/** Short label of a receive mode. */
export function receiveLabel(mode) {
  return pick(RECEIVE_LABELS, mode) ?? 'Everyone';
}

/** Describes how a peer was found. */
export function sourceLabel(source) {
  return pick(SOURCE_LABELS, source) ?? (typeof source === 'string' && source ? source : 'Unknown');
}

/**
 * Picks the avatar glyph for a device: laptop / desktop / server by kind, a
 * terminal for Linux devices of unknown kind, a generic device otherwise.
 */
export function glyphFor(platform, kind) {
  if (kind === 'server') return 'server';
  if (kind === 'laptop') return 'laptop';
  if (kind === 'desktop') return 'desktop';
  if (platform === 'linux') return 'terminal';
  if (platform === 'macos' || platform === 'windows') return 'desktop';
  return 'device';
}

// ---------------------------------------------------------------------------
// First-run copy
// ---------------------------------------------------------------------------

const OS_NOTES = {
  windows: 'Windows will ask whether to allow ChimeraLink on your network – choose Allow (Private networks).',
  macos: 'macOS will ask to allow ChimeraLink to find devices on your local network – choose Allow.',
  linux: 'If this computer uses a firewall (such as ufw or firewalld), allow ChimeraLink on TCP and UDP port 47474.',
};

/** First-run note on Linux when ChimeraLink runs (or is about to run) as the background service. */
export const LINUX_BACKGROUND_NOTE = 'ChimeraLink keeps receiving in the background, even when nobody is logged in.';

/**
 * The note on the first-run sheet for an Env. On Linux it promises background
 * receiving only when that holds: the core already is the background service
 * (shell "headless", docs/SPEC.md §8.1) or the user is about to install ChimeraLink
 * for this user, which sets the service up. Otherwise Linux gets the firewall hint.
 *
 * @param {object} env  the Env view (untrusted shape)
 * @param {boolean} installing  the "Install ChimeraLink for this user" box is ticked
 */
export function welcomeNote(env, installing = false) {
  const os = env?.os;
  if (os === 'linux' && (env?.shell === 'headless' || (env?.can_self_install === true && installing === true))) {
    return LINUX_BACKGROUND_NOTE;
  }
  return pick(OS_NOTES, os) ?? '';
}

/** Label of the first-run "install for this user" checkbox. */
export function installLabel(os) {
  return os === 'linux'
    ? 'Install ChimeraLink for this user (background service, app menu, right-click menu)'
    : 'Install ChimeraLink for this user';
}

/** What to tell the user when a self-install relaunch takes too long. */
export function reopenHint(os) {
  if (os === 'windows') return 'If ChimeraLink doesn’t come back, open it again from the Start menu.';
  if (os === 'linux') return 'If ChimeraLink doesn’t come back, open it again from your app menu.';
  return 'If ChimeraLink doesn’t come back, open it again.';
}

/**
 * Where the first-run self-install relaunch stands. The core that answered
 * "relaunching: true" keeps serving for a moment, and its own "env" event already
 * says first_run:false, so setup is only finished once the window is connected to
 * a different core process: env.instance (random per process) differs from the
 * instance recorded when the setup was sent. When either instance is unknown (an
 * older core), a fresh "hello" after the stream dropped stands in for it.
 *
 * @param {{from?: string, reconnected?: boolean}} relaunch  what the window recorded
 * @param {object|null} env  the current Env (untrusted shape)
 * @param {boolean} connected  the event stream is open
 * @returns {'wait'|'done'|'setup'}  setup: the new core still asks for first-run setup
 */
export function relaunchProgress(relaunch, env, connected) {
  if (!connected || env === null || typeof env !== 'object') return 'wait';
  const from = typeof relaunch?.from === 'string' ? relaunch.from : '';
  const now = typeof env.instance === 'string' ? env.instance : '';
  const fresh = from && now ? now !== from : relaunch?.reconnected === true;
  if (!fresh) return 'wait';
  return env.first_run === true ? 'setup' : 'done';
}

// ---------------------------------------------------------------------------
// Event stream
// ---------------------------------------------------------------------------

/** SSE events the web UI subscribes to and applies (docs/SPEC.md §4.3). */
export const UI_EVENTS = Object.freeze(['hello', 'peers', 'transfer', 'transfers_cleared', 'settings', 'staged', 'self', 'share', 'env', 'attention', 'render']);

/**
 * SSE events meant for desktop companions (docs/SPEC.md §8.2). The web UI never
 * subscribes to them, so EventSource drops them without a sound; a UI window
 * learns the same facts from "transfer" and "attention".
 */
export const DESKTOP_EVENTS = Object.freeze(['notify', 'show', 'badge']);

function rev(snapshot) {
  const n = Number(snapshot?.rev);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

/**
 * Reports whether a transfer snapshot that just arrived is older than the one the
 * window holds for the same transfer, so it must be ignored. Snapshots carry "rev",
 * which grows with every event of a transfer; a "hello" built from live state can
 * be newer than transfer events still queued behind it. A missing or zero rev (an
 * older core) is never stale.
 */
export function isStaleSnapshot(held, incoming) {
  const before = rev(held);
  const next = rev(incoming);
  return before > 0 && next > 0 && next < before;
}

// ---------------------------------------------------------------------------
// One window (several browser windows of the same core)
// ---------------------------------------------------------------------------

/** The BroadcastChannel of this origin's ChimeraLink windows: only the newest one stays in use. */
export const WINDOW_CHANNEL = 'chimeralink.windows';

/**
 * Orders two window claims ({id, at}) sent over the windows' BroadcastChannel:
 * true when `a` is newer than `b` (later `at`; equal times are decided by id, so
 * two windows never both think they are the newest).
 */
export function isNewerClaim(a, b) {
  const at = (c) => {
    const n = Number(c?.at);
    return Number.isFinite(n) ? n : 0;
  };
  if (at(a) !== at(b)) return at(a) > at(b);
  return String(a?.id ?? '') > String(b?.id ?? '');
}

// ---------------------------------------------------------------------------
// The mark: Chimera's three triangles and the link node, as LED dots
// ---------------------------------------------------------------------------

/**
 * The ChimeraLink mark in blocks, 18 wide and 14 tall: "#" is a dot of a triangle, "o" a
 * dot of the link node, "." no dot. The top triangle points down, the left and right ones
 * point at each other, one block apart, and the 2 x 2 node sits between their tips.
 */
export const MARK_ROWS = Object.freeze([
  '......######......',
  '.....########.....',
  '.....########.....',
  '......######......',
  '......######......',
  '.......####.......',
  '.##.....##.....##.',
  '#####........#####',
  '######..oo..######',
  '#######.oo.#######',
  '#######....#######',
  '######......######',
  '#####........#####',
  '.##............##.',
]);

/** The mark's size in blocks. */
export const MARK_WIDTH = 18;
export const MARK_HEIGHT = 14;

/**
 * The mark's dots, row by row: {x, y, part}, x and y the block's column and row (the dot's
 * centre is at x + 0.5, y + 0.5) and part "top", "left", "right" (the triangles) or "node".
 * The top triangle is rows 0 to 6 of columns 5 to 12; the left and right ones are the
 * rest, left and right of the middle.
 */
export function markDots() {
  const dots = [];
  MARK_ROWS.forEach((row, y) => {
    [...row].forEach((c, x) => {
      if (c === 'o') dots.push({ x, y, part: 'node' });
      else if (c === '#') dots.push({ x, y, part: y <= 6 && x >= 5 && x <= 12 ? 'top' : x < MARK_WIDTH / 2 ? 'left' : 'right' });
    });
  });
  return dots;
}

/**
 * How far a triangle's dot lies from the triangle's base towards its tip, from 0 (the
 * base) to 1 (the tip): the top triangle's rows 0 to 6, the left one's columns 0 to 6,
 * the right one's columns 17 to 11.
 */
export function dotDepth({ x, y, part }) {
  if (part === 'top') return y / 6;
  if (part === 'left') return x / 6;
  if (part === 'right') return (MARK_WIDTH - 1 - x) / 6;
  return 1;
}

/** Where a dot lies around the node's centre (9, 9): the part of a clockwise turn from straight up, 0 to 1. */
export function dotTurn({ x, y }) {
  const turn = Math.atan2(x + 0.5 - 9, 9 - (y + 0.5)) / (2 * Math.PI);
  return turn < 0 ? turn + 1 : turn;
}

/**
 * SVG path data that draws dots as lines of no length, moved by (dx, dy) blocks: with a
 * round line cap, each one shows as a dot of the stroke's width.
 */
export function dotsPath(dots, dx = 0, dy = 0) {
  return dots.map(({ x, y }) => `M${x + dx + 0.5} ${y + dy + 0.5}h0`).join('');
}

/**
 * The LED panel of the receive switch (index.html #mark-switch): a round panel `size`
 * blocks across, the switch's well. Its blocks are those whose unlit dot (radius 0.25)
 * fits in the well with `margin` blocks to spare, and the mark sits in its middle, with
 * unlit dots all around it. Returns the panel's size, its blocks ({x, y}, those under the
 * mark too) and the column and row of the mark's top left block.
 */
export function ledPanel(size = 26, margin = 0.5) {
  const reach = size / 2 - margin - 0.25; // from the centre to the farthest dot's centre
  const blocks = [];
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      if (Math.hypot(x + 0.5 - size / 2, y + 0.5 - size / 2) <= reach) blocks.push({ x, y });
    }
  }
  return { size, blocks, markX: (size - MARK_WIDTH) / 2, markY: (size - MARK_HEIGHT) / 2 };
}

/**
 * The still mark, in two parts. MARK_DEFS are its paints: the light of the triangles' dots
 * (one gradient from the top left over the whole mark) and the glow behind the node's ice
 * dots. MARK_SHAPES are its dots, a circle each: Chrome still draws a circle where a dot is
 * a device pixel or less, and leaves out the lines of dotsPath (and paths of arcs) there.
 * Each of the node's dots carries the glow itself, as WebKit draws only the first circle of
 * a group with a filter. MARK_SVG is the two together, the content of an
 * <svg viewBox="0 0 18 14">.
 *
 * The download page (internal/app/share.go) holds MARK_SVG. The window (index.html) holds
 * the two parts apart: MARK_DEFS in its sprite's <defs>, where the receive switch and the
 * welcome sheet paint with them too, and MARK_SHAPES as #mark. The tests keep them
 * identical; the page a closed window leaves behind draws it from here. No page it is
 * drawn in uses its ids for anything else.
 */
export const MARK_DEFS =
  '<linearGradient id="mark-lit" gradientUnits="userSpaceOnUse" x1="2.823" y1="3.481" x2="13.149" y2="16.217">' +
  '<stop offset="0" stop-color="#e6e8eb"/><stop offset=".25" stop-color="#d4d6d9"/><stop offset=".5" stop-color="#bfc2c5"/>' +
  '<stop offset=".75" stop-color="#a7abaf"/><stop offset="1" stop-color="#898e93"/></linearGradient>' +
  '<filter id="mark-glow" filterUnits="userSpaceOnUse" x="6" y="6" width="6" height="6">' +
  '<feGaussianBlur stdDeviation=".45"/><feComponentTransfer><feFuncA type="linear" slope=".9"/></feComponentTransfer>' +
  '<feMerge><feMergeNode/><feMergeNode in="SourceGraphic"/></feMerge></filter>';

export const MARK_SHAPES = (() => {
  const circles = (dots, attrs = '') => dots.map(({ x, y }) => `<circle cx="${x + 0.5}" cy="${y + 0.5}" r=".39"${attrs}/>`).join('');
  const dots = markDots();
  return (
    `<g fill="url(#mark-lit)">${circles(dots.filter((d) => d.part !== 'node'))}</g>` +
    `<g fill="#8ecde6">${circles(dots.filter((d) => d.part === 'node'), ' filter="url(#mark-glow)"')}</g>`
  );
})();

export const MARK_SVG = `<defs>${MARK_DEFS}</defs>${MARK_SHAPES}`;

// ---------------------------------------------------------------------------
// The page a finished window leaves behind (docs/SPEC.md §4)
// ---------------------------------------------------------------------------

const HTML_ESCAPES = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

/** Escapes text for HTML element content and quoted attribute values. */
export function escapeHTML(value) {
  return String(value ?? '').replace(/[&<>"']/g, (c) => HTML_ESCAPES[c]);
}

// The page loads nothing: its own policy allows only its inline style and script and
// data: images (the tab icon is the still mark, inline).
const STANDALONE_CSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'";

// The tab icon: the still mark in the middle of a dark square (the page's background), so
// its light dots show on a light tab strip too.
const STANDALONE_ICON = `data:image/svg+xml,${encodeURIComponent(
  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-1 -3 20 20"><rect x="-1" y="-3" width="20" height="20" rx="4" fill="#1b1e21"/>${MARK_SVG}</svg>`,
)}`;

// The notice of style.css (Chimera's graphite, dark only like the app), for a page of
// its own: the same colours behind it, on the card and of both texts, and the same title size.
const STANDALONE_CSS = `
:root {
  color-scheme: dark;
  --bg: #1b1e21;
  --panel: #22262a;
  --edge: #30353a;
  --text: #dadde0;
  --text-2: #8f969d;
}
*, *::before, *::after { box-sizing: border-box; }
html { background: var(--bg); -webkit-text-size-adjust: 100%; text-size-adjust: 100%; }
body {
  margin: 0;
  font-family: system-ui, -apple-system, "Segoe UI", Ubuntu, Cantarell, "Noto Sans", sans-serif;
  font-size: 14px;
  line-height: 1.5;
  color: var(--text);
  background: var(--bg);
  -webkit-font-smoothing: antialiased;
  -moz-osx-font-smoothing: grayscale;
}
.notice { display: grid; place-items: center; min-height: 100vh; padding: 24px; background: rgba(10, 12, 14, 0.72); }
.notice-card {
  width: min(460px, 100%);
  padding: 30px 32px;
  border-radius: 20px;
  background-color: var(--panel);
  background-image: linear-gradient(180deg, #25292e, #1f2226);
  border: 1px solid var(--edge);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.05), 0 30px 80px rgba(0, 0, 0, 0.6);
}
.logo { display: block; width: 72px; height: 56px; margin-bottom: 18px; overflow: visible; }
h1 { margin: 0; font-size: 21px; font-weight: 600; line-height: 1.2; color: var(--text); text-wrap: balance; }
p { margin: 8px 0 0; color: var(--text-2); text-wrap: pretty; }
`;

// Like a window that can't be used any more (app.js onWindowMessage): once a newer
// ChimeraLink window works and claims the windows' channel, this one closes itself (where
// the browser lets a script close it; otherwise the message stays).
const STANDALONE_SCRIPT = `
(() => {
  try {
    const channel = new BroadcastChannel(${JSON.stringify(WINDOW_CHANNEL)});
    channel.onmessage = (e) => {
      const m = e.data;
      if (m && typeof m === 'object' && m.type === 'claim' && typeof m.id === 'string' && m.id !== '') window.close();
    };
  } catch {
    // No channel here: the window stays until it is closed.
  }
})();
`;

/**
 * The page a ChimeraLink window turns into when it can't be used again ("ChimeraLink has quit",
 * "Something else is answering on ChimeraLink's address."): the notice's title and text
 * alone, styled like the notice (dark, like the whole app). app.js shows it from a blob:
 * URL, so reloading the window can't reach whatever answers on ChimeraLink's port. The
 * page holds no token or code (only the two texts given), loads nothing, and keeps the
 * ids the notice has (#notice, #notice-title, #notice-text).
 */
export function standalonePage(title, text) {
  return [
    '<!doctype html>',
    '<html lang="en">',
    '<head>',
    '<meta charset="utf-8">',
    `<meta http-equiv="Content-Security-Policy" content="${STANDALONE_CSP}">`,
    '<meta name="viewport" content="width=device-width, initial-scale=1">',
    '<meta name="color-scheme" content="dark">',
    '<meta name="referrer" content="no-referrer">',
    '<title>ChimeraLink</title>',
    `<link rel="icon" href="${escapeHTML(STANDALONE_ICON)}">`,
    `<style>${STANDALONE_CSS}</style>`,
    '</head>',
    '<body>',
    '<main id="notice" class="notice">',
    '<div class="notice-card">',
    `<svg class="logo" viewBox="0 0 18 14" aria-hidden="true" focusable="false">${MARK_SVG}</svg>`,
    `<h1 id="notice-title">${escapeHTML(title)}</h1>`,
    `<p id="notice-text">${escapeHTML(text)}</p>`,
    '</div>',
    '</main>',
    `<script>${STANDALONE_SCRIPT}</script>`,
    '</body>',
    '</html>',
    '',
  ].join('\n');
}

// ---------------------------------------------------------------------------
// Server proof (GET /api/local/proof, docs/SPEC.md §4)
// ---------------------------------------------------------------------------

/**
 * The message the core authenticates for GET /api/local/proof?nonce=…:
 * "chimeralink-proof-v1\n" + the UI port in decimal + "\n" + the nonce. The answer is
 * HMAC-SHA256(key = the UTF-8 bytes of the UI token, this message) in lowercase hex,
 * which only a holder of the token can compute. The page checks it before it sends
 * the token anywhere.
 */
export function proofMessage(port, nonce) {
  return `chimeralink-proof-v1\n${port}\n${nonce}`;
}

/** The port the core listens on, as the page sees it: location.port, or 80 when the address has none. */
export function pagePort(port) {
  const s = typeof port === 'number' ? String(port) : typeof port === 'string' ? port : '';
  return /^\d{1,5}$/.test(s) ? s : '80';
}

/** Lowercase hex of a byte array. */
export function toHex(bytes) {
  return Array.from(bytes ?? [], (b) => (b & 0xff).toString(16).padStart(2, '0')).join('');
}

/**
 * Reports whether the proof a server answered equals the one the page computed:
 * both 64 lowercase hex characters, compared without stopping at the first
 * difference. Anything else (missing, another type, uppercase, wrong length) fails.
 */
export function proofMatches(answer, expected) {
  if (typeof answer !== 'string' || typeof expected !== 'string') return false;
  if (!/^[0-9a-f]{64}$/.test(answer) || !/^[0-9a-f]{64}$/.test(expected)) return false;
  let diff = 0;
  for (let i = 0; i < 64; i++) diff |= answer.charCodeAt(i) ^ expected.charCodeAt(i);
  return diff === 0;
}

const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be,
  0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa,
  0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967, 0x27b70a85,
  0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3,
  0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f,
  0x682e6ff3, 0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

const rotr = (x, n) => (x >>> n) | (x << (32 - n));

/** SHA-256 of a byte array (FIPS 180-4). */
export function sha256(bytes) {
  const h = new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19]);
  const padded = new Uint8Array((((bytes.length + 9 + 63) / 64) | 0) * 64);
  padded.set(bytes);
  padded[bytes.length] = 0x80;
  const view = new DataView(padded.buffer);
  const bits = bytes.length * 8;
  view.setUint32(padded.length - 8, Math.floor(bits / 0x100000000));
  view.setUint32(padded.length - 4, bits >>> 0);
  const w = new Uint32Array(64);
  for (let block = 0; block < padded.length; block += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(block + i * 4);
    for (let i = 16; i < 64; i++) {
      const s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3);
      const s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10);
      w[i] = w[i - 16] + s0 + w[i - 7] + s1;
    }
    let [a, b, c, d, e, f, g, k] = h;
    for (let i = 0; i < 64; i++) {
      const t1 = (k + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + SHA256_K[i] + w[i]) | 0;
      const t2 = ((rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c))) | 0;
      k = g;
      g = f;
      f = e;
      e = (d + t1) | 0;
      d = c;
      c = b;
      b = a;
      a = (t1 + t2) | 0;
    }
    h[0] += a;
    h[1] += b;
    h[2] += c;
    h[3] += d;
    h[4] += e;
    h[5] += f;
    h[6] += g;
    h[7] += k;
  }
  const out = new Uint8Array(32);
  const outView = new DataView(out.buffer);
  for (let i = 0; i < 8; i++) outView.setUint32(i * 4, h[i]);
  return out;
}

/**
 * HMAC-SHA256 (RFC 2104) of two strings (UTF-8) as lowercase hex. The page computes
 * the server proof with WebCrypto; this plain-JavaScript version is used only where
 * crypto.subtle is missing (a page that is not a secure context).
 */
export function hmacSha256Hex(key, message) {
  const utf8 = new TextEncoder();
  let k = utf8.encode(String(key ?? ''));
  if (k.length > 64) k = sha256(k);
  const msg = utf8.encode(String(message ?? ''));
  const inner = new Uint8Array(64 + msg.length);
  const outer = new Uint8Array(64 + 32);
  for (let i = 0; i < 64; i++) {
    inner[i] = (k[i] ?? 0) ^ 0x36;
    outer[i] = (k[i] ?? 0) ^ 0x5c;
  }
  inner.set(msg, 64);
  outer.set(sha256(inner), 64);
  return toHex(sha256(outer));
}

// ---------------------------------------------------------------------------
// "Get ChimeraLink on another device"
// ---------------------------------------------------------------------------

/** Download names of the Linux builds (shareCatalog in internal/app/share.go). */
export const LINUX_X64 = 'chimeralink-linux-x64';
export const LINUX_ARM64 = 'chimeralink-linux-arm64';

const SHARE_RANK = { linux: 0, macos: 1, windows: 2, other: 3 };

/** Classifies a ShareInfo file by name and label: linux | macos | windows | other. */
export function shareFileKind(file) {
  const name = typeof file?.name === 'string' ? file.name.toLowerCase() : '';
  const label = typeof file?.label === 'string' ? file.label.toLowerCase() : '';
  if (name.endsWith('.exe') || name.endsWith('.msi') || name.includes('windows') || label.includes('windows')) return 'windows';
  if (name.includes('linux') || label.includes('linux')) return 'linux';
  if (name.includes('macos') || name.endsWith('.dmg') || label.includes('macos')) return 'macos';
  return 'other';
}

/** The objects of a ShareInfo file list, Linux builds first, then Mac, Windows, others (stable). */
export function sortShareFiles(files) {
  const list = Array.isArray(files) ? files.filter((f) => f !== null && typeof f === 'object' && !Array.isArray(f)) : [];
  return list.sort((a, b) => SHARE_RANK[shareFileKind(a)] - SHARE_RANK[shareFileKind(b)]);
}

/**
 * The terminal command that makes a Linux build downloaded by a browser executable
 * and installs it. Only the two canonical names are ever put into the command.
 */
export function linuxInstallCommand(file = LINUX_X64) {
  const name = file === LINUX_ARM64 ? LINUX_ARM64 : LINUX_X64;
  return `chmod +x ~/Downloads/${name} && ~/Downloads/${name} install`;
}

/**
 * What the share dialog's instructions say for a ShareInfo file list:
 * linuxFile / linuxLabel / linuxCommand describe the Linux build to download (the
 * x86-64 one unless only the ARM64 one is offered); linuxAlt names the ARM64 build
 * when both are offered; mac and windows report whether such a build is offered
 * (the Windows instructions are shown only then).
 */
export function shareGuide(files) {
  const list = Array.isArray(files) ? files : [];
  const names = new Set(list.map((f) => (typeof f?.name === 'string' ? f.name : '')));
  const kinds = new Set(list.map(shareFileKind));
  const x64 = names.has(LINUX_X64);
  const arm = names.has(LINUX_ARM64);
  const linuxFile = arm && !x64 ? LINUX_ARM64 : LINUX_X64;
  return {
    linuxFile,
    linuxLabel: linuxFile === LINUX_ARM64 ? 'Linux (ARM64)' : 'Linux (x86-64)',
    linuxCommand: linuxInstallCommand(linuxFile),
    linuxAlt: x64 && arm ? LINUX_ARM64 : null,
    mac: kinds.has('macos'),
    windows: kinds.has('windows'),
  };
}

// ---------------------------------------------------------------------------
// Text & transfers
// ---------------------------------------------------------------------------

// Bidi embeddings/overrides/isolates: they can make "gnp.exe" display as "exe.png".
const BIDI_CONTROLS = /[\u202a-\u202e\u2066-\u2069]/g;
// Invisible formatting characters that could disguise a link.
const INVISIBLE = /[\u00ad\u061c\u180e\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;

/**
 * Makes an untrusted label (device name, file name, title) safe to show: removes
 * bidi override/embedding/isolate controls so text displays in its real order.
 */
export function cleanLabel(value) {
  return typeof value === 'string' ? value.replace(BIDI_CONTROLS, '') : '';
}

/**
 * Returns the trimmed text when the whole text is a single http(s) URL, else null.
 * Texts with invisible formatting characters are refused (they could disguise
 * where the link goes).
 */
export function singleURL(text) {
  if (typeof text !== 'string') return null;
  const s = text.trim();
  if (!s || s.length > 8192 || /\s/.test(s) || INVISIBLE.test(s) || !/^https?:\/\//i.test(s)) return null;
  try {
    const u = new URL(s);
    if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.hostname) return null;
  } catch {
    return null;
  }
  return s;
}

/** First non-empty line of a text, whitespace-collapsed and truncated with "…". */
export function textPreview(text, max = 90) {
  if (typeof text !== 'string') return '';
  const line = cleanLabel(text).split(/\r?\n/).map((l) => l.trim()).find(Boolean) ?? '';
  const chars = Array.from(line.replace(/\s+/g, ' '));
  return chars.length > max ? `${chars.slice(0, max - 1).join('').trimEnd()}…` : chars.join('');
}

/** UTF-8 byte length of a string. */
export function textBytes(text) {
  return typeof text === 'string' ? new TextEncoder().encode(text).length : 0;
}

/**
 * Number of top-level items of a transfer snapshot. Snapshots list at most the
 * first 50 items and give the total in item_count; snapshots from older versions
 * (history) have item_count 0, and then the list is complete.
 */
export function itemCount(t) {
  const n = Math.trunc(num(t?.item_count));
  if (n > 0) return n;
  return Array.isArray(t?.items) ? t.items.length : 0;
}

/**
 * Title of a list of item summaries: "Photos" or "Photos and 2 more". count is the
 * total number of items when the list holds only the first ones.
 */
export function itemsTitle(items, count) {
  const list = Array.isArray(items) ? items : [];
  const total = Math.max(list.length, Math.trunc(num(count)));
  if (!list.length) return total > 0 ? countLabel(total, 'item', 'items') : 'Nothing';
  const first = cleanLabel(list[0]?.name) || 'Untitled';
  return total === 1 ? first : `${first} and ${(total - 1).toLocaleString('en-US')} more`;
}

/** Title of a transfer snapshot for lists. */
export function transferTitle(t) {
  if (t?.kind === 'text') return singleURL(t.text) ?? (textPreview(t.text) || 'Text');
  return itemsTitle(t?.items, itemCount(t));
}

/** Size line of an item summary ("12 files · 48 MB" for folders). */
export function itemDetail(item) {
  const size = formatBytes(item?.size);
  if (!item?.dir) return size;
  return `${countLabel(item.files, 'file', 'files')} · ${size}`;
}

/** Fraction (0..1) of a transfer's bytes that are done. */
export function transferFraction(t) {
  const total = num(t?.total_bytes);
  if (total <= 0) return t?.state === 'done' ? 1 : 0;
  return Math.min(1, Math.max(0, num(t?.done_bytes) / total));
}

/** Seconds left at the current speed, or NaN when unknown. */
export function transferETA(t) {
  const bps = num(t?.bytes_per_sec);
  if (bps <= 0) return NaN;
  return Math.max(0, num(t?.total_bytes) - num(t?.done_bytes)) / bps;
}

function aggregateFraction(list) {
  let done = 0;
  let total = 0;
  for (const t of list) {
    done += Math.max(0, num(t.done_bytes));
    total += Math.max(0, num(t.total_bytes));
  }
  return total > 0 ? Math.min(1, done / total) : 0;
}

// ---------------------------------------------------------------------------
// Verification codes and fingerprints (docs/SPEC.md §2)
// ---------------------------------------------------------------------------

/**
 * The verification code of a transfer snapshot as both screens show it ("482 913"), or
 * '' when it has none (yet): the code is worked out per transfer, once the two devices
 * exchanged their secrets, and only when the receiver asks its user.
 */
export function verifyCodeOf(t) {
  const digits = typeof t?.verify_code === 'string' ? t.verify_code.replace(/ /g, '') : '';
  return /^\d{6}$/.test(digits) ? `${digits.slice(0, 3)} ${digits.slice(3)}` : '';
}

/**
 * The outgoing transfers waiting for the other device's answer whose code is known,
 * oldest first (the order in which the other device shows its requests).
 */
export function waitingCodes(transfers) {
  const list = [];
  for (const t of transfers ?? []) {
    if (t && t.direction === 'out' && t.state === 'waiting' && verifyCodeOf(t)) list.push(t);
  }
  const time = (t) => parseTime(t.created_at) || 0;
  return list.sort((a, b) => time(a) - time(b) || (String(a.id) < String(b.id) ? -1 : 1));
}

/**
 * A SHA-256 in hex as people compare it: two lines of eight groups of four characters
 * ("3a7b 9c2d … 3c4d"), lowercase; null for anything that isn't 64 hex characters.
 */
export function sha256Lines(sum) {
  if (typeof sum !== 'string' || !/^[0-9a-fA-F]{64}$/.test(sum)) return null;
  const hex = sum.toLowerCase();
  const line = (from) => hex.slice(from, from + 32).match(/.{4}/g).join(' ');
  return [line(0), line(32)];
}

/**
 * Computes what a device row shows: progress, a spinner (preparing, or waiting for the
 * other device's answer: with the transfer's code once it is known), a flash of the
 * last result, or nothing.
 *
 * @param {string} peerId
 * @param {Iterable<object>} transfers  transfer snapshots
 * @param {{state:string,direction:string,until:number}|undefined} flash  last live result
 * @param {number} now  current time (ms)
 * @param {boolean} localWork  the UI itself is preparing a send to this device
 * @returns {{ring:null|'progress'|'spin'|'full'|'error', fraction:number, label:string, tone:string, waiting:boolean, code:string}}
 *   waiting: a send waits for the other device's answer; code: the verification code of
 *   the oldest one with a code ('' when none).
 */
export function peerStatus(peerId, transfers, flash, now, localWork = false) {
  const sending = [];
  const receiving = [];
  let wantsToSend = false;
  for (const t of transfers) {
    if (!t || t.peer?.id !== peerId) continue;
    if (t.direction === 'out' && isActive(t.state)) sending.push(t);
    else if (t.direction === 'in' && t.state === 'transferring') receiving.push(t);
    else if (t.direction === 'in' && t.state === 'pending') wantsToSend = true;
  }
  const status = (ring, fraction, label, tone, waiting = false, code = '') => ({ ring, fraction, label, tone, waiting, code });
  // The code of a send waiting for the other device's answer comes first: that device asks
  // its user now (another send to it may keep moving meanwhile: its bar stays).
  const coded = waitingCodes(sending)[0];
  const code = coded ? verifyCodeOf(coded) : '';
  const moving = sending.filter((t) => t.state === 'transferring');
  if (moving.length) {
    const f = aggregateFraction(moving);
    if (code) return status('progress', f, `Waiting · ${code}`, 'accent', true, code);
    return status('progress', f, `Sending ${Math.floor(f * 100)}%`, 'active');
  }
  if (sending.length || localWork) {
    if (code) return status('spin', 0, `Waiting · ${code}`, 'accent', true, code);
    const waiting = sending.some((t) => t.state === 'waiting');
    return waiting ? status('spin', 0, 'Waiting…', 'accent', true) : status('spin', 0, 'Preparing…', 'active');
  }
  if (receiving.length) {
    const f = aggregateFraction(receiving);
    return status('progress', f, `Receiving ${Math.floor(f * 100)}%`, 'active');
  }
  if (flash && flash.until > now) {
    switch (flash.state) {
      case 'done':
        return status('full', 1, flash.direction === 'in' ? 'Received' : 'Sent', 'success');
      case 'declined':
        return status('error', 1, 'Declined', 'danger');
      case 'failed':
        return status('error', 1, 'Failed', 'danger');
      case 'cancelled':
        return status(null, 0, 'Cancelled', 'muted');
      default:
        break;
    }
  }
  if (wantsToSend) return status(null, 0, 'Wants to send', 'accent');
  return status(null, 0, '', '');
}

// ---------------------------------------------------------------------------
// Device names & URL hash
// ---------------------------------------------------------------------------

/** Validates a device name; returns an error message or null. */
export function validateDeviceName(name) {
  const s = typeof name === 'string' ? name.trim() : '';
  if (!s) return 'Enter a name for this device.';
  if (Array.from(s).length > MAX_NAME_RUNES) return `Use at most ${MAX_NAME_RUNES} characters.`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(s)) return 'The name contains characters that are not allowed.';
  return null;
}

/**
 * Reports whether a value can be a UI token or a window launch code: 1–256
 * characters of [A-Za-z0-9_-] (anything else could not be sent in a header).
 */
export function validToken(value) {
  return typeof value === 'string' && /^[A-Za-z0-9_-]{1,256}$/.test(value);
}

function hashValue(part, prefix) {
  let value = part.slice(prefix.length);
  try {
    value = decodeURIComponent(value);
  } catch {
    value = '';
  }
  return validToken(value) ? value : null;
}

/**
 * Splits a location hash into the auth token, a single-use launch code and the
 * remaining parameters.
 * "#token=abc&demo" → {token:"abc", code:null, rest:"demo", demo:true, firstRun:false, demoOS:"macos"};
 * "#code=Zk3…" → {token:null, code:"Zk3…", rest:"", …}. A window opened by another
 * program gets a code (the token never goes on a command line) and trades it for
 * the token through POST /api/local/redeem.
 * Demo flavours: "#demo-linux" / "#demo-windows" pretend to be that OS, and
 * "#demo-firstrun[-linux|-windows]" also shows the first-run sheet.
 * Tokens and codes with characters outside [A-Za-z0-9_-] are ignored; neither
 * ever ends up in rest.
 */
export function parseHash(hash) {
  const raw = typeof hash === 'string' ? hash.replace(/^#/, '') : '';
  const rest = [];
  let token = null;
  let code = null;
  for (const part of raw.split('&')) {
    if (!part) continue;
    if (part.startsWith('token=')) token = hashValue(part, 'token=') ?? token;
    else if (part.startsWith('code=')) code = hashValue(part, 'code=') ?? code;
    else rest.push(part);
  }
  const demo = rest.some((p) => p.includes('demo'));
  const firstRun = rest.some((p) => p.includes('demo-firstrun'));
  let demoOS = 'macos';
  if (rest.some((p) => p.includes('windows'))) demoOS = 'windows';
  else if (rest.some((p) => p.includes('linux'))) demoOS = 'linux';
  return { token, code, rest: rest.join('&'), demo, firstRun, demoOS };
}

// ---------------------------------------------------------------------------
// Browser-side file trees (drag & drop, <input type=file>)
// ---------------------------------------------------------------------------

const JUNK = new Set(['.ds_store', 'thumbs.db', 'desktop.ini', '.localized']);

/** Reports whether a file name is never sent (mirrors fsutil.IsJunk). */
export function isJunk(name) {
  if (typeof name !== 'string') return false;
  return JUNK.has(name.toLowerCase()) || name.startsWith('._');
}

/**
 * Makes a file-system name acceptable as a manifest path component: no slashes,
 * backslashes, NUL or other control characters, never "", "." or "..".
 */
export function safeComponent(name) {
  // eslint-disable-next-line no-control-regex
  let s = String(name ?? '').replace(/[/\\\u0000-\u001f\u007f]/g, '_');
  if (s === '' || s === '.' || s === '..') s = '_';
  return s;
}

/** Top-level names must not look like a Windows drive ("C:foo"). */
function safeTopName(name) {
  const s = safeComponent(name);
  return /^[A-Za-z]:/.test(s) ? `${s[0]}_${s.slice(2)}` : s;
}

/**
 * Returns name, or "base (1).ext", "base (2).ext", … when it is already in taken
 * (folders get no extension split; ".tar.gz"-style suffixes stay together). With
 * fold (default) names are compared lower-cased and taken must hold lower-cased
 * names; otherwise names are compared exactly.
 */
export function uniqueName(name, isDir, taken, fold = true) {
  const key = (s) => (fold ? s.toLowerCase() : s);
  if (!taken.has(key(name))) return name;
  let base = name;
  let ext = '';
  if (!isDir) {
    const m = /\.tar\.(gz|bz2|xz|zst)$/i.exec(name);
    const dot = m && m.index > 0 ? m.index : name.lastIndexOf('.');
    if (dot > 0) {
      base = name.slice(0, dot);
      ext = name.slice(dot);
    }
  }
  for (let i = 1; i < 10000; i++) {
    const candidate = `${base} (${i})${ext}`;
    if (!taken.has(key(candidate))) return candidate;
  }
  return `${base} (${Date.now()})${ext}`;
}

/** Creates a directory node of a browser file tree. */
export function dirNode(name) {
  return { name: safeComponent(name), dir: true, size: 0, mtime: 0, file: null, children: [], index: new Map() };
}

/** Creates a file node; `file` is the opaque payload (a File in browsers). */
export function fileNode(name, size, mtime, file) {
  return {
    name: safeComponent(name),
    dir: false,
    size: Math.max(0, Math.trunc(num(size))),
    mtime: Math.max(0, Math.trunc(num(mtime))),
    file: file ?? null,
    children: null,
    index: null,
  };
}

/** Adds a child node to a directory node (keeps the lookup index in sync). */
export function addChild(dir, child) {
  dir.children.push(child);
  if (child.dir) dir.index.set(child.name, child);
}

/**
 * Inserts a file given by a slash-separated relative path (e.g. a File's
 * webkitRelativePath) into a forest of root nodes, creating parent folders.
 * Junk files are skipped. Returns false if nothing was added.
 */
export function insertPath(roots, relPath, size, mtime, file) {
  const parts = String(relPath ?? '').split('/').filter((p) => p !== '' && p !== '.' && p !== '..');
  if (!parts.length) return false;
  const name = parts[parts.length - 1];
  if (isJunk(name)) return false;
  if (parts.length === 1) {
    roots.push(fileNode(name, size, mtime, file));
    return true;
  }
  let parent = roots.find((r) => r.dir && r.name === safeComponent(parts[0]));
  if (!parent) {
    parent = dirNode(parts[0]);
    roots.push(parent);
  }
  for (let i = 1; i < parts.length - 1; i++) {
    const key = safeComponent(parts[i]);
    let next = parent.index.get(key);
    if (!next) {
      next = dirNode(parts[i]);
      addChild(parent, next);
    }
    parent = next;
  }
  addChild(parent, fileNode(name, size, mtime, file));
  return true;
}

function byName(a, b) {
  if (a.name < b.name) return -1;
  return a.name > b.name ? 1 : 0;
}

/**
 * Flattens root nodes into a transfer manifest in a deterministic order: each root
 * in order (top-level names made unique), folders before their contents, children
 * sorted by name. Returns parallel arrays of protocol.FileEntry objects and payloads
 * (the File for files, null for folders).
 */
export function flattenRoots(roots) {
  const entries = [];
  const payloads = [];
  const taken = new Set();
  const walk = (node, path) => {
    if (node.dir) {
      entries.push({ path, size: 0, dir: true });
      payloads.push(null);
      const names = new Set();
      for (const child of [...node.children].sort(byName)) {
        const name = uniqueName(child.name, child.dir, names, false);
        names.add(name);
        walk(child, `${path}/${name}`);
      }
      return;
    }
    const entry = { path, size: node.size };
    if (node.mtime > 0) entry.mtime = node.mtime;
    entries.push(entry);
    payloads.push(node.file);
  };
  for (const root of roots) {
    const name = uniqueName(safeTopName(root.name), root.dir, taken);
    taken.add(name.toLowerCase());
    walk(root, name);
  }
  return { entries, payloads };
}

/** Counts the manifest entries a forest would produce. */
export function countEntries(roots) {
  let n = 0;
  const stack = [...roots];
  while (stack.length) {
    const node = stack.pop();
    n++;
    if (node.dir) stack.push(...node.children);
  }
  return n;
}

/** Top-level item summaries (protocol.ItemSummary) of a forest. */
export function summarizeRoots(roots) {
  const totals = (node) => {
    if (!node.dir) return { size: node.size, files: 1 };
    let size = 0;
    let files = 0;
    for (const child of node.children) {
      const t = totals(child);
      size += t.size;
      files += t.files;
    }
    return { size, files };
  };
  return roots.map((root) => {
    const t = totals(root);
    return { name: root.name, size: t.size, dir: root.dir, files: t.files };
  });
}

// ---------------------------------------------------------------------------
// Rendering Blender files (docs/SPEC.md §9.9)
// ---------------------------------------------------------------------------

/** The most frames of a render job (protocol.MaxRenderFrames). */
export const MAX_RENDER_FRAMES = 100000;
/** The most dots of a render's frame grid: more frames share a dot. */
export const MAX_GRID_DOTS = 480;
/** The colours of a render's lanes, in order (Chimera's ice and silver first). */
export const LANE_COLOURS = Object.freeze(['#93d4ee', '#dadde0', '#8fe0b0', '#c3b3f5', '#f2c6a0']);

/**
 * Reads a frame list as the core writes it and the user types it: "1-240", "1-240x2",
 * "5,7,9-12". Returns [{start, end, step}] or null when it isn't a valid list (frames
 * 0 to 1048574, ranges that don't end before they start).
 */
export function parseFrameList(spec) {
  if (typeof spec !== 'string' || !spec.trim()) return null;
  const out = [];
  for (const raw of spec.split(',')) {
    const m = /^\s*(\d{1,7})(?:\s*-\s*(\d{1,7})(?:\s*[xX]\s*(\d{1,7}))?)?\s*$/.exec(raw);
    if (!m) return null;
    const start = Number(m[1]);
    const end = m[2] === undefined ? start : Number(m[2]);
    const step = m[3] === undefined ? 1 : Number(m[3]);
    if (end < start || step < 1 || end > 1048574) return null;
    out.push({ start, end, step });
  }
  return out;
}

/** The frames of ranges, sorted, each once (at most limit of them). */
export function expandFrames(ranges, limit = MAX_RENDER_FRAMES) {
  const seen = new Set();
  for (const r of ranges ?? []) {
    for (let f = r.start; f <= r.end && seen.size < limit; f += r.step || 1) seen.add(f);
  }
  return [...seen].sort((a, b) => a - b);
}

/** How many frames a frame list names (0 when it isn't one). */
export function countFrames(spec) {
  const ranges = parseFrameList(spec);
  return ranges ? expandFrames(ranges).length : 0;
}

/** A scene's frames as a frame list: "1-250", "1-250x2" with a step, "7" for one frame. */
export function sceneFrames(scene) {
  const start = Math.max(0, Number(scene?.frame_start) || 0);
  const end = Math.max(start, Number(scene?.frame_end) || start);
  const step = Math.max(1, Number(scene?.frame_step) || 1);
  if (start === end) return String(start);
  return step > 1 ? `${start}-${end}x${step}` : `${start}-${end}`;
}

const RENDER_STATES = {
  preparing: 'Preparing',
  sending: 'Sending the file',
  rendering: 'Rendering',
  done: 'Done',
  failed: 'Failed',
  cancelled: 'Cancelled',
};

/** What a render job's state is called. */
export function renderStateLabel(state) {
  return pick(RENDER_STATES, state) ?? 'Rendering';
}

/** Whether a render job has ended. */
export function renderFinal(state) {
  return state === 'done' || state === 'failed' || state === 'cancelled';
}

/** A lane's Blender and GPU: "Blender 5.2.5 · NVIDIA … with OptiX" ("" when unknown). */
export function laneHardware(lane) {
  const parts = [];
  if (typeof lane?.blender === 'string' && lane.blender) parts.push(`Blender ${lane.blender}`);
  if (typeof lane?.device === 'string' && lane.device) parts.push(lane.device);
  return parts.join(' · ');
}

/**
 * The frame grid of a render job: one entry per dot, in frame order. A dot stands for
 * one frame, or for several when there are more than maxDots: {state: "saved" | "given"
 * | "waiting", lane: the index of the lane that saved its (last) frame, else -1}.
 */
export function frameGrid(job, maxDots = MAX_GRID_DOTS) {
  const frames = expandFrames(parseFrameList(job?.frames) ?? []);
  if (!frames.length) return [];
  const owner = new Map();
  const given = new Set();
  (Array.isArray(job.lanes) ? job.lanes : []).forEach((lane, i) => {
    for (const f of expandFrames(parseFrameList(lane?.saved) ?? [])) owner.set(f, i);
    for (const f of expandFrames(parseFrameList(lane?.chunk) ?? [])) given.add(f);
  });
  const per = Math.ceil(frames.length / Math.max(1, maxDots));
  const dots = [];
  for (let i = 0; i < frames.length; i += per) {
    const group = frames.slice(i, i + per);
    const saved = group.filter((f) => owner.has(f));
    if (saved.length === group.length) {
      dots.push({ state: 'saved', lane: owner.get(group[group.length - 1]) });
    } else if (group.some((f) => given.has(f) || owner.has(f))) {
      dots.push({ state: 'given', lane: -1 });
    } else {
      dots.push({ state: 'waiting', lane: -1 });
    }
  }
  return dots;
}

/**
 * A rough time left of a running render, in seconds, from the pace of the frames saved
 * so far (0 when it can't tell yet: fewer than 2 frames, or not rendering).
 */
export function renderTimeLeft(job, now = Date.now()) {
  const saved = Number(job?.frames_saved) || 0;
  const total = Number(job?.frames_total) || 0;
  const started = parseTime(job?.started_at);
  if (job?.state !== 'rendering' || saved < 2 || total <= saved || !started) return 0;
  const elapsed = (now - started) / 1000;
  if (elapsed <= 0) return 0;
  return Math.round(((total - saved) * elapsed) / saved);
}
