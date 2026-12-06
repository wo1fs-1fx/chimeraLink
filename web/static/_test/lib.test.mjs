// Unit tests for the pure UI helpers in lib.js:
//
//   node --test web/static/_test/lib.test.mjs     (or plain "node --test" in the repo)
//
// This folder starts with "_", so go:embed leaves it out of the binary.

import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import { test } from 'node:test';

import {
  LANE_COLOURS,
  MARK_DEFS,
  MARK_HEIGHT,
  MARK_ROWS,
  MARK_SHAPES,
  MARK_SVG,
  MARK_WIDTH,
  MAX_WINDOW_MANIFEST_BYTES,
  UI_EVENTS,
  WINDOW_CHANNEL,
  cleanLabel,
  countFrames,
  expandFrames,
  frameGrid,
  laneHardware,
  parseFrameList,
  renderFinal,
  renderStateLabel,
  renderTimeLeft,
  sceneFrames,
  dotDepth,
  dotsPath,
  dotTurn,
  escapeHTML,
  hmacSha256Hex,
  isNewerClaim,
  isStaleSnapshot,
  itemCount,
  itemsTitle,
  ledPanel,
  markDots,
  pagePort,
  parseHash,
  peerStatus,
  proofMatches,
  proofMessage,
  relaunchProgress,
  sha256,
  sha256Lines,
  singleURL,
  standalonePage,
  textBytes,
  toHex,
  tooBigForWindow,
  transferTitle,
  validToken,
  verifyCodeOf,
  waitingCodes,
} from '../lib.js';

// The core's side of GET /api/local/proof (docs/SPEC.md §4), as the Go code computes it.
const coreProof = (token, port, nonce) =>
  crypto.createHmac('sha256', Buffer.from(token, 'utf8')).update(`chimeralink-proof-v1\n${port}\n${nonce}`, 'utf8').digest('hex');

test('proofMessage: the exact bytes the core authenticates', () => {
  assert.equal(proofMessage('47475', 'ab'.repeat(16)), `chimeralink-proof-v1\n47475\n${'ab'.repeat(16)}`);
  assert.equal(proofMessage(80, '00'), 'chimeralink-proof-v1\n80\n00');
});

test('pagePort: location.port, or 80 without one', () => {
  assert.equal(pagePort('47475'), '47475');
  assert.equal(pagePort(''), '80');
  assert.equal(pagePort(undefined), '80');
  assert.equal(pagePort(8080), '8080');
  assert.equal(pagePort('12a'), '80');
});

test('sha256 / hmacSha256Hex match node:crypto (the fallback for pages without crypto.subtle)', () => {
  assert.equal(toHex(sha256(new Uint8Array(0))), 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
  assert.equal(toHex(sha256(new TextEncoder().encode('abc'))), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  for (const len of [55, 56, 64, 1000, 100000]) {
    const bytes = crypto.randomBytes(len);
    assert.equal(toHex(sha256(bytes)), crypto.createHash('sha256').update(bytes).digest('hex'), `${len} bytes`);
  }
  // RFC 4231 test case 2.
  assert.equal(hmacSha256Hex('Jefe', 'what do ya want for nothing?'), '5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843');
  // Every length around the 64-byte block (the UI token is 64 hex characters) and the padding edges.
  for (const keyLen of [0, 1, 32, 63, 64, 65, 100, 200]) {
    for (const msgLen of [0, 1, 55, 56, 63, 64, 65, 119, 120, 1000]) {
      const key = crypto.randomBytes(keyLen).toString('hex').slice(0, keyLen);
      const msg = 'é'.repeat(msgLen).slice(0, msgLen);
      const want = crypto.createHmac('sha256', Buffer.from(key, 'utf8')).update(msg, 'utf8').digest('hex');
      assert.equal(hmacSha256Hex(key, msg), want, `key ${keyLen}, message ${msgLen}`);
    }
  }
  for (let i = 0; i < 200; i++) {
    const token = crypto.randomBytes(32).toString('hex');
    const nonce = crypto.randomBytes(16).toString('hex');
    const port = String(1024 + i * 211);
    assert.equal(hmacSha256Hex(token, proofMessage(port, nonce)), coreProof(token, port, nonce));
  }
});

test('proofMatches: exactly the expected 64 lowercase hex characters', () => {
  const token = 'f'.repeat(64);
  const good = coreProof(token, '47475', '0123456789abcdef0123456789abcdef');
  assert.equal(proofMatches(good, good), true);
  assert.equal(proofMatches(good.toUpperCase(), good), false, 'uppercase is not the answer the core gives');
  assert.equal(proofMatches(good.slice(1), good), false);
  assert.equal(proofMatches(`${good}0`, good), false);
  assert.equal(proofMatches(coreProof('e'.repeat(64), '47475', '0123456789abcdef0123456789abcdef'), good), false, 'made with another token');
  assert.equal(proofMatches(coreProof(token, '47476', '0123456789abcdef0123456789abcdef'), good), false, 'another port');
  for (const bad of [undefined, null, '', 42, {}, [], 'z'.repeat(64)]) assert.equal(proofMatches(bad, good), false, String(bad));
  assert.equal(proofMatches(good, undefined), false);
});

test('parseHash: launch code', () => {
  const code = 'Zk3_q-8AbCdEfGhIjKlMnO'; // 22 chars of base64url, like the core's codes
  assert.deepEqual(parseHash(`#code=${code}`), { token: null, code, rest: '', demo: false, firstRun: false, demoOS: 'macos' });
  assert.equal(parseHash('#code=%5Aab').code, 'Zab', 'percent-encoded codes are decoded');
  assert.equal(parseHash('code=abc').code, 'abc', 'the leading # is optional');
});

test('parseHash: invalid codes are dropped and never end up in rest', () => {
  for (const bad of ['#code=', '#code=a!b', '#code=%E0%A4%A', `#code=${'a'.repeat(257)}`, '#code=a%20b', '#code=a/b']) {
    const info = parseHash(bad);
    assert.equal(info.code, null, bad);
    assert.equal(info.rest, '', bad);
  }
  assert.equal(parseHash(`#code=${'a'.repeat(256)}`).code.length, 256);
});

test('parseHash: token, code and other parameters together', () => {
  const info = parseHash('#token=t0k&code=c0d&demo-firstrun-linux');
  assert.equal(info.token, 't0k');
  assert.equal(info.code, 'c0d');
  assert.equal(info.rest, 'demo-firstrun-linux');
  assert.equal(info.demo, true);
  assert.equal(info.firstRun, true);
  assert.equal(info.demoOS, 'linux');
  // A code never makes a page a demo, even if it contains the word.
  assert.equal(parseHash('#code=demo-linux').demo, false);
  // The last valid value wins; invalid ones don't erase it.
  assert.equal(parseHash('#code=first&code=bad!').code, 'first');
  assert.equal(parseHash('#code=first&code=second').code, 'second');
});

test('parseHash: token handling is unchanged', () => {
  assert.deepEqual(parseHash('#token=abc&demo'), { token: 'abc', code: null, rest: 'demo', demo: true, firstRun: false, demoOS: 'macos' });
  assert.equal(parseHash('#token=a b').token, null);
  assert.deepEqual(parseHash(undefined), { token: null, code: null, rest: '', demo: false, firstRun: false, demoOS: 'macos' });
});

test('validToken', () => {
  assert.equal(validToken('a'.repeat(64)), true);
  assert.equal(validToken('A-z_9'), true);
  for (const bad of ['', 'a b', 'a\nb', 'ä', 'a'.repeat(257), null, undefined, 42, {}]) assert.equal(validToken(bad), false, String(bad));
});

test('itemCount: item_count wins, else the list length (older snapshots)', () => {
  const fifty = Array.from({ length: 50 }, (_, i) => ({ name: `f${i}` }));
  assert.equal(itemCount({ items: fifty, item_count: 120 }), 120);
  assert.equal(itemCount({ items: [{ name: 'a' }, { name: 'b' }], item_count: 0 }), 2);
  assert.equal(itemCount({ items: [{ name: 'a' }] }), 1);
  assert.equal(itemCount({ items: [{ name: 'a' }], item_count: -3 }), 1);
  assert.equal(itemCount({ items: [{ name: 'a' }], item_count: 'x' }), 1);
  assert.equal(itemCount({ items: [{ name: 'a' }], item_count: 2.9 }), 2);
  assert.equal(itemCount({ items: 'nope' }), 0);
  assert.equal(itemCount(null), 0);
});

test('itemsTitle / transferTitle use the total count', () => {
  const fifty = Array.from({ length: 50 }, (_, i) => ({ name: `IMG_${i}.HEIC` }));
  assert.equal(transferTitle({ kind: 'files', items: fifty, item_count: 64 }), 'IMG_0.HEIC and 63 more');
  assert.equal(transferTitle({ kind: 'files', items: fifty, item_count: 2000 }), 'IMG_0.HEIC and 1,999 more');
  assert.equal(transferTitle({ kind: 'files', items: [{ name: 'One' }], item_count: 1 }), 'One');
  assert.equal(transferTitle({ kind: 'files', items: [{ name: 'One' }], item_count: 5 }), 'One and 4 more');
  // Older snapshots: no item_count.
  assert.equal(transferTitle({ kind: 'files', items: [{ name: 'a' }, { name: 'b' }, { name: 'c' }] }), 'a and 2 more');
  assert.equal(transferTitle({ kind: 'files', items: [] }), 'Nothing');
  assert.equal(itemsTitle([], 3), '3 items');
  assert.equal(itemsTitle([{ name: 'a' }]), 'a');
  // A count below the list length never hides listed items.
  assert.equal(itemsTitle([{ name: 'a' }, { name: 'b' }], 1), 'a and 1 more');
  assert.equal(transferTitle({ kind: 'text', text: 'hello there', item_count: 9 }), 'hello there');
});

test('isStaleSnapshot: only a smaller, known rev is stale', () => {
  assert.equal(isStaleSnapshot({ rev: 10 }, { rev: 8 }), true);
  assert.equal(isStaleSnapshot({ rev: 10 }, { rev: 10 }), false, 'the same event again is applied');
  assert.equal(isStaleSnapshot({ rev: 10 }, { rev: 11 }), false);
  assert.equal(isStaleSnapshot({ rev: 10 }, { rev: 0 }), false, 'rev 0 is never stale');
  assert.equal(isStaleSnapshot({ rev: 10 }, {}), false, 'a missing rev is never stale');
  assert.equal(isStaleSnapshot({}, { rev: 3 }), false);
  assert.equal(isStaleSnapshot({ rev: 0 }, { rev: 3 }), false);
  assert.equal(isStaleSnapshot(undefined, { rev: 3 }), false, 'a new transfer');
  assert.equal(isStaleSnapshot({ rev: 'x' }, { rev: 3 }), false);
  assert.equal(isStaleSnapshot({ rev: 2 ** 40 }, { rev: 2 ** 40 - 1 }), true);
});

test('isNewerClaim: later time wins, ties by id, total order', () => {
  assert.equal(isNewerClaim({ id: 'a', at: 2 }, { id: 'b', at: 1 }), true);
  assert.equal(isNewerClaim({ id: 'b', at: 1 }, { id: 'a', at: 2 }), false);
  assert.equal(isNewerClaim({ id: 'b', at: 5 }, { id: 'a', at: 5 }), true);
  assert.equal(isNewerClaim({ id: 'a', at: 5 }, { id: 'b', at: 5 }), false);
  assert.equal(isNewerClaim({ id: 'a', at: 5 }, { id: 'a', at: 5 }), false, 'never newer than itself');
  assert.equal(isNewerClaim({ id: 'a', at: 'junk' }, { id: 'b', at: 1 }), false);
  assert.equal(isNewerClaim({ id: 'z' }, { id: 'a', at: 0 }), true);
  // Exactly one of two distinct claims is the newer one.
  const claims = [
    { id: '1', at: 7 },
    { id: '2', at: 7 },
    { id: '3', at: 8 },
  ];
  for (const a of claims) {
    for (const b of claims) {
      if (a === b) continue;
      assert.notEqual(isNewerClaim(a, b), isNewerClaim(b, a), `${a.id} vs ${b.id}`);
    }
  }
});

test('relaunchProgress: done only on a different core instance', () => {
  const asked = { from: 'aaaaaaaaaaaaaaaa', dropped: false, reconnected: false };
  // The old core's own env (first_run:false) and the "relaunching" reply: keep waiting.
  assert.equal(relaunchProgress(asked, { first_run: false, instance: 'aaaaaaaaaaaaaaaa' }, true), 'wait');
  // Disconnected: wait.
  assert.equal(relaunchProgress(asked, { first_run: false, instance: 'bbbbbbbbbbbbbbbb' }, false), 'wait');
  // The new core answered.
  assert.equal(relaunchProgress(asked, { first_run: false, instance: 'bbbbbbbbbbbbbbbb' }, true), 'done');
  // The new core still wants setup.
  assert.equal(relaunchProgress(asked, { first_run: true, instance: 'bbbbbbbbbbbbbbbb' }, true), 'setup');
  // No env yet.
  assert.equal(relaunchProgress(asked, null, true), 'wait');
  // A reconnect alone is not enough while both instances are known.
  assert.equal(relaunchProgress({ ...asked, reconnected: true }, { first_run: false, instance: 'aaaaaaaaaaaaaaaa' }, true), 'wait');
});

test('relaunchProgress: older cores without instance need a reconnect', () => {
  const asked = { from: '', dropped: false, reconnected: false };
  assert.equal(relaunchProgress(asked, { first_run: false }, true), 'wait');
  assert.equal(relaunchProgress({ ...asked, dropped: true, reconnected: true }, { first_run: false }, true), 'done');
  // Old core had an instance, the new one reports none: also fall back to the reconnect.
  assert.equal(relaunchProgress({ from: 'aaaa', reconnected: false }, { first_run: false }, true), 'wait');
  assert.equal(relaunchProgress({ from: 'aaaa', reconnected: true }, { first_run: false }, true), 'done');
  assert.equal(relaunchProgress(null, { first_run: false }, true), 'wait');
});

test('tooBigForWindow: explains the other ways to send', () => {
  const linux = tooBigForWindow('linux', true);
  assert.match(linux, /^This folder is too big to send from the ChimeraLink window\./);
  assert.match(linux, /Right-click it in Files and choose Scripts → Send with ChimeraLink/);
  assert.match(linux, /chimeralink send --to DEVICE PATH/);
  assert.match(tooBigForWindow('macos', false), /^These items are too big.*Right-click them in Finder and choose Quick Actions → Send with ChimeraLink/);
  assert.match(tooBigForWindow('windows', true), /File Explorer and choose Send to → ChimeraLink/);
  assert.match(tooBigForWindow('other', true), /in Files/);
});

test('escapeHTML: text and quoted attribute values', () => {
  assert.equal(escapeHTML(`<a href="x">Tom & Jerry's</a>`), '&lt;a href=&quot;x&quot;&gt;Tom &amp; Jerry&#39;s&lt;/a&gt;');
  assert.equal(escapeHTML("Something else is answering on ChimeraLink's address."), 'Something else is answering on ChimeraLink&#39;s address.');
  assert.equal(escapeHTML(undefined), '');
  assert.equal(escapeHTML(42), '42');
});

test('standalonePage: the notice alone, loading nothing, with no secrets in it', () => {
  const title = "Something else is answering on ChimeraLink's address.";
  const text = 'Close this window and open ChimeraLink again from the app menu or the tray icon.';
  const page = standalonePage(title, text);
  assert.match(page, /^<!doctype html>\n<html lang="en">/);
  assert.ok(page.includes(`<h1 id="notice-title">${escapeHTML(title)}</h1>`), 'the title, as text');
  assert.ok(page.includes(`<p id="notice-text">${escapeHTML(text)}</p>`), 'the text, as text');
  assert.ok(page.includes('<main id="notice" class="notice">'), 'the ids the notice has');
  assert.ok(page.includes('<title>ChimeraLink</title>'));
  // Nothing is loaded from anywhere: the page's own policy, no src at all, only data: links.
  assert.ok(page.includes(`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'">`));
  assert.ok(page.indexOf('Content-Security-Policy') < page.indexOf('<link'), 'the policy comes before anything that could load');
  assert.equal(/\ssrc\s*=/i.test(page), false, 'no src attributes');
  const hrefs = [...page.matchAll(/\shref\s*=\s*"([^"]*)"/gi)].map((m) => m[1]);
  assert.deepEqual(
    hrefs.map((h) => h.slice(0, 19)),
    ['data:image/svg+xml,'],
    `only the inline tab icon (${hrefs.map((h) => h.slice(0, 40)).join(', ')})`,
  );
  assert.equal(/@import|url\((?!#|%23)/i.test(page), false, 'no style loads anything (url() only for the mark\'s gradient and glow)');
  assert.equal((page.match(/<script/g) ?? []).length, 1, 'one inline script');
  // Dark only, like the app (Chimera's graphite): the notice's colours whatever the system scheme.
  assert.match(page, /<meta name="color-scheme" content="dark">/);
  assert.match(page, /:root \{\s*color-scheme: dark;\s*--bg: #1b1e21;\s*--panel: #22262a;[^}]*--text: #dadde0;\s*--text-2: #8f969d;/);
  assert.equal(/prefers-color-scheme|light dark/.test(page), false, 'no light variant to fall back to');
  // The still mark (the triangles' dots and the link node), drawn inline: no <use>, nothing
  // to load. The tab icon is the same mark in the middle of a dark square (the page's
  // background), so it shows on a tab strip of any colour.
  assert.ok(page.includes(`<svg class="logo" viewBox="0 0 18 14" aria-hidden="true" focusable="false">${MARK_SVG}</svg>`));
  const icon = decodeURIComponent(page.match(/<link rel="icon" href="data:image\/svg\+xml,([^"]*)">/)[1].replaceAll('&#39;', "'"));
  assert.equal(
    icon,
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-1 -3 20 20"><rect x="-1" y="-3" width="20" height="20" rx="4" fill="#1b1e21"/>${MARK_SVG}</svg>`,
    'the tab icon',
  );
  assert.match(page, /\.logo \{[^}]*width: 72px; height: 56px;/, 'the mark at 4 px a block, like the notice');
  assert.equal(/<use\b/.test(page), false);
  // It closes itself when a newer window claims the windows' channel, like app.js does.
  assert.equal(WINDOW_CHANNEL, 'chimeralink.windows');
  assert.ok(page.includes(`new BroadcastChannel(${JSON.stringify(WINDOW_CHANNEL)})`));
  assert.match(page, /m\.type === 'claim' && typeof m\.id === 'string' && m\.id !== ''\) window\.close\(\)/);
  // Only the two texts given go in: nothing that looks like a token or a launch code.
  assert.equal(/[0-9a-f]{32}/i.test(page), false, 'no token-like hex');
  assert.equal(/token|code=|sessionStorage|localStorage|fetch\(|XMLHttpRequest|serviceWorker/i.test(page), false);
});

// ---------------------------------------------------------------------------
// The mark
// ---------------------------------------------------------------------------

const readRepo = (file) => fs.readFileSync(new URL(`../../../${file}`, import.meta.url), 'utf8');

test('markDots: three triangles of 40 dots, one block apart, and the 2 x 2 node between their tips', () => {
  assert.equal(MARK_ROWS.length, MARK_HEIGHT);
  assert.ok(MARK_ROWS.every((row) => row.length === MARK_WIDTH && /^[.#o]+$/.test(row)));
  const dots = markDots();
  const of = (part) => dots.filter((d) => d.part === part);
  for (const part of ['top', 'left', 'right']) assert.equal(of(part).length, 40, part);
  assert.deepEqual(of('node').map(({ x, y }) => [x, y]), [[8, 8], [9, 8], [8, 9], [9, 9]]);
  assert.equal(dots.length, 124);
  // The top triangle is rows 0 to 6 of columns 5 to 12; the left and right ones start at row 6.
  assert.ok(of('top').every(({ x, y }) => y <= 6 && x >= 5 && x <= 12));
  assert.ok(of('left').every(({ x, y }) => y >= 6 && x <= 6));
  assert.ok(of('right').every(({ x, y }) => y >= 6 && x >= 11));
  // Symmetric: the right triangle mirrors the left one, the top one mirrors itself.
  const mirrored = (list) => new Set(list.map(({ x, y }) => `${MARK_WIDTH - 1 - x},${y}`));
  const keys = (list) => new Set(list.map(({ x, y }) => `${x},${y}`));
  assert.deepEqual(keys(of('right')), mirrored(of('left')));
  assert.deepEqual(keys(of('top')), mirrored(of('top')));
});

test('the app icons draw the same mark: ledMark in scripts/make-icons.swift', () => {
  const swift = readRepo('scripts/make-icons.swift');
  const block = swift.match(/\nlet ledMark = BlockMark\(\[\n([\s\S]*?)\n\]\)/);
  assert.ok(block, 'ledMark in make-icons.swift');
  assert.deepEqual([...block[1].matchAll(/^ {4}"([.#o]+)",$/gm)].map((m) => m[1]), [...MARK_ROWS]);
});

test('dotDepth and dotTurn: from a triangle\'s base to its tip, and clockwise round the node', () => {
  const dots = markDots();
  const of = (part) => dots.filter((d) => d.part === part);
  const at = (list, depth) => list.filter((d) => dotDepth(d) === depth).map(({ x, y }) => [x, y]);
  assert.deepEqual(at(of('top'), 0), [[6, 0], [7, 0], [8, 0], [9, 0], [10, 0], [11, 0]]);
  assert.deepEqual(at(of('top'), 1), [[8, 6], [9, 6]]);
  assert.deepEqual(at(of('left'), 0), [[0, 7], [0, 8], [0, 9], [0, 10], [0, 11], [0, 12]]);
  assert.deepEqual(at(of('left'), 1), [[6, 9], [6, 10]]);
  assert.deepEqual(at(of('right'), 0), [[17, 7], [17, 8], [17, 9], [17, 10], [17, 11], [17, 12]]);
  assert.deepEqual(at(of('right'), 1), [[11, 9], [11, 10]]);
  assert.ok(dots.every((d) => dotDepth(d) >= 0 && dotDepth(d) <= 1));
  // A turn starts straight up from the node's centre (9, 9) and goes clockwise.
  assert.equal(dotTurn({ x: 8.5, y: 0 }), 0);
  assert.equal(dotTurn({ x: 17, y: 8.5 }), 0.25);
  assert.equal(dotTurn({ x: 8.5, y: 13 }), 0.5);
  assert.equal(dotTurn({ x: 0, y: 8.5 }), 0.75);
  assert.ok(of('right').every((d) => dotTurn(d) > 0 && dotTurn(d) < 0.5));
  assert.ok(of('left').every((d) => dotTurn(d) > 0.5 && dotTurn(d) < 1));
  assert.ok(of('top').every((d) => dotTurn(d) < 0.1 || dotTurn(d) > 0.9));
  assert.equal(dotsPath([{ x: 1, y: 2 }, { x: 0, y: 0 }], 3, 4), 'M4.5 6.5h0M3.5 4.5h0');
});

test('the still mark: the same markup in the window, on the download page and on the page a closed window leaves', () => {
  const index = readRepo('web/static/index.html');
  const share = readRepo('internal/app/share.go');
  const page = standalonePage('ChimeraLink has quit', 'You can close this window.');
  assert.equal(MARK_SVG, `<defs>${MARK_DEFS}</defs>${MARK_SHAPES}`);
  // The window holds its two parts apart: the paints in the sprite's <defs> (the receive
  // switch and the welcome sheet paint with them too), the dots as #mark.
  assert.ok(index.includes(`\n  <defs>${MARK_DEFS}</defs>\n`), 'index.html: the paints');
  assert.ok(index.includes(`<symbol id="mark" viewBox="0 0 18 14">${MARK_SHAPES}</symbol>`), 'index.html #mark');
  assert.ok(share.includes(`<svg class="mark" viewBox="0 0 18 14" aria-hidden="true" focusable="false">${MARK_SVG}</svg>`), 'the download page');
  assert.ok(page.includes(`viewBox="0 0 18 14" aria-hidden="true" focusable="false">${MARK_SVG}</svg>`), 'the standalone page');
  // No paint in a <symbol> of the window: a browser may hide what is in a symbol wherever
  // no <use> draws it, and a hidden gradient or filter paints nothing.
  const symbols = [...index.replace(/<!--[\s\S]*?-->/g, '').matchAll(/<symbol\b[^>]*>([\s\S]*?)<\/symbol>/g)].map((m) => m[1]);
  assert.ok(symbols.length > 1);
  for (const s of symbols) assert.equal(/<(linearGradient|radialGradient|pattern|filter|clipPath|mask)\b/.test(s), false, s.slice(0, 80));
  // The window's header and notice draw #mark.
  for (const cls of ['brand-mark', 'notice-mark']) {
    assert.ok(index.includes(`<svg class="${cls}" viewBox="0 0 18 14" aria-hidden="true" focusable="false"><use href="#mark"/></svg>`), cls);
  }
  // Its ids are used once in each page: nothing there clashes with them.
  for (const [where, text] of [['index.html', index], ['share.go', share], ['the standalone page', page]]) {
    for (const id of ['mark-lit', 'mark-glow']) assert.equal(text.split(`id="${id}"`).length, 2, `${id} in ${where}`);
  }
  // The triangles' 120 dots (circles of radius 0.39, one gradient from the top left), the
  // node's 4 in ice, each with its glow (not the group: WebKit would draw only the first
  // dot); no unlit dots, nothing that runs or loads.
  const groups = [...MARK_SHAPES.matchAll(/<g ([^>]*)>(.*?)<\/g>/g)];
  assert.equal(groups.map((m) => m[0]).join(''), MARK_SHAPES, 'two groups, nothing else');
  assert.deepEqual(groups.map((m) => m[1]), ['fill="url(#mark-lit)"', 'fill="#8ecde6"']);
  const drawn = (circles, attrs = '') => {
    const each = new RegExp(`<circle cx="([\\d.]+)" cy="([\\d.]+)" r="\\.39"${attrs}/>`, 'g');
    return circles.replace(each, '$1,$2 ').trim().split(' ');
  };
  const centres = (dots) => dots.map(({ x, y }) => `${x + 0.5},${y + 0.5}`);
  const dots = markDots();
  assert.deepEqual(drawn(groups[0][2]), centres(dots.filter((d) => d.part !== 'node')));
  assert.equal(drawn(groups[0][2]).length, 120);
  assert.deepEqual(drawn(groups[1][2], ' filter="url\\(#mark-glow\\)"'), ['8.5,8.5', '9.5,8.5', '8.5,9.5', '9.5,9.5']);
  assert.ok(MARK_DEFS.startsWith('<linearGradient id="mark-lit" gradientUnits="userSpaceOnUse" x1="2.823" y1="3.481" x2="13.149" y2="16.217">'));
  assert.deepEqual(
    [...MARK_SVG.matchAll(/<stop offset="([^"]+)" stop-color="([^"]+)"\/>/g)].map((m) => `${m[1]} ${m[2]}`),
    ['0 #e6e8eb', '.25 #d4d6d9', '.5 #bfc2c5', '.75 #a7abaf', '1 #898e93'],
  );
  assert.equal(/<script|<use|<image|href=|\son\w+=/i.test(MARK_SVG), false);
  // The glow (the node's dots blurred, 0.45 blocks) is not clipped: three blurs past the dots.
  const region = MARK_SVG.match(/<filter id="mark-glow" filterUnits="userSpaceOnUse" x="([\d.]+)" y="([\d.]+)" width="([\d.]+)" height="([\d.]+)">/).slice(1).map(Number);
  assert.ok(MARK_SVG.includes('<feGaussianBlur stdDeviation=".45"/>'));
  const [lo, hi] = [8.5 - 0.39 - 3 * 0.45, 9.5 + 0.39 + 3 * 0.45];
  assert.ok(region[0] <= lo && region[1] <= lo && region[0] + region[2] >= hi && region[1] + region[3] >= hi, `filter region ${region}`);
  // Every box it is drawn in keeps its 9:7.
  const style = readRepo('web/static/style.css');
  const boxes = [
    ...[...style.matchAll(/\.(?:brand|notice|setup)-mark \{ width: (\d+)px; height: (\d+)px;/g)],
    ...[...share.matchAll(/\.mark \{ display: block; width: (\d+)px; height: (\d+)px;/g)],
    ...[...page.matchAll(/\.logo \{ display: block; width: (\d+)px; height: (\d+)px;/g)],
  ].map((m) => [Number(m[1]), Number(m[2])]);
  assert.ok(boxes.length >= 7, `boxes found: ${JSON.stringify(boxes)}`);
  for (const [w, h] of boxes) assert.equal(w * 7, h * 9, `${w} x ${h}`);
});

test('ledPanel: the switch\'s round panel, the mark in its middle with unlit dots all round it', () => {
  const { size, blocks, markX, markY } = ledPanel();
  assert.equal(size, 26);
  assert.deepEqual([markX, markY], [4, 6]);
  const on = new Set(blocks.map(({ x, y }) => `${x},${y}`));
  assert.equal(on.size, blocks.length);
  // Every dot, even a lit one (radius 0.39), is whole inside the round well.
  for (const { x, y } of blocks) assert.ok(Math.hypot(x + 0.5 - size / 2, y + 0.5 - size / 2) + 0.39 <= size / 2, `${x},${y}`);
  // The mark and a ring of blocks round it are on the panel.
  for (let y = -1; y <= MARK_HEIGHT; y++) {
    for (let x = -1; x <= MARK_WIDTH; x++) assert.ok(on.has(`${markX + x},${markY + y}`), `${x},${y} of the mark`);
  }
  // Off, the triangles a block further out still land on the panel's dots.
  const apart = { top: [0, -1], left: [-1, 0], right: [1, 0] };
  for (const d of markDots().filter((d) => d.part !== 'node')) {
    const [dx, dy] = apart[d.part];
    assert.ok(on.has(`${markX + d.x + dx},${markY + d.y + dy}`), `${d.part} ${d.x},${d.y}`);
  }
  // Round: the same mirrored either way.
  for (const { x, y } of blocks) assert.ok(on.has(`${size - 1 - x},${y}`) && on.has(`${x},${size - 1 - y}`) && on.has(`${y},${x}`));
});

test('standalonePage: untrusted-looking texts stay text', () => {
  const page = standalonePage('<img src=x onerror=alert(1)>', '</p><script>alert(2)</script>');
  assert.ok(page.includes('<h1 id="notice-title">&lt;img src=x onerror=alert(1)&gt;</h1>'));
  assert.ok(page.includes('<p id="notice-text">&lt;/p&gt;&lt;script&gt;alert(2)&lt;/script&gt;</p>'));
  assert.equal((page.match(/<script/g) ?? []).length, 1);
});

test('MAX_WINDOW_MANIFEST_BYTES leaves room below protocol.MaxOfferBytes (64 MiB)', () => {
  assert.equal(MAX_WINDOW_MANIFEST_BYTES, 60 * 1024 * 1024);
  assert.ok(MAX_WINDOW_MANIFEST_BYTES < 64 * 1024 * 1024);
  // The UI measures UTF-8 bytes, not string length.
  assert.equal(textBytes('€'), 3);
});

test('verifyCodeOf: a transfer\'s code as both screens show it, or nothing', () => {
  assert.equal(verifyCodeOf({ verify_code: '482 913' }), '482 913');
  assert.equal(verifyCodeOf({ verify_code: '007123' }), '007 123');
  for (const t of [{ verify_code: '' }, {}, null, undefined, { verify_code: '48 2913x' }, { verify_code: '4829131' }, { verify_code: 482913 }, { verify_code: '４８２９１３' }]) {
    assert.equal(verifyCodeOf(t), '', JSON.stringify(t));
  }
});

test('waitingCodes: outgoing sends that wait with their code, oldest first', () => {
  const t = (id, over) => ({ id, direction: 'out', state: 'waiting', verify_code: '111 111', created_at: '2026-12-01T10:00:00Z', ...over });
  const list = [
    t('a', { created_at: '2026-12-01T10:00:05Z' }),
    t('b', { verify_code: '' }), // the code isn't known yet
    t('c', { direction: 'in', state: 'pending' }), // a request to this device: the request dialog shows it
    t('d', { state: 'transferring' }), // answered
    t('e', { created_at: '2026-12-01T10:00:01Z' }),
  ];
  assert.deepEqual(waitingCodes(list).map((x) => x.id), ['e', 'a']);
  assert.deepEqual(waitingCodes(new Map(list.map((x) => [x.id, x])).values()).map((x) => x.id), ['e', 'a']);
  assert.deepEqual(waitingCodes(undefined), []);
});

test('peerStatus: a send waiting for the answer shows its code once known', () => {
  const peer = 'p1';
  const base = { id: 'x', direction: 'out', state: 'waiting', peer: { id: peer }, created_at: '2026-12-01T10:00:00Z' };
  let st = peerStatus(peer, [{ ...base, verify_code: '' }], undefined, 0);
  assert.equal(st.label, 'Waiting…');
  assert.ok(st.waiting && st.code === '' && st.tone === 'accent' && st.ring === 'spin');
  st = peerStatus(peer, [{ ...base, verify_code: '482 913' }], undefined, 0);
  assert.equal(st.label, 'Waiting · 482 913');
  assert.ok(st.waiting && st.code === '482 913' && st.tone === 'accent');
  // Two at once: the oldest one's code (the other device asks about it first).
  st = peerStatus(peer, [{ ...base, id: 'y', verify_code: '222 222', created_at: '2026-12-01T10:00:09Z' }, { ...base, verify_code: '111 111' }], undefined, 0);
  assert.equal(st.code, '111 111');
  // Another device's send, or one that moves: no code here.
  assert.equal(peerStatus('other', [{ ...base, verify_code: '482 913' }], undefined, 0).code, '');
  st = peerStatus(peer, [{ ...base, state: 'transferring', verify_code: '482 913', total_bytes: 4, done_bytes: 1 }], undefined, 0);
  assert.ok(st.label === 'Sending 25%' && !st.waiting && st.code === '');
  // One moves and another waits with its code: the code comes first, the bar stays.
  st = peerStatus(peer, [{ ...base, id: 'm', state: 'transferring', total_bytes: 4, done_bytes: 2 }, { ...base, verify_code: '482 913' }], undefined, 0);
  assert.ok(st.label === 'Waiting · 482 913' && st.ring === 'progress' && st.fraction === 0.5 && st.waiting && st.code === '482 913', JSON.stringify(st));
  st = peerStatus(peer, [{ ...base, state: 'preparing' }], undefined, 0);
  assert.ok(st.label === 'Preparing…' && !st.waiting && st.tone === 'active');
  assert.deepEqual(peerStatus(peer, [], undefined, 0), { ring: null, fraction: 0, label: '', tone: '', waiting: false, code: '' });
});

test('sha256Lines: two lines of eight groups of four, as people compare it', () => {
  const sum = crypto.createHash('sha256').update('x').digest('hex');
  const lines = sha256Lines(sum);
  assert.equal(lines.length, 2);
  assert.equal(lines.join(' ').replace(/ /g, ''), sum);
  for (const line of lines) assert.match(line, /^([0-9a-f]{4} ){7}[0-9a-f]{4}$/);
  assert.deepEqual(sha256Lines(sum.toUpperCase()), lines);
  for (const bad of ['', sum.slice(1), `${sum}0`, `g${sum.slice(1)}`, null, 42]) assert.equal(sha256Lines(bad), null, String(bad));
});

test('standalonePage: the title wraps balanced, the text pretty', () => {
  const html = standalonePage('ChimeraLink has quit', 'You can close this window.');
  assert.match(html, /h1 \{[^}]*text-wrap: balance;/);
  assert.match(html, /p \{[^}]*text-wrap: pretty;/);
});

// The characters below are made from code points, so that this file holds none of them
// as they are (scripts/sourcetext_test.go).
const fromCodePoints = (...cps) => cps.map((cp) => String.fromCodePoint(cp));

test('cleanLabel: removes bidi embeddings, overrides and isolates, nothing else', () => {
  for (const c of fromCodePoints(0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069)) {
    assert.equal(cleanLabel(`invoice${c}txt.exe`), 'invoicetxt.exe');
  }
  for (const c of fromCodePoints(0x200e, 0x200f, 0x2029, 0xe9, 0x2065, 0x206a)) {
    assert.equal(cleanLabel(`a${c}b`), `a${c}b`);
  }
});

test('singleURL: a link with an invisible formatting character is refused', () => {
  assert.equal(singleURL(' https://example.com/a '), 'https://example.com/a');
  const invisible = [0xad, 0x61c, 0x180e, 0x200b, 0x200c, 0x200d, 0x200e, 0x200f, 0x202a, 0x202e, 0x2060, 0x2064, 0x2066, 0x2069, 0xfeff];
  for (const cp of invisible) {
    assert.equal(singleURL(`https://example.com/${String.fromCodePoint(cp)}a`), null, `U+${cp.toString(16)}`);
  }
});

test('parseFrameList: the frame lists the core and the Render view use', () => {
  assert.deepEqual(parseFrameList('1-240'), [{ start: 1, end: 240, step: 1 }]);
  assert.deepEqual(parseFrameList(' 1 - 9 x 4 , 12'), [{ start: 1, end: 9, step: 4 }, { start: 12, end: 12, step: 1 }]);
  assert.deepEqual(parseFrameList('0'), [{ start: 0, end: 0, step: 1 }]);
  for (const bad of ['', '  ', '-1', '5-1', '1-9x0', '1,,2', 'a', '1048575', '12345678', '1.5', undefined, 7]) {
    assert.equal(parseFrameList(bad), null, String(bad));
  }
});

test('expandFrames / countFrames: sorted, each frame once', () => {
  assert.deepEqual(expandFrames(parseFrameList('5,1-3,3')), [1, 2, 3, 5]);
  assert.deepEqual(expandFrames(parseFrameList('1-9x4')), [1, 5, 9]);
  assert.equal(countFrames('1-240x2'), 120);
  assert.equal(countFrames('nope'), 0);
  assert.equal(expandFrames(parseFrameList('0-200000'), 10).length, 10);
});

test('sceneFrames: a scene range as a frame list', () => {
  assert.equal(sceneFrames({ frame_start: 1, frame_end: 250, frame_step: 1 }), '1-250');
  assert.equal(sceneFrames({ frame_start: 1, frame_end: 250, frame_step: 2 }), '1-250x2');
  assert.equal(sceneFrames({ frame_start: 7, frame_end: 7 }), '7');
  assert.equal(sceneFrames({ frame_start: -3, frame_end: 10 }), '0-10');
  assert.equal(sceneFrames(null), '0');
});

test('frameGrid: saved frames light in their lane, given ones amber, the rest wait', () => {
  const job = { frames: '1-6', lanes: [{ saved: '1-2', chunk: '3-4' }, { saved: '5' }] };
  assert.deepEqual(frameGrid(job), [
    { state: 'saved', lane: 0 },
    { state: 'saved', lane: 0 },
    { state: 'given', lane: -1 },
    { state: 'given', lane: -1 },
    { state: 'saved', lane: 1 },
    { state: 'waiting', lane: -1 },
  ]);
  // More frames than dots: a dot lights once all its frames are saved.
  const big = { frames: '1-10', lanes: [{ saved: '1-5', chunk: '' }, { saved: '6', chunk: '' }] };
  assert.deepEqual(frameGrid(big, 5), [
    { state: 'saved', lane: 0 }, // frames 1-2
    { state: 'saved', lane: 0 }, // 3-4
    { state: 'saved', lane: 1 }, // 5-6: saved by two lanes, coloured by the last one's
    { state: 'waiting', lane: -1 }, // 7-8
    { state: 'waiting', lane: -1 }, // 9-10
  ]);
  assert.deepEqual(frameGrid({ frames: '', lanes: [] }), []);
  assert.deepEqual(frameGrid({ frames: '1-3', lanes: 'nope' }).map((d) => d.state), ['waiting', 'waiting', 'waiting']);
  assert.ok(LANE_COLOURS.length >= 4);
});

test('renderTimeLeft: from the pace so far, only while rendering', () => {
  const now = Date.parse('2026-12-05T10:10:00Z');
  const job = { state: 'rendering', frames_saved: 10, frames_total: 40, started_at: '2026-12-05T10:00:00Z' };
  assert.equal(renderTimeLeft(job, now), 1800); // 10 frames in 10 min: 30 more take 30 min
  assert.equal(renderTimeLeft({ ...job, frames_saved: 1 }, now), 0);
  assert.equal(renderTimeLeft({ ...job, state: 'done' }, now), 0);
  assert.equal(renderTimeLeft({ ...job, started_at: '' }, now), 0);
});

test('render labels', () => {
  assert.equal(renderStateLabel('sending'), 'Sending the file');
  assert.equal(renderStateLabel('something new'), 'Rendering');
  assert.ok(renderFinal('done') && renderFinal('failed') && renderFinal('cancelled') && !renderFinal('rendering'));
  assert.equal(laneHardware({ blender: '5.2.5', device: 'RTX with OptiX' }), 'Blender 5.2.5 · RTX with OptiX');
  assert.equal(laneHardware({}), '');
  assert.ok(UI_EVENTS.includes('render'));
});
