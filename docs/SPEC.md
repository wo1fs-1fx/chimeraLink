# ChimeraLink — Architecture & Contracts (v1)

ChimeraLink is an AirDrop-style app for sending files, folders, text and links between
macOS, Windows and Linux computers on the same local network. One Go "core" runs on
every OS; the UI is an embedded web app served on 127.0.0.1. On macOS a small native
Swift shell (menu bar app + WKWebView window) hosts the core. On Windows/Linux the core
shows a tray icon and opens the UI in a chromeless Edge/Chrome `--app` window (or the
default browser as a fallback).

This file is the single source of truth for every package. **The exported Go APIs listed
here are stable**: add unexported helpers freely, add *new* exported identifiers only when
needed, and don't rename, remove or change the signature of existing ones.

Module path: `chimeralink` (Go 1.27.4 or newer, as go.mod's `go` line says). The only
dependencies are the ones in go.mod: `fyne.io/systray`, `golang.org/x/net/ipv4`,
`golang.org/x/sys/{unix,windows,windows/registry}`, `golang.org/x/text/unicode/norm`,
and `github.com/godbus/dbus/v5`, which `fyne.io/systray` brings into the Linux and
Windows builds (go.mod lists it as indirect). A
new dependency needs a good reason, and every third-party component (with its license)
is listed in THIRD_PARTY_NOTICES.md.
Everything must build with `CGO_ENABLED=0` for darwin/{arm64,amd64}, windows/amd64,
linux/{amd64,arm64}. Use build tags / `_windows.go` / `_unix.go` / `_darwin.go` /
`_linux.go` file suffixes for OS-specific code.

---------------------------------------------------------------------------------------

## 0. Product behaviour (what the user experiences)

* Open ChimeraLink on two computers on the same Wi-Fi/LAN → each appears in the other's
  "Nearby" list within ~2 s (UDP broadcast + multicast; subnet-scan and "add by
  address" fallbacks).
* The window (dark only, in the Chimera look) has three views: **Devices** (the deck
  with the mark switch that turns receiving off and on, the receive mode and *Choose
  files…* / *Choose folder…*; then the Nearby list of device rows), **Activity**
  (requests waiting for an answer, running and finished transfers) and **Settings**.
* Drag files/folders onto a device (its row) or the window (or pick files, or
  right-click → "Send with ChimeraLink" in Finder / "Send to → ChimeraLink" in Explorer /
  file-manager script on Linux, then click a device). The receiver gets an
  Accept/Decline prompt showing the sender, the items and the transfer's 6-digit
  verification code, which the sender shows too while it waits (§2.5); a checkbox
  "Always accept from \<device>" marks the sender as trusted. Trusted devices are
  auto-accepted (like AirDrop between your own Apple-ID devices). Each device has a
  fingerprint for checks outside a transfer (§2.1).
* Files land in the Downloads folder (configurable). Folders keep their structure.
  Name clashes become `name (1).ext`. Delivery is all-or-nothing: files are written
  into a hidden temp folder first and moved into Downloads only when everything arrived.
* Progress bar in the device's row and in the deck, Activity with speed/ETA, cancel on
  both sides, "Show in Finder/Explorer", "Open".
* Text/links/clipboard: send a snippet or your clipboard; receiver sees it, it's copied
  to the receiver's clipboard (setting, default on), links get an "Open link" button.
* Everything is end-to-end encrypted with mutual TLS 1.3; each device's identity is a
  self-signed certificate whose public-key fingerprint is its device ID.
* Receive modes: Everyone (prompt unknown, auto-accept trusted) / Trusted only / Off.
* "Get ChimeraLink on another device": temporarily serves the Windows/Linux builds over plain
  HTTP on port 47476 so a PC can download the app from the Mac with a browser, with each
  build's SHA-256 to compare with the share dialog on the Mac (§4.4).

---------------------------------------------------------------------------------------

## 1. Repository layout

```
go.mod, tools.go
cmd/chimeralink/        CLI entry point
internal/version/       version vars
internal/protocol/      wire types & constants
internal/identity/      keys, self-signed cert, fingerprints
internal/fsutil/        filename sanitising, unique names, walking, free space
internal/peer/          HTTPS peer server + client (mutual TLS)
internal/transfer/      transfer manager (send/receive state machine)
internal/discovery/     UDP announce/listen, peer table, scan, manual
internal/platform/      OS integration (windows/launch/notify/...)
internal/tray/          tray icon (windows/linux via fyne systray)
internal/config/        settings persistence
internal/app/           wiring, local API (HTTP+SSE), share server, CLI handoff
internal/render/        rendering Blender files on another device (§9)
web/                    embedded UI (embed.go + static/)
macos/                  Swift shell sources, Info.plist
scripts/                build + install scripts (and their Go tests), icon generator
assets/icons/           generated icons
README.md, docs/        user docs
LICENSE                 the MIT License (code and documentation)
SECURITY.md             how to report a vulnerability
THIRD_PARTY_NOTICES.md  third-party components and their licenses
TRADEMARKS.md           the names and branding, which the MIT License doesn't cover
.github/ISSUE_TEMPLATE/ bug report form
```

The embedded icon files `internal/tray/icons/tray.ico`, `internal/tray/icons/tray.png`,
`internal/platform/icons/chimeralink-256.png` and `web/static/favicon.png` are written by
the icon generator (scripts/make-icons.swift), together with assets/icons/; they must
exist for `go:embed`. Change the generator and run it again rather than editing them.

---------------------------------------------------------------------------------------

## 2. Ports, discovery, wire protocol

| Purpose | Port | Bind |
|---|---|---|
| Peer API (HTTPS, mutual TLS 1.3) | TCP 47474 (fallback: OS-assigned if busy; real port is announced) | 0.0.0.0 |
| Discovery | UDP 47474 (SO_REUSEADDR/SO_REUSEPORT) | 0.0.0.0 |
| Local UI + local API | TCP 47475 (fallback: OS-assigned) | 127.0.0.1 only |
| "Get ChimeraLink" download page (only while enabled) | TCP 47476 | 0.0.0.0 |

Multicast group `239.255.74.74`. All constants are in `internal/protocol`.

### 2.1 Identity
* ECDSA P-256 key + self-signed X.509 cert (CN `ChimeraLink <first 8 of ID>`, valid
  NotBefore = now-24h, NotAfter = now+20y, serial random 128-bit). Stored PEM (key +
  cert) in `<configDir>/identity.pem`, file mode 0600. Created on first run.
* **Device ID = lowercase hex SHA-256 of the certificate's SubjectPublicKeyInfo DER**
  (64 chars). `identity.ShortID(id)` = first 8 hex chars uppercased, as `XXXX-XXXX`.
* Fingerprint for checks outside a transfer: `protocol.Fingerprint(id)` = the first 20
  hex characters of the device ID (80 bits), uppercase, in 5 groups of 4
  (`"48B3 DFFC 1A2B 3C4D 9E8F"`); `""` for an ID shorter than 20 characters or one that
  doesn't begin with 20 hex digits. Another key whose device ID begins with the same 80
  bits takes about 2^80 key generations, out of reach of key grinding. The local API
  has it as `self.fingerprint` (shown under Settings → About) and `peers[].fingerprint`
  (the device menu, whose *Device ID* row has the full 64-hex ID as its tooltip, as
  Settings → About has for this device); `chimeralink trust` and `chimeralink status`
  print it (§6). (Where this spec says "SPKI fingerprint" or "TLS fingerprint" it means
  the full SHA-256, the device ID itself.)
* The verification code that users compare is made per transfer, from secret nonces
  of both devices (§2.5). Nothing is derived from the two device IDs alone.

### 2.2 Discovery (signed UDP JSON datagrams, ≤ 4096 bytes; format v2)
`protocol.Announcement{magic:"chimeralink", proto:1, type:"announce"|"reply"|"bye", query:bool, ts:int64, to:string, addrs:[]string, key:string, sig:string, device:DeviceInfo}`

* On start, on every interval (5 s ± 1 s jitter), after settings changes and on
  Refresh: send `announce` to (a) multicast group on every up, non-loopback,
  multicast-capable IPv4 interface (x/net/ipv4 `SetMulticastInterface` per interface),
  (b) each interface's directed broadcast address, (c) 255.255.255.255, (d) any
  `ExtraTargets`. Startup/Refresh announcements set `query:true`. The interfaces and
  their addresses are listed again before every announcement round; changes (DHCP,
  another network) apply at once, otherwise everything is re-checked every 30 s.
  Multicast and broadcast copies go out only where their source address is one of
  `addrs`: only out of an interface whose first IPv4 address is listed, a subnet's
  directed broadcast only when the interface's first address in that subnet is listed,
  and 255.255.255.255 only while the default-route address is listed.
* Every datagram (announce, reply, bye) is signed with the device's identity key
  (`discovery.Options.Signer` = the private key in `identity.pem`). `Start` fails if the
  key is missing, is not ECDSA P-256, or if hex(SHA-256(its SPKI DER)) ≠ `Self().ID`.
  * `ts`: sender unix milliseconds, strictly increasing per sending process
    (max(now, last+1)). All copies of one datagram carry the same `ts`.
  * `to`: in a `reply`, the device ID (64 lowercase hex) of the device whose datagram it
    answers; left out (empty) in `announce` and `bye`.
  * `addrs`: the sender's own IPv4 addresses in canonical dotted-decimal form
    ("203.0.113.23"), ranked so that the cap keeps the useful ones: first the address
    the kernel uses for the IPv4 default route (found without sending anything: a UDP
    socket connected to 192.0.2.1:9, then its local address), then the addresses of
    interfaces with physical-looking names (`en*`, `eth*`, `wl*`), then the other
    interfaces', with bridges and virtual interfaces last (`br-*`, `docker*`, `virbr*`,
    `cni*`, `lxdbr*`, `veth*`, `vmnet*`, `vboxnet*`, `tap*`, `tun*`, `utun*`, `zt*`,
    `tailscale*`, `wg*`); within a rank,
    interface-name order. Then its loopback addresses when it also talks over loopback
    (`Options.Loopback` or a loopback `ExtraTargets` entry; 127.0.0.1 if no loopback
    interface is listed), which are always kept. 1–32 entries. A device without such an
    address sends nothing; a host with more than 32 addresses isn't seen over UDP from
    the networks whose addresses don't fit (add it by address there).
  * `key`: base64 (standard, padded) of the DER SubjectPublicKeyInfo
    (`x509.MarshalPKIXPublicKey`) of the sender's ECDSA P-256 public key.
  * `sig`: base64 (standard, padded) of the ASN.1 ECDSA-SHA256 signature over the bytes
    `"chimeralink-announce-v2\n" + type + "\n" + ("1" if query else "0") + "\n" + decimal(ts) + "\n" + to + "\n" + strings.Join(addrs, ",") + "\n" + <the exact bytes of the "device" JSON value as transmitted>`
    (`to` and `addrs` as decoded, `to` = "" when absent; the device value from its `{`
    to its `}`).
* Receiving:
  * Ignore oversized packets, malformed JSON, wrong magic, `proto` ≠ 1, invalid device
    info and our own ID.
  * Accept a datagram only if all of these hold: `key` parses as an ECDSA P-256 public
    key and hex(SHA-256(key DER)) == `device.id`; `addrs` has 1–32 entries, all canonical
    dotted IPv4 addresses; **the packet's source IP is one of `addrs`**; a `reply`'s `to`
    is the receiver's own device ID (an `announce` or `bye` with a `to` is malformed);
    `sig` verifies over the received bytes. Anything else counts as invalid and changes
    nothing: unsigned datagrams, datagrams in the first signed format (no `addrs`),
    datagrams relayed by another host or rewritten by NAT, and replies meant for another
    device. Parsed keys are cached (bounded).
  * Per device ID, the newest accepted `ts` orders datagrams. An `announce` or `reply`
    with an older `ts` is ignored. An equal `ts` is the same datagram arriving via
    another of the sender's addresses: within 1 s of the first copy it may add its
    source as an address, but only into a free slot (a device keeps at most 4
    addresses). It never replaces an address, never comes first, and never changes the
    device info or its freshness; later copies are ignored.
* The peer's address = **packet source IP** + `device.port`. Reply with a unicast `reply`
  (`to` = the sender's ID) to the packet's source ip:port when the (newest) announce has
  `query:true` or the sender ID was not seen in the last 15 s. Replies are rate-limited to
  1/s per ID and 50/s in all.
* `bye` is honoured only if the device is in the table and the bye's `ts` ≥ the newest
  accepted `ts`; it removes the peer immediately. A `bye` for a device that is not in the
  table is ignored and leaves no mark. Peers learned by UDP expire after 20 s of silence.
* When a device leaves the table (bye, expiry, eviction, removal), its newest `ts` is
  remembered for 1 hour (after a bye: the bye's `ts`), in a bounded LRU of 4096 devices.
  Datagrams of that device that are not newer are ignored, so recorded datagrams can't
  bring a sleeping or departed device back. A device whose clock went backwards is
  accepted again once its clock passes that `ts`, or an hour after it left; scan, manual
  and learned peers (TLS) still find it meanwhile.
* The table holds at most 512 devices. UDP datagrams from one source IP may introduce at
  most 16 devices in any minute that the table doesn't remember (neither in the table nor
  left it within the last hour), checked before the signature. Trusted devices,
  remembered devices and devices introduced over TLS (manual addresses and
  `send --to <ip>`, learned offers, probes, scans) are exempt: a LAN host can spoof any
  source address, but not a TLS connection. The refusal is logged at most once a minute:
  `discovery: too many new devices announced from <ip> within a minute (the address may
  be spoofed); ignoring more of them for now`. When the table is full, the least recently seen device
  that is neither trusted (`discovery.Options.Keep`, which the app sets to "is this ID
  trusted") nor confirmed over TLS within the last 20 s is evicted for the newcomer; if
  there is none, the newcomer is refused.
* Device names that look like device IDs (after trimming,
  `^[0-9A-Fa-f]{4}-?[0-9A-Fa-f]{4,64}$`; `discovery.LooksLikeDeviceID`) are shown as
  `Device <name>`, cut to 64 characters, for announced, probed and learned devices
  alike. This device never takes such a name itself (§4.2).
* Builds from before signed discovery, and builds with the first signed format, are not
  shown by newer ones. Their datagrams are ignored and the device is logged at most every
  10 min (`discovery: ignoring unsigned announcements from <ip> ("<name>"): that device
  needs a newer ChimeraLink`, or `… announcements in an older format …`). Datagrams whose
  source isn't in their `addrs` are logged as `discovery: ignoring announcements for
  "<name>" from <ip>: that address isn't one the device announces as its own (relayed,
  or a NAT in between)`. Scan, manual and learned peers (TLS) still find all of them.
* UDP discovery needs the devices on one network without NAT between them. Devices
  behind a VM's or container's NAT, behind Docker port publishing, or across routers
  that NAT are added by address.
* Subnet scan fallback (automatic ~3 s after start if no peers yet, then at most every
  2 min while the peer list is empty; also on Refresh): for each private IPv4 interface
  with prefix /22–/30, probe every host on the peer TCP port with `Probe` (HTTPS GET
  /api/v1/info, 800 ms timeout, 128 concurrent). Found peers get source `scan`.
* Manual peers (`AddManual("203.0.113.40")` → port defaults to 47474) and `learned`
  peers (the TLS-verified sender of an offer that was admitted, i.e. shown as a prompt
  or accepted; an offer that still waits for its verification nonce is neither, §2.5)
  are re-probed every 30 s; offline after 75 s without a successful probe.
  Manual entries persist in config (the app passes them via `SetManual`).
* Peer address list: most recently confirmed first; dedupe; at most 4.

### 2.3 Peer HTTPS API (all requests need a client certificate)
Server TLS: `ClientAuth: tls.RequireAnyClientCert`, `MinVersion: TLS1.3`,
`NextProtos: ["http/1.1"]`. The handler identifies the caller by the SHA-256 SPKI
fingerprint of `r.TLS.PeerCertificates[0]` (= sender device ID).
Client TLS: presents own cert, `InsecureSkipVerify: true` + custom
`VerifyPeerCertificate` that compares the server's SPKI fingerprint with the expected
device ID (when expected ID is ""—probing—accept any but require `info.id` ==
fingerprint). HTTP/1.1 only.

| Method & path | Body | Response |
|---|---|---|
| `GET /api/v1/info` | – | `DeviceInfo` |
| `POST /api/v1/transfers` | `Offer` (≤ 64 MiB) | `OfferResponse`. **Long-poll**: returns when the receiver accepts at once or turns the offer down, when an offer that waits for its verification nonce ends (§2.5), when the user decides, when the decision timeout (3 min from when the prompt shows) fires, or when the sender disconnects. |
| `PUT /api/v1/transfers/{id}/data?token=T` | raw bytes: all file contents concatenated in manifest order (dirs and empty files contribute 0 bytes); `Content-Length` = `total_size` | `UploadResponse` after everything is written & moved into place |
| `GET /api/v1/transfers/{id}` | – | `StatusResponse` (only for the original sender; anyone else and unknown IDs get 404 `{"status":"error","reason":"unknown transfer"}`). While the transfer is pending it carries `sas_commit`, and `sas_nonce` once the prompt shows (§2.5). |
| `POST /api/v1/transfers/{id}/sas` | `SASReveal` `{"nonce":"<64 hex>"}` (≤ 1 KiB) | `SASAnswer` 200 `{"status":"pending","sas_nonce":"<64 hex>"}`, or 400 / 404 / 409 with `{"status":"error","reason":…}` (§2.5) |
| `DELETE /api/v1/transfers/{id}` | – | 200 `{"status":"cancelled"}` (sender cancels) |

Server limits:
* Connections: at most 32 TCP connections at a time from one remote IP address and 1024
  in total, counted when a connection is accepted (before the TLS handshake). Once a
  trusted device has made a request on a connection, that connection is vouched for: it
  no longer counts toward its IP's limit (it still counts toward the 1024), it is never
  reset to make room, and for 10 minutes that IP may open up to 256 new connections at a
  time (a trusted device that starts many transfers at once opens a burst of
  connections before it can identify itself on them). A connection that would exceed a
  limit makes room for itself: the server resets the oldest unvouched connection that
  has been open for at least 2 s or on which a device that isn't trusted has made a
  request (from the same IP for the per-IP limit; for the total, from the IP with the
  most unvouched connections) and admits the newcomer; only when there is no such
  connection is the newcomer reset at once. Logged at most once per 30 s with the limit
  in effect (`peer: too many connections from <ip> (at most <32|256> at a time); closing
  its oldest ones that no trusted device uses to make room`, or `… closing its new ones
  at once`). Idle kept-alive connections are closed after 30 s; the peer client closes
  its own idle connections after 25 s.
* Offer bodies are decoded as they arrive (trusted senders too). The body must be a JSON
  object and its `files` member null or an array of objects with at most MaxFiles
  (200000) elements: when element 200001 starts, decoding stops without reading the rest
  (400 "invalid offer: more than 200000 files"); a non-object element, a `files` that is
  neither an array nor null, or a body that isn't an object gets 400 "invalid offer:
  malformed JSON". Everything else decodes like encoding/json. While an offer is decoded
  its manifest costs at most MaxFiles × 40 bytes plus its strings.
* Before reading an offer body the server asks the transfer manager whether the TLS
  fingerprint is a trusted device (`peer.TrustChecker`), applies the size rules
  (> 64 MiB → 413; untrusted without `Content-Length` → 411), then asks whether it would
  turn the offer down anyway (`peer.OfferPrechecker`: receive mode, pending caps,
  pending manifest budget). If so, the offer is answered HTTP 200 with that answer
  (declined or busy, with the usual reason) before it takes or waits for a read slot,
  and its body is not read or decoded. An answer of accepted, or one with no status,
  becomes busy, and no token is ever sent. The manager checks everything again after
  decoding.
* Trusted senders: at most 4 offer bodies read at a time, rolling 30 s read deadline,
  3 min in total; an offer that finds no free slot within 3 min is answered busy.
* Everyone else (a separate pool of 2, at most 1 at a time per remote IP):
  `Content-Length` required (411 otherwise), rolling 10 s read deadline, at most
  min(3 min, 15 s + size at 256 KiB/s) in total (408 "the offer arrived too slowly"). At
  most 4 offers per remote IP wait for a read slot; any more get HTTP 200
  `{"status":"busy"}` (no reason) at once, and so does an offer that cannot start being
  read within 10 s; their bodies are not read. The sender shows "\<name> is busy - try
  again in a moment".
* Verification nonces (`POST …/sas`, every sender): the body is read with the untrusted
  offers' rolling 10 s read deadline, for at most 10 s in total, and at most
  `protocol.MaxSASRevealBytes` (1 KiB) of it. A body that could not be read to its end
  (the connection broke or stalled) is answered 400
  `{"status":"error","reason":"incomplete request"}` without reaching the transfer
  manager; anything else read, including a body over 1 KiB or one that isn't a JSON
  object, reaches it (§2.5).
* Offers > 64 MiB → 413. A connection on which a request body was not read to the end,
  or on which a read failed or was aborted, is closed after the answer
  (`Connection: close`); an unread rest is discarded for at most 2 s. The server's
  ReadTimeout (30 s) only bounds bodies that no handler reads. An upload body's
  `Abort()` is a no-op for an empty body, once all bytes have been read, and after the
  handler returned (moving the read deadline while net/http's background read is
  pending would poison the keep-alive connection).

Rules (receiver side):
* `offer.sender.id` must equal the TLS client fingerprint → else 403.
* Validate: `transfer_id` is 32 lowercase hex (`protocol.ValidID`), kind is files|text,
  `len(files) ≤ MaxFiles`, every path passes `fsutil.ValidateRelPath`, sizes ≥ 0, sum of
  sizes == `total_size`, dir entries have size 0, text ≤ 1 MiB and only for kind text.
  Invalid → 400 `{"status":"error","reason":...}`.
* Policy: mode `off` → `declined` "\<name> is not receiving files right now"; mode
  `trusted` and sender not trusted → `declined` "\<name> only accepts from trusted
  devices"; insufficient free space (need total + 64 MiB) → `declined` "Not enough disk
  space on \<name>" (\<name> is the receiver's own name).
* Pending prompts are limited separately for trusted devices (when auto-accept from
  trusted devices is off) and for everyone else: each class may have at most 8 waiting
  prompts, at most 2 of them from one device; an offer beyond its class's limits is
  answered `busy` ("\<name> is busy - try again in a moment"). Prompts from untrusted
  devices therefore never make a trusted device's offer busy. Undecided offers from
  untrusted devices may together hold at most 400,000 manifest entries (2 × MaxFiles)
  and at most 64 MiB of manifest, measured as Σ(len(path) + 48) over their entries (the
  precheck uses the offer's Content-Length); an untrusted offer beyond either budget is
  answered busy. Offers that still wait for their verification nonce count as prompts
  in all of these, and an untrusted prompt that its sender took back keeps its place
  among the 8 until it would have timed out (§2.5). A sender is learned by discovery
  only when its offer is admitted (shown as a prompt or accepted).
* A `DELETE` for a transfer the receiver does not know yet is remembered for 1 minute
  (per sender, at most 256); if that offer arrives later it is answered
  200 `{"status":"cancelled"}` and not recorded.
* Trusted + `auto_accept_trusted` → accept immediately (`auto_accepted:true`), with no
  verification code. Every other offer that passes these rules (untrusted senders, and
  trusted senders while `auto_accept_trusted` is off) first waits, unpublished, for its
  sender's verification nonce and becomes a prompt only once the nonce arrives (§2.5).
* Each upload request must come from the same fingerprint and carry the token issued
  in the accept response; only one upload per transfer; stall detection: 60 s without
  any body bytes → fail. Data must start within 2 min of acceptance or the transfer
  fails: the receiver records "Sender never started" and tells a sender that asks "The
  upload did not start in time". If the upload stream breaks, the receiver waits up to
  1 s for the sender's `DELETE` before it records a failure (so a sender's cancel shows
  "Cancelled by \<sender>", not "Transfer interrupted"). Only bodies with
  `Content-Length` > 0 are ever aborted.
* Receiver writes into `<downloadDir>/.chimeralink-partial/<transferID>/` mirroring the
  (sanitised) tree via `fsutil.TreeResolver`, then moves each top-level item into
  `<downloadDir>` with `fsutil.UniqueName` (manager-wide mutex while placing). On any
  failure/cancel the temp folder is deleted (all-or-nothing). The partial root is
  removed when empty. Received files get the sender's mtime. On unix a file with
  `exec:true` gets mode 0755 only when the transfer was accepted from a sender that was
  trusted at that moment: auto-accepted as trusted, accepted with `trust:true` ("Always
  accept"), or accepted while the sender was already trusted (`xfer.keepExec`, fixed
  before the upload can start). Every other regular file gets 0644. The mode is applied
  with chmod after creation, whatever the umask. On macOS every received file and folder gets the
  extended attributes `com.apple.quarantine` and `engineering.chimera.link.received`, both
  `0081;<unix seconds as 8 hex>;ChimeraLink;`, as soon as it is created in the hidden
  temporary folder (a file through its open descriptor before any content is written, a
  folder right after it is created; items copied across volumes when placing are marked
  before their content is written). The quarantine works like AirDrop's, so Gatekeeper
  checks apps and scripts before they open. The second attribute stays as it is on
  copies made with cp, ditto or Finder, which write a copy's quarantine without its agent
  (`0281;<time>;;`), so install-macos.sh still recognises a copy of a received file
  (§8.5). Nothing walks the
  received tree after the last byte. Best effort: the first failure of a transfer is
  logged once and never fails it. When ChimeraLink quits it waits (up to its shutdown limit)
  for offers that are still being answered, so their final state is saved.
* Text offers: accepted → the transfer is immediately `done` (text kept in the snapshot).
* Memory and history: the core remembers and stores the last 200 finished transfers. Of
  these, at most 20 are offers from untrusted devices that ended without being accepted
  (declined, cancelled — including when the sender hung up or ChimeraLink quit — timed out or
  failed while still prompts); the oldest go first. A text or files accepted from an
  untrusted device are ordinary history. An offer that ends while it still waits for
  its verification nonce is never published and leaves no history (§2.5). A transfer's file
  list is dropped once nothing needs it any more, and the text of a text offer that was
  never accepted is not kept. `Snapshot.items` lists at most 50 top-level items;
  `item_count` is the total. history.json is read entry by entry, so a damaged file
  keeps the entries before the damage. Verification codes are never saved: `verify_code`
  is dropped when history.json is written and when it is read (files written by older
  versions may hold one).

### 2.4 Sender side
SendPaths → `preparing` (walk sources with `fsutil.CollectSources`; skip junk files
`.DS_Store`, `._*`, `Thumbs.db`, `desktop.ini`; follow file symlinks, skip directory
symlinks; include empty dirs) → `waiting` (offer long-poll; meanwhile the transfer's
verification code is set up with the receiver, §2.5) → `transferring` (single PUT
streaming all files in order; count progress) → `done`.
* Addresses: try the next address only when one is unreachable (`peer.ErrUnreachable`:
  the request was not completely written) or presents another device's key
  (`peer.ErrIdentityMismatch`); "Security check failed: \<name>'s identity has changed"
  only if no address presented the expected key. Once the connection is lost after the
  offer was sent (`peer.ErrConnectionLost`), never re-offer elsewhere: fail with "Lost
  the connection to \<name>. Try sending again." and send `DELETE` to every known
  address (the lost one first, 2 s each). A 409 "duplicate transfer ID" is handled the
  same way, and so is any failure of the offer at an address whose receiver already
  gave a verification commitment, even an unreachable one: the transfer stays bound to
  that address (§2.5).
* Declined/busy/timeout → `declined` with the receiver's reason; busy or declined
  without a reason → "\<name> is busy - try again in a moment". Declined or busy with
  one of the receiver's verification reasons ("The verification failed.", "The other
  device didn't finish the verification.") → `failed` with "Couldn't set up the
  verification code with \<name>.".
* No decision within 3 min 30 s of the transfer's code showing (§2.5) → `DELETE` (best
  effort), then `declined` with "No response from \<name>", like an offer nobody
  answered.
* Errors → `failed` with a friendly reason (after a failed upload, ask
  `GET /api/v1/transfers/{id}` for the receiver's reason; that status call is retried
  within 5 s).
* User cancel → `cancelled` at once. During an upload the stream stops sending, the
  `DELETE` goes first (at most 2 s), then the stream closes, so the receiver shows
  "Cancelled by \<sender>". Close (quit) tears uploads down at once.
* The sender never lets a file contribute more or fewer bytes than its manifest size
  (shrinking file → fail "“\<file>” changed while sending").

### 2.5 Verification code of a transfer
The 6-digit code that users compare is a short authentication string made for each
offer that the receiver's user decides on. It comes from two secret nonces, one from
each device, exchanged with a commitment so that neither device can steer the code.
Offers that are accepted at once have no code, on either screen: a sender can't check a
receiver that accepts at once (one that trusts it, or claims to) by the code, so users
compare its fingerprint (§2.1) and trust it. There is no code per device (for checks
outside a transfer, users compare fingerprints, §2.1).

**Values** (`internal/protocol`):
* Nonce: 32 random bytes (crypto/rand) as 64 lowercase hex characters
  (`protocol.NewSASNonce`). `Ns` is the sender's nonce, `Nr` the receiver's.
* Commitment: `protocol.SASCommitment(Nr)` = lowercase hex of
  SHA-256(`"chimeralink-sas-commit-v1\n" + Nr`) (64 characters).
* Code: `protocol.SASCode(senderID, receiverID, Ns, Nr)` = the first 8 bytes of
  SHA-256(`"chimeralink-sas-v1\n" + senderID + "\n" + receiverID + "\n" + Ns + "\n" + Nr`)
  read as a big-endian unsigned integer, modulo 1,000,000, zero-padded to 6 digits and
  shown as `"482 913"`. The IDs are 64-hex device IDs: the receiver uses the
  TLS-verified ID of the sender and its own ID, the sender its own ID and the pinned ID
  of the receiver. The order matters: swapping sender and receiver gives another code.
* A nonce or commitment is valid only as exactly 64 lowercase hex characters
  (`protocol.ValidSASValue`).
* Test vectors (`internal/protocol/protocol_test.go`): `SASCommitment("11"×32)` =
  `823472a874ac763c52a89bc6b95e789ff345c1d5585dcc9094f605c1baad81de`; `SASCode` with
  sender ID `"aa"×32`, receiver ID `"bb"×32`, `Ns` = `"11"×32` and `Nr` = `"22"×32` is
  `"672 916"`, with sender and receiver swapped `"710 238"`, and with `Nr` set to 62
  zeros followed by `ad` it is `"000 493"`.

**Exchange.** The offer's long-poll (`POST /api/v1/transfers`) stays open throughout.
1. The sender posts the offer. `protocol.Offer` carries nothing for the code (a member
   such as `"sas_commit"` from a pre-release build is ignored like any unknown member).
2. The receiver checks the offer as in §2.3. An offer accepted at once (trusted sender,
   `auto_accept_trusted` on) has no code; offers declined, answered busy, invalid,
   duplicate or cancelled in advance are answered as before. Every other admitted offer
   gets a fresh `Nr` and enters the *verifying* state (below).
3. The sender asks `GET /api/v1/transfers/{id}` at once, then again after 100 ms,
   doubling the pause up to 1 s between tries (each request at most 5 s), until the
   status carries `sas_commit` or the long-poll ends. While the offer verifies, the
   status is `{"status":"pending","done_bytes":0,"sas_commit":"<64 hex>"}`. A
   commitment that is not 64 lowercase hex fails the send (below).
4. The sender picks a new `Ns` for that commitment (it is never stored on the
   transfer, and never sent to another address or for another commitment) and posts
   `{"nonce":"<Ns>"}` (`protocol.SASReveal`) to `POST /api/v1/transfers/{id}/sas`
   (`protocol.TransferSASPath`).
5. The receiver computes the code, publishes the prompt carrying it (snapshot
   `verify_code`, `transfer` and `attention` events, request notification, badge, the
   printed request with its `chimeralink accept` hint), starts the decision timeout
   (3 min from this moment), and only then answers 200
   `{"status":"pending","sas_nonce":"<Nr>"}` (`protocol.SASAnswer`). From then on,
   while the prompt is pending, the status is
   `{"status":"pending","done_bytes":0,"sas_commit":"<64 hex>","sas_nonce":"<Nr>"}`.
6. The sender checks that `Nr` is 64 lowercase hex and that `SASCommitment(Nr)` equals
   the commitment (constant-time comparison), computes the code and sets it on its
   outgoing transfer (snapshot `verify_code`, published with a `transfer` event in
   state `waiting`). A code once shown is never replaced. The decision then arrives on
   the long-poll as usual, within the decision wait (Sender side, below).

Why it holds: the receiver is bound to `Nr` before it sees `Ns`, and the sender picks
`Ns` knowing nothing about `Nr`, so however much either device computes, the code is
random. A sender learns the code only once the receiver's prompt shows it. A receiver
learns it as soon as `Ns` arrives, but can no longer change it: all it can do is make
the send fail on the sender's screen (the sender reveals one nonce per transfer and
never offers that transfer elsewhere once a receiver gave it a commitment). Both
device IDs go into the code, so relaying the same nonces between two other devices
gives different codes on the two sides. A device in the middle therefore matches the
two screens only by chance: one in a million per prompt the receiver's user is shown,
or per failed send the sender's user sees. And a sender shows a code only for as long as
an honest receiver could still answer (the decision wait below), so the prompts that a
device in the middle can show the receiver's user against one code are only those that
the 8 untrusted places (each held 3 minutes) allow in that time, not those of the whole
15-minute offer wait.

**Status** (`GET /api/v1/transfers/{id}`): only the authenticated sender of the transfer
gets it; anyone else, and unknown IDs, get 404 without SAS members. `sas_commit`
(`StatusResponse.SASCommit`) is present only while the transfer is pending (verifying,
or a prompt waiting for the user); `sas_nonce` (`StatusResponse.SASNonce`) only while
the prompt is pending, never before it shows. Both are omitted in every other state.

**Reveal** (`POST /api/v1/transfers/{id}/sas`, authenticated sender only; body at most
1 KiB, `protocol.MaxSASRevealBytes`, read as in §2.3; `peer.SASHandler.HandleSAS`):

| Answer | When |
|---|---|
| 200 `{"status":"pending","sas_nonce":"<Nr>"}` | the nonce was taken; the prompt was published before the answer is written |
| 404 `{"status":"error","reason":"unknown transfer"}` | an unknown transfer, another device's transfer, or one that ended while verifying; nothing is revealed |
| 409 `{"status":"error","reason":"the transfer is not waiting for a verification nonce"}` | the sender's own transfer that no longer verifies (a second reveal, or after the decision); changes nothing |
| 400 `{"status":"error","reason":"the verification failed"}` | the body is not one JSON object of at most 1 KiB, or its nonce is not 64 lowercase hex. The offer ends declined with reason "The verification failed.", unpublished, and one line is logged: `transfer: offer <id> from <name> declined: its verification nonce is malformed` |
| 400 `{"status":"error","reason":"incomplete request"}` | the body could not be read to its end (the connection broke or stalled). It never reaches the transfer manager, the offer keeps verifying, and the sender may send the same nonce again (`peer.ErrIncompleteRequest`) |

**Verifying state** (receiver, `transfer.Manager.verifying`):
* It counts like a prompt against every limit: 8 prompts per class, 2 per sender, the
  untrusted 400,000-entry and 64 MiB manifest budgets, and `PrecheckOffer`.
* It is not published: no snapshot, no SSE `transfer` or `attention` event, no
  notification, no shell line, no badge, no printed request; not in
  `GET /api/local/state`. `Accept`, `Decline` and `Cancel` don't find it
  (`transfer.ErrNotFound`; local API 404 "That transfer doesn't exist any more."). The
  sender is not learned by discovery yet, and the log line `transfer: offer <id> from
  <name> waiting for a decision` is written only when the offer becomes a prompt.
* A valid reveal makes it a prompt (step 5). Otherwise it ends unpublished, its
  manifest and text are dropped, and status and reveal get 404 afterwards:
  * no valid reveal within 15 s of its admission: declined with reason "The other
    device didn't finish the verification.", logged once as `transfer: offer <id> from
    <name> declined: the sender didn't finish the verification within 15s`;
  * a malformed reveal: declined, "The verification failed." (above);
  * the sender's `DELETE`, or its offer connection hanging up: the long-poll answers
    `{"status":"cancelled","reason":"Cancelled"}` and the offer's place is freed at
    once;
  * the receiver quits (Close): the sender gets `cancelled` with "Cancelled by
    \<receiver name>".

**Abandoned prompts keep their place.** A prompt from an untrusted device that already
shows, and that its sender takes back (`DELETE`, or hanging up the long-poll, which
includes the sender's automatic `DELETE` after a lost connection) before the user
decided, keeps its place among the 8 untrusted prompt places until its decision
timeout (3 min after it showed) would have fired. It counts toward the class, not
toward its sender's 2, and holds no manifest. Not held: prompts from trusted devices,
prompts the user decided, timed-out prompts, offers still verifying, and Close. So
taking prompts back doesn't make room for new ones any sooner: unless the user answers
them, untrusted devices can show at most 8 prompts per decision timeout, and every
prompt is a fresh one-in-a-million chance at the code. (Tests that flood turn this
off: `Manager.holdAbandoned`.)

**Sender side** (`transfer.Manager.sendVerifiedOffer`, `verifyOffer`, `revealNonce`):
* No code is shown for offers answered at once (accepted at once, declined, busy):
  the commitment requests stop when the long-poll ends, and an answer always wins.
* The reveal goes to the same address with the same nonce only, for at most 15 s in
  all, pausing 100 ms and doubling up to 1 s between tries:
  * a reveal that was not completely written (`peer.ErrUnreachable`) is sent again;
  * after any other failure the sender reads the status (repeating a status request
    that fails on the way). If it carries `sas_nonce`, that nonce is the answer: the
    reveal got there and only its answer was lost (for example a re-sent reveal that
    got 409 because the first one arrived late);
  * if the reveal's connection broke after it was written (`peer.ErrConnectionLost`),
    or the receiver answered 400 "incomplete request" (`peer.ErrIncompleteRequest`),
    and the status is still pending with the same `sas_commit` and no `sas_nonce`, the
    same nonce is sent again;
  * anything else ends the verification at once: a refusal (another 400, a 404),
    another commitment in the status, or no status.
* Failure: when the code can't be set up (a malformed commitment, a refused or
  undeliverable reveal, a nonce that doesn't match the commitment), the long-poll is
  abandoned, the transfer fails with "Couldn't set up the verification code with
  \<name>.", and the offer is taken back with `DELETE` at that address. When the
  receiver declines the offer with one of its verification reasons, the send fails the
  same way (§2.4).
* Decision wait: once the code shows, the sender waits for the decision at most 3 min
  30 s from that moment (`transfer.defaultDecisionWait`: the receiver's decision timeout
  of 3 min, which starts when its prompt shows, before it gives its nonce, plus 30 s for
  the network). An honest receiver has answered by then. When no answer has come, the
  long-poll is abandoned, the offer is taken back with `DELETE` at that address (best
  effort), the transfer ends `declined` with "No response from \<name>", like an offer
  nobody answered, and one line is logged: `transfer: <id>: no decision from <addr>
  within 3m30s of showing the verification code; taking the offer back`. An answer that
  arrives first still wins. Offers without a code keep the 15-minute offer wait.
* Bound address: once the receiver at an address gave a commitment, the transfer stays
  there. If the offer then fails at that address, even as unreachable, the transfer
  fails with "Lost the connection to \<name>. Try sending again." and is taken back
  with `DELETE` (§2.4); no other address is offered it. Moving on would give a device
  that saw the sender's nonce at one address, or learned the code there, a second try
  at another.

**Go API**: `protocol.StatusResponse.SASCommit` (`sas_commit`, omitempty) and `.SASNonce`
(`sas_nonce`, omitempty), `protocol.SASReveal`, `protocol.SASAnswer`,
`protocol.TransferSASPath`, `protocol.MaxSASRevealBytes`; `peer.SASHandler`
(implemented by `transfer.Manager`), `peer.Client.RevealSAS` (404 → unknown transfer;
400 "incomplete request" → an error wrapping `peer.ErrIncompleteRequest`; a 400 whose
body is cut short → `peer.ErrConnectionLost`; any other 400 → "peer: verification
nonce: HTTP 400"; `errors.Is(err, ErrUnreachable)` and `errors.Is(err,
ErrConnectionLost)` are false for `ErrIncompleteRequest`). On the local API the code is
the snapshot's `verify_code` (§4.1).

---------------------------------------------------------------------------------------

## 3. Go package APIs (stable)

See the source — every exported identifier has a doc comment describing required
behaviour. Summary:

* `internal/protocol` — complete. DeviceInfo, Announcement (signed, format v2: `ts`, `to`,
  `addrs`, `key`, `sig`, see §2.2), FileEntry, Offer, OfferResponse, UploadResponse,
  StatusResponse (with `sas_commit`, `sas_nonce`), SASReveal, SASAnswer, ItemSummary,
  NewID, ValidID, ValidDeviceID, Fingerprint (§2.1), NewSASNonce, ValidSASValue,
  SASCommitment, SASCode (§2.5), path helpers (TransferDataPath, TransferSASPath),
  limits (MaxSASRevealBytes among them).
* `internal/identity` — `LoadOrCreate(dir)`, `FingerprintCert`, `FingerprintDER`, `ShortID`.
* `internal/fsutil` — `SanitizeComponent`, `ValidateRelPath`, `UniqueName`,
  `TreeResolver`, `CollectSources`, `Summarize`, `IsJunk`, `FreeSpace`, `DirSize`.
* `internal/peer` — `Client` (Info/Offer/Upload/Status/RevealSAS/Cancel), `Server`,
  `Handler` interface, optional `TrustChecker`, `OfferPrechecker` and `SASHandler`,
  `ErrIdentityMismatch`, `ErrUnreachable` (the request was not completely written; may
  be retried elsewhere), `ErrConnectionLost` (the request was written, then the
  connection failed; never re-send elsewhere), `ErrIncompleteRequest` (the device
  couldn't read a verification nonce to its end and didn't act on it; §2.5).
* `internal/transfer` — `Manager` (implements `peer.Handler`, `peer.TrustChecker`,
  `peer.OfferPrechecker` and `peer.SASHandler`), `Policy`, `Options`, `Snapshot` (with
  `item_count`, `rev` and `verify_code`), `Event`, states.
* `internal/discovery` — `Service`, `Peer`, `Options` (`Signer`, the identity key, is
  required), `Stats`, `LocalAddrs`.
* `internal/platform` — OS integration functions (see stub).
* `internal/tray` — `Supported`, `Run`, `SetReceiveMode`, `SetBusy`, `Quit`.
* `web` — `Static() fs.FS`.

---------------------------------------------------------------------------------------

## 4. Local API (127.0.0.1 only) — consumed by the web UI and the macOS shell

Base URL `http://127.0.0.1:<uiPort>`. Static UI files are served at `/` (no auth).
The UI is dark only (`color-scheme: dark`, `theme-color` #1d2024; the standalone notice
page and the download page too) and loads the Archivo font from
`/fonts/archivo-var.woff` (same origin, `font-src 'self'`). Opened with `#demo` the page
runs on an in-memory mock of this API (web/static/demo.js) and sends no API requests:
`#demo-linux` is a Linux laptop whose window belongs to the background service
(`env.service: true`, so Settings shows the service note instead of Quit),
`#demo-windows` a PC, `#demo-firstrun` shows the welcome sheet, `#demo-empty` has
nothing nearby and no history yet.
UI URL handed to windows opened by another program (browser, xdg-open):
`http://127.0.0.1:<uiPort>/#code=<launch code>` from `POST /api/local/launch` (single
use, valid 60 s). The page trades the code for the token with `POST /api/local/redeem`,
keeps the token in sessionStorage and removes the code from the address. The tokenised
`#token=<token>` URL appears only in the macOS shell's ready message (a pipe) and in
the banner printed to a terminal: no tokenised URL is ever put on a command line,
printed to stderr or logged (log lines blank `#code=`/`#token=`/`?token=` values as
`…`). The page still accepts `#token=` (macOS shell, older companions).

**Auth & hardening**: every `/api/local/*` request except
`POST /api/local/redeem` and `GET /api/local/proof` must carry header `X-ChimeraLink-Token: <token>` (the SSE endpoint and
`GET` download links may instead use `?token=`). Compare in constant time. Reject
requests whose `Host` is not `127.0.0.1:<port>` or `localhost:<port>` (DNS-rebinding
defence) and requests with a foreign `Origin`. No CORS headers ever. Bodies are JSON
(≤ 4 MiB; send-browser ≤ 64 MiB, redeem ≤ 4 KiB) except the browser file upload.
Errors: `{"error":"human readable message"}` with 4xx/5xx. The token is random 32
bytes hex, persisted in `<configDir>/ui-token` (0600) and reused across restarts so open
windows reconnect.
Every connection whose remote address is not a loopback address (127.0.0.0/8, ::1,
IPv4-mapped 127.x.y.z) gets 403 `{"error":"This ChimeraLink only answers connections from
this computer's own loopback address."}` (`Connection: close`) on every path, whatever
the token, on every OS (on Linux a local program can connect to 127.0.0.1 from a socket
bound to a LAN or docker0 address).
On Linux the owner of every connection is looked up once per connection
(`platform.LoopbackPeerUID`):
the other end's TCP socket is found with an exact NETLINK_SOCK_DIAG (inet_diag) lookup
of the connection's 4-tuple — constant time however many sockets exist — and
/proc/net/tcp[6] is scanned only where netlink is unavailable. Only the server's end
must be loopback, so a local client connecting from another of the machine's addresses
is identified too; a connection the server has not accepted yet belongs to the owner of
the listening socket. An answer that names another user is checked with a second
lookup at once: the kernel reads a socket's uid and its inode one after the other, so a
server's end that is accepted between the two reads comes back with its inode and uid 0
(the uid of a socket no process holds yet); the second answer is used unless it is
unknown. The lookup runs lazily on the connection's own goroutine when its
first request is checked (http.Server.ConnContext only stores a sync.OnceValues; the
accept loop never waits). A connection opened by another local user gets 403
`{"error":"This ChimeraLink belongs to another user of this computer."}`
(`Connection: close`) on every path, static files included; a leaked token is
therefore useless to other accounts. Each kind of refusal is logged at most once a
minute. Where `platform.LoopbackPeerUIDWorks()` (a once-per-process self-test run when
the UI server starts) is true, a connection whose owner can't be found gets 403
`{"error":"This ChimeraLink couldn't check who is connecting."}` (`Connection: close`) on
every path, whatever the token (a redeem refused this way doesn't use up the code). An
unknown owner is what a request looks like when its client wrote it and closed its
socket at once — an account with a leaked token doesn't need to read the answer —
while real clients (browsers, the `chimeralink` command, the desktop companion, sshd
forwarding a port) hold their socket while they wait. Elsewhere (macOS, Windows, Linux
where the self-test fails) an unknown owner gets the usual Host, Origin and token
checks.

**Server proof** (web UI): a window sends the token only to a core that proved it knows
it. It asks `GET /api/local/proof?nonce=<32 random lowercase hex>` without the token and
compares the answer with the HMAC it computes with WebCrypto (key = the token, port =
location.port or 80). It does this before the first use of the token (#token=, right
after redeeming a #code=, or the token the tab kept) and after every disconnect (the
event stream breaking or ending — the page closes it and never lets the browser
reconnect on its own —, a request failing on the network, the window going idle or
being reactivated). Until the proof succeeds no request carrying the token is sent. A
wrong or missing proof, or any status but 200, ends the window: it stops reconnecting,
never sends the token, and shows "Something else is answering on ChimeraLink's address.
Close this window and open ChimeraLink again from the app menu or the tray icon." In a
browser (not the macOS shell, not the demo) such a window, and a window whose user quit
ChimeraLink from it, then forgets the tab's stored token and replaces its page with a copy
of its message held in a blob: URL (title and text only, its own `default-src 'none'`
policy, no token or code); that page still closes itself when a newer working window
claims the windows' channel. Reloading it never contacts ChimeraLink's address (the blob
lives only as long as the page that made it, so the browser shows its own "file
couldn't be accessed" page), so a program on the port can't get its page loaded at
ChimeraLink's origin, where it could read the tab's storage or register a service worker
that takes over later windows of that address. Residual: a window reloaded while it
shows *Reconnecting…* (ChimeraLink is down and nothing answers yet) loads whatever answers
on the port next — with the Linux service, chimeralink.socket keeps the port ChimeraLink's while
the core is down (§8.1).

### 4.1 JSON shapes
```jsonc
// SelfView ("fingerprint" = protocol.Fingerprint(id), §2.1)
{"id":"…64 hex…","short_id":"4F2A-9C1B","fingerprint":"4F2A 9C1B 7D3E 0A15 C2B8",
 "name":"Morgan's MacBook Pro","platform":"macos","kind":"laptop","version":"1.0.0",
 "port":47474,"receive":"everyone","addresses":["203.0.113.23"]}

// PeerView  (only peers currently online; the device itself shows the same
// "fingerprint" as its SelfView, under Settings → About)
{"id":"…","short_id":"…","fingerprint":"…","name":"Gaming PC","platform":"windows",
 "kind":"laptop","version":"1.0.0","receive":"everyone","trusted":true,
 "source":"broadcast","address":"203.0.113.40:47474","last_seen":"2026-12-02T10:00:00Z"}

// Settings
{"device_name":"…","download_dir":"/Users/Morgan/Downloads","receive_mode":"everyone",
 "auto_accept_trusted":true,"copy_text_to_clipboard":true,"open_window_on_request":true,
 "notifications":true,"launch_at_login":false,
 "trusted_devices":[{"id":"…","name":"…","platform":"windows","added_at":"…"}],
 "manual_peers":["203.0.113.40:47474"],
 "render_enabled":false,"blender_path":""}   // §9.1

// TransferView = transfer.Snapshot (see internal/transfer for exact fields). "items" holds
// the first 50 top-level items, "item_count" their total (0 in history written by older
// builds: use items.length), "rev" grows with every event of a transfer: a client that
// holds rev r ignores a later-arriving snapshot of the same transfer with rev < r (0 is
// never stale); a "hello" replaces everything. "verify_code" (omitted when empty) is the
// transfer's verification code, "482 913" (§2.5): on an incoming prompt from the moment
// it shows (offers still verifying are never published); on an outgoing transfer once
// the receiver showed its prompt, while it waits for the decision. Empty for transfers
// accepted at once and before the code is known, and never in history (a finished
// transfer may keep it in memory until ChimeraLink restarts).
// StagedView
{"items":[{"name":"Photos","size":123,"dir":true,"files":12}],"file_count":12,
 "total_bytes":123,"paths":["/Users/Morgan/Pictures/Photos"]}

// ShareInfo ("sha256": the build's SHA-256, 64 lowercase hex, omitted when unknown; §4.4)
{"enabled":true,"urls":["http://203.0.113.23:47476/"],"expires_at":"…",
 "files":[{"name":"chimeralink-linux-x64","label":"Linux (x86-64)","size":123,
           "sha256":"…64 hex…"}]}

// Env
{"os":"macos","shell":"mac"|"browser"|"headless","version":"1.0.0","ui_port":47475,
 "peer_port":47474,"first_run":true,"can_self_install":false,"installed":true,
 "native_pick":true,"warnings":["Your network \"Home\" is set to Public …"],
 "networking":true,           // false while Windows first-run setup is pending
 "service":false,             // true when the core is the systemd service (Linux): the UI hides Quit
 "instance":"9f1c0a7e5b2d4c38"} // 16 random hex chars, new for every core process

// State (GET /api/local/state and SSE "hello")
{"self":SelfView,"settings":Settings,"peers":[PeerView],"transfers":[TransferView],
 "staged":StagedView|null,"share":ShareInfo,"env":Env,
 "renders":[RenderJobView]}   // §9.6
```

### 4.2 Endpoints
| Method | Path | Body → Response |
|---|---|---|
| GET | `/api/local/ping` | → `{"ok":true,"pid":123,"version":"…"}` |
| GET | `/api/local/state` | → State |
| GET | `/api/local/events?token=` | SSE stream (below) |
| POST | `/api/local/send` | `{"peer_id","paths"?:[…],"staged"?:true,"text"?:"…","clipboard"?:true}` → `{"transfer_id"}`. Exactly one of paths / staged / text / clipboard. `staged:true` sends the staged items and clears staging. |
| POST | `/api/local/send-browser` | `{"peer_id","files":[FileEntry]}` → `{"transfer_id"}` (UI then uploads bytes). Body ≤ protocol.MaxOfferBytes (64 MiB); larger → 413 "This folder has too many files to send from the window. Send it with “Send with ChimeraLink” in your file manager, or in a terminal with: chimeralink send --to DEVICE FOLDER". The UI itself refuses above 60 MiB with the same advice. |
| POST | `/api/local/transfers/{id}/files/{index}` | raw bytes of manifest entry `index` (only entries with size>0 and !dir) → `{}` once fully consumed; 409 if the transfer can no longer use it. Blocks until the engine reads it (may take minutes while waiting for acceptance). |
| POST | `/api/local/transfers/{id}/accept` | `{"trust":bool}` → `{}`. With `trust:true`, or when the sender is already trusted, received files keep their executable bits (§2.3). An offer that still waits for its verification nonce is not found (§2.5): 404 "That transfer doesn't exist any more.", as for accept, decline and cancel of any unknown transfer. |
| POST | `/api/local/transfers/{id}/decline` | → `{}` |
| POST | `/api/local/transfers/{id}/cancel` | → `{}` |
| POST | `/api/local/transfers/{id}/reveal` | → `{}` (show saved item in file manager) |
| POST | `/api/local/transfers/{id}/open` | → `{}` (open first saved item with default app) |
| POST | `/api/local/transfers/{id}/copy` | → `{}` (copy received text to the OS clipboard) |
| DELETE | `/api/local/transfers` | clear finished → `{}` |
| PATCH | `/api/local/settings` | partial Settings (any subset of: device_name, download_dir, receive_mode, auto_accept_trusted, copy_text_to_clipboard, open_window_on_request, notifications, launch_at_login) → Settings. A device_name that looks like a device ID or short ID (after trimming: `^[0-9A-Fa-f]{4}-?[0-9A-Fa-f]{4,64}$`) → 400 `{"error":"Pick a name that doesn't look like a device ID."}` (also first-run, `chimeralink config set device_name` and `serve --name`). A default name taken from such a host name gets "Device " in front. |
| POST | `/api/local/devices/{id}/trust` | `{"trusted":bool}` → `{}` (trusting needs the device online or already trusted) |
| POST | `/api/local/devices/add` | `{"address":"203.0.113.40[:port]"}` → PeerView (probe; 502 with error if unreachable) |
| POST | `/api/local/devices/remove-manual` | `{"address"}` → `{}` |
| POST | `/api/local/refresh` | → `{}` (announce now + subnet scan) |
| POST | `/api/local/stage` | `{"paths":[…]}` → StagedView (also emits `attention` reason `staged`) |
| DELETE | `/api/local/stage` | → `{}` |
| POST | `/api/local/pick` | `{"mode":"files"\|"folder","peer_id"?}` → `{"paths":[…]}` (empty = cancelled). If `peer_id` given and paths non-empty, sends immediately and returns `{"paths","transfer_id"}`; otherwise stages them. 501 `{"error":"unsupported"}` when no native picker → UI falls back to `<input type=file>`. |
| POST | `/api/local/pick-download-dir` | → `{"path":"…"}` (empty if cancelled; 501 if unsupported). Saves the setting. |
| POST | `/api/local/open-download-dir` | → `{}` |
| POST | `/api/local/open-url` | `{"url":"https://…"}` (http/https only) → `{}` |
| POST | `/api/local/share-app` | `{"enabled":bool}` → ShareInfo. Turning sharing on (or extending it) works out each build's SHA-256 first (§4.4); a build that can't be read is left out and logged (`download page: leaving out <name>: <error>`); when no build is left → 409 "This copy of ChimeraLink doesn't include installers for other computers." |
| POST | `/api/local/integrations` | `{"action":"install"\|"remove"}` → `{"installed":[…],"notes":[…]}` |
| POST | `/api/local/repair-firewall` | → `{}` (Windows; 501 elsewhere) |
| GET | `/api/local/diagnostics` | → `{"config_dir","log_file","peer_port","ui_port","udp_port","interfaces":[{"name","ip","prefix","broadcast"}],"discovery":Stats,"warnings":[…],"version","os"}` |
| POST | `/api/local/first-run` | `{"device_name","launch_at_login":bool,"integrations":bool,"self_install":bool}` → `{"relaunching":bool,"notes":[…]}`. After `relaunching:true` the window keeps "Finishing setup…" until it is connected to a core whose `env.instance` differs (older cores: a hello after the stream dropped); if that core still reports first_run the form is shown again; after 60 s it adds "This is taking longer than expected. If ChimeraLink doesn’t come back, open it again from your app menu." |
| POST | `/api/local/launch` | → `{"url":"http://127.0.0.1:<port>/#code=<22 base64url chars>"}`. Token required. 16 random bytes, single use, valid 60 s, at most 16 outstanding (the oldest is dropped). |
| POST | `/api/local/redeem` | `{"code"}` → `{"token"}`. **No token**; Host, Origin, loopback and peer-user checks apply (on Linux, when the connection's owner can't be found although lookups work: 403 "This ChimeraLink couldn't check who is connecting."). Unknown, used or expired code → 403 `{"error":"This link has expired. Open ChimeraLink again."}`; malformed JSON → 400. A request refused by any of these checks does not use up the code. |
| GET | `/api/local/proof?nonce=<16–64 lowercase hex>` | → `{"proof":"<lowercase hex HMAC-SHA256(key = UTF-8 bytes of the UI token, message = "chimeralink-proof-v1\n" + decimal(UI port the server listens on) + "\n" + nonce)>"}`. **No token**; Host, Origin, loopback and peer-user checks apply. A missing, repeated or malformed nonce → 400 `{"error":"Missing or invalid nonce (16 to 64 lowercase hex characters)."}`. A valid nonce always gets 200. |
| POST | `/api/local/show` | → `{}` (bring the window up; used by CLI handoff) |
| POST | `/api/local/quit` | → `{}` (graceful shutdown) |

The render endpoints (`/api/local/render…`) are in §9.6.

### 4.3 SSE (`text/event-stream`)
First event `hello` with the full State. Then:
* `peers` → `[PeerView]` (whenever the set/info changes)
* `transfer` → TransferView (state changes immediately; progress ≤ 4×/s per transfer)
* `transfers_cleared` → `{}`
* `settings` → Settings
* `staged` → StagedView or `null`
* `self` → SelfView
* `share` → ShareInfo
* `env` → Env
* `attention` → `{"reason":"request"|"staged"|"show"|"text","transfer_id"?}`
* `render` → RenderJobView (§9.6)
* comment `: ping` every 15 s.
Clients reconnect automatically (EventSource) and re-sync from `hello`. Client kinds:
`?client=desktop` is a desktop companion, `?client=cli` a command-line watcher
(LocalClient.Events, e.g. `chimeralink send --to`), anything else a UI window. Only UI
windows count for show() and the browser-mode window de-duplication.

**One window** (web UI in a browser; not in the macOS shell, not in the demo): windows of
one core talk over BroadcastChannel `chimeralink.windows` with `{type:"claim", id, at}` (at =
when the window got its token or resumed; sent once its event stream delivered the
hello). A window that hears a newer claim closes its event stream, stops reconnecting
and calls window.close() — unless it is still uploading (browser sends until their last
file is supplied, queued sends, drops being read) or holds files picked or dropped in
it; then, or if the browser refuses to close it within 300 ms (a Firefox tab), it shows
"ChimeraLink is open in another window." with "Use this window" (reconnects and claims
again). It closes itself once its uploads are done and nothing is staged. An active
window answers an older claim with its own. Windows that cannot be used (expired link,
out of date, after Quit) close when a working window claims. So explicit opens (tray
Open, Files "Send with ChimeraLink", the launcher) simply open a new launch-URL window,
which also brings ChimeraLink to the front on GNOME Wayland. While a notice covers a window
(idle, expired link, out of date, quit, something else answering), it is modal: the rest
of the page is inert (aria-modal) and user-action handlers do nothing. Browser sends of
all windows of one core share one budget of 3 (Web Locks `chimeralink-send-0..2`, held from
the manifest POST until the last file is supplied; per window where the browser lacks
Web Locks), so an idle window's waiting uploads plus a new window's sends never use up
the browser's ~6 connections per host. Items staged in the window stay staged when the
60 MiB check refuses to send them.

### 4.4 Download page ("Get ChimeraLink on another device")
`POST /api/local/share-app {"enabled":true}` starts (or extends) a plain-HTTP server on
all interfaces, TCP 47476 (else OS-assigned), for 30 minutes. It serves a fixed set of
files and nothing else:
* Builds, by canonical name only (Linux first): `chimeralink-linux-x64`,
  `chimeralink-linux-arm64`, the macOS zip/dmg names, `ChimeraLink-Windows-x64.exe`,
  found in the installers folder (`ChimeraLink.app/Contents/Resources/installers`, or
  `installers/` next to the executable) and, on Linux and Windows, the running
  executable under its canonical name.
* SHA-256: worked out for every build when sharing is turned on or extended (once per
  enable, never per page view), cached by path, size and modification time, and
  computed without holding the share lock. A build that can't be read is left out of
  the page and logged. ShareInfo carries each value (`files[].sha256`); the share
  dialog shows it in mono, in two lines of eight groups of four, with Copy (64
  lowercase hex characters), and the note "The download page shows the same SHA-256
  values. To check a download on the other computer, compare its value with the one
  here."
* `GET /` — the page (no script; CSP `default-src 'none'; style-src 'unsafe-inline';
  font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`). Under
  each download it shows the SHA-256 the same way, "Check this value on the computer
  that shares it." and the command that prints a downloaded file's value in the folder
  it was saved to: `sha256sum NAME` (Linux), `shasum -a 256 NAME` (macOS),
  `certutil -hashfile NAME SHA256` (Windows). The value on the page arrives over the
  same plain HTTP as the file; the one to trust is in the share dialog.
* `GET /download/{name}` — a build (`application/octet-stream`, attachment; each GET is
  logged as `download page: <address> is downloading <name>`).
* `GET /licenses/LICENSE` and `GET /licenses/THIRD_PARTY_NOTICES.md` — when those files
  sit next to a shared build (the installers folder when it holds one, or the running
  executable's folder when it shares itself; the first folder that has the file wins),
  the page's footer links them ("Licenses: ChimeraLink · Third-party software"). Served
  as `text/plain; charset=utf-8`; plain files only (no symbolic links), at most 1 MiB,
  read whole and checked again on every request; otherwise 404.
* `GET /fonts/archivo-var.woff` — the embedded Archivo font (`font/woff`,
  `Cache-Control: public, max-age=86400`, ETag).

Every answer carries `X-Content-Type-Options: nosniff` and `Referrer-Policy:
no-referrer`, and everything but the font `Cache-Control: no-store`. Anything else gets
404.

---------------------------------------------------------------------------------------

## 5. macOS shell ⇄ core contract

Bundle id `engineering.chimera.link`, minimum macOS 13.0 (Go 1.27 builds need it;
`LSMinimumSystemVersion` and build-macos-app.sh's `MIN_MACOS` must match, and the build
refuses a core that needs a newer macOS). Layout:
```
ChimeraLink.app/Contents/MacOS/ChimeraLink          Swift shell (universal)
ChimeraLink.app/Contents/MacOS/chimeralink-core     Go core (universal)   ← note: different name;
                                            APFS is case-insensitive so "chimeralink" would clash
ChimeraLink.app/Contents/Resources/AppIcon.icns, MenuBarIcon.png, MenuBarIcon@2x.png
ChimeraLink.app/Contents/Resources/LICENSE, THIRD_PARTY_NOTICES.md
ChimeraLink.app/Contents/Resources/installers/  (optional) ChimeraLink-Windows-x64.exe,
                                            chimeralink-linux-x64, chimeralink-linux-arm64,
                                            and LICENSE, THIRD_PARTY_NOTICES.md next to
                                            them when at least one build is bundled
```
build-macos-app.sh stops when LICENSE or THIRD_PARTY_NOTICES.md is missing.
`NSHumanReadableCopyright` (the About box) is `Copyright © <year and holder from
LICENSE>. MIT License.`, kept in step with LICENSE's copyright line by a test
(scripts/build_test.go).

The shell is dark only, like the UI: `NSApp.appearance` is Dark Aqua from launch (every
window, sheet, alert, open panel and menu), and the window's background and the web
view's under-page background are graphite #1b1e21 (`Theme` in Support.swift). If the web
content process ends, the shell hides the web view behind graphite and its spinner
until the reload has drawn.

The shell runs `chimeralink-core serve --shell=mac` with stdin = a pipe it keeps open
(**core exits when stdin hits EOF**, so it never outlives the shell). Core stdout lines
beginning with `CHIMERALINK ` carry one JSON object; all other lines are logs.

Core → shell messages:
```jsonc
{"type":"ready","port":47475,"token":"…","url":"http://127.0.0.1:47475/#token=…"}
{"type":"show"}                                   // bring window to front
{"type":"notify","title":"…","body":"…","transfer_id":"…",
 "category":"request"|"received"|"text"|"failed"} // request ⇒ offer Accept/Decline actions;
                                                  // the same body as on every other path
                                                  // (text: its length only, §7)
{"type":"badge","count":2}                        // pending incoming requests (Dock badge, and " 2" next to the menu bar icon)
{"type":"receive_mode","mode":"everyone"}         // keep the status-menu checkmarks in sync
{"type":"quit"}                                   // user chose Quit in the UI
```
Shell → core: plain local-API calls with the token (stage files, accept/decline from a
notification, PATCH settings for receive mode, POST /api/local/quit).

In `--shell=mac` mode the core does NOT call platform.Notify / OpenAppWindow; it emits
the messages above instead. Launch-at-login on macOS is owned by the shell
(SMAppService) — the web UI asks the bridge.

### 5.1 Web UI ⇄ native bridge (WKScriptMessageHandlerWithReply named `chimeralink`)
JS: `const r = await window.webkit.messageHandlers.chimeralink.postMessage({action, ...})`
| action | extra | reply |
|---|---|---|
| `info` | – | `{"shell":"mac","version":"…"}` |
| `pickFiles` | – | `{"paths":[…]}` (NSOpenPanel, files only, multi; empty = cancelled) |
| `pickFolder` | – | `{"paths":[…]}` (directories only, multi) |
| `pickDirectory` | – | `{"path":"…"}` or `{"path":null}` (single directory, for the download folder) |
| `takeDroppedPaths` | – | `{"paths":[…]}` file paths of the most recent native drag onto the web view (then cleared) |
| `openExternal` | `url` | `{}` |
| `getLaunchAtLogin` | – | `{"enabled":bool,"supported":bool}` (supported is always true: SMAppService exists on every supported macOS) |
| `setLaunchAtLogin` | `enabled` | `{"enabled":bool}` |
| `hideWindow` | – | `{}` |
The UI detects the shell with `window.webkit?.messageHandlers?.chimeralink` and then adds
class `shell-mac` to `<html>` (leave ~28 px at the top for the traffic lights; the
title bar is transparent and full-size, with no toolbar). Below 900 px the header puts
the brand and the status into that 28 px strip, starting 78 px from the window's left
edge (right of the window buttons), with the Devices · Activity · Settings modes under
it; dialogs and the device menu stay below the strip. The shell calls
`window.chimeralinkUI?.openSettings()` for "Settings…" (⌘,), which shows the Settings
view (and does nothing while a notice covers the window), and
`window.chimeralinkUI?.pickAndStage()` for "Send Files…". `pickAndStage(mode = 'files')`
also takes `'folder'` (the deck's *Choose folder…* uses it); without an argument it picks
files.

---------------------------------------------------------------------------------------

## 6. CLI (`cmd/chimeralink`)

```
chimeralink                       Run the app (or, if already running, show its window).
chimeralink --background          Same, but start hidden in the tray (used for login items).
chimeralink serve [flags]         Run the core. --shell=mac | --headless | --no-window
                              --config-dir DIR  --port N  --ui-port N  --name NAME
                              --download-dir DIR  --receive everyone|trusted|off
                              --extra-target ip:port (repeatable, testing)
                              --verbose
chimeralink send [--to TARGET] [--text TEXT | --clipboard] [paths…]
                              With --to (device name, ID prefix, or ip[:port]): send now,
                              print progress, exit 0 on success / 1 on failure. Uses the
                              running instance if any, else an ephemeral core.
                              Without --to: stage in the running app and show its window
                              (or become the app with those items staged). Outside a
                              desktop session (Linux, e.g. over SSH) it stages nothing
                              and exits 2 with "There's no desktop here to show
                              ChimeraLink's window. Send directly instead: chimeralink send --to
                              DEVICE PATH... / List devices with: chimeralink devices".
chimeralink devices [--wait 3s] [--json]
chimeralink accept <transfer-id-prefix> [--trust] | decline <id-prefix>
chimeralink trust <device> | untrust <device>
chimeralink status | open | quit | version
chimeralink open-url chimeralink://open | chimeralink://reveal/<transfer-id>
chimeralink integrate [--remove]  Install/remove right-click menu integration.
chimeralink render --on DEVICE [--frames …] [--format …] [--out DIR] [--no-pack] FILE.blend
chimeralink render --check [--on DEVICE]   Render on another computer (§9.7).
chimeralink install | uninstall   Windows/Linux per-user install (copy exe, shortcuts).
```
Device targets (`send --to`, `trust`, `untrust`). A target that looks like a device ID
is read as an ID: hex digits, at least 4 and at most 64, with an optional single dash
after the first 4 (`4F2A-9C1B`, `4f2a9c`, a full ID). Resolution order:
(1) an ID-like target that begins the ID of trusted devices (settings
`trusted_devices`) means only those devices; (2) otherwise a target equal (ignoring case
and extra spaces) to a trusted device's stored name, or to the name an online trusted
device uses now, means only those trusted devices; (3) otherwise an ID-like target means
the devices whose ID begins with it, whatever other devices are called; only when no
device's ID begins with it: the exact name (ignoring case), then a unique name prefix,
then ip[:port] or host:port. In (1) and (2), when none of those trusted devices is
online, `send --to` and `trust` exit 1 with `Your trusted device "MacBook Pro"
(4F2A-9C1B) isn't online.`, plus, when other online devices match by name or ID,
`Another device called "MacBook Pro" is online (7C10-22AB), but it isn't the trusted
one. To send to it anyway, use --to 7C10-22AB.` (for trust: `To trust it anyway, run:
chimeralink trust 7C10-22AB`; plural forms for several). `untrust` also finds offline
trusted devices. When a target picks an untrusted device by its name, stderr gets
`Note: "<name>" (<short id>) isn't a trusted device yet. If it asks to accept, check
that both screens show the same verification code.` (a device that accepts at once
shows no code, so the note promises none).
`chimeralink trust` prints `Trusted "<name>" (<short id>). Check
that <name> shows the fingerprint <fingerprint> under Settings → About.` (the first name
quoted, the second plain; without a fingerprint only `Trusted "<name>" (<short id>).`).
`chimeralink status` prints `Fingerprint: <fingerprint>` (this device's: like `trust`,
`protocol.Fingerprint` of the device ID, and the core's `self.fingerprint` only when the
ID gives none) after the `Device:` line, with every label padded to that width
(`Device:      `, `Fingerprint: `, `Receiving:   `, `Ports:       `, `Nearby:      `,
`Transfers:   `, `Warning:     `). While `chimeralink send --to` waits for the answer it shows the
transfer's code once the receiver's prompt shows it: `Waiting for <peer> to accept
<what>... (verification code 482 913)` (redrawn on a terminal; one more line when output
is not a terminal); there is no code when the offer is accepted at once. The stored trusted name follows the
device's renames: when a signed announcement or TLS-verified info shows a trusted ID
under a new name, `trusted_devices[].name` is updated. So a trusted device's ID (any
prefix of 4 or more digits), its stored name and the name it uses online are reserved
for it.

Long-lived processes (the desktop companion and every core that runs inside the chimeralink
process: single-process app, `--background`, all serve modes) change their working
directory to the home directory (fallback `/`) once path arguments are absolute, so a
USB stick or network share they were started from can be ejected. Short-lived commands
keep their working directory.
Global: `--config-dir` or env `CHIMERALINK_HOME` overrides the config directory.
Config dir: macOS `~/Library/Application Support/ChimeraLink`, Windows `%APPDATA%\ChimeraLink`,
Linux `$XDG_CONFIG_HOME/chimeralink` (default `~/.config/chimeralink`).
Files there: `identity.pem`, `config.json`, `history.json`, `ui-token`,
`runtime.json` (`{"pid","ui_port","token","peer_port","version","started_at"}`, 0600,
removed on exit), `chimeralink.log` (rotated at 5 MB to `chimeralink.log.1`).
Single instance: only while a core holds `<configDir>/core.lock` (app.CoreLockHeld)
does a new invocation read runtime.json and GET `/api/local/ping` (which carries the
token); if alive it hands off (stage/show/send) and exits. Without the lock nothing is
contacted: runtime.json may be left over from a crashed core and its port may now belong
to any program, so a restarting `serve` never exits because something else answers the
old port (it starts, on another UI port if the old one stays busy for 2 s). On Linux
every LocalClient connection (CLI, companion, launcher) checks the owner of the
listening socket right after connecting (platform.LoopbackPeerUID with the client's own
addresses, which finds the core's accepted socket). While the owner isn't this user
(unknown although `platform.LoopbackPeerUIDWorks()`, or another user) it is looked up
again after 1, 4, 15, 30 and 50 ms, stopping as soon as it is this user; a known owner
is never replaced by an unknown one. When it is still another user after that, the
connection is closed before anything is written (error wraps app.ErrForeignListener);
an owner that stays unknown is accepted.

Windows specifics: built with `-H windowsgui`; CLI subcommands call
`platform.AttachConsole()` so output appears when run from a terminal. First run from
a non-install location starts in *setup mode* (local UI only, `env.networking=false`)
until `/api/local/first-run` completes; if `self_install` is chosen the exe copies itself
to `%LOCALAPPDATA%\Programs\ChimeraLink\ChimeraLink.exe`, creates Start-menu + Send-To
shortcuts and the `chimeralink://` URL scheme (HKCU\Software\Classes\chimeralink, command
`"<exe>" open-url -- "%1"`, `platform.URLHandlerCommand`: the `--` keeps whatever a link
adds a positional argument, and open-url refuses more than one, so a link that tries to
add options exits 2 without starting a core (cmd/chimeralink/urlhandler_test.go runs such
links through the CLI); existing installs get it with the next `chimeralink
install` or `chimeralink integrate`; the Linux .desktop entry stays `<exe> open-url
%u`), relaunches from there with `--background`
(plus `--config-dir <dir>` when the config directory isn't the default one; if "Open
ChimeraLink when I log in" was unticked, ChimeraLink's login item is removed first) and exits (the open window reconnects to the same port/token). This makes the Windows
Firewall prompt appear once, for the final exe path.

---------------------------------------------------------------------------------------

## 7. Security checklist (everyone)
* Device names, file names, text, reasons coming from the network are untrusted: in the
  UI use `textContent`, never `innerHTML` with them; never interpolate them into shell /
  PowerShell / AppleScript source — pass via argv or environment variables.
* Receiver never writes outside `<downloadDir>`; every path goes through
  `fsutil.ValidateRelPath` + `TreeResolver`.
* Limit sizes: offer JSON 64 MiB, text 1 MiB, announcement 4 KiB, local API JSON 4 MiB
  (send-browser 64 MiB, redeem 4 KiB).
* Local API only on 127.0.0.1, with token + Host/Origin checks; connections from
  non-loopback source addresses are refused on every OS; on Linux connections from
  another local user are refused, and clients (CLI, companion, launcher) refuse to talk
  to another user's listener; nothing is sent to runtime.json's port unless a core holds
  core.lock; windows verify the server (proof) before they send the token (§4, §6). No
  long-lived secret on any command line: windows open with single-use launch codes. Peer
  API always mutual TLS.
* Discovery datagrams are signed with the device key and verified before they change the
  peer table (§2.2): key ↔ device ID, the signature, the packet's source IP among the
  sender's signed addresses, a reply's recipient, and per-device timestamp order,
  remembered for an hour after a device leaves. Another LAN host can't rename a device,
  change its receive mode, port or addresses, put its own address in a device's list by
  relaying its datagrams, remove the device, or bring a departed device back with
  recorded datagrams. Made-up devices are limited to 16 new ones per minute per address,
  and trusted devices are never evicted from the table. A host can still announce its
  own device under any name; names that look like device IDs are shown as
  `Device <name>`, so names stay untrusted (`send --to` reserves trusted names and IDs,
  §6).
* Peer connections are capped per address and in total, and offers ChimeraLink would turn
  down anyway are answered without being read (§2.3).
* Unaccepted offers from untrusted devices are bounded in memory, pending budget and
  history (§2.3); untrusted offers get their own read capacity so they can't block
  trusted devices.
* The verification code users compare is made per transfer from both devices' secret
  nonces with a commitment (§2.5), never from the device IDs alone, so no key can be
  ground offline to match or collide with another device's code. A device in the middle
  matches the two screens only by chance (one in a million per attempt), every attempt
  shows the user a prompt or a failed send, and untrusted prompts are limited (8 at a
  time; one that its sender takes back keeps its place until it would have timed out,
  so prompts can't be cycled faster than the user answers them), and a sender shows its
  code for at most 3 min 30 s (the decision wait, §2.5). An offer accepted at once has
  no code on either screen, so sending to an untrusted device is checked by its
  fingerprint, not by the code. Checks outside a transfer use the 80-bit fingerprint
  (§2.1).
* Received text is never written to stdout, stderr or chimeralink.log: the service prints
  `Text from <sender> (<N> characters)` (plus `, copied to the clipboard`), and the
  headless notification log line is `notification: <title>`. No text notification
  carries the text, the macOS shell's included (desktop companion, platform.Notify —
  notify-send's argv on Linux, which other accounts can read — and macOS, whose
  Notification Center keeps banners): body `<N> characters` (plus ` – copied to the
  clipboard`). (Request notifications still name the sender and the items on
  notify-send's command line while they are shown.)
* Received files keep executable bits only when the sender was trusted when the transfer
  was accepted; from everyone else regular files are written 0644 (§2.3). On macOS
  received files are quarantined (§2.3).
* The download page (§4.4) is plain HTTP: it serves only catalogued build names and the
  two license files, never through symbolic links, and shows each build's SHA-256 so
  the download can be compared with the share dialog on the computer that shares it.
* On Windows every helper process (PowerShell, etc.) is started hidden
  (`HideWindow` + `CREATE_NO_WINDOW`).
* Rendering for other devices is opt-in, for trusted devices only, with a command line
  the helper builds itself (§9.8).

---------------------------------------------------------------------------------------

## 8. Linux: always-on service + desktop companion (target: Ubuntu 26.04 GNOME)

Reference system: Ubuntu 26.04 LTS (amd64), GNOME on **Wayland only**, Ubuntu's
AppIndicator extension on (SNI tray works), Google Chrome or Chromium for the app window
(the default browser, the Firefox snap, is the fallback), Nautilus, ufw installed but
inactive, avahi on (the computer answers as `<hostname>.local`). The design case is a
computer that must receive unattended, such as a laptop on AC with its lid closed and
often **nobody logged in**: `loginctl enable-linger` on, suspend on AC disabled, and
wl-clipboard for the clipboard. Windows is no longer a target (code stays, untested,
built only on request).

### 8.1 Processes
1. **Core service** — `~/.config/systemd/user/chimeralink.service` written by `chimeralink install`
   (platform.SelfInstallWith{Service:true}):
   ```ini
   [Unit]
   Description=ChimeraLink file sharing
   After=network-online.target
   Wants=network-online.target
   Wants=chimeralink.socket
   After=chimeralink.socket
   [Service]
   Type=simple
   ExecStart=%h/.local/bin/chimeralink serve --headless
   Restart=on-failure
   RestartSec=3
   [Install]
   WantedBy=default.target
   ```
   and `~/.config/systemd/user/chimeralink.socket`, which holds the window/command port while
   the core restarts, crashes or updates (socket activation):
   ```ini
   [Unit]
   Description=ChimeraLink window and command-line port
   [Socket]
   ListenStream=127.0.0.1:<ui port>      # config.json's ui_port when set, else 47475
   FileDescriptorName=chimeralink-ui
   NoDelay=true
   [Install]
   WantedBy=sockets.target
   ```
   chimeralink.service has `Wants=chimeralink.socket` and `After=chimeralink.socket` (Wants, not
   Requires: if the socket can't bind, the service still starts and binds a port
   itself). When systemd starts the service with the socket's descriptor, the core uses
   it as its UI listener if LISTEN_PID is its pid, 1 ≤ LISTEN_FDS ≤ 1024 and the
   descriptor named chimeralink-ui (or fd 3) is a listening TCP socket on 127.0.0.1; anything
   else is closed and the core binds as before. All passed descriptors become
   close-on-exec and LISTEN_* are removed from the environment. The socket's port wins
   over `--ui-port` and config.json's `ui_port`; when they differ the core logs
   `local UI: systemd's chimeralink.socket holds port N, so ChimeraLink uses it instead of
   port M (to move the socket, set "ui_port": M in <configDir>/config.json, then run
   chimeralink install)`, because `chimeralink install` writes `ListenStream=` from
   config.json's `ui_port` only (a `--ui-port` in the service's command line never moves
   the socket). A crash or
   `systemctl --user restart` keeps the socket: the port stays held and connections wait
   in its backlog until the core is back. A quit on request (`chimeralink quit`, POST
   /api/local/quit, the tray's Quit) first stops chimeralink.socket
   (`platform.StopUISocket`, at most 5 s), so a connection to the port doesn't start the
   service again. Both stay stopped until `systemctl --user start chimeralink`, the next
   boot, or a desktop companion that finds no core (item 2: the login item at the next
   desktop login, opening ChimeraLink, the tray's Open) starts the service; that start
   doesn't check whether the units are enabled, so `systemctl --user disable` alone
   doesn't keep a logged-in user's companion from starting it. `systemctl --user stop chimeralink`
   alone stops only the core (the next connection to the port starts it again).
   `serve --headless` is the service mode: no tray, no window. It emits desktop events
   (8.2) for companions. Fallbacks while **no desktop companion is connected**: it calls
   platform.Notify itself and copies received text to the clipboard only when
   platform.DesktopReachable() is true. A boot-time service has no display of its own,
   but on Linux the GUI helpers it starts (xdg-open, Files' ShowItems, notify-send,
   wl-copy, the browser) borrow the live session's WAYLAND_DISPLAY/DISPLAY & co. from
   `systemctl --user show-environment` while someone is logged in (only if the Wayland
   socket / X display exists), so window actions such as Show in Files, Open, Open link
   and Copy work against the service too. Incoming requests are printed (journal) with
   the `chimeralink accept <id>` hint, as today. HasDesktopSession() keeps meaning "this
   process itself is inside a session" (the CLI uses it to decide whether to launch the
   companion).
2. **Desktop companion** — what plain `chimeralink` runs on Linux inside a graphical session
   (app-grid entry `Exec=chimeralink`, XDG autostart `chimeralink --background`):
   * Session check: if !platform.HasDesktopSession() → print a short status (is a core
     running? `systemctl --user status chimeralink`, `chimeralink status/send/accept`) and exit 0.
   * Single companion per session: lock file `$XDG_RUNTIME_DIR/chimeralink-desktop.lock`
     (fallback `<configDir>/desktop.lock`), flock(LOCK_EX|LOCK_NB), PID written inside. If
     another companion holds it: open the window (unless --background) and exit 0.
   * Find the core: app.FindRunning (core.lock held + runtime.json + ping). If none and
     platform.ServiceInstalled(): if !ServiceActive() → StartService(false); then poll
     FindRunning up to 10 s. If still none → fall back to today's single-process browser
     mode (in-process core + tray), unchanged.
   * Attached mode (core found): tray via internal/tray with callbacks calling the core's
     local API (LocalClient); subscribe to `/api/local/events?token=…&client=desktop`
     (auto-reconnect with backoff; tooltip "ChimeraLink — not connected" while down).
     - `notify` events: category "request" → platform.NotifyWithActions with actions
       accept "Accept", decline "Decline" (+ body click "default" → open window); the
       chosen action POSTs /transfers/{id}/accept {"trust":false} or /decline. If
       NotifyWithActions returns ErrUnsupported → it already fell back to Notify; also
       open the window when settings.open_window_on_request. Other categories →
       platform.Notify (URL chimeralink://reveal/\<id> for "received"). Respect
       settings.notifications (read from hello/settings events).
     - `show` → platform.OpenAppWindow(LocalClient.LaunchURL()) unless a UI window is
       connected (the core decides: it only emits `show` when needed, see 8.2). Tray
       Open, Send Files… and a notification body click also open launch URLs, never
       UIURL. If no launch URL can be had, the failure is logged, and a user-initiated
       open also shows "Couldn't open the ChimeraLink window: \<reason>".
     - `badge` → tooltip "ChimeraLink — N request(s) waiting".
     - `transfer` events: incoming kind "text" reaching state done with
       settings.copy_text_to_clipboard → platform.CopyToClipboard (wl-copy on Wayland).
     - settings/receive_mode changes → tray.SetReceiveMode; active transfers →
       tray.SetBusy.
     - Tray menu: Open ChimeraLink (OpenAppWindow), Send Files… (platform.PickFiles; on
       ErrUnsupported just open the window) → POST /api/local/stage → open window,
       Receive From ▸ (PATCH settings), Open Downloads Folder (OpenPath(download_dir)),
       Quit ChimeraLink → **quits the companion only** (the service keeps receiving; say so in
       the tooltip when attached to a service).
   * Unless --background, the companion opens the window at start.
3. **Window**: Chrome/Chromium `--app=URL --class=ChimeraLink` (Firefox tab fallback). The
   app-grid .desktop has `StartupWMClass=ChimeraLink`.
4. **GUI helpers in their own scope**: when the core or companion runs as a systemd unit
   (INVOCATION_ID is set), the long-lived GUI helpers it starts — the browser window,
   xdg-open/gio open (Open, Open link, the folder fallback of Show in Files) and the
   clipboard owner (wl-copy, xclip, xsel) — are started with
   `systemd-run --user --scope --quiet --collect --description=ChimeraLink --expand-environment=no -- <helper> <args…>`
   when systemd-run is in PATH, the user manager listens on
   `$XDG_RUNTIME_DIR/systemd/private` and a probe run once per process works
   (`systemd-run <same options> -- true`; if it fails, the same without
   `--expand-environment=no` (systemd < 254), whose options are then used; if both fail,
   helpers start directly and ChimeraLink logs once `chimeralink: systemd-run --user --scope
   doesn't work here (<reason>); …`). The fixed description keeps file paths and launch
   URLs out of the user journal. Each helper then lives in its own transient scope and
   survives `systemctl --user restart/stop chimeralink`, updates, `chimeralink quit` and crashes.
   These helpers never get a pipe as stdout or stderr (the null device, or an unlinked
   temporary file read back only for an early failure's message), and a helper that
   exits successfully while a program it started still holds its output counts as
   success. notify-send, the D-Bus ShowItems call, pickers and systemctl run directly. Every
   long-lived child (StartDetached, browser windows, xdg-open/gio, clipboard owners; on
   Windows also the ShellExecute/rundll32/explorer opens) runs with the user's home
   directory as working directory (fallback `/`), with PWD to match.
5. **Launch at login** (Linux/Windows; the macOS shell owns its own): the OS login item is
   the truth. At every core start (all modes, not during Windows first-run setup) the
   stored `launch_at_login` follows it: a login item turns it on; a setting that is on
   while the item is missing registers it again (so delete it with the Settings toggle,
   not by hand). Settings PATCH and first-run compare the wanted value with the OS login
   item; first-run self-install with the box unticked removes an existing item.
   `SelfInstallWith` with Autostart false removes an existing ChimeraLink login item
   (~/.config/autostart/chimeralink.desktop; Windows Run value "ChimeraLink"), whatever it
   starts; `InstallResult.LoginItem` (`login_item`) says whether one is left.

### 8.2 New SSE events and client kinds
Core → companions (the web UI ignores them): `notify` {title, body, transfer_id,
category}, `show` {}, `badge` {count} — identical JSON to the macOS shell messages
(§5) and emitted at the same moments in every mode (a text notification's body is its
length only; a body that quotes the text, from an older core, is replaced). SSE clients that connect with
`client=desktop` are *desktop clients*, `client=cli` are command-line watchers (never
counted); others are *UI windows*. show() in headless mode:
if a UI window is connected → `attention {reason:"show"}`; else if a desktop client is
connected → `show` event (the companion opens the window); else log the URL.
Notifications in headless mode go to desktop clients when ≥ 1 is connected (no local
platform.Notify then).

### 8.3 Core single-instance lock
Every core (all modes, including ephemeral CLI cores) holds an exclusive lock on
`<configDir>/core.lock` for its lifetime (unix flock; Windows LockFileEx via
golang.org/x/sys/windows). A starting core retries for up to 10 s (covers a service
restart or a short-lived ephemeral core), then exits 1: "another ChimeraLink core is
running (pid N)" (pid read from runtime.json when present). This removes the
same-instant double-start race.

### 8.4 CLI additions / changes
* Path arguments are made absolute (filepath.Abs) before any handoff.
* A launcher that finds a running core opens the window itself (OpenAppWindow) when it
  has a desktop session; it no longer asks a headless core to do it.
* `chimeralink config` (list all), `chimeralink config get KEY`, `chimeralink config set KEY VALUE`
  for device_name, download_dir, receive_mode, auto_accept_trusted,
  copy_text_to_clipboard, open_window_on_request, notifications, render_enabled and
  blender_path (§9.1). Uses the running core
  (PATCH /api/local/settings) or edits config.json (config.Store) when none runs.
* `chimeralink install [--no-service] [--no-autostart | --autostart]` (Linux, Windows):
  platform.SelfInstallWith, which writes both units, enables them, (re)starts
  chimeralink.socket only when its file is new or changed (before the service) and then
  (re)starts the service, so an update never frees the window port. With the service
  running, `install` doesn't ask the core to quit first (a requested quit would stop the
  socket); it replaces the program file and restarts the service. `chimeralink uninstall`
  stops the socket first, then the service, and removes both. The login item is added
  unless `--no-autostart`, or unless
  config.json exists with first_run_done=true and launch_at_login=false (the user opted
  out). When the choice is off, either way, ChimeraLink's login item is removed before the
  install (re)starts the service (platform.SetLaunchAtLogin(false)), and `--no-autostart`
  also saves launch_at_login=false in config.json when the file exists and the setting
  is on (holding `<dir>/core.lock`), because a core that starts with the setting on adds
  a missing login item again. `"Open ChimeraLink when I log in" stays off, as you chose. To
  turn it on, use ChimeraLink's settings or run: chimeralink install --autostart` is printed only
  when no login item remains; failures to remove or save print a warning (exit 0).
  `--autostart` forces the item; both flags together exit 2;
  afterwards, if a desktop session exists, stop an old companion (SIGTERM to the PID in
  the desktop lock file) and start the new one detached (`--background`). Prints a
  summary incl. InstallResult.Notes. `chimeralink uninstall` stops the companion and service.
* Progress output when stdout is not a terminal: one line per state change only (no
  repeated "Waiting…" lines: snapshots with an older `rev` are ignored); never print
  "Preparing 0 files…" (use "Preparing…").
* A launcher in a desktop session opens `LocalClient.LaunchURL()` (falls back to
  POST /api/local/show when that fails); it never opens a tokenised URL.

### 8.5 Build & docs
build.sh builds the Mac app (+zip) and Linux x64/arm64 by default; Windows only with
`--with-windows` (the rsrc step runs only then). It also writes the Blender add-on as
`chimeralink-blender.zip` (§9.10) with `go run ./blender/zipaddon`, built for the host,
and lists it in SHA256SUMS.txt after the binaries. It needs Go 1.27.4 or newer, stops early
when LICENSE or THIRD_PARTY_NOTICES.md is missing, copies both into the output folder and
lists them in SHA256SUMS.txt after the install scripts (`shasum -a 256 -c` on a computer
that holds only some of the files needs `--ignore-missing`). build-macos-app.sh puts them
into the app (§5). The app is zipped with
`TZ=UTC ditto -c -k --norsrc --noextattr --noacl --keepParent`, so the published zip
carries none of the build Mac's extended attributes (no `._` entries) and its DOS times
are UTC, which keeps the build Mac's time zone out of it. README/TROUBLESHOOTING are Mac +
Ubuntu first; Windows is a short "untested" appendix. The share page lists Linux first and
links the license files when they sit next to the builds (§4.4).

install-macos.sh installs the first of: `ChimeraLink-macOS.zip` next to the script, the
repository's `dist/ChimeraLink.app` (`<script dir>/../dist`), `ChimeraLink.app` next to
the script (`--app` takes an app or a zip). A zip is checked against SHA256SUMS.txt when
that file sits next to it (unlisted or different → stop; a renamed zip is checked
against the `ChimeraLink-macOS.zip` line), and its SHA-256 is printed. The script
refuses a ChimeraLink.app (when it or anything inside it carries one of these marks;
also with `--app`), a zip (the one next to the script or one named with `--app`; for a
symbolic link, also the file it points to) and the SHA256SUMS.txt next to the zip, when
it carries:

- `engineering.chimera.link.received`, or a `com.apple.quarantine` whose agent is
  `ChimeraLink`: it arrived through ChimeraLink (§2.3), or it is a copy of something that
  did (cp, ditto and Finder keep the first attribute, mv keeps both, and older versions
  of ChimeraLink set only the quarantine);
- a `com.apple.quarantine` without an agent (`0281;<time>;;`): a copy made with cp,
  ditto, unzip or a similar tool, so where the original came from is unknown.

A received zip or SHA256SUMS.txt stops the install before it is read; a copy of unknown
origin once the zip's SHA-256 is known, which the message shows so it can be compared
with the building Mac. The app unpacked from a zip is checked too, for the received marks
only: a zip made from a received app (Finder's Compress, `ditto -c -k`) stores them and
`ditto -x -k` restores them, while unpacking any downloaded zip writes an agent-less
quarantine on everything, so that one can't count there. The message ends in a pasteable
command for each mark the file carries (`xattr -d engineering.chimera.link.received '<path>'`,
`xattr -d com.apple.quarantine '<path>'`; `xattr -dr` for an app). Files that came by
AirDrop, a browser or a USB drive (another agent, or no quarantine), and files moved with
Finder or mv, are used as before. The script only sees the marks macOS keeps: tools
that drop extended attributes (tar, rsync) make a received file look like one from a
USB drive, which is why the README asks to compare the printed SHA-256 with
SHA256SUMS.txt on the building Mac. Quarantine is cleared only on the installed copy;
sources are never changed.
Its tests are in scripts/install_macos_test.go (PATH stubs, temporary HOME, `--dest`,
`LSREGISTER=/usr/bin/true`).

---------------------------------------------------------------------------------------

## 9. Rendering Blender files on other computers

A computer can render the frames of a Blender file on other computers of the user's (and
on itself) and get the pictures back. Stage 1 was the command line with one helper per
job; stage 2 splits a render over several computers, this one included (§9.5), and adds
the Render view of the window (§9.9) and a Blender add-on (§9.10). Collecting caches and
other files that can't be packed, and turning the frames into a video, come later.

### 9.0 What the user does
* On the computer that renders (the **helper**): install Blender and turn rendering on
  with `chimeralink config set render_enabled on`. It is off by default.
* Both computers trust each other (`chimeralink trust`). A helper renders only for
  devices it trusts, and a requester renders only on devices it trusts.
* On the computer with the file (the **requester**): `chimeralink render --on "Linux PC"
  scene.blend`. ChimeraLink packs the file with this computer's Blender, sends it, the
  helper renders the frames, and they arrive in `<download dir>/<file name> frames/`
  while the render runs.
* `chimeralink render --check [--on DEVICE]` tells what Blender a computer has, which
  GPU it renders with and whether it renders for this computer.
* Several computers share a render: `--on` once per helper, and `--here` lets this
  computer render too. The frames go out a few at a time, so faster computers render
  more of them.
* The window's Render view does the same without a terminal (§9.9), and the Blender
  add-on starts a render of the open file from Blender (§9.10).

### 9.1 Settings
Two settings join the Settings shape (§4.1), PATCH /api/local/settings and
`chimeralink config`:
* `render_enabled` (bool, default false): let trusted devices render Blender files on
  this computer.
* `blender_path` (string, default ""): the Blender program to use; "" finds it (§9.2).
  It must be empty or an absolute path (config.Validate: "blender_path must be a full
  path"). On macOS an app bundle (`/Applications/Blender.app`) means its
  `Contents/MacOS/Blender`. A running core checks a new value by running it with
  `--version`: when that fails or prints no Blender version → 400 "That isn't a Blender
  program: <reason>". `chimeralink config set blender_path PATH` makes PATH absolute
  first.

### 9.2 Finding Blender (internal/render)
Places, in this order (each is used once, by its resolved real path):
1. `blender_path`, when set (then nothing else is searched).
2. macOS: `/Applications/Blender*.app`, `~/Applications/Blender*.app`.
   Linux: `blender` on PATH, `/usr/bin/blender`, `/usr/local/bin/blender`,
   `/snap/bin/blender`, `~/.local/bin/blender`, and `blender` in the folders
   `/opt/blender*`, `~/blender*`, `~/Applications/blender*`, `~/.local/opt/blender*`,
   `~/Downloads/blender*` (where Blender's own download unpacks).
   Windows (untested): `blender.exe` on PATH and in `%ProgramFiles%\Blender Foundation\Blender*`.
A candidate counts only when `<program> --version` (run with no other arguments, 20 s
limit, at most 1 MiB of output) prints a first line beginning `Blender X.Y` (an
optional `.Z` and anything after it). Results are cached by path, size and
modification time. Installs are listed newest version first.

The Blender for a file whose version is X.Y (`render.ReadBlendVersion`: the file
header, `BLENDER-v405` before 5.0 and `BLENDER17-01v0502` from 5.0 on, also inside a
gzip file; unknown for a zstd-compressed file): the newest install of X.Y, else the
newest install of the oldest series newer than X.Y, else the newest install (the job
then carries the note
"<helper> has Blender A.B, older than the file's X.Y; it may not open it correctly").
An unknown version picks the newest install.

GPUs: the probe script (render/scripts/probe.py) lists the devices Cycles can use, in
the order OptiX, CUDA, HIP, oneAPI, Metal; the first kind with a device is the one used.
Results are cached per install. A device is shown as `<name> with <kind>`, for example
`NVIDIA GeForce RTX 4080 with OptiX`; with none, Cycles renders on the CPU.

### 9.3 Peer API additions (mutual TLS, like §2.3)
| Method & path | Body | Response |
|---|---|---|
| `GET /api/v1/render` | – | `RenderInfo` |
| `POST /api/v1/render/jobs` | `RenderOffer` (≤ 1 MiB) | `OfferResponse` (`accepted` with a token, `declined` or `busy` with a reason, `error` with HTTP 400) |
| `PUT /api/v1/render/jobs/{id}/blend?token=T` | the .blend's bytes; `Content-Length` = `blend_size` | `RenderStatus` once the file is stored |
| `GET /api/v1/render/jobs/{id}?rev=R&from=N` | – | `RenderStatus`. Long-poll: answers at once when the job's `rev` is greater than R, else when it changes or after 20 s. `frames` lists the finished frames from index N on, at most 1000. |
| `POST /api/v1/render/jobs/{id}/frames` | `{"frames":[FrameRange]}` (≤ 1 MiB) | `RenderStatus` (the job renders the new frames too); 400 for frames already given or over the limits, 409 `{"status":"error","reason":"the render job has ended"}` for an ended job |
| `GET /api/v1/render/jobs/{id}/frames/{frame}` | – | the frame's file (`Content-Length`, `application/octet-stream`) |
| `DELETE /api/v1/render/jobs/{id}` | – | 200 `{"status":"cancelled"}`: stops Blender and deletes the job's files |

Only the device that offered a job can see, download or delete it; anyone else and
unknown IDs get 404 `{"status":"error","reason":"unknown render job"}`. A core without
a render helper (an ephemeral core, or an older version: then the whole route is
unknown) answers 404 to every render path. `GET /api/v1/render` gives an untrusted
caller only `{"enabled":false,"reason":"<name> only renders for trusted devices."}`.

```jsonc
// RenderInfo
{"enabled":true,"reason":"",            // reason says why not when enabled is false
 "blenders":["5.2.5"],                  // installs found, newest first
 "devices":["NVIDIA GeForce RTX 4080 with OptiX"],
 "busy":false}                          // rendering another job now

// RenderOffer
{"job_id":"…32 hex…","name":"orbit.blend","blend_size":184320000,
 "blend_version":"5.2",                 // "" when unknown
 "frames":[{"start":1,"end":240,"step":1}],
 "format":"PNG"}                        // "" keeps the scene's image format

// RenderStatus
{"state":"waiting|rendering|idle|failed|cancelled","reason":"…","rev":17,
 "blender":"5.2.5","device":"NVIDIA … with OptiX","engine":"CYCLES",
 "notes":["…"],"frames_total":240,"frames_done":12,"from":0,
 "frames":[{"frame":1,"size":1048576,"ext":".png"}],
 "current_frame":13,"progress":0.42}    // current_frame omitted while none renders
```
A job is open-ended: `frames` of the offer are the first frames, the requester adds more
with `POST …/frames`, and a job whose frames are all rendered is `idle` until frames are
added or the requester deletes it. `frames_total` counts the frames given so far.
Limits (protocol): offers ≤ 1 MiB; `blend_size` 1 B to 64 GiB; frames 0 to 1048574
(Blender's `-f` reads a leading minus as "from the end", so stage 1 takes no negative
frames); at most 1000 ranges and 100000 frames per job; `step` 1 to 1048574 (0 or
absent means 1; a frame listed twice counts twice); `format` one of "", PNG, JPEG, OPEN_EXR, TIFF; `name` 1 to 255 bytes
of valid UTF-8 without control characters, ending in `.blend` (any case).

### 9.4 Helper
An offer is answered, in this order: invalid → 400 `error`; `render_enabled` off →
`declined` "<name> doesn't render for other devices. Turn on rendering there with:
chimeralink config set render_enabled on"; sender not trusted → `declined` "<name> only
renders for trusted devices."; no Blender → `declined` "Blender isn't installed on
<name>."; a job already waits or renders → `busy` "<name> is already rendering.";
free space in the work folder below `blend_size` + 1 GiB → `declined` "Not enough disk
space on <name>."; else `accepted` with a 32-hex token. <name> is the helper's own
device name. The helper's own device ID passes the `render_enabled` and trust checks:
that is a render this computer takes part in (§9.5), which reaches the helper in the
same process, never over the network.

Files live in `<work>/jobs/<job id>/` (folders 0700, files 0600). `<work>` is
`<user cache dir>/ChimeraLink/render-<first 8 hex of the device ID>` (Linux
`$XDG_CACHE_HOME/chimeralink/…`, default `~/.cache/chimeralink/…`); a core removes
`<work>/jobs` when it starts. The upload must start within 2 minutes of the answer
(else the job is dropped: "The upload did not start in time"), is read with the 60 s
stall timeout of §2.3, and must be exactly `blend_size` bytes. Then Blender runs:

```
<blender> -b -Y --factory-startup <job>/job.blend --python-exit-code 3 --python <job>/setup.py -f <frames> -- <job>/setup.json
```
* The command line is built by the helper from the validated offer only; the requester
  never passes arguments or scripts. `-Y` keeps Blender's automatic Python scripts off,
  `--factory-startup` skips the user's preferences, startup file and add-ons, and
  `--python-exit-code 3` makes an error in ChimeraLink's script end Blender.
* `<frames>` is Blender's list syntax (`1..240`, `1,3,5`). A frame list longer than 16
  KiB is split over several runs of Blender, one after the other. Frames added later
  (`POST …/frames`) are queued and rendered by further runs; the job is `idle` while it
  has none left. Added frames must be valid frame ranges (§9.3) that the job doesn't have
  yet, and the job's frames stay within the per-job limits.
* setup.py (embedded, render/scripts/setup.py; setup.json gives it the output and extra
  folders and the format) exits when its standard input closes (ChimeraLink went away);
  turns on the GPU of §9.2 for Cycles (`scene.cycles.device = "GPU"`); switches the
  OptiX denoiser to OpenImageDenoise when OptiX isn't the device in use; writes frames
  as `<job>/out/frame_#######` with extensions, overwriting, without placeholders;
  turns a video output (FFmpeg, `media_type` VIDEO in 5.x) into PNG frames unless the
  offer named a format; points compositor File Output nodes into `<job>/extra/<n>/`
  (they are not sent back in stage 1: the job carries a note); refuses stereo 3D
  (multiview) output ("Stereo 3D output isn't supported yet."); prints `CHIMERALINK
  BLENDER|DEVICE|ENGINE|NOTE|START|FRAME|ERROR …` lines, FRAME after each written frame
  (from a `render_write` handler).
* Blender runs with its environment minus `PYTHON*` variables, in `<job>`, with the
  standard input a pipe that ChimeraLink holds, at a lower priority (nice 10 on unix).
  Its standard output and error are read line by line (lines over 64 KiB are cut):
  progress comes from `Fra: N` with `Sample A/B` (Cycles) or `Rendering A / B samples`
  (EEVEE); the last 40 lines are kept for errors.
* A finished frame's file must be a regular file directly in `<job>/out`, named for
  that frame. A run that exits 0 after writing all its frames lets the job go on (or
  become `idle`); anything else ends the job `failed` with the last `CHIMERALINK ERROR`
  text, else the last line that contains "Error" (but not Blender's "Not freed memory
  blocks" report), else "Blender stopped (exit code N)." or "Blender didn't render frame
  N."
* Cancelling (DELETE, rendering turned off, the requester gone, quitting) closes
  Blender's standard input and sends SIGINT to its process group; SIGKILL follows 10 s
  later.
* A job that no request of its requester touched for 30 minutes is cancelled and its
  files are deleted (the requester went away); so is an ended or idle one.
* While a job renders, the computer is kept awake (§0) and the user gets a notification
  "<requester> is rendering <file> on this computer" (setting `notifications`); the log
  gets one line when a job starts and one when it ends.
* Turning `render_enabled` off cancels the running jobs of other devices (reason
  "Rendering was turned off on <name>."); this computer's own renders (§9.5) go on.

### 9.5 Requester
1. **Preparing.** The file must be a readable regular file whose name ends in `.blend`.
   With a Blender on this computer (picked for the file's version, §9.2; for a file
   whose version the header doesn't tell, with several installs, an inspect run of the
   newest learns it first, since packing saves the copy in the packing Blender's
   format), render/scripts/pack.py opens it (`-b -Y --factory-startup
   --python-exit-code 3`), reads the active scene (frame
   range and step, engine, image format, the file's version) and, unless `--no-pack`,
   packs linked libraries and every resource Blender can pack, makes the other paths
   absolute and saves a compressed copy in `<work>/requests/<job id>/`; the original is
   never changed. Paths still not packed are listed as a note ("2 files aren't packed,
   so <helper> won't have them: …", at most 5 named). Without Blender here the file is
   sent as it is, and `--frames` is required ("Blender isn't on this computer, so
   ChimeraLink can't read the file's frames. Give them with --frames."). Frames default
   to the scene's range and step. A core removes entries of `<work>/requests` older
   than two days when it starts.
2. **Lanes.** Every computer taking part is a *lane*: each helper given (online and
   trusted, as in §9.6), plus this computer with `here` (through its own Helper, in the
   same process: an ephemeral core has none, so `here` needs the running app). The
   lanes work at the same time. A lane offers its first frames with `POST
   /api/v1/render/jobs` at the helper's addresses (the next address only for
   `peer.ErrUnreachable`, as in §2.4), sends the packed file (the PUT, with progress)
   and then asks for more frames each time its frames are rendered (`POST …/frames`).
   A helper without the render routes → "<helper> has an older ChimeraLink that can't
   render. Update it there." Declined, busy, a failed upload or a failed job end that
   lane with the helper's reason; its frames that weren't saved go back to the others.
3. **Frames.** The frames are handed out in order. With one lane left it gets all the
   frames that are left at once (one run of Blender); otherwise a lane gets 2 frames
   first, then about 90 seconds' worth by its own pace so far (1 to 50 frames), and never
   more than half of its share of the frames left (frames left ÷ (2 × lanes), at least
   1), so the last frames don't wait for a slow computer. A lane that has nothing to do
   waits, still long-polling its helper, until frames come back from a lane that ended
   or the render is complete.
4. **Rendering**: each lane long-polls its helper and downloads every finished frame
   while the render runs, one at a time, into `<out>/.chimeralink-partial-<job id>/`,
   then moves it to `<out>/<file name without .blend>_<frame, at least 4
   digits><ext>` (replacing a file of that name). `<out>` is `--out DIR` (created if
   needed), else `<download dir>/<file name without .blend> frames` made unique (`…
   frames (1)`). Network failures are retried every 2 s for up to 5 minutes, then the
   lane ends "Lost the connection to <helper>."
5. **Done** once every frame is here; then each lane sends `DELETE` (best effort). When
   every lane has ended before that, the job fails: with one lane, with its reason; with
   several, with the lanes' reasons one after another (each a sentence that names its
   computer). Cancelling sends `DELETE` to every
   helper (3 s) and keeps the frames already saved. The partial folder and the packed
   copy are removed in every case.

### 9.6 Local API
| Method | Path | Body → Response |
|---|---|---|
| POST | `/api/local/render` | `{"peer_ids"?:[…],"peer_id"?,"here"?:bool,"path","frames"?:"1-240x2,300","format"?:"png\|jpeg\|exr\|tiff","out_dir"?,"no_pack"?:bool}` → `{"job_id"}`. At least one helper or `here`. Every helper must be online and trusted (else 400 "<name> isn't a trusted device. Rendering uses only trusted devices: run chimeralink trust <name> here, and trust this computer there."); `here` needs Blender on this computer and a core with a Helper (else 400 "This computer can't render: …"). |
| POST | `/api/local/render/{id}/cancel` | → `{}` |
| POST | `/api/local/render/{id}/reveal` | → `{}` (shows the output folder in the file manager; 409 before it exists) |
| POST | `/api/local/render/addon` | → `{"path"}`: saves the Blender add-on (§9.10) as `<download dir>/chimeralink-blender.zip`, replacing an earlier copy (written to a temporary file first), and shows it in the file manager |
| POST | `/api/local/render/check` | `{"peer_id"?}` → `RenderCheck`: `{"id","name","self":bool,"enabled","reason","blenders":[{"version","path"?}],"devices":[…],"busy"}` (paths only for this computer) |
| POST | `/api/local/render/candidates` | → `[RenderCheck]`: this computer first (`enabled` = it has Blender, whatever `render_enabled` says: a render of its own), then every trusted online device, checked at the same time (at most 20 s each; "Couldn't reach <name>." otherwise) |
| POST | `/api/local/render/inspect` | `{"path"}` → `RenderScene` `{"file","path","version","scene","frame_start","frame_end","frame_step","engine","format","media_type","resolution_x","resolution_y","fps","unpacked":[…],"blender"}` from pack.py's inspect mode (§9.5). 409 "Blender isn't installed on this computer." without one; 400 for a path that isn't a readable `.blend` file; 422 with Blender's reason when it can't read the file. |

`POST /api/local/pick` (§4.2) also takes mode `render-file` (one file) and
`render-folder` (one folder): they only return `{"paths"}`, never stage or send.
`Env` gains `"blender":bool`: Blender was found on this computer (looked up when the core
starts and again when `blender_path` changes; the window shows its Render view when
this is true, a render job exists or `render_enabled` is on).

`State.renders` lists the render jobs this core started (newest first, kept in memory
until it stops) as `RenderJobView`; SSE `render` → `RenderJobView` on every change
(progress at most 4 times a second per job; a change that comes sooner is sent when
the quarter second is over):
```jsonc
{"id":"…","file":"orbit.blend","path":"/Users/…/orbit.blend",
 "frames":"1-240",                      // the frames to render, once known
 "state":"preparing|sending|rendering|done|failed|cancelled","reason":"",
 "frames_total":240,"frames_rendered":12,"frames_saved":11,"bytes_total":184320000,
 "out_dir":"/Users/…/Downloads/orbit frames","local_blender":"5.2.2",
 "engine":"CYCLES","notes":[],
 "lanes":[{"id":"…","name":"Linux PC","platform":"linux","here":false,
           "state":"starting|sending|rendering|idle|done|failed","reason":"",
           "blender":"5.2.5","device":"NVIDIA … with OptiX",
           "frames_rendered":8,"frames_saved":7,"current_frame":13,"frame_progress":0.42,
           "bytes_sent":0,"bytes_per_sec":0,"sec_per_frame":3.1,
           "saved":"1-7","chunk":"13-14"}],   // FormatFrames of the frames saved / given now
 "started_at":"…","finished_at":"…","rev":31}
```

### 9.7 CLI
```
chimeralink render [--on DEVICE]... [--here] [--frames 1-240x2,300]
                   [--format png|jpeg|exr|tiff] [--out DIR] [--no-pack]
                   [--detach] [--json] FILE.blend
chimeralink render --check [--on DEVICE]
chimeralink render --list [--json]
chimeralink render --watch JOB [--json]
chimeralink render --cancel JOB
```
DEVICE is resolved like `send --to` (§6); `--on` may be given several times, and `--here`
lets this computer render too (it needs the running app, not an ephemeral core). Uses
the running core, else an ephemeral one. Prints `Preparing <file> with Blender
<version>...` (only with a Blender here), `Sending <file> (<size>) to <helpers>...`
(then percent and speed on a terminal), and once a lane's Blender starts `<lane>
renders with Blender <version>, <device>`; then, on a terminal, a redrawn `<N> of <M>
frames saved` (with each lane's count after it when there are several, `rendering
frame <F> (<P>%)` with one), otherwise one `Saved <N> of <M> frames` line per saved
frame. At the end `Rendered <M> frames on <lanes> in <time>. Saved in <out>` (exit 0);
failures exit 1 with the reason (and how many frames were saved where); Ctrl-C cancels
the job on every computer (exit 1). Notes print to stderr as `Note: …`; a lane that ends
early prints `Note: <lane> stopped: <reason>`.
* `--json` prints every update as one RenderJobView per line instead (nothing else on
  standard output); `--detach` starts the job and prints its ID (`{"job_id":…}` with
  `--json`), then exits 0 while the job goes on in the core.
* `--watch JOB` (an ID or the beginning of one, of a job of the running core) follows a
  job like a render does; Ctrl-C only stops watching (`Stopped watching; the render goes
  on.`). `--cancel JOB` cancels one.
* `--check` prints whether the computer renders (for this one), its Blender versions
  (with paths for this computer) and GPUs; it exits 0 when the computer renders, else 1.
  `--list` prints the candidates of §9.6 (`--json`: the RenderCheck list); without the
  running app it looks for devices for 3 s first, like `devices`.
* `--detach`, `--watch` and `--cancel` use only the running app (a detached job must
  outlive the command, and the others act on the app's jobs): without it they exit 1
  with "ChimeraLink isn't running: start it, then try again".

### 9.8 Security
* Rendering is off unless the helper's user turns it on, and then only for trusted
  devices. A device allowed to render can make the helper's Blender read any file
  Blender can open there (a texture or library given by absolute path) and gets the
  rendered pictures back; Blender also isn't hardened against hostile files. The README
  says to turn rendering on only for one's own computers.
* The helper builds Blender's command line itself (§9.4); frames, format and sizes are
  validated; nothing from the requester reaches a shell, and its file name is used for
  display only.
* Job files stay inside `<work>/jobs/<id>`; frame files are served only from
  `<work>/jobs/<id>/out`, to the job's requester.

### 9.9 The Render view (web UI)
A fourth mode button, **Render** (between Activity and Settings), shows when `env.blender`
is true, `state.renders` isn't empty or `render_enabled` is on.
* **New render** panel: the `.blend` file (*Choose file…*: the macOS shell's `pickFiles`
  bridge, else `POST /api/local/pick` mode `render-file`; in the macOS app a `.blend`
  dropped on the window while the Render view shows becomes the file, through
  `takeDroppedPaths`). The core inspects it (`/api/local/render/inspect`) and the panel
  shows the scene (name, engine, resolution, frames, image format) and the files that
  won't be packed. The frames (filled with the scene's range), the image format (the
  scene's, PNG, JPEG, OpenEXR or TIFF) and the output folder (*Change…*: the shell's
  `pickFolder` or mode `render-folder`; *Default* goes back to `<download dir>/<name>
  frames`) can be changed. **Computers** lists `/api/local/render/candidates` (fetched
  when the view opens and with *Refresh*): a tick box per computer, its Blender and GPU,
  and why it can't render when it can't (its box then can't be ticked). *Render* starts
  the job and keeps the choices for the next render of the window.
* **Renders**: one card per job of `state.renders`, newest first: the file, its state
  and reason, a progress bar of the frames saved, one row per lane (an LED in the lane's
  colour, its name, Blender and GPU, frames saved, the frame it renders and how far, or
  why it ended), the notes, and a frame grid: one LED dot per frame (frames are grouped
  when there are more than 480, a dot then lighting once all its frames are saved) lit in
  the colour of the lane that rendered it, amber while given to a lane, dark while
  waiting. *Cancel* while it runs; *Show in Finder* (Files on Linux) once the output
  folder exists. In a cancelled job, a lane that the cancel stopped (`failed` without a
  reason) shows its frames, not a failure.
* **From inside Blender**, below the renders: *Get the Blender add-on* saves it in the
  download folder (`/api/local/render/addon`), which shows it in Finder or Files, and says
  how to install it (drag it onto Blender's window, or *Edit › Preferences › Get
  Extensions › Install from Disk*).
* Settings gets a **Rendering** panel: the `render_enabled` switch ("Let my trusted
  devices render Blender files on this computer") and which Blender this computer has
  (`/api/local/render/check` without a device).
Names, reasons, notes and paths are shown with textContent only.

### 9.10 Blender add-on (blender/chimeralink_render)
A Blender extension for Blender 4.2 or later (`blender_manifest.toml`: id
`chimeralink_render`, MIT, permissions `network` and `files`). The Go package
`chimeralink/blender` embeds its files (named one by one: a pattern would leave out
`__init__.py` and could take in `__pycache__`) and zips them with the manifest at the
root of the zip, in name order, with a fixed time and mode 0644, so the zip comes out the
same every time. The app saves it with *Get the Blender add-on* (§9.9) and build.sh
writes it as `chimeralink-blender.zip` next to the other builds (§8.5). It is installed
by dragging the zip onto Blender's window, or with *Edit › Preferences › Get Extensions
› Install from Disk*.

It talks to ChimeraLink only through the `chimeralink` command, so Blender never sees the
app's token. The command is the one set in the add-on's preferences, else `chimeralink`
on the PATH, else `~/.local/bin/chimeralink`,
`/Applications/ChimeraLink.app/Contents/MacOS/chimeralink-core` or the same in
`~/Applications` (Blender started from the Dock or a desktop launcher often has a short
PATH). When the command fails, the add-on shows its own message (the last `chimeralink:
…` line it printed).
* A **ChimeraLink** panel in the Output properties lists the computers of `render --list
  --json`, fetched in a thread the first time the panel shows and with *Refresh*: a tick
  per computer that can render (all ticked at first; the ticks last until Blender
  quits), its Blender and GPU, or why it can't render. *Open ChimeraLink* runs
  `chimeralink` without arguments, which shows the window and starts the app when it
  isn't running.
* **Frames**: the scene's (`--frames <start>-<end>`, with `x<step>` for a step) or only
  the current frame. ChimeraLink renders frames from 0 up.
* *Render on My Computers* (also at the end of the Render menu) refuses a file that was
  never saved ("Save the file first."); asks before going on when simulations aren't
  baked into the file (rigid bodies, cloth, soft bodies, dynamic paint, particles and
  hair dynamics whose point cache isn't baked or is baked to disk, and fluid domains,
  whose cache is a folder of files), since each computer would simulate its own frames;
  saves the file when it has unsaved changes; then, in a thread, runs `chimeralink render
  --detach --json [--here] [--on <device ID>]… --frames … FILE` (`--here` for this
  computer; before the list was loaded it lists first and takes every computer that can
  render) and follows the job with `chimeralink render --watch JOB --json`.
* Below it the panel shows the job: the file, a progress bar with the state and the frames
  saved, one line per computer (its frames, the frame it renders and how far, or why it
  stopped), the notes, *Cancel* (`render --cancel JOB`) while it runs and *Show Frames*
  once the output folder exists. A new render takes the place of the one shown. Quitting
  Blender only stops following the job: the render goes on in ChimeraLink, whose window
  shows it.
* chimeralink_render/cli.py (running the command and reading its JSON) imports nothing
  from Blender: blender/tests/test_cli.py tests it with plain Python and a fake
  `chimeralink` script (`go test ./blender/` runs it when python3 is installed).
  blender/tests/test_addon.py installs the zip in Blender's background mode with an empty
  user folder (`BLENDER_USER_RESOURCES`) and drives the operators and the panel with the
  fake command; `go test ./blender/` runs it, after Blender's `extension validate`, when
  `CHIMERALINK_TEST_BLENDER` names Blender's program (`make test-blender BLENDER=…`).
