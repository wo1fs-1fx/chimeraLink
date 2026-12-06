# chimeraLink

<p align="center">
  <img src="docs/images/icon.png" width="160" alt="ChimeraLink icon">
</p>

<p align="center"><strong>AirDrop-style sharing between Macs and Linux computers, over your own network.</strong></p>

ChimeraLink is part of the Chimera family of apps,
[Chimera](https://chimera.engineering).

![The Devices page of the ChimeraLink window: the lit receive switch while files are being sent and received, this computer's name, address and download folder, and the Nearby list of other computers](docs/images/devices.png)

<sub>The screenshots show ChimeraLink's built-in demo with sample data.</sub>

ChimeraLink sends files, whole folders, text, links and the clipboard between Macs and Linux
computers on the same Wi-Fi or wired network. Transfers are encrypted end to end, nothing
goes through the cloud, and there is no account to create.

- **Devices find each other.** Computers running ChimeraLink on the same network appear in
  each other's *Nearby* list within a couple of seconds. If the network gets in the way, add
  a computer by its IP address or host name.
- **Send anything.** Files, whole folders (their structure is kept), text, links and the
  clipboard. Drag files onto a device, use the right-click menu in Finder or Files, or the
  command line.
- **Accept or decline, like AirDrop.** The receiver sees who is sending what, with a 6-digit
  verification code that the sending computer shows too, new for every request. Trust a
  device once, and from then on its transfers come straight in.
- **Nothing half-finished.** Files appear in your Downloads folder (or one you pick) only
  once everything has arrived, and nothing is overwritten.
- **Receives unattended on Linux.** A background service keeps receiving with nobody logged
  in, on a home server, a desktop that stays on or a laptop with its lid closed. The
  `chimeralink` command checks on it, sends, accepts and changes settings, also over SSH.
- **Progress you can see.** Progress bars, speed and time left, cancel from either side,
  then *Show in Finder* (or *Files*) or *Open*.
- **Private by design.** Mutual TLS 1.3 between devices, keys that never leave the
  computer, no cloud, no account, no tracking.

ChimeraLink runs on computers (macOS and Linux), not on iPhone or iPad; between Apple
devices, AirDrop is still the best tool. The Windows code is untested: see
[Other platforms](#other-platforms).

## Contents

- [Download](#download)
- [Install on the Mac](#install-on-the-mac)
- [Install on Linux](#install-on-linux)
- [Using ChimeraLink](#using-chimeralink)
- [Headless use over SSH](#headless-use-over-ssh)
- [Rendering Blender files on your other computers](#rendering-blender-files-on-your-other-computers)
- [Command-line reference](#command-line-reference)
- [How it works](#how-it-works)
- [Security model](#security-model)
- [Ports](#ports)
- [Troubleshooting](#troubleshooting)
- [Uninstalling](#uninstalling)
- [Building and project layout](#building-and-project-layout)
- [Other platforms](#other-platforms)
- [Reporting problems](#reporting-problems)
- [Third-party software](#third-party-software)
- [License](#license)

## Download

Ready-made builds are on the [Releases page](https://github.com/wo1fs-1fx/chimeraLink/releases),
from version 1.0.0 on. Each release has these files:

| File | What it is |
|---|---|
| `ChimeraLink-macOS.zip` | The Mac app, for Apple silicon and Intel |
| `install-macos.sh` | Installs the Mac app (see [Install on the Mac](#install-on-the-mac)) |
| `chimeralink-linux-x64` | The Linux program for x86-64 (Intel and AMD) |
| `chimeralink-linux-arm64` | The Linux program for ARM64, such as a Raspberry Pi with a 64-bit OS |
| `install-linux.sh` | An optional install script for Linux |
| `chimeralink-blender.zip` | The Blender add-on (see [From Blender](#from-blender)); from version 1.1.0 on |
| `SHA256SUMS.txt` | The SHA-256 checksums of the files above |
| `LICENSE`, `THIRD_PARTY_NOTICES.md` | ChimeraLink's license (MIT) and the licenses of the third-party software in the builds |

A Mac needs `ChimeraLink-macOS.zip`, `install-macos.sh` and `SHA256SUMS.txt`. A Linux
computer needs the program for its CPU and `SHA256SUMS.txt`.

**The builds aren't signed by a known developer.** The Mac app is only ad-hoc signed (no
Apple Developer ID signature, not notarized), and the Linux programs and the untested Windows
build aren't signed at all, so macOS and Windows treat ChimeraLink as software from an
unidentified developer. What you can check is that a download is exactly the file the
release lists: `install-macos.sh` checks the Mac app's zip against `SHA256SUMS.txt`, and
`sha256sum -c SHA256SUMS.txt --ignore-missing` checks the files you downloaded on Linux
(`shasum -a 256 -c SHA256SUMS.txt --ignore-missing` on a Mac). The checksums come from the
same release as the files, so they show that a download is complete and unchanged, not who
made it.

You can also build ChimeraLink from this repository: on a Mac, see
[Build it yourself](#build-it-yourself); on Linux, `./scripts/build.sh --no-mac` builds the
Linux programs (see [Building and project layout](#building-and-project-layout)).

### What you need

| Computer | Requirements |
|---|---|
| Mac | macOS 13 Ventura or later, Apple silicon or Intel. |
| Linux | 64-bit Linux on x86-64 or ARM64. Made for and tested on Ubuntu 26.04 LTS with GNOME on Wayland. Nice to have: systemd with `loginctl enable-linger` (receiving with nobody logged in), Ubuntu's AppIndicator extension (tray icon; on by default), Google Chrome or Chromium (the ChimeraLink window), `wl-clipboard` (clipboard), `notify-send` from `libnotify-bin` (notifications), `zenity` (the file picker in the tray menu). |
| Building | Go 1.27.4 or newer; for the Mac app also a Mac with the Xcode Command Line Tools. |

All computers must be on the same local network: the same router, Wi-Fi or Ethernet.

## Install on the Mac

On a Mac, ChimeraLink is a menu bar app with a window. It isn't on the App Store: install a
release, or build it yourself.

### Install a release

1. **Download** `ChimeraLink-macOS.zip`, `install-macos.sh` and `SHA256SUMS.txt` from the
   [Releases page](https://github.com/wo1fs-1fx/chimeraLink/releases) into the same folder,
   such as Downloads. Move any older copies of these three files out of that folder first.
   A browser saves a download under another name when the name is taken (such as
   `install-macos (1).sh`), but the script only uses the exact names. ChimeraLink also
   saves what other computers send you in Downloads, so a file there with one of these
   names may not be yours.

   **In Safari,** turn off **Open "safe" files after downloading** (*Safari → Settings →
   General*) before you download, or use another browser. With it on, Safari unpacks the
   zip into `ChimeraLink.app` by itself, and `install-macos.sh` checks only a zip against
   `SHA256SUMS.txt`: with no zip next to it, it falls back to the `ChimeraLink.app` there
   and installs that without a checksum check. If Safari already unpacked it, move that
   `ChimeraLink.app` to the Trash and download the zip again.
2. **Install.** In Terminal (*Applications → Utilities*):
   ```sh
   bash ~/Downloads/install-macos.sh
   ```
   (For another folder, `cd` into it and run `bash install-macos.sh`.) The script checks
   the zip against `SHA256SUMS.txt`, prints its SHA-256 (`Unpacking … (SHA-256 …)`), quits
   a running ChimeraLink, copies ChimeraLink into Applications (or `~/Applications` if you
   can't write to Applications), clears the download quarantine of the installed copy and
   opens it. Add `--cli` (`bash ~/Downloads/install-macos.sh --cli`) to also get the
   `chimeralink` command in Terminal (a link in `~/.local/bin`).
3. **Allow local network access.** When macOS asks whether ChimeraLink may find devices on
   your local network, click **Allow**. Missed it? *System Settings → Privacy & Security →
   Local Network* → turn on **ChimeraLink**. If the macOS firewall is on and asks about
   incoming connections, click **Allow** too.
4. **Welcome screen.** Give this Mac a name (other computers see it under that name), and
   choose whether ChimeraLink starts when you log in and whether to add **Send with
   ChimeraLink** to Finder.

<p align="center">
  <img src="docs/images/welcome.png" width="588" alt="The welcome screen on first start: a name for this device, a switch to start ChimeraLink at login, and a switch to add Send with ChimeraLink to the right-click menu">
</p>

ChimeraLink now lives in the menu bar; *Open ChimeraLink* there shows its window.

**The Finder Quick Action (optional).** If you skipped it on the welcome screen: ChimeraLink
→ *Settings → Right-click menu →* **Add to right-click menu**. Then right-click files in
Finder → *Quick Actions* → **Send with ChimeraLink** and click the device to send to.

**Updating.** Download the new release's three files the same way (move the old ones out of
Downloads first) and run `bash ~/Downloads/install-macos.sh` again. It quits ChimeraLink,
replaces it and opens the new version; settings, trusted devices and received files are
kept. macOS may ask again for the Local Network permission after an update.

**Without the script.** Check the zip first, in Terminal:

```sh
cd ~/Downloads
shasum -a 256 -c SHA256SUMS.txt --ignore-missing    # must say: ChimeraLink-macOS.zip: OK
```

Then double-click the zip to unpack it, drag ChimeraLink into Applications and open it.
Because the app isn't notarized, macOS won't open it the first time: go to *System Settings
→ Privacy & Security* and click **Open Anyway**.

### Build it yourself

You need the Xcode Command Line Tools and Go 1.27.4 or newer. The build takes a few minutes.

1. **Install the tools** (one time). In Terminal:
   ```sh
   xcode-select --install        # Xcode Command Line Tools
   brew install go               # or download Go 1.27.4+ from https://go.dev/dl/
   ```
2. **Get the source:** `git clone https://github.com/wo1fs-1fx/chimeraLink.git`, or
   **Code → Download ZIP** on GitHub.
3. **Build** (in Terminal, inside that folder):
   ```sh
   ./scripts/build.sh
   ```
   It runs the tests, then builds the Mac app and the two Linux programs into `dist/`. The
   first build may download the Go modules ChimeraLink uses, so be online. `--skip-tests`
   makes it quicker.
4. **Install:**
   ```sh
   ./dist/install-macos.sh
   ```
   This installs the `ChimeraLink-macOS.zip` next to it after checking it against
   `dist/SHA256SUMS.txt`, as described above (`--cli` adds the `chimeralink` command). Then
   allow local network access and fill in the welcome screen (steps 3 and 4 above).

To update, build again with `./scripts/build.sh` and run `./dist/install-macos.sh`.

### Your other Macs

On each Mac, you can download and install a release as above. To install a build you made on
one Mac on another one, copy `ChimeraLink-macOS.zip`, `SHA256SUMS.txt` and
`install-macos.sh` from `dist/` with AirDrop or a USB drive, not through ChimeraLink: the
script won't use a zip or `SHA256SUMS.txt` that arrived through ChimeraLink, because anyone
who can send files to that Mac could have sent them, a zip and a `SHA256SUMS.txt` that match
each other included. AirDrop saves the files in Downloads and renames a file whose name is
already taken (`install-macos 2.sh`), and ChimeraLink saves received files there too, so
first move any older copies of these three files out of Downloads on that Mac. Then run
`bash ~/Downloads/install-macos.sh` there.

To use another folder instead, *move* the three files into it (drag them in Finder, or use
`mv`) and run `bash install-macos.sh` there; don't copy them with `cp` or `ditto`: a copy no
longer says where the file came from, so the script refuses it. The script prints the zip's
SHA-256 (`Unpacking … (SHA-256 …)`): compare that value with `SHA256SUMS.txt` on the Mac
that built it, because the script's own checks can only go by the marks macOS keeps on
files.

### What install-macos.sh checks

The Mac app is signed *ad hoc*, so Gatekeeper doesn't know it. `install-macos.sh` therefore
removes the download quarantine flag from the copy it installs (never from the files it
installs from). Only use it with a release from this repository or a build you made
yourself (or got from someone you trust).

- **What it installs:** the first of `ChimeraLink-macOS.zip` next to the script, the
  repository's `dist/ChimeraLink.app`, and a `ChimeraLink.app` next to the script. With
  `--app PATH` it installs that app or zip instead.
- **The checksum:** a zip is checked against the `SHA256SUMS.txt` next to it; a zip that
  isn't listed there, or doesn't match, stops the install. Without a `SHA256SUMS.txt` next
  to it, the zip is installed unchecked. The script prints the zip's SHA-256 either way. An
  app is installed without a checksum check.
- **What it refuses:** a `ChimeraLink.app`, zip or `SHA256SUMS.txt` that macOS marks as
  having arrived through ChimeraLink (anyone who can send files to your Mac could have sent
  it), copies of one included, and a copy that no longer says where it came from (`cp`,
  `ditto` and `unzip` make such copies). Files downloaded with a browser, AirDropped or
  copied from a USB drive, and files moved in Finder or with `mv`, are fine. When it refuses
  a file you trust, its message shows the `xattr` commands that remove the marks.
- **Its limits:** it can only go by the marks macOS keeps on files, which some tools drop
  (`tar`, `rsync`), and it can't check itself: a planted `install-macos.sh` would run
  instead of yours. That's why you move older copies out of the folder before you download
  (step 1 of [Install a release](#install-a-release)). `SHA256SUMS.txt` lists
  `install-macos.sh` too, so `shasum -a 256 -c SHA256SUMS.txt --ignore-missing` in that
  folder checks the script as well as the zip, but only if that `SHA256SUMS.txt` is the one
  you just downloaded: whoever can plant a script there can plant a matching
  `SHA256SUMS.txt` with it. When the files came from another Mac, also compare the SHA-256
  the script prints with `SHA256SUMS.txt` on the Mac that built the zip.

Its other options: `--dest DIR` installs into another folder, `--no-open` doesn't open
ChimeraLink afterwards, and `--help` explains them all. If you have an Apple Developer ID,
`scripts/build-macos-app.sh` (the step of `build.sh` that assembles the app) can sign with it
instead: see `--sign` in its `--help`. Notarizing is up to you.

## Install on Linux

On Linux, ChimeraLink is one program file that installs itself for your user, without
sudo. It sets up a background service that receives files even when nobody is logged in,
and when you log in to the desktop you also get a tray icon, notifications and the
ChimeraLink window. On a computer without a desktop, such as a server, the background
service is all you need: see [Headless use over SSH](#headless-use-over-ssh).

### Get the program

You need one file: `chimeralink-linux-x64` on an x86-64 (Intel or AMD) computer, or
`chimeralink-linux-arm64` on ARM64 (`uname -m` prints `x86_64` or `aarch64`). The examples
here use `chimeralink-linux-x64`.

**From the Releases page.** Download the program and `SHA256SUMS.txt` from the
[Releases page](https://github.com/wo1fs-1fx/chimeraLink/releases); move any older copies
out of Downloads first, or the browser saves the new ones under other names. Then check the
download in the folder you saved it to:

```sh
cd ~/Downloads
sha256sum -c SHA256SUMS.txt --ignore-missing    # must say: chimeralink-linux-x64: OK
```

**From a computer that runs ChimeraLink.** ChimeraLink can offer its installers on your
network: a Mac offers the Linux programs that the Mac app carries, a Linux computer its own
program.

1. On that computer, open ChimeraLink → **Settings** → *Get ChimeraLink on another device* →
   **Share installers…** and switch on **Share installers on this network**.
2. ChimeraLink shows an address like `http://203.0.113.23:47476/`. On the Linux computer,
   open it in Firefox or Chrome and download **Linux (x86-64)** (or **Linux (ARM64, e.g.
   Raspberry Pi)**). If the browser warns that the download isn't secure, keep it: the page
   is plain HTTP on your own network.
3. Check the download: in the folder you saved it to, run `sha256sum chimeralink-linux-x64`
   and compare the result with the **SHA-256** that the sharing computer's dialog shows for
   that build. The page shows the value too, with the command for each system, but it comes
   over the same network as the file: the value in the sharing computer's own window is the
   one to trust. A Mac's page also links ChimeraLink's license and the third-party notices.
4. Switch sharing off again; it also turns itself off after 30 minutes.

**With `scp` or a USB stick.** From a computer that has the file (for example in `dist/`
after a build), copy it with `scp chimeralink-linux-x64 you@linux-pc.local:`, with your user
name and the Linux computer's host name. That needs an SSH server on the Linux computer
(`sudo apt install openssh-server`); with an SSH key, `ssh-copy-id you@linux-pc.local`, run
once, saves typing the password. From a USB stick, copy the file into your home folder
first: programs can't run straight from most USB sticks.

### Run the installer

In a terminal on the Linux computer (or over SSH), in the folder with the file
(`cd ~/Downloads` after a browser download):

```sh
chmod +x chimeralink-linux-x64 && ./chimeralink-linux-x64 install
```

No sudo needed; everything goes into your home folder. It sets up:

- **The program** at `~/.local/bin/chimeralink`, so the `chimeralink` command works in new
  terminals (Ubuntu adds `~/.local/bin` to your PATH when you next log in).
- **A background service** (`~/.config/systemd/user/chimeralink.service`, running
  `chimeralink serve --headless`) that starts at boot and **receives files even when nobody
  is logged in**, as long as lingering is on for your user (the installer turns it on, or
  tells you to run `sudo loginctl enable-linger $USER`).
- **A tray companion** that starts when you log in to the desktop: the ChimeraLink icon in
  the top bar, notifications with **Accept**/**Decline** buttons, and received text copied
  to your clipboard. It talks to the background service; *Quit ChimeraLink* in the tray
  menu quits only the companion, and the service keeps receiving.
- **ChimeraLink in the app grid.** It opens the ChimeraLink window as an app window of
  Google Chrome or Chromium (no tabs or address bar; Microsoft Edge and Brave work too);
  without one of them it opens as a tab of your default browser.
- **"Send with ChimeraLink" in the file manager:** in Files, right-click files or folders →
  *Scripts* → **Send with ChimeraLink**, then click the device. Dolphin gets the same entry,
  and so do Nemo and Caja if you use them.

It also tells you which optional helpers are missing (`wl-clipboard`, `libnotify-bin`,
Chrome or Chromium, `zenity`) and how to install them.

Options: `--no-service` skips the background service (ChimeraLink then receives only while
you are logged in and it runs), and `--no-autostart` doesn't start the tray companion at
login (it also removes a login item an earlier install left, and turns *Open ChimeraLink
when I log in* off). When you update, `install` keeps your choice: if you turned that
setting off, it stays off (it says so); `--autostart` turns it back on.

The computer appears on the others under its computer name (for example *linux-pc*). To
change that, click the pencil next to its name under *This device* at the top of the
ChimeraLink window (or use *Settings → This device*), or run
`chimeralink config set device_name "Home server"`.

A laptop that should keep receiving with its lid closed must not suspend when the lid
closes: see
[A Linux computer sleeps or drops off the network](docs/TROUBLESHOOTING.md#a-linux-computer-sleeps-or-drops-off-the-network).

**Prefer a script?** `install-linux.sh` does the same with a few extras: put it next to the
`chimeralink-linux-*` files (a USB stick is fine) and run `sh install-linux.sh`. It picks the
right program for the CPU, copies it off a USB stick first if needed, runs
`chimeralink install` (with `--no-service`, `--no-autostart` or `--autostart` if you give
them), checks that the service runs, and prints firewall and PATH hints.

**Firewall.** Ubuntu's firewall (`ufw`) is installed but off by default, so there's usually
nothing to do. If you've turned it on: `sudo ufw allow 47474/tcp && sudo ufw allow 47474/udp`.
With firewalld:
`sudo firewall-cmd --permanent --add-port=47474/tcp --add-port=47474/udp && sudo firewall-cmd --reload`.

**Updating.** Get the new program file the same way and run
`chmod +x chimeralink-linux-x64 && ./chimeralink-linux-x64 install` again. It replaces the
installed copy and restarts the service; settings, trusted devices and received files are
kept. From another computer in one go:
`scp chimeralink-linux-x64 you@linux-pc.local: && ssh you@linux-pc.local 'chmod +x chimeralink-linux-x64 && ./chimeralink-linux-x64 install'`.

## Using ChimeraLink

The ChimeraLink window has three views, switched at the top: **Devices** (what this computer
is doing, who can send to it, and the *Nearby* list of other computers), **Activity**
(requests waiting for your answer, transfers running and finished; its button counts the
requests waiting and the transfers running) and **Settings**. On a Mac, *Open ChimeraLink* in
the menu bar opens it; on Linux, the tray icon, the app grid or the `chimeralink` command.
Its look is dark only, like the other Chimera apps, and so are the Mac app's menus and
dialogs; it doesn't follow the system's light mode. The round ChimeraLink mark at the top of
*Devices* is a switch: press it to stop receiving (transfers already running still finish),
and again to receive as before.

![The Activity page: a request waiting for an answer, transfers in progress with their speed and time left, and finished transfers with Show in Files, Open, Open link and Copy](docs/images/activity.png)

### Sending from a Mac

- **Drag** files or folders onto a device in the ChimeraLink window (or anywhere on the
  window, then click the device).
- **Choose files…** or **Choose folder…** at the top of *Devices*, then click the device.
- **Click a device** (or its **Send…** button) for its menu: *Send Files…*, *Send Folder…*,
  *Send Text…*, *Send Clipboard*, and *Trust this device*. It also shows the device's
  address, ID (hold the pointer over it for the full device ID), fingerprint and version.
- **Finder:** right-click → *Quick Actions* → **Send with ChimeraLink**, then click the
  device.
- **Dock:** drop files on ChimeraLink's Dock icon (it's in the Dock while the window is
  open), then click the device.
- **Menu bar** icon → **Send Files…**

### Sending from Linux

- **Tray icon** → **Send Files…** picks files (with `zenity` or `kdialog` installed;
  otherwise it opens the window), then click the device in the ChimeraLink window.
- **Files (Nautilus):** right-click → *Scripts* → **Send with ChimeraLink**, then click the
  device.
- **The window** works exactly as on a Mac: drag files onto a device, or click it.
- **Command line:** `chimeralink send --to "MacBook Pro" ~/backup.tar.gz` (see
  [Headless use over SSH](#headless-use-over-ssh)).

### While the other computer decides

The device's row says *Waiting* with the request's verification code (`Waiting · 482 913`);
so do the top of *Devices* (with several sends waiting, it points you to *Activity*) and the
transfer's entry under *Activity*, and `chimeralink send` prints it. Check that the other
screen shows the same code. If nobody answers there, the send ends after 3 minutes with "No
response from …". A computer that trusts you accepts at once and shows no code; for one you
haven't trusted yourself, see [Trusted devices](#trusted-devices) for how to check it. While a
transfer runs you see a progress bar in the device's row and at the top of *Devices*, and the
speed and time left under *Activity*. Either side can cancel.

### Receiving

When someone sends you something, ChimeraLink shows who is sending, what (names and sizes)
and the **verification code** of this request, with **Accept** and **Decline**, plus a
switch **Always accept from …** that trusts the sender. Requests wait under *Activity* too.

<p align="center">
  <img src="docs/images/request.png" width="508" alt="An incoming request from MacBook Air: the file it wants to send and its size, the verification code, a switch to always accept from MacBook Air, and the Decline and Accept buttons">
</p>

- **On a Mac** the request appears in the ChimeraLink window and as a notification with
  Accept/Decline buttons. While requests wait, the menu bar icon shows how many (so does the
  Dock icon while the window is open).
- **On Linux, logged in to the desktop:** a notification with **Accept**/**Decline**
  buttons; click the notification itself to open the window (that's where *Always accept*
  is).
- **On Linux, with nobody logged in:** trusted devices are accepted automatically. Other
  requests wait (up to 3 minutes) for `chimeralink accept` over SSH; the service log shows
  the exact command (see [Headless use over SSH](#headless-use-over-ssh)).

In Settings you choose whether ChimeraLink comes to the front when a request arrives and
whether it shows notifications.

### Trusted devices

Trusting your own computers is what makes ChimeraLink feel like AirDrop: tick
**Always accept from …** once, or choose *Trust this device* in a device's menu (or run
`chimeralink trust "MacBook Pro"`), and their transfers arrive without a prompt. That also
means a trusted device can deliver files without asking you, so trust only computers you
control. Manage the list under **Settings → Trusted devices**; `chimeralink untrust` removes
one. Prefer to confirm even trusted devices? Turn off **Accept automatically from trusted
devices** in Settings.

Before you accept from a new device, and especially before you tick *Always accept*, check
that the sending computer shows **the same verification code** as the request (in the
device's row, at the top of *Devices* or under *Activity*; `chimeralink send` prints it).
Every request gets a new code. If they differ, decline: something is pretending to be the
other computer, or sits in between.

When you trust a device from its menu or with `chimeralink trust`, there's no request and no
code. Compare its **fingerprint** instead: the device's menu (and the command) shows it, and
the device itself shows the same one under **Settings → About**. (Holding the pointer over
*Device ID* in either place shows the full device ID.)

The code appears only when the receiving computer asks its user. A computer that trusts the
sender accepts at once, and then neither screen shows a code. So when you send to a device
you haven't trusted yourself, the code can't tell you whether it's the computer you mean:
compare its fingerprint first, then trust it.

### Text, links and the clipboard

Send a piece of text or a link with *Send Text…*, or whatever is on your clipboard with
*Send Clipboard* (command line: `--text "…"`, `--text -` for standard input, or
`--clipboard`). Up to 1 MB of text. The receiver shows it with **Copy** and, for links,
**Open link**, and copies it to the clipboard (setting *Copy received text to the
clipboard*, on by default). On Linux that needs a desktop login and `wl-clipboard`; with
nobody logged in, the text waits under *Activity* in the ChimeraLink window. The text itself
never goes into a log or a notification: the service log only says
`Text from <device> (<N> characters)`, and notifications only say how long it is, so
passwords and codes you send yourself don't end up in the journal or in the list of
notifications.

### Where received files go

- Into your **Downloads** folder. Choose another one in **Settings → Save received files
  to**, or with `chimeralink config set download_dir ~/Incoming`.
- Folders arrive with their structure intact; a name that already exists gets `(1)`, `(2)` …
- When it's done: **Show in Finder** (**Show in Files** on Linux) or **Open**.
- On a Mac, received files are marked as downloaded, like AirDrop does, so macOS checks an
  app or script from another computer before it opens it. ChimeraLink also gives them an
  attribute of its own, `engineering.chimera.link.received`, which stays on copies; only
  `install-macos.sh` looks at it.
- Programs and scripts keep their executable bit only when the sending device is trusted at
  the moment the transfer is accepted (also when you tick *Always accept* as you accept it).
  From any other device they arrive as plain files; if you trust one, make it executable
  yourself (`chmod +x <file>`).
- On Linux, apps ChimeraLink opens for you (**Open**, **Open link**) keep running when the
  ChimeraLink service restarts or updates.

### Who can send to you

Choose at the top of *Devices* (**Everyone** / **Trusted only** / **Off**; the round mark
next to it switches receiving off and back on), in **Settings → Receiving**, under
**Receive From** in the menu bar or tray menu, or with
`chimeralink config set receive_mode …`:

| Mode | `receive_mode` | What happens |
|---|---|---|
| **Everyone nearby** | `everyone` | Unknown devices need your OK; trusted devices are accepted automatically. (Default.) |
| **Trusted devices only** | `trusted` | Only trusted devices can send; everyone else is turned away without a prompt. |
| **Off** (*No One* in the menus) | `off` | Every transfer is declined. |

### Settings

*Settings* has these sections: **This device** (the name other computers see),
**Receiving** (who can send to this device, where received files go, and switches for
accepting trusted devices automatically, copying received text to the clipboard, showing
ChimeraLink when someone wants to send something, and notifications), **General** (*Open
ChimeraLink when I log in*), **Trusted devices**, **Devices added by address**,
**Right-click menu**, **Get ChimeraLink on another device**, **Diagnostics** and **About**
(version, device ID, fingerprint and settings folder).

![The top of the Settings page: the device name, who can send to this device and where received files go, next to Trusted devices, Devices added by address and Right-click menu](docs/images/settings.png)

## Headless use over SSH

A Linux computer doesn't need a screen or a login to use ChimeraLink: the background
service does the receiving, and the `chimeralink` command talks to it.

```sh
ssh you@linux-pc.local

chimeralink status                         # running? device name, fingerprint, receive mode, download folder, transfers
chimeralink devices                        # who's nearby (--wait 5s looks longer, --json for scripts)

chimeralink send --to "MacBook Pro" ~/reports/summary.pdf      # progress, exit code 0 on success
chimeralink send --to "MacBook Pro" ~/projects/website         # a whole folder
chimeralink send --to "MacBook Pro" --text "backup finished"

journalctl --user -u chimeralink -f        # watch requests arrive, with the exact accept command
chimeralink accept 3f2a                    # accept a waiting request (start of its ID is enough)
chimeralink accept 3f2a --trust            # ...and always accept from that device
chimeralink decline 3f2a
chimeralink trust "MacBook Pro"            # accept from that Mac without asking, from now on

chimeralink config                         # show all settings
chimeralink config get download_dir
chimeralink config set download_dir ~/Incoming
chimeralink config set receive_mode trusted

systemctl --user status chimeralink        # the service itself
systemctl --user restart chimeralink
```

`--to` takes a device's name as `chimeralink devices` shows it (or the beginning of it, if
that's unique), the start of its device ID, or an IP address or host name (optionally with
`:port`). `chimeralink trust` needs the device to be online.

A trusted device's ID, its name and the name it uses now are reserved: `--to "MacBook Pro"`
or `--to 4F2A-9C1B` only ever sends to the device you trusted. If it's offline the command
fails and says so, even when another device calls itself that or has an ID that begins the
same way (it shows that device's ID in case you really mean it). An ID (4 or more hex digits,
like the short ID) always means the device with that ID, never one that is merely called
that. When `--to` picks a device you haven't trusted by its name, it prints a note: if that
device asks to accept, check that both screens show the same verification code (a device
that accepts at once shows none: compare its fingerprint instead). While the other device
decides, `chimeralink send` shows that request's code:
`Waiting for MacBook Pro to accept summary.pdf... (verification code 482 913)`.
`chimeralink trust` and `untrust` find devices the same way, and `chimeralink trust` prints
the device's fingerprint, to compare with what that device shows under *Settings → About*.

Over SSH there's no desktop to show the ChimeraLink window on, so `chimeralink send PATH`
without `--to` tells you to use `chimeralink send --to DEVICE PATH` instead.

`chimeralink config` works whether or not ChimeraLink is running: with the service running
it changes the setting live, otherwise it edits the settings file. The keys are
`device_name`, `download_dir`, `receive_mode` (`everyone`, `trusted` or `off`),
`auto_accept_trusted`, `copy_text_to_clipboard`, `open_window_on_request`,
`notifications` and `render_enabled` (the last five `true` or `false`; `on`/`off` and
`yes`/`no` work too), and `blender_path` (see
[Rendering Blender files on your other computers](#rendering-blender-files-on-your-other-computers)).
`download_dir` is a folder path (a relative path counts from the current folder; `~/Incoming`
works too) and is created if needed.

A good setup for a computer that runs unattended: trust the computers you send from once
with `chimeralink trust`, then either leave receiving on *Everyone nearby* (requests from
others simply time out when nobody answers) or switch to `trusted`.

Note that `chimeralink quit` stops the background service too (and `chimeralink.socket`, the
systemd socket that holds ChimeraLink's window port while it restarts), but only for a
while: both start again with `systemctl --user start chimeralink`, at the next reboot, or
when the tray icon finds ChimeraLink stopped, which it does when you log in to the desktop
(with *Open ChimeraLink when I log in* on), open ChimeraLink or click the tray's **Open
ChimeraLink**. Disabling the units with `systemctl --user disable` doesn't stop the tray icon
from starting the service either. To stop receiving, set `receive_mode` to `off`; to remove
the service and the login item, run `chimeralink uninstall`.
`systemctl --user stop chimeralink` alone stops only the program: the next connection to its
window port starts it again.

## Rendering Blender files on your other computers

*Experimental.* ChimeraLink can render the frames of a [Blender](https://www.blender.org)
animation on your other computers, for example a Linux PC with a fast graphics card, and on
this one at the same time, and bring the pictures back while it renders. Unlike a render
farm such as Flamenco, it needs no shared drive and nothing to set up beyond ChimeraLink:
it sends the file itself, over the same encrypted connection as transfers.

**On each computer that renders for the others:**

1. Install Blender. ChimeraLink finds it in the usual places: `/Applications` and
   `~/Applications` on a Mac; on Linux `blender` on your `PATH`, `/usr/bin`, `/snap/bin`,
   `~/.local/bin`, and Blender's own download unpacked in `/opt`, your home folder,
   `~/Applications`, `~/.local/opt` or `~/Downloads` (a folder whose name starts with
   `blender`). Elsewhere, tell it with `chimeralink config set blender_path /path/to/blender`.
2. Turn rendering on: the *Rendering* switch in the window's Settings, or
   `chimeralink config set render_enabled on`. It's off until you do.
3. Trust the computer you'll render from (`chimeralink trust "Studio Mac"`).

**On the computer with the .blend file**, trust those computers too. This computer can
render along with them without turning anything on: the switch is only for renders that
other computers ask for.

### From the window

The **Render** view shows once ChimeraLink finds Blender on this computer (or rendering is
on). Choose the .blend file (on a Mac you can also drop it on the window), check the frames,
the image format and the folder for the frames, tick the computers to use and click
**Render**. Each computer in the list says which Blender and graphics card it renders with,
or why it can't. A render shows every computer's part and a dot per frame, lit in the
colour of the computer that rendered it.

![The Render view: a new render with its Blender file, frames, image format, folder and the computers to use, one of which doesn't render for others; next to it a render going on this Mac and a Linux PC, a dot per frame lit in the colour of the computer that rendered it, and a finished render](docs/images/render.png)

### From Blender

The ChimeraLink add-on (Blender 4.2 or later) puts the same controls in Blender:

1. In ChimeraLink's Render view, click **Get the Blender add-on**. It saves
   `chimeralink-blender.zip` in your download folder (it's also with the release files).
2. Drag the zip onto Blender's window, or in Blender choose *Edit › Preferences › Get
   Extensions*, then *Install from Disk* in the menu at the top right.
3. In *Properties › Output*, the **ChimeraLink** panel lists your computers. Tick the ones
   to use, choose the scene's frames or only the current one, and click **Render on My
   Computers** (also at the end of the *Render* menu).

The add-on saves the file first when it has unsaved changes, and asks before rendering
simulations that aren't baked. The panel follows the render, with *Cancel* and *Show
Frames*; quitting Blender doesn't stop it, it goes on in ChimeraLink. ChimeraLink has to be
running. The add-on works through the `chimeralink` command; if it can't find it, set the
path in the add-on's preferences (on a Mac:
`/Applications/ChimeraLink.app/Contents/MacOS/chimeralink-core`).

### From the command line

```sh
chimeralink render --list                           # the computers a render can use
chimeralink render --check --on "Linux PC"          # which Blender and GPU it renders with
chimeralink render --on "Linux PC" ~/shots/orbit.blend
chimeralink render --on "Linux PC" --on "Office iMac" --here ~/shots/orbit.blend
chimeralink render --on "Linux PC" --frames 1-120 --format exr ~/shots/orbit.blend
```

```text
Preparing orbit.blend with Blender 5.2.2...
Sending orbit.blend (184.3 MB) to Linux PC...
Rendering frames 1-240 on Studio Mac (this computer) and Linux PC
  Studio Mac (this computer) renders with Blender 5.2.2, Apple M3 Max (GPU - 30 cores) with Metal
  Linux PC renders with Blender 5.2.5, NVIDIA GeForce RTX 4080 with OptiX
37 of 240 frames saved  (Studio Mac 15, Linux PC 22)
```

`--on` takes one computer and can be given again for more; `--here` lets this computer
render too. Press Ctrl-C to stop the render on every computer; frames already saved stay.
`--detach` starts the render and returns while it goes on in ChimeraLink: `--watch JOB`
follows it again (Ctrl-C then only stops watching) and `--cancel JOB` stops it. `--json`
prints every update as a line of JSON.

The frames arrive in `<file name> frames` in your download folder (`--out DIR` picks
another), named `orbit_0001.png`, `orbit_0002.png` and so on, while the render runs.

- **Several computers.** The frames go out a few at a time: two at first, then about 90
  seconds' worth at each computer's own pace, so a faster computer renders more of them. If
  a computer stops, the others render its frames.
- **Packing.** With Blender on this computer too, ChimeraLink first packs a copy of the
  file (textures and linked libraries go into it; your file isn't changed), so the other
  computers have everything. What can't be packed (simulation and Alembic caches, VDB
  sequences, movie files) is listed in a note. Without Blender here, the file goes as it is
  and you give the frames with `--frames`. `--no-pack` sends the file as it is.
- **Simulations.** Each computer renders its frames from the file on its own, so bake
  simulations (cloth, rigid bodies, particles, simulation nodes) into the file first, or
  their frames won't match.
- **Frames.** By default the scene's frame range (and step). `--frames` takes `1-240`,
  `1-240x2` (every second frame) and lists like `1,5,10-20`. Only frames 0 and higher can be
  rendered this way for now.
- **Output.** The scene's image format, or `--format png|jpeg|exr|tiff`. A scene set to
  render a video gives PNG frames instead.
- **Same Blender.** Use the same Blender version on every computer where you can.
  ChimeraLink picks each computer's Blender that matches the file's version and adds a note
  when a computer's Blender is older than the file.
- **On the other computers,** Blender runs in the background with its own default settings
  (`--factory-startup`, no add-ons), with Python scripts in the file kept off, at a lower
  priority, and on the GPU when Cycles finds one (OptiX, CUDA, HIP, oneAPI or Metal). A
  notification says when another computer renders there, and the computer stays awake
  meanwhile.
- **Not yet:** bringing back the pictures of the compositor's File Output nodes, stereo 3D,
  sending caches that can't be packed, and making a video of the frames.

**Only turn rendering on for your own computers.** A device that may render on a computer
can make that computer's Blender open any file Blender can read there (a texture or library
given by its full path) and gets the rendered pictures back, and Blender isn't built to
handle hostile files. ChimeraLink limits what the other device decides: it sends a file,
frame numbers and an image format, and the helper builds Blender's command line itself.

## Command-line reference

On Linux the command is `chimeralink` (in `~/.local/bin`). On a Mac, run `install-macos.sh`
once with `--cli` to get it; without that, use
`/Applications/ChimeraLink.app/Contents/MacOS/chimeralink-core`.

| Command | What it does |
|---|---|
| `chimeralink` | Open ChimeraLink, or bring its window to the front if it's running. On Linux this is the desktop companion (tray icon and window); without a desktop session it prints a short status instead. |
| `chimeralink --background` | The same, without opening the window (used at login). |
| `chimeralink send --to DEVICE PATH...` | Send files and folders now, with progress; exits 0 on success, 1 on failure. Uses the running ChimeraLink, or starts a temporary one. |
| `chimeralink send --to DEVICE --text TEXT` | Send text (`--text -` reads standard input); `--clipboard` sends the clipboard. |
| `chimeralink send PATH...` | Without `--to`: add the items to the ChimeraLink window and pick the device there (in a desktop session; over SSH it explains how to use `--to`). |
| `chimeralink devices [--wait 3s] [--json]` | List nearby devices. |
| `chimeralink render --on DEVICE FILE.blend` | Render a Blender file's frames on other computers and get them back: `--on` again for more computers, `--here` for this one too (`--frames`, `--format`, `--out`, `--no-pack`; see [Rendering Blender files on your other computers](#rendering-blender-files-on-your-other-computers)). |
| `chimeralink render --detach [--json] ...` | Start the render and return; it goes on in ChimeraLink. `--json` prints updates (or the job ID) as JSON. |
| `chimeralink render --watch JOB` / `--cancel JOB` | Follow a render of the running ChimeraLink again / stop it (the start of its ID is enough). |
| `chimeralink render --list [--json]` | The computers a render can use, with their Blender and GPU or why they can't. |
| `chimeralink render --check [--on DEVICE]` | Show which Blender and GPU a computer renders with, and whether it renders for this one. |
| `chimeralink accept ID [--trust]` | Accept a waiting transfer (the start of its ID is enough); `--trust` also trusts the sender. |
| `chimeralink decline ID` | Decline a waiting transfer. |
| `chimeralink trust DEVICE` / `untrust DEVICE` | Always accept from DEVICE (prints its fingerprint to compare) / ask again. |
| `chimeralink config` | Show all settings. |
| `chimeralink config get KEY` / `config set KEY VALUE` | Read or change one setting (keys in [Headless use over SSH](#headless-use-over-ssh)). |
| `chimeralink status` | Whether ChimeraLink runs, this device's fingerprint, and what it's doing. |
| `chimeralink open` | Show the ChimeraLink window. |
| `chimeralink quit` | Quit the running ChimeraLink (on Linux: the background service). |
| `chimeralink install [--no-service] [--no-autostart \| --autostart]` | Linux: install or update for this user (see [Install on Linux](#install-on-linux)). Keeps a login-item opt-out unless you add `--autostart`; `--no-autostart` removes the login item. |
| `chimeralink uninstall` | Linux: stop ChimeraLink (tray companion and service) and remove what `install` set up. Settings and received files are kept. |
| `chimeralink integrate [--remove]` | Add or remove *Send with ChimeraLink* in the file manager (the Finder Quick Action on a Mac). |
| `chimeralink serve [options]` | Run the ChimeraLink core in the foreground: `--headless`, `--name NAME`, `--download-dir DIR`, `--receive everyone\|trusted\|off`, `--port N`, `--ui-port N`, `--verbose`. |
| `chimeralink open-url URL` | Handle a `chimeralink://open` or `chimeralink://reveal/ID` link (used by notifications). |
| `chimeralink version` | Print the version. |

Global option: `--config-dir DIR` (or the `CHIMERALINK_HOME` environment variable) keeps
settings in another folder. Every command takes `-h` for its options.

## How it works

**Finding each other.** Every ChimeraLink says "here I am" every few seconds with a small
UDP message on port 47474 (broadcast, plus the multicast group `239.255.74.74`), and answers
the others right away, so devices appear within about two seconds. Some routers and mesh
systems drop that kind of traffic, so ChimeraLink also scans your local subnet for other
ChimeraLink devices when it can't find any (a few seconds after it starts, then every 2
minutes while it finds none, and when you click *Search again*). And you can always add a
computer by IP address or host name; ChimeraLink remembers it and checks every 30 seconds
whether it's online.

**Encryption.** On first start, each device creates its own key (ECDSA P-256) and a
self-signed certificate. Its **device ID** is the SHA-256 fingerprint of that public key.
Transfers use HTTPS with **mutual TLS 1.3** on TCP port 47474: both sides present their
certificates, the receiver knows exactly which device is sending, and the sender checks
that the receiver's key matches the device ID it picked, so nobody can quietly take its
place.

**Trust.** The first time a new device sends you something, you get an *Accept* / *Decline*
prompt with a **verification code** such as `482 913`. The sending computer shows the same
code while it waits for your answer. The code is new for every request: the two computers
make it together from secret random numbers, in a way that neither of them can steer (see
[Security model](#security-model)). If both screens show the same code, you're talking to
the right computer. Tick **Always accept from …** to trust that device: from then on its
transfers are accepted automatically, like AirDrop between your own Apple devices. Trust is
tied to the device ID, not to a name or an IP address, so a stranger can't become trusted by
copying a trusted device's name. To check a device without sending anything, compare its
**fingerprint** (such as `48B3 DFFC 1A2B 3C4D 9E8F`) in its menu with the one it shows under
*Settings → About* (see [Trusted devices](#trusted-devices)). A request nobody answers is
declined after 3 minutes.

**All-or-nothing delivery.** The receiver writes incoming files into a hidden
`.chimeralink-partial` folder inside the download folder and moves them into place only
when every byte has arrived. A cancelled or failed transfer leaves nothing behind. The
receiver needs the transfer's size plus 64 MB of free space, or it declines with "Not enough
disk space on *name*".

## Security model

- **Every computer has its own identity:** an ECDSA P-256 key and a self-signed certificate,
  created on first run and kept only on that computer (`identity.pem`, readable only by
  you). The **device ID** is the SHA-256 fingerprint of the public key.
- **Every transfer is encrypted with mutual TLS 1.3.** Both sides prove who they are, and
  the sender checks that the receiver's key matches the device ID it chose.
- **Every request has its own verification code.** When ChimeraLink asks you about a
  request, the two computers first agree on a 6-digit code: the receiving computer commits
  to a secret random number before it sees the sender's, the sender then reveals its own,
  and the code is made from both numbers and both device IDs. So neither computer can choose
  the code, and the sending computer learns it only once your request is on screen. The
  request shows it on the receiving computer; on the sending computer it's in the device's
  row, at the top of *Devices* and under *Activity* (`chimeralink send` prints it).
  - *What it protects against:* a device on your network that pretends to be one of your
    computers (by copying its name) or sits between two of them and passes everything on.
    Encryption keeps others from reading or changing a transfer between two computers that
    know each other's keys; at first contact, before you trust a device, the code is how you
    check that the other end really is the computer you mean.
  - *How well:* if both screens show the same code, you're talking to the right computer.
    Something in the middle makes the codes match only by luck: one chance in a million for
    each attempt, and every attempt puts a request on your screen that you can decline (or
    makes a send fail on the sending computer). Devices you haven't trusted can have at most
    8 requests showing, and one that its sender takes back keeps its place until it would
    have timed out (3 minutes after it appeared), so they can't make attempts quickly. The
    sending computer keeps a code on screen only while the other computer could still
    answer: 30 seconds after that computer's 3 minutes to decide are up, it stops waiting
    and takes the request back.
  - *When there's no code:* transfers that the receiving computer accepts at once because
    it trusts the sender. Their trust is tied to the device's key, which never leaves that
    computer. The sending computer shows no code then either, so sending to a computer you
    haven't trusted yourself can't be checked by the code (it may accept at once): compare
    its fingerprint, then trust it.
- **Fingerprints for checks outside a transfer.** Each device has a fingerprint: the first
  20 characters of its device ID (80 bits), such as `48B3 DFFC 1A2B 3C4D 9E8F`. Making
  another key with the same fingerprint is out of reach of key grinding. A device's menu
  shows its fingerprint (and its full device ID in the tooltip of *Device ID*), *Settings →
  About* shows this computer's own, `chimeralink trust` prints the trusted device's and
  `chimeralink status` this computer's. When you trust a device without a request (*Trust
  this device*, `chimeralink trust`), compare the fingerprint on both computers.
- **Trusted devices** are remembered by device ID, not by name or IP address, and
  `chimeralink send --to` reserves a trusted device's ID and name for that device, including
  its new name after it renames itself. Device names can't look like a device ID (such as
  6178-89A9). A trusted device can deliver files without asking you (unless you turn off
  *Accept automatically from trusted devices*), so trust only computers you control.
- **Discovery is signed.** Every "here I am", answer and "goodbye" message is signed with
  the device's key and lists the device's own addresses. So another computer on your network
  can't change how your devices appear (name, whether they receive, where they are) or make
  them disappear, can't stand in for a device by passing on its messages, and can't bring
  back a device that left by replaying old messages. A flood of made-up devices can't push
  your trusted devices out of the list. Another computer can still give its own device any
  name, so look for the *Trusted* label, or compare the fingerprint or the request's
  verification code; names that look like a device ID are shown as "Device …".
- **A noisy or hostile device can't wear ChimeraLink down:** each address may keep only a
  limited number of connections open at once. When that limit (or the total) is reached, the
  oldest connections your trusted devices aren't using make room for new ones, so your
  trusted devices still get through. Requests from devices you haven't trusted have their
  own limited capacity, size and history budget, requests ChimeraLink would turn down anyway
  are answered without being read, and a request listing more than 200,000 files is turned
  down as soon as that shows. So a flood of connections or offers doesn't hold up your
  trusted devices or push out your history.
- **You choose who may send** (everyone with your OK, trusted only, or no one), and every
  incoming item is checked: received files are only ever written inside your download
  folder, unsafe file names are cleaned up, and sizes are limited. Programs and scripts from
  a device that isn't trusted when you accept arrive without their executable bit, so they
  can't run until you make them executable yourself.
- **ChimeraLink can only be controlled from the computer it runs on, by you.** The window
  and the `chimeralink` command talk to it over `127.0.0.1`, which other computers can't
  reach, and every request needs a secret token (in `ui-token` in the settings folder,
  readable only by you), so web pages you visit can't control it either. The token is never
  put on a command line: windows open with a one-time code that expires after a minute.
  ChimeraLink only answers connections from this computer's own loopback address, and on
  Linux it also refuses connections from every other user account on the computer, even if
  one got hold of the token. After a restart, the `chimeralink` command, the tray icon and an
  open window first check that what answers really is your ChimeraLink before they send it
  anything, so a program another account started on ChimeraLink's old address gets nothing.
  On Linux, systemd holds ChimeraLink's window port even while ChimeraLink restarts or
  updates, so no other program can take it. A window that says ChimeraLink has quit, or that
  something else is answering on its address, turns into a page of its own that never
  contacts that address again (reloading it only shows the browser's "file couldn't be
  accessed" page): close it and open ChimeraLink again. (If a window keeps saying
  *Reconnecting…*, close it and open ChimeraLink again rather than reloading it.)
- **Notifications don't show received text.** A text notification only says how long the
  text is ("28 characters – copied to the clipboard"), on a Mac and on Linux alike: received
  text is often a password, macOS keeps notifications in Notification Center, and on Linux
  every account on the computer can read a notification's text while it is shown.
- **Rendering is opt-in.** A computer renders Blender files for other devices only after
  you turn `render_enabled` on, and then only for trusted devices (see
  [Rendering Blender files on your other computers](#rendering-blender-files-on-your-other-computers)).
- **Received apps and scripts are checked on a Mac:** ChimeraLink marks what it receives as
  downloaded, so Gatekeeper asks before an app or script from another computer runs.
- **No internet, no cloud, no account, no tracking.** Devices talk to each other directly on
  your local network.
- **Good to know:** to be discoverable, ChimeraLink announces its device name, platform,
  version, receive mode and IPv4 addresses on your local network (unencrypted), so pick a
  name you're happy for others on the network to see. The *Get ChimeraLink on another
  device* page is plain HTTP, serves nothing but the ChimeraLink builds, their license files
  and the page's font, and only while you have it switched on; compare a download's SHA-256
  with the one in the share dialog of the computer that shares it. The apps aren't signed by
  a known developer; `SHA256SUMS.txt` lets you check that a copy is exactly what was built
  (see [Download](#download)).
- **Found a security problem?** Please report it privately, not in a public issue:
  [SECURITY.md](SECURITY.md) explains how, and lists the known limitations.

## Ports

| Port | Protocol | What for | Who connects |
|---|---|---|---|
| 47474 | TCP | Transfers between devices (HTTPS, mutual TLS 1.3) | Other ChimeraLink devices on your network |
| 47474 | UDP | Finding devices (broadcast and multicast group `239.255.74.74`) | Other ChimeraLink devices on your network |
| 47475 | TCP | The ChimeraLink window and the `chimeralink` command (local API), bound to `127.0.0.1` | Only this computer |
| 47476 | TCP | *Get ChimeraLink on another device* download page (plain HTTP), only while sharing is on | Your other computers, temporarily |

If another program already uses TCP port 47474, ChimeraLink picks a free port and announces
it to the other devices (port 47475 falls back the same way). A firewall rule for port 47474
then doesn't cover it; `chimeralink status` shows the ports in use.

## Troubleshooting

The step-by-step guide is **[docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md)**. The usual
suspects:

- **The other computer doesn't show up:** both must be on the same network (not a guest
  Wi-Fi, no *AP isolation*, no VPN in the way). On a Mac, *System Settings → Privacy &
  Security → Local Network* → **ChimeraLink** must be on. On Linux, if `ufw` is on, allow
  port 47474 TCP and UDP. Still nothing? Add it by address: click **Add by address** next to
  *Nearby* and type its IP address (on a Mac, a Linux computer's `.local` name such as
  `linux-pc.local` works too). See
  [The other computer doesn't show up](docs/TROUBLESHOOTING.md#the-other-computer-doesnt-show-up).
- **A Linux computer doesn't receive while nobody is logged in:** check the service with
  `systemctl --user status chimeralink` and lingering with
  `loginctl show-user $USER -p Linger`. See
  [The background service](docs/TROUBLESHOOTING.md#the-background-service-on-linux).
- **No tray icon, notifications without buttons, the window opens as a browser tab, the
  clipboard isn't filled (Linux):** see
  [The desktop companion](docs/TROUBLESHOOTING.md#the-desktop-companion-on-linux).
- **A Linux laptop is unreachable after you close the lid:** it went to sleep; see
  [A Linux computer sleeps](docs/TROUBLESHOOTING.md#a-linux-computer-sleeps-or-drops-off-the-network).
- **A message you haven't seen before** ("This link has expired", "ChimeraLink is open in
  another window", "Lost the connection to …", "… is busy", "Couldn't set up the
  verification code with …", "Your trusted device … isn't online"): see
  [Messages](docs/TROUBLESHOOTING.md#messages-and-what-they-mean) and
  [sending fails](docs/TROUBLESHOOTING.md#the-device-shows-up-but-sending-fails).
- **The verification codes on the two screens differ:** decline; see
  [The verification codes don't match](docs/TROUBLESHOOTING.md#the-verification-codes-dont-match).

Logs: on Linux `~/.config/chimeralink/chimeralink.log` and
`journalctl --user -u chimeralink`; on a Mac
`~/Library/Application Support/ChimeraLink/chimeralink.log` and
`~/Library/Logs/ChimeraLink/shell.log`. *Settings → Diagnostics* shows network interfaces and
discovery counters, and **Copy details** copies them for a bug report (read
[Reporting problems](#reporting-problems) before you post them).

## Uninstalling

Files you received are never touched.

**Linux**
1. Run `chimeralink uninstall`. It stops the tray companion and the background service and
   removes the program, the service, the app-grid entry, the login item and the Files
   script. (`sh install-linux.sh --uninstall` does the same and also cleans up a service
   left by older versions.)
2. To remove your settings, device identity and history too: `rm -rf ~/.config/chimeralink`.

**Mac**
1. Quit ChimeraLink from its menu bar icon.
2. Delete `ChimeraLink.app` from Applications (or `~/Applications`).
3. To remove everything else too, delete:
   - `~/Library/Application Support/ChimeraLink` (settings, identity, history)
   - `~/Library/Services/Send with ChimeraLink.workflow` (the Finder Quick Action)
   - `~/Library/Logs/ChimeraLink`
   - `~/.local/bin/chimeralink`, if you used `--cli`
4. If ChimeraLink started when you logged in (*Start ChimeraLink when I log in* on the
   welcome screen, *Open ChimeraLink when I log in* in Settings, or *Open at Login* in the
   menu bar), check *System Settings → General → Login Items*.

## Building and project layout

You need Go 1.27.4 or newer (go.mod asks for it; earlier 1.27 releases have security bugs in
`net/http` and in the Go toolchain), and for the Mac app the Xcode Command Line Tools
(`xcode-select --install`).

```sh
./scripts/build.sh                 # Mac app + Linux x86-64 and ARM64 (on a Mac)
./scripts/build.sh --no-mac        # only the Linux builds (works on Linux too)
./scripts/build.sh --skip-tests    # skip "go vet" and "go test"
./scripts/build.sh --version 1.2.0 --out ~/Desktop/chimeralink-release
./scripts/build.sh --with-windows  # also the (untested) Windows build
./scripts/build.sh --dry-run       # print the commands without running them
```

What lands in `dist/`:

| File | What it is |
|---|---|
| `ChimeraLink.app`, `ChimeraLink-macOS.zip` | The Mac app for Apple silicon and Intel, plain and zipped. It carries both Linux builds for *Get ChimeraLink on another device*, and the license files. |
| `chimeralink-linux-x64`, `chimeralink-linux-arm64` | Linux, x86-64 and ARM64 |
| `chimeralink-blender.zip` | The Blender add-on (Blender 4.2 or later), the same zip the app saves |
| `install-macos.sh`, `install-linux.sh` | Installers |
| `LICENSE`, `THIRD_PARTY_NOTICES.md` | ChimeraLink's license (MIT) and the licenses of the third-party software in the builds |
| `SHA256SUMS.txt` | Checksums of the files above; check with `shasum -a 256 -c SHA256SUMS.txt` (Linux: `sha256sum -c SHA256SUMS.txt`), adding `--ignore-missing` where you copied only some of the files |
| `ChimeraLink-Windows-x64.exe` | Only with `--with-windows` (then also inside the Mac app) |

The version comes from the `VERSION` file.

Developer shortcuts (`make help` lists them):

| Command | What it does |
|---|---|
| `make` / `make build` | `scripts/build.sh` (pass options with `BUILD_FLAGS="--skip-tests"`) |
| `make linux` | Only the Linux builds (`--no-mac`) |
| `make windows` | Everything plus the untested Windows build (`--with-windows`) |
| `make quick` | Build the core for this computer only, into `build/chimeralink` |
| `make test` | `go test -race ./...` |
| `make test-ui` / `make test-ui-e2e` | Web UI unit tests (Node), and end-to-end tests in headless Chrome against a fake core. The window also runs on its own demo data: add `#demo` to its address (`#demo-linux`, `#demo-empty` and `#demo-firstrun` show other states). |
| `make test-mac` | Unit tests of the Mac menu bar app (nothing is shown on screen) |
| `make test-blender BLENDER=/path/to/blender` | The tests that need a real Blender: the add-on installed in a Blender with an empty user folder, and a render through two cores (`make test` runs the add-on's plain-Python tests when `python3` is installed) |
| `make vet` | `go vet` for every OS and CPU that must compile (macOS, Linux, Windows) |
| `make run` | Run the core in the foreground with verbose logging |
| `make icons` | Regenerate the icons (Mac) |
| `make clean` | Delete `build/`, `dist/` and generated files |

One Go program, the "core", runs on every operating system and serves the interface (a small
web app) on `127.0.0.1`. On a Mac a small Swift app hosts it in the menu bar. On Linux the
core runs as the background service, and the desktop companion (the same program, run as
`chimeralink`) provides the tray icon, notifications and the Chrome app window. The
architecture and every contract between the parts are in [docs/SPEC.md](docs/SPEC.md).

| Path | Contents |
|---|---|
| `cmd/chimeralink/` | The `chimeralink` program and command-line interface |
| `internal/app/` | Wiring, the local API for the interface, the download page |
| `internal/config/` | Settings |
| `internal/discovery/` | Finding devices: UDP announcements, subnet scan, add by address |
| `internal/peer/` | Device-to-device HTTPS API with mutual TLS |
| `internal/transfer/` | Sending and receiving |
| `internal/render/` | Rendering Blender files: finding Blender, rendering for other computers, splitting a render over several |
| `internal/identity/` | Device key, certificate and fingerprint |
| `internal/fsutil/` | Safe file names, folder walking, free space |
| `internal/platform/` | Operating-system integration (notifications, clipboard, right-click menus, install, the systemd service) |
| `internal/tray/` | Tray icon on Linux (and Windows) |
| `internal/protocol/` | Wire format shared by all devices |
| `web/` | The interface (HTML, CSS, JavaScript, embedded into the program) |
| `blender/` | The Blender add-on (Python), embedded into the program, and its tests |
| `macos/` | The Swift menu bar app |
| `scripts/` | Build, install and icon scripts, and Go tests for them |
| `assets/icons/` | Generated icons |
| `docs/` | [Specification](docs/SPEC.md), [troubleshooting guide](docs/TROUBLESHOOTING.md) and the screenshots in this README (`docs/images/`) |
| `LICENSE` | [The MIT License](LICENSE) |
| `SECURITY.md` | [How to report a vulnerability](SECURITY.md), and the known limitations |
| `THIRD_PARTY_NOTICES.md` | [Third-party components and their licenses](THIRD_PARTY_NOTICES.md) |
| `TRADEMARKS.md` | [The names and branding](TRADEMARKS.md), which the MIT License doesn't cover |
| `.github/` | The bug report form for GitHub issues |

## Other platforms

The Windows code is still in the repository and still compiles, but it's **untested** and no
longer built by default. To build it anyway: `./scripts/build.sh --with-windows` (or
`make windows`). That produces `dist/ChimeraLink-Windows-x64.exe` and adds it to the Mac
app's *Get ChimeraLink on another device* page; on the PC, run it and follow its setup. The
old Windows notes are in
[docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md#windows-untested).

## Reporting problems

**Security problems:** don't open a public issue. Report them privately as described in
[SECURITY.md](SECURITY.md) (the repository's **Security** tab → **Report a vulnerability**).

**Bugs:** open an [issue](https://github.com/wo1fs-1fx/chimeraLink/issues) with the
ChimeraLink version (`chimeralink version`), the operating systems involved, what you did
and what happened. Diagnostics and log lines help, but read them through first: the
diagnostics list your local IP addresses and the path of the settings folder (which contains
your user name), and the logs name devices, IP addresses and the files you sent or received.
Replace anything you don't want to publish.

## Third-party software

ChimeraLink is built with a few Go modules (`fyne.io/systray`, `github.com/godbus/dbus/v5`,
`golang.org/x/net`, `golang.org/x/sys`, `golang.org/x/text`) and the Go standard library, and
its interface uses the Archivo font. They keep their own licenses (Apache 2.0, BSD and the
SIL Open Font License); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
`scripts/build.sh` puts that file and [LICENSE](LICENSE) next to the programs in `dist/` and
inside the Mac app, and the *Get ChimeraLink on another device* page links both when they sit
next to the builds it shares (as they do in the Mac app).

## License

ChimeraLink is released under the [MIT License](LICENSE); the copyright line is in that
file.

The MIT License covers ChimeraLink's code and documentation. It grants no rights to the
Chimera and ChimeraLink names, the ChimeraLink mark, the icons or other branding, and a fork
uses its own name and icon: see [TRADEMARKS.md](TRADEMARKS.md). The Archivo font keeps its
own license, the SIL Open Font License 1.1, and the other third-party components keep theirs
([THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)).
