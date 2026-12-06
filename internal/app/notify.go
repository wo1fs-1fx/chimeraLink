package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"chimeralink/internal/identity"
	"chimeralink/internal/platform"
	"chimeralink/internal/protocol"
	"chimeralink/internal/transfer"
	"chimeralink/internal/version"
)

// windowStartGrace is how long after opening a window no second one is opened while
// waiting for the first to connect (browsers can take a few seconds to start).
const windowStartGrace = 15 * time.Second

// ---- transfer event queue ----

// queuedEvent is a transfer event, or a "transfers cleared" marker, waiting for the
// event loop.
type queuedEvent struct {
	ev      transfer.Event
	cleared bool
}

// eventQueue is an unbounded FIFO between the transfer manager (whose callback must
// never block) and the event loop. A progress update replaces a still-queued progress
// update of the same transfer, so the queue only grows with real state changes.
type eventQueue struct {
	mu     sync.Mutex
	items  []queuedEvent
	signal chan struct{}
}

func (q *eventQueue) init() { q.signal = make(chan struct{}, 1) }

func (q *eventQueue) push(e queuedEvent) {
	q.mu.Lock()
	if q.coalesce(e) {
		q.mu.Unlock()
		return
	}
	q.items = append(q.items, e)
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

// coalesce replaces the last queued event of the same transfer when both are
// progress-only updates. Called with q.mu held.
func (q *eventQueue) coalesce(e queuedEvent) bool {
	if e.cleared || !e.ev.Progress {
		return false
	}
	for i := len(q.items) - 1; i >= 0; i-- {
		it := q.items[i]
		if it.cleared || it.ev.Transfer.ID != e.ev.Transfer.ID {
			continue
		}
		if it.ev.Progress {
			q.items[i] = e
			return true
		}
		return false
	}
	return false
}

func (q *eventQueue) drain() []queuedEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items
	q.items = nil
	return items
}

// onTransferEvent is the transfer manager's OnEvent callback: it only queues.
func (a *App) onTransferEvent(ev transfer.Event) {
	a.events.push(queuedEvent{ev: ev})
}

// eventLoop processes queued transfer events in order.
func (a *App) eventLoop() {
	for {
		select {
		case <-a.events.signal:
			for _, it := range a.events.drain() {
				a.handleQueued(it)
			}
		case <-a.loopStop:
			for _, it := range a.events.drain() {
				a.handleQueued(it)
			}
			return
		}
	}
}

func (a *App) handleQueued(q queuedEvent) {
	if q.cleared {
		a.hub.publish("transfers_cleared", struct{}{})
	} else {
		a.hub.publish("transfer", q.ev.Transfer)
		if q.ev.Progress {
			return
		}
		if q.ev.PrevState != q.ev.Transfer.State {
			a.reactToTransition(q.ev.Transfer, q.ev.PrevState)
		}
	}
	a.updateCounters()
}

// updateCounters keeps the badge (Dock / companion tooltip), keep-awake and tray busy
// state in sync.
func (a *App) updateCounters() {
	pending := a.mgr.PendingCount()
	busy := a.mgr.ActiveCount() > 0 || a.renderActive()
	a.mu.Lock()
	badgeChanged := pending != a.lastBadge
	busyChanged := busy != a.busy
	a.lastBadge, a.busy = pending, busy
	a.mu.Unlock()
	if badgeChanged && !a.ephemeral {
		a.emitDesktop("badge", shellBadge{Type: "badge", Count: pending})
	}
	if busyChanged {
		a.sys.keepAwake(busy)
		a.sys.traySetBusy(busy)
	}
}

// reactToTransition notifies the user about state changes.
func (a *App) reactToTransition(s transfer.Snapshot, prev transfer.State) {
	if a.ephemeral || a.closing.Load() {
		return
	}
	switch s.Direction {
	case transfer.Incoming:
		a.onIncomingTransition(s, prev)
	case transfer.Outgoing:
		a.onOutgoingTransition(s)
	}
}

func (a *App) onIncomingTransition(s transfer.Snapshot, prev transfer.State) {
	sender := displayName(s.Peer)
	switch s.State {
	case transfer.StatePending:
		if s.AutoAccepted {
			return
		}
		a.hub.publish("attention", attention{Reason: "request", TransferID: s.ID})
		a.notify(notification{
			Title:      version.AppName,
			Body:       fmt.Sprintf("%s wants to send you %s", sender, Summary(s)),
			URL:        "chimeralink://open",
			TransferID: s.ID,
			Category:   "request",
		})
		a.printRequest(s, sender)
		if a.store.Get().OpenWindowOnRequest {
			a.show()
		}
	case transfer.StateDone:
		if s.Kind == protocol.KindText {
			a.onTextReceived(s, sender)
			return
		}
		a.notify(notification{
			Title:      version.AppName,
			Body:       fmt.Sprintf("Received %s from %s", Summary(s), sender),
			URL:        "chimeralink://reveal/" + s.ID,
			TransferID: s.ID,
			Category:   "received",
		})
		where := ""
		switch len(s.SavedPaths) {
		case 0:
		case 1:
			where = " -> " + displayText(s.SavedPaths[0], 300)
		default:
			where = " -> " + displayText(filepath.Dir(s.SavedPaths[0]), 300)
		}
		a.printf("Received %s from %s%s\n", Summary(s), sender, where)
	case transfer.StateFailed:
		if prev != transfer.StateTransferring {
			return
		}
		reason := reasonText(s.Reason, "The transfer was interrupted.")
		a.notify(notification{
			Title:      "Couldn't receive from " + sender,
			Body:       reason,
			URL:        "chimeralink://open",
			TransferID: s.ID,
			Category:   "failed",
		})
		a.printf("Receiving %s from %s failed: %s\n", Summary(s), sender, reason)
	}
}

// onTextReceived copies received text to the clipboard (if enabled) and notifies. A
// headless core leaves the copying to its desktop companions (they see the "transfer"
// event) and copies itself only without one, inside a desktop session (SPEC §8.1).
// The text itself (often a password or a code) never goes to stdout or the log, which
// end up in the journal: only its length is printed. Every notification shows only its
// length too (textNotificationBody), the macOS shell's included: the system keeps
// notifications (Notification Center, lock screen previews).
func (a *App) onTextReceived(s transfer.Snapshot, sender string) {
	a.hub.publish("attention", attention{Reason: "text", TransferID: s.ID})
	copyIt := s.Text != "" && a.store.Get().CopyTextToClipboard
	byCompanion := copyIt && a.mode == ModeHeadless && a.hub.desktopCount() > 0
	copyHere := copyIt && !byCompanion && (a.mode != ModeHeadless || a.sys.desktopReachable())
	a.goBackground(func() {
		copied := byCompanion
		if copyHere {
			if err := a.sys.copyToClipboard(s.Text); err != nil {
				a.logf("copying received text to the clipboard: %v", err)
			} else {
				copied = true
			}
		}
		chars := utf8.RuneCountInString(s.Text)
		line := fmt.Sprintf("Text from %s (%s)", sender, countNoun(chars, "character"))
		if copied {
			line += ", copied to the clipboard"
		}
		a.printf("%s\n", line)
		a.notify(notification{
			Title:      "Text from " + sender,
			Body:       textNotificationBody(chars, copied),
			URL:        "chimeralink://open",
			TransferID: s.ID,
			Category:   "text",
		})
	})
}

// textCopiedSuffix ends a text notification's body when the text was copied.
const textCopiedSuffix = " – copied to the clipboard"

// textNotificationBody is the body of every received-text notification: the text's
// length, never its content ("26 characters – copied to the clipboard"). Such a
// notification is shown by another program — on Linux notify-send, whose command line
// every local user can read; on macOS the system's notification service — and may be
// kept in the notification list; the text itself is often a password or a code.
func textNotificationBody(chars int, copied bool) string {
	body := countNoun(chars, "character")
	if copied {
		body += textCopiedSuffix
	}
	return body
}

func (a *App) onOutgoingTransition(s transfer.Snapshot) {
	peerName := displayName(s.Peer)
	var reason string
	switch s.State {
	case transfer.StateDeclined:
		reason = reasonText(s.Reason, peerName+" declined.")
	case transfer.StateFailed:
		reason = reasonText(s.Reason, "The transfer failed.")
	default:
		return
	}
	a.notify(notification{
		Title:      "Couldn't send to " + peerName,
		Body:       reason,
		URL:        "chimeralink://open",
		TransferID: s.ID,
		Category:   "failed",
	})
	a.printf("Sending %s to %s: %s\n", Summary(s), peerName, reason)
}

// ---- notifications and windows ----

// notification is shown by the OS (browser mode), by the macOS shell or by a desktop
// companion; each of them hands it to another program, so it never quotes received
// text.
type notification struct {
	Title, Body, URL, TransferID, Category string
}

// notify shows n unless notifications are turned off or the app is shutting down.
// Every mode emits the "notify" event for desktop companions (and the shell line in
// shell mode). Browser mode also shows it through the OS. Headless mode logs its title
// and shows it through the OS only when no desktop companion is connected and this
// process has a desktop session (a lingering systemd service has none and stays
// silent; its journal has the printed request instead).
func (a *App) notify(n notification) {
	if a.ephemeral || a.closing.Load() || !a.store.Get().Notifications {
		return
	}
	ev := shellNotify{Type: "notify", Title: n.Title, Body: n.Body, TransferID: n.TransferID, Category: n.Category}
	if a.shell != nil {
		a.shell.send(ev)
	}
	a.hub.publish("notify", ev) // for desktop companions, like emitDesktop
	switch a.mode {
	case ModeShell:
		return
	case ModeHeadless:
		// The title only: a body names what was received (names from the network), and
		// the log is mirrored to the journal.
		a.logf("notification: %s", n.Title)
		if a.hub.desktopCount() > 0 || !a.sys.desktopReachable() {
			return
		}
	}
	a.goBackground(func() {
		err := a.sys.notify(platform.Notification{Title: n.Title, Body: n.Body, URL: n.URL})
		if err != nil && !errors.Is(err, platform.ErrUnsupported) {
			a.logf("showing a notification: %v", err)
		}
	})
}

// show brings the UI to the front: the shell's window in shell mode; in browser mode
// a connected window gets attention{reason:"show"} and a new app window is opened
// only when none is connected; headless mode see showHeadless.
func (a *App) show() {
	if a.ephemeral || a.closing.Load() {
		return
	}
	switch a.mode {
	case ModeShell:
		a.emitDesktop("show", shellSimple{Type: "show"})
	case ModeHeadless:
		a.showHeadless()
	default:
		a.showBrowser()
	}
}

// showHeadless (SPEC §8.2): a connected UI window gets attention{reason:"show"};
// else a connected desktop companion gets the "show" event and opens the window;
// else the URL is logged.
func (a *App) showHeadless() {
	switch {
	case a.hub.clientCount() > 0:
		a.hub.publish("attention", attention{Reason: "show"})
	case a.hub.desktopCount() > 0:
		a.hub.publish("show", shellSimple{Type: "show"})
	default:
		a.logf("web UI: http://127.0.0.1:%d/ (token in %s)", a.uiPort, tokenFileName)
	}
}

func (a *App) showBrowser() {
	a.hub.publish("attention", attention{Reason: "show"})
	if a.hub.clientCount() > 0 {
		return
	}
	now := time.Now()
	a.mu.Lock()
	opened := a.windowOpenedAt
	starting := !opened.IsZero() && now.Sub(opened) < windowStartGrace && a.hub.lastConnectTime().Before(opened)
	if !starting {
		a.windowOpenedAt = now
	}
	a.mu.Unlock()
	if starting {
		return // the window we just opened has not connected yet
	}
	// A single-use launch URL: the browser's command line is readable by every local
	// user, so it must never carry the UI token.
	url := a.launchURL()
	a.goBackground(func() {
		if err := a.sys.openAppWindow(url); err != nil {
			why := redactURLSecrets(err.Error()) // a browser may quote the URL
			a.logf("opening the ChimeraLink window: %s", why)
			// Visible when started from a terminal (e.g. over SSH without a desktop).
			fmt.Fprintf(a.opts.Stderr, "chimeralink: couldn't open the ChimeraLink window (%s). Run \"chimeralink open\" to try again.\n", why)
		}
	})
}

// printf writes to stdout in headless mode only.
func (a *App) printf(format string, args ...any) {
	if a.mode != ModeHeadless || a.ephemeral {
		return
	}
	a.outMu.Lock()
	defer a.outMu.Unlock()
	fmt.Fprintf(a.opts.Stdout, format, args...)
}

// printRequest prints an incoming request with the commands that answer it.
func (a *App) printRequest(s transfer.Snapshot, sender string) {
	size := ""
	if s.Kind != protocol.KindText {
		size = " (" + FormatBytes(s.TotalBytes) + ")"
	}
	short := s.ID
	if len(short) > 8 {
		short = short[:8]
	}
	a.printf("\n%s wants to send you %s%s. Verification code: %s\n  Accept:  chimeralink accept %s\n  Decline: chimeralink decline %s\n",
		sender, Summary(s), size, s.VerifyCode, short, short)
}

// printBanner prints the headless startup summary. The tokenised UI link is only
// printed to a terminal, so service logs never contain the token.
func (a *App) printBanner() {
	s := a.store.Get()
	a.printf("%s %s is running as %q (%s)\n", version.AppName, version.Version, s.DeviceName, identity.ShortID(a.selfID))
	a.printf("Receiving from: %s. Saving to: %s\n", s.ReceiveMode, s.DownloadDir)
	ui := fmt.Sprintf("http://127.0.0.1:%d/ (the token is in %s)", a.uiPort, filepath.Join(a.dir, tokenFileName))
	if isTerminal(a.opts.Stdout) {
		ui = a.UIURL()
	}
	a.printf("Peer port: %d. Web UI: %s\n", a.PeerPort(), ui)
}

// isTerminal reports whether w is a terminal (character device).
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// ---- text helpers ----

// Summary describes a transfer's content for people: a single item by name ("Photos
// (12 files)" for a folder), several items as "3 items", text as "a text snippet".
// The item count is Snapshot.ItemCount (Items holds only the first items); snapshots
// written by older versions have no ItemCount and count their Items.
func Summary(s transfer.Snapshot) string {
	if s.Kind == protocol.KindText {
		return "a text snippet"
	}
	n := s.ItemCount
	if n <= 0 {
		n = len(s.Items)
	}
	switch {
	case n == 0:
		return countNoun(s.FileCount, "file")
	case n == 1 && len(s.Items) > 0:
		return ItemLabel(s.Items[0])
	default:
		return countNoun(n, "item")
	}
}

// ItemLabel describes one top-level item: a file by name, a folder by name and file
// count.
func ItemLabel(it protocol.ItemSummary) string {
	name := displayText(it.Name, 80)
	if name == "" {
		name = "an item"
	}
	if !it.Dir {
		return name
	}
	if it.Files == 0 {
		return name + " (empty folder)"
	}
	return name + " (" + countNoun(it.Files, "file") + ")"
}

func countNoun(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// FormatBytes formats a byte count with decimal units ("12.3 MB").
func FormatBytes(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", max(n, 0))
	}
	v := float64(n)
	for _, unit := range []string{"KB", "MB", "GB", "TB", "PB"} {
		v /= 1000
		if v < 999.95 {
			if v < 99.95 {
				return fmt.Sprintf("%.1f %s", v, unit)
			}
			return fmt.Sprintf("%.0f %s", v, unit)
		}
	}
	return fmt.Sprintf("%.0f EB", v/1000)
}

// displayName returns a safe display name for the other device.
func displayName(p transfer.PeerRef) string {
	if name := displayText(p.Name, protocol.MaxDeviceNameRunes); name != "" {
		return name
	}
	if p.ID != "" {
		return identity.ShortID(p.ID)
	}
	return "Unknown device"
}

// displayText makes untrusted text safe for one-line display: control and
// bidi-override characters are removed, whitespace runs collapse to one space, and
// the result is cut to limit runes (at least 1) with an ellipsis.
func displayText(s string, limit int) string {
	limit = max(limit, 1)
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unwantedDisplayRune(r):
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > limit {
		out = strings.TrimSpace(string([]rune(out)[:limit-1])) + "…"
	}
	return out
}

// SafeText makes untrusted text (device and file names, reasons) safe to print on
// one line: control and bidi-override characters are removed, whitespace collapsed
// and the result cut to limit characters.
func SafeText(s string, limit int) string { return displayText(s, limit) }

// PeerName returns a printable name for the other device of a transfer.
func PeerName(p transfer.PeerRef) string { return displayName(p) }

// reasonText cleans a reason string from the network, or returns def.
func reasonText(reason, def string) string {
	r := displayText(reason, 200)
	if r == "" {
		return def
	}
	first, size := utf8.DecodeRuneInString(r)
	return string(unicode.ToUpper(first)) + r[size:]
}

// unwantedDisplayRune reports control, format-control and bidi characters.
func unwantedDisplayRune(r rune) bool {
	switch {
	case unicode.IsControl(r):
		return true
	case r == 0xfeff, r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
