# Security policy

ChimeraLink accepts connections from other computers on your network and runs a small web
server on each computer it runs on, so security reports are very welcome.

## Reporting a vulnerability

**Please report vulnerabilities privately, never in a public issue, pull request or
discussion.**

Use GitHub's private vulnerability reporting: open this repository's **Security** tab and
click **Report a vulnerability**. Only the maintainer sees the report; it becomes a draft
security advisory where the problem and the fix can be discussed with you.

Please include:

- the ChimeraLink version (Settings → *About*, or `chimeralink version`) and the operating
  system of every computer involved;
- what an attacker needs (a device on the same network, another account on the same
  computer, a web page the user opens, …) and what they can do with it;
- steps or a proof of concept that reproduce it.

Leave out personal data you don't need to share, such as real IP addresses, device names,
user names or whole log files: placeholders are fine.

## What happens next

ChimeraLink is a small project, so answers are best effort. You'll get an
acknowledgement, updates while a fix is prepared, and credit in the published advisory
unless you prefer to stay anonymous. Please allow time for a fix to be released before you
disclose the problem yourself; unless we agree otherwise, that is 90 days from your report.

## Supported versions

Only the newest version gets security fixes, so keep ChimeraLink up to date on every
computer you use it on.

The Windows build is untested and not supported. Reports about it are still welcome, but
may take longer.

## Scope

In scope:

- the `chimeralink` program: the device-to-device protocol (mutual TLS, offers, uploads),
  discovery, the local API on `127.0.0.1` and the web interface it serves, the
  *Get ChimeraLink on another device* page, the command line;
- rendering Blender files on other computers (the render routes, the helper that starts
  Blender, `chimeralink render`) and the Blender add-on (`blender/`);
- the macOS menu bar app (`macos/`), the Finder Quick Action and the `chimeralink://` URL
  scheme;
- the Linux integration (systemd units, the desktop companion, the Files script) and the
  build and install scripts in `scripts/`.

Not in scope:

- attacks that need administrator or root rights, or the user's own account, on a computer
  that runs ChimeraLink (that account can already read ChimeraLink's settings, key and
  access token);
- files that someone you accepted a transfer from sends you and you then open (on macOS,
  ChimeraLink marks received files as downloaded so that Gatekeeper checks them, and
  files from devices you don't trust arrive without their executable bit);
- what a device you trusted sends you: trusting a device lets it deliver files without
  asking (see below);
- bugs in the operating system, the browser or a third-party component, unless ChimeraLink
  uses it in an unsafe way (please report those upstream, and tell us if ChimeraLink needs
  an update).

## How devices check each other

Every computer has its own key pair, created on first start; the private key never leaves
that computer, and its **device ID** is the SHA-256 of the public key. Transfers use
mutual TLS 1.3, and the sender checks that the receiver's key matches the device ID it
chose. On top of that:

- **A verification code for every request.** When a computer asks its user about a
  request, it and the sending computer first agree on a 6-digit code. The receiver
  commits to a secret random number before it sees the sender's, the sender then reveals
  its own, and the code is computed from both numbers and both device IDs. Neither
  computer can choose the code, and the sender learns it only once the request is on the
  receiver's screen. The receiver shows it in the request; the sender shows it while it
  waits (in the device's row, at the top of *Devices* and under *Activity*;
  `chimeralink send` prints it).
  - *What it protects against:* a device on the same network that pretends to be one of
    your computers (it can copy any name) or sits between two of them and relays the
    connection. Before you trust a device, the code is how you check that the other end
    is the computer you mean.
  - *How strong it is:* a device in the middle makes the two codes match only by chance,
    one in a million per attempt, and every attempt shows the receiving user a request
    (or makes a send fail in front of the sending user). Devices you haven't trusted can
    have at most 8 requests showing at a time, and a request that its sender takes back
    keeps its place until it would have timed out (3 minutes after it appeared), so
    attempts can't be repeated quickly. The sending computer keeps its code on screen
    only while the receiver could still answer (its 3 minutes to decide plus 30
    seconds), then takes the request back. While one code shows on the sending screen,
    a device in the middle can therefore try only as often on the receiving computer as
    its 8 places for untrusted requests allow in that time (each place stays taken for
    3 minutes, so about 16 tries), not as often as the whole 15-minute wait for an
    answer would allow.
  - *What it doesn't cover:* it only helps if someone compares the two screens, and only
    when the receiving computer asks its user. A computer that accepts a request at
    once, because it trusts the sender, shows no code, and neither does the sender; such
    transfers rely on the trusted device's key. So sending to a device you haven't
    trusted yourself can't be checked by the code: a device in the middle can accept at
    once, as if it trusted you. Check that device's fingerprint, then trust it.
- **Fingerprints for checks outside a transfer.** A device's fingerprint is the first 20
  characters of its device ID (80 bits), such as `48B3 DFFC 1A2B 3C4D 9E8F`. Making
  another key with the same fingerprint takes about 2^80 key generations, which is out
  of reach of key grinding. When you trust a device without a request (*Trust this
  device* in its menu, or `chimeralink trust`), compare the fingerprint shown in the menu
  or printed by the command with the one the device shows under *Settings → About* (or
  in `chimeralink status`). The full device ID is in the tooltip of *Device ID* in the
  device's menu and under *Settings → About*, and `chimeralink devices --json` lists the
  other devices' IDs.
- **Trusting a device lets it deliver files without asking.** With *Accept automatically
  from trusted devices* on (the default), everything a trusted device sends is saved at
  once, with no request and no code. Trust only computers you control, and remove a device
  under *Settings → Trusted devices* (or with `chimeralink untrust`) when you no longer
  do, for example when you give it away.
- **Received files from untrusted devices lose their executable bit.** On macOS and
  Linux a received file keeps the executable bit it had on the sender only when the
  sending device is trusted at the moment the transfer is accepted (automatically, or
  with *Always accept* ticked). From every other device ChimeraLink saves plain files
  (mode 0644), so nothing they send can be started by accident; the user can still make a
  file executable on purpose. On macOS every received file and folder is also marked as
  downloaded (quarantine), so Gatekeeper checks apps and scripts before they open, and
  gets ChimeraLink's own attribute `engineering.chimera.link.received`, which copies made
  with `cp`, `ditto` or Finder keep, so `install-macos.sh` can refuse copies of received
  files. Files are only ever written inside the download folder.

## Known limitations

These are documented trade-offs rather than vulnerabilities. A report that shows one of them
is worse than described here is still welcome.

- **Discovery is public on your network.** To be found, ChimeraLink announces its device
  ID and name, the kind of computer, platform, version, port, receive mode and IPv4
  addresses (those of VPN and virtual interfaces included) on the local network, without
  encryption. The messages are signed, so nobody else can change or fake a device's
  announcements, but anyone on the network can read them. Pick a device name you're happy
  for others on the network to see.
- **First contact relies on you comparing the code.** Nothing stops a user from accepting
  a request, or ticking *Always accept*, without comparing the verification code on both
  screens. Trust is tied to the device's key from then on, so a wrong trust decision lasts
  until the device is removed from the trusted devices.
- **Sending to a device you haven't trusted has no code to compare when it accepts at
  once.** A device that trusts the sender accepts without asking its user, so neither
  screen shows a code, and a device that only pretends to be the one you mean can do the
  same. Before you send something sensitive to a device you haven't trusted, compare the
  fingerprint in its menu with the one it shows under *Settings → About*, then trust it.
- **The *Get ChimeraLink on another device* page is plain HTTP**, served on your network
  only while you switch it on (30 minutes at most). Someone who can tamper with your
  network traffic could change a download and the SHA-256 printed on the page alike, so
  compare the downloaded file's SHA-256 with the value in the share dialog of the computer
  that shares it (or with `SHA256SUMS.txt` from the computer that built it).
- **Builds are not signed by a known developer.** The Mac app is ad-hoc signed and not
  notarized; the Linux and Windows programs are unsigned. `install-macos.sh` checks the
  zip against the `SHA256SUMS.txt` next to it and refuses an app, a zip or a
  `SHA256SUMS.txt` that macOS marks as having arrived through ChimeraLink, copies of one
  included, and copies that no longer say where they came from. It can only go by those
  marks, which some tools drop (`tar`, `rsync`), and it can't check itself: a planted
  `install-macos.sh` would run instead of yours. So compare the SHA-256 it prints with
  `SHA256SUMS.txt` on the Mac that built the zip. ChimeraLink and AirDrop both save into
  Downloads, so move older copies of the installer files out of Downloads before you
  AirDrop new ones, and move the files rather than copy them if you want them in another
  folder (*Your other Macs* in the [README](README.md#install-on-the-mac)).
- **macOS and Windows don't check which local account connects to the local API.** On Linux,
  ChimeraLink refuses connections from other user accounts. On macOS and Windows (and on
  Linux systems where that check doesn't work) it relies on the loopback-only address, the
  `Host`/`Origin` checks and the access token, which is stored readable only by you.
- **Linux notifications for incoming requests** name the sender and the items on
  `notify-send`'s command line while they are shown, where other accounts on the same
  computer can see them. Text notifications never include the text, on Linux or on the
  Mac: they only say how long it is.
- **A browser window reloaded while it shows *Reconnecting…*** loads whatever answers on
  ChimeraLink's local port at that moment. With the Linux background service, systemd keeps
  that port reserved for ChimeraLink.
- **Floods from untrusted devices** are bounded but not free: offers from devices you don't
  trust have their own small capacity and limits, so they can't block your trusted devices,
  yet a determined flood can still make ChimeraLink use noticeably more memory, and answer
  other untrusted devices *busy*, for a while. Because requests that their senders take
  back keep their places for up to 3 minutes, a device that keeps doing that can make
  ChimeraLink answer other untrusted devices *busy* for that long, and declining doesn't
  clear those places; trusted devices are not affected.

The details are in [docs/SPEC.md](docs/SPEC.md) (§2.3 for offer limits and received files,
§2.5 for the verification code, §4 for the local API, §4.4 for the download page, §7 for
the security checklist).
