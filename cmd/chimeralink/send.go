package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"chimeralink/internal/app"
	"chimeralink/internal/protocol"
	"chimeralink/internal/transfer"
)

// Timing of "send --to" and "devices".
const (
	targetRefreshAt  = 1500 * time.Millisecond
	targetPoll       = 200 * time.Millisecond
	defaultDevWait   = 3 * time.Second
	progressInterval = 100 * time.Millisecond
)

// targetWait is how long "send --to" looks for the target device (tests shorten it).
var targetWait = 4 * time.Second

// backend is what "send --to" and "devices" need: the running instance's local API
// (*app.LocalClient) or an in-process ephemeral core (localBackend).
type backend interface {
	State(ctx context.Context) (app.State, error)
	AddDevice(ctx context.Context, addr string) (app.PeerView, error)
	Refresh(ctx context.Context) error
	Send(ctx context.Context, req app.SendRequest) (string, error)
	Cancel(ctx context.Context, id string) error
	Events(ctx context.Context, fn func(name string, data []byte) error) error
	Render(ctx context.Context, req app.RenderRequest) (string, error)
	RenderCancel(ctx context.Context, id string) error
	RenderCheck(ctx context.Context, peerID string) (app.RenderCheck, error)
	RenderCandidates(ctx context.Context) ([]app.RenderCheck, error)
	Close()
}

var _ backend = (*app.LocalClient)(nil)

// localBackend adapts an ephemeral *app.App.
type localBackend struct{ a *app.App }

func (l localBackend) State(context.Context) (app.State, error) { return l.a.State(), nil }
func (l localBackend) AddDevice(ctx context.Context, addr string) (app.PeerView, error) {
	return l.a.AddDevice(ctx, addr)
}
func (l localBackend) Refresh(context.Context) error { return l.a.Refresh() }
func (l localBackend) Send(_ context.Context, req app.SendRequest) (string, error) {
	return l.a.Send(req)
}
func (l localBackend) Cancel(_ context.Context, id string) error { return l.a.Cancel(id) }
func (l localBackend) Events(ctx context.Context, fn func(string, []byte) error) error {
	return l.a.Events(ctx, fn)
}
func (l localBackend) Render(_ context.Context, req app.RenderRequest) (string, error) {
	return l.a.Render(req)
}
func (l localBackend) RenderCancel(_ context.Context, id string) error { return l.a.RenderCancel(id) }
func (l localBackend) RenderCheck(ctx context.Context, peerID string) (app.RenderCheck, error) {
	return l.a.RenderCheck(ctx, peerID)
}
func (l localBackend) RenderCandidates(ctx context.Context) ([]app.RenderCheck, error) {
	return l.a.RenderCandidates(ctx)
}
func (l localBackend) Close() { _ = l.a.Close() }

// cmdSend implements "chimeralink send".
func (c *cli) cmdSend(args []string) int {
	fs := c.flagSet("send", "send [--to DEVICE] [--text TEXT | --clipboard] [PATH...]")
	to := fs.String("to", "", "device name, ID (or prefix) or ip[:port] to send to now")
	var text optionalString
	fs.Var(&text, "text", `text to send ("-" reads standard input)`)
	clip := fs.Bool("clipboard", false, "send the clipboard text")
	pos, code, ok := c.parse(fs, args)
	if !ok {
		return code
	}
	req, err := c.buildSendRequest(pos, text, *clip)
	if err != nil {
		c.errorf("%v", err)
		return exitUsage
	}
	if *to == "" {
		if len(req.Paths) == 0 {
			c.errorf("choose a device with --to when sending text")
			return exitUsage
		}
		return c.launch(app.Options{Mode: app.ModeBrowser, Stage: req.Paths})
	}
	return c.sendTo(*to, req)
}

// buildSendRequest checks that exactly one source was given and resolves paths.
func (c *cli) buildSendRequest(pos []string, text optionalString, clip bool) (app.SendRequest, error) {
	var req app.SendRequest
	sources := 0
	for _, set := range []bool{len(pos) > 0, text.set, clip} {
		if set {
			sources++
		}
	}
	switch {
	case sources == 0:
		return req, errors.New("nothing to send: give files or folders, --text or --clipboard")
	case sources > 1:
		return req, errors.New("send either files and folders, --text or --clipboard")
	case len(pos) > 0:
		paths, err := absPaths(pos)
		if err != nil {
			return req, err
		}
		req.Paths = paths
	case text.set:
		t := text.value
		if t == "-" {
			data, err := io.ReadAll(io.LimitReader(os.Stdin, protocol.MaxTextBytes+1))
			if err != nil {
				return req, fmt.Errorf("reading standard input: %w", err)
			}
			t = string(data)
		}
		if strings.TrimSpace(t) == "" {
			return req, errors.New("the text is empty")
		}
		if len(t) > protocol.MaxTextBytes {
			return req, fmt.Errorf("the text is too long (at most %d bytes)", protocol.MaxTextBytes)
		}
		req.Text = &t
	default:
		req.Clipboard = true
	}
	return req, nil
}

// absPaths makes paths absolute (against this process's working directory, before
// anything is handed to a core that runs elsewhere) and checks that they exist.
func absPaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if _, err := os.Stat(abs); err != nil {
			return nil, fmt.Errorf("can't find %s", p)
		}
		out = append(out, abs)
	}
	return out, nil
}

// sendTo sends now and reports progress; it exits 0 only when the transfer is done.
func (c *cli) sendTo(target string, req app.SendRequest) int {
	dir, err := c.dir()
	if err != nil {
		c.errorf("%v", err)
		return exitFail
	}
	ctx, stop := signalContext()
	defer stop()
	b, err := c.openBackend(ctx, dir)
	if err != nil {
		c.errorf("%v", err)
		return exitFail
	}
	defer b.Close()

	peer, warn, err := findTarget(ctx, b, target, targetWait)
	if err != nil {
		c.errorf("%v", err)
		return exitFail
	}
	if warn {
		// Any device can announce any name. If the device asks its user, both screens
		// show the request's verification code, which tells whether this is the device
		// the user means; a device that accepts at once (one that trusts this device)
		// shows none, so nothing promises a code here.
		fmt.Fprintf(c.stderr, "Note: %q (%s) isn't a trusted device yet. If it asks to accept, check that both screens show the same verification code.\n",
			app.SafeText(peer.Name, 64), peerShortID(peer))
	}
	req.PeerID = peer.ID
	id, err := b.Send(ctx, req)
	if err != nil {
		c.errorf("couldn't send to %s: %s", app.SafeText(peer.Name, 64), apiMessage(err))
		return exitFail
	}

	p := newProgress(c.stdout, isTerminal(c.stdout))
	snap, err := watchTransfer(ctx, b, id, p.update)
	p.finish()
	if ctx.Err() != nil {
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = b.Cancel(cctx, id)
		cancel()
		c.errorf("cancelled")
		return exitFail
	}
	if err != nil {
		c.errorf("lost track of the transfer: %v", err)
		return exitFail
	}
	if snap.State == transfer.StateDone {
		c.printf("%s\n", outcome(snap))
		return exitOK
	}
	c.errorf("%s", outcome(snap))
	return exitFail
}

// openBackend uses the running instance (waiting a moment for one that is starting),
// or starts an ephemeral core, which needs neither the core lock nor write access to
// the config directory.
func (c *cli) openBackend(ctx context.Context, dir string) (backend, error) {
	client, _, err := findRunningOrWait(ctx, dir)
	if err == nil {
		return client, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !errors.Is(err, app.ErrNotRunning) && c.verbose {
		c.errorf("%v; sending with a separate ChimeraLink instance", err)
	}
	a, err := c.newEphemeral(dir)
	if err != nil {
		return nil, fmt.Errorf("couldn't start ChimeraLink: %w", err)
	}
	return localBackend{a: a}, nil
}

// newEphemeral starts a short-lived core for this command.
func (c *cli) newEphemeral(dir string) (*app.App, error) {
	opts := app.Options{
		ConfigDir:  dir,
		Mode:       app.ModeHeadless,
		Ephemeral:  true,
		Port:       app.AnyPort,
		NoAutoScan: true,
		Verbose:    c.verbose,
		Stdout:     io.Discard,
		Stderr:     c.stderr,
	}
	if c.tweakEphemeral != nil {
		c.tweakEphemeral(&opts)
	}
	return app.New(opts)
}

// findTarget resolves target to an online device (resolveSendTarget), waiting up to
// wait for it to be discovered. Addresses are added as manual devices. warn reports
// an untrusted device that was picked by its name.
func findTarget(ctx context.Context, b backend, target string, wait time.Duration) (p app.PeerView, warn bool, err error) {
	target = strings.TrimSpace(target)
	if isAddressTarget(target) {
		p, err := b.AddDevice(ctx, target)
		if err != nil {
			return app.PeerView{}, false, errors.New(apiMessage(err))
		}
		return p, false, nil
	}
	start := time.Now()
	refreshed := false
	for {
		st, err := b.State(ctx)
		if err != nil {
			return app.PeerView{}, false, errors.New(apiMessage(err))
		}
		p, warn, err := resolveSendTarget(st.Peers, st.Settings.TrustedDevices, target)
		if err == nil {
			return p, warn, nil
		}
		if errors.Is(err, errAmbiguous) {
			return app.PeerView{}, false, err
		}
		elapsed := time.Since(start)
		if elapsed >= wait {
			if looksLikeHostname(target) {
				if p, aerr := b.AddDevice(ctx, target); aerr == nil {
					// The name of a trusted device stays reserved for that device.
					if te, ok := errors.AsType[*trustedOfflineError](err); !ok || te.trusts(p.ID) {
						return p, false, nil
					}
				}
			}
			return app.PeerView{}, false, err
		}
		if !refreshed && elapsed >= targetRefreshAt {
			refreshed = true
			_ = b.Refresh(ctx)
		}
		if !sleepCtx(ctx, targetPoll) {
			return app.PeerView{}, false, ctx.Err()
		}
	}
}

// errWatchDone stops the event stream once the transfer finished.
var errWatchDone = errors.New("transfer finished")

// watchTransfer follows one transfer through the event stream, calling update for
// each snapshot, until it reaches a final state. Snapshots carry a revision that
// grows with every change: "transfer" events still queued when the stream's
// "hello" was taken arrive after it, and one older than the snapshot already seen
// (a smaller rev; 0 means unknown and is never stale) is ignored, so the state never
// goes backwards ("Waiting…", "Preparing…", "Waiting…" again).
func watchTransfer(ctx context.Context, b backend, id string, update func(transfer.Snapshot)) (transfer.Snapshot, error) {
	var last transfer.Snapshot
	var rev uint64 // the newest revision seen
	err := b.Events(ctx, func(name string, data []byte) error {
		snap, ok := snapshotFromEvent(name, data, id)
		if !ok {
			return nil
		}
		switch {
		case name == "hello":
			rev = snap.Rev // a hello replaces what was known
		case snap.Rev != 0 && snap.Rev < rev:
			return nil // stale
		default:
			rev = max(rev, snap.Rev)
		}
		last = snap
		update(snap)
		if snap.State.Terminal() {
			return errWatchDone
		}
		return nil
	})
	if errors.Is(err, errWatchDone) {
		return last, nil
	}
	return last, err
}

// snapshotFromEvent extracts transfer id from a "hello" or "transfer" event.
func snapshotFromEvent(name string, data []byte, id string) (transfer.Snapshot, bool) {
	switch name {
	case "hello":
		var st app.State
		if json.Unmarshal(data, &st) != nil {
			return transfer.Snapshot{}, false
		}
		for _, t := range st.Transfers {
			if t.ID == id {
				return t, true
			}
		}
	case "transfer":
		var t transfer.Snapshot
		if json.Unmarshal(data, &t) == nil && t.ID == id {
			return t, true
		}
	}
	return transfer.Snapshot{}, false
}

// progress renders a transfer on one updating line (terminal) or, when stdout is not
// a terminal (pipes, files, the journal), as one line per state change and never the
// same line twice (SPEC §8.4). The verification code counts as a change: it arrives
// while the transfer is waiting, once the receiver asks its user.
type progress struct {
	w         io.Writer
	tty       bool
	lastState transfer.State
	lastCode  string
	lastLine  string // non-terminal output: the last line printed
	lastDraw  time.Time
	lastLen   int
	open      bool
}

func newProgress(w io.Writer, tty bool) *progress { return &progress{w: w, tty: tty} }

func (p *progress) update(s transfer.Snapshot) {
	if s.State.Terminal() {
		return
	}
	changed := s.State != p.lastState || s.VerifyCode != p.lastCode
	p.lastState, p.lastCode = s.State, s.VerifyCode
	if !p.tty {
		if line := progressLine(s, false); changed && line != p.lastLine {
			fmt.Fprintln(p.w, line)
			p.lastLine = line
		}
		return
	}
	if !changed && time.Since(p.lastDraw) < progressInterval {
		return
	}
	line := progressLine(s, true)
	n := utf8.RuneCountInString(line)
	fmt.Fprintf(p.w, "\r%s%s", line, strings.Repeat(" ", max(p.lastLen-n, 0)))
	p.lastLen, p.lastDraw, p.open = n, time.Now(), true
}

// finish ends an open progress line.
func (p *progress) finish() {
	if p.open {
		fmt.Fprintln(p.w)
		p.open = false
	}
}

// progressLine describes a running transfer.
func progressLine(s transfer.Snapshot, stats bool) string {
	peer := app.PeerName(s.Peer)
	what := transferSummary(s)
	switch s.State {
	case transfer.StatePreparing:
		if itemCount(s) == 0 && s.FileCount == 0 && s.Kind != protocol.KindText {
			return "Preparing..." // nothing counted yet: not "Preparing 0 files..."
		}
		return "Preparing " + what + "..."
	case transfer.StateWaiting:
		line := "Waiting for " + peer + " to accept " + what + "..."
		if s.VerifyCode != "" {
			line += " (verification code " + s.VerifyCode + ")"
		}
		return line
	case transfer.StateTransferring:
		line := "Sending " + what + " to " + peer
		if !stats {
			return line + "..."
		}
		if s.TotalBytes > 0 {
			pct := s.DoneBytes * 100 / s.TotalBytes
			line += fmt.Sprintf("  %d%%", min(max(pct, 0), 100))
		}
		if s.BytesPerSec > 0 {
			line += "  " + app.FormatBytes(int64(s.BytesPerSec)) + "/s"
		}
		return line
	}
	return string(s.State)
}

// itemCount is the number of top-level items of a transfer: Items holds only the
// first ones and ItemCount the total, which is 0 in history written by older
// versions.
func itemCount(s transfer.Snapshot) int {
	if s.ItemCount > 0 {
		return s.ItemCount
	}
	return len(s.Items)
}

// transferSummary is app.Summary ("Photos (12 files)", "3 items", "a text snippet")
// counting every top-level item, not only those listed in Items ("75 items").
func transferSummary(s transfer.Snapshot) string {
	n := itemCount(s)
	switch {
	case s.Kind == protocol.KindText || n == len(s.Items):
		return app.Summary(s)
	case n == 1 && len(s.Items) > 0:
		return app.ItemLabel(s.Items[0])
	case n == 1:
		return "1 item"
	}
	return fmt.Sprintf("%d items", n)
}

// outcome describes a finished transfer.
func outcome(s transfer.Snapshot) string {
	peer := app.PeerName(s.Peer)
	reason := app.SafeText(s.Reason, 200)
	switch s.State {
	case transfer.StateDone:
		return "Sent " + transferSummary(s) + " to " + peer + "."
	case transfer.StateDeclined:
		switch {
		case reason == "":
			return peer + " declined."
		case strings.Contains(strings.ToLower(reason), "declin"), strings.Contains(reason, peer):
			return reason // already says who declined ("Declined by Bravo")
		}
		return peer + " declined: " + reason
	case transfer.StateCancelled:
		if reason == "" {
			return "The transfer was cancelled."
		}
		return "The transfer was cancelled: " + reason
	}
	if reason == "" {
		reason = "unknown error"
	}
	return "Sending failed: " + reason
}
