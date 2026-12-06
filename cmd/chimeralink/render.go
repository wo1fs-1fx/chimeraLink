package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"chimeralink/internal/app"
	"chimeralink/internal/protocol"
	"chimeralink/internal/render"
)

// renderUsage is the usage line of "chimeralink render".
const renderUsage = "render [--on DEVICE]... [--here] [--frames 1-240x2,300] [--format png|jpeg|exr|tiff]\n" +
	"                          [--out DIR] [--no-pack] [--detach] [--json] FILE.blend\n" +
	"       chimeralink render --check [--on DEVICE]\n" +
	"       chimeralink render --list [--json]\n" +
	"       chimeralink render --watch JOB [--json]\n" +
	"       chimeralink render --cancel JOB"

// renderFlags are the options of "chimeralink render".
type renderFlags struct {
	on                       stringList
	here, noPack, check      bool
	list, detach, jsonOutput bool
	frames, format, out      string
	watch, cancel            string
}

// cmdRender implements "chimeralink render" (docs/SPEC.md §9.7).
func (c *cli) cmdRender(args []string) int {
	fs := c.flagSet("render", renderUsage)
	var f renderFlags
	fs.Var(&f.on, "on", "a computer that renders: a name, ID or IP address (repeat for several)")
	fs.BoolVar(&f.here, "here", false, "this computer renders too")
	fs.StringVar(&f.frames, "frames", "", "frames to render, like 1-240, 1-240x2 or 5,7,9-12 (default: the scene's)")
	fs.StringVar(&f.format, "format", "", "image format of the frames: png, jpeg, exr or tiff (default: the scene's)")
	fs.StringVar(&f.out, "out", "", `folder for the frames (default: "<file> frames" in the download folder)`)
	fs.BoolVar(&f.noPack, "no-pack", false, "send the file as it is, without packing its textures and libraries into it")
	fs.BoolVar(&f.detach, "detach", false, "start the render, print its job ID and return (it goes on in ChimeraLink)")
	fs.BoolVar(&f.jsonOutput, "json", false, "print every update as a line of JSON")
	fs.BoolVar(&f.check, "check", false, "show which Blender and GPU a computer renders with")
	fs.BoolVar(&f.list, "list", false, "list the computers a render can use")
	fs.StringVar(&f.watch, "watch", "", "follow the render JOB (its ID or the start of it)")
	fs.StringVar(&f.cancel, "cancel", "", "cancel the render JOB (its ID or the start of it)")
	pos, code, ok := c.parse(fs, args)
	if !ok {
		return code
	}
	startOpts := len(pos) > 0 || f.frames != "" || f.format != "" || f.out != "" || f.noPack || f.detach || f.here
	switch {
	case f.check:
		if startOpts || f.list || f.watch != "" || f.cancel != "" || len(f.on) > 1 || f.jsonOutput {
			c.errorf("--check takes only --on (once)")
			return exitUsage
		}
		target := ""
		if len(f.on) == 1 {
			target = f.on[0]
		}
		return c.renderCheck(target)
	case f.list:
		if startOpts || len(f.on) > 0 || f.watch != "" || f.cancel != "" {
			c.errorf("--list takes only --json")
			return exitUsage
		}
		return c.renderList(f.jsonOutput)
	case f.watch != "" || f.cancel != "":
		if startOpts || len(f.on) > 0 || f.watch != "" && f.cancel != "" {
			c.errorf("--watch and --cancel take a job ID only")
			return exitUsage
		}
		if f.cancel != "" {
			if f.jsonOutput {
				c.errorf("--cancel doesn't take --json")
				return exitUsage
			}
			return c.renderCancel(f.cancel)
		}
		return c.renderWatch(f.watch, f.jsonOutput)
	}
	if len(f.on) == 0 && !f.here {
		c.errorf("choose the computers that render with --on (and --here for this one)")
		return exitUsage
	}
	if len(pos) != 1 {
		c.errorf("give one .blend file to render")
		return exitUsage
	}
	if f.frames != "" {
		if _, err := protocol.ParseFrames(f.frames); err != nil {
			c.errorf("--frames: %v", err)
			return exitUsage
		}
	}
	if _, err := protocol.RenderFormat(f.format); err != nil {
		c.errorf("--format: %v", err)
		return exitUsage
	}
	paths, err := absPaths(pos)
	if err != nil {
		c.errorf("%v", err)
		return exitUsage
	}
	outDir := ""
	if f.out != "" {
		if outDir, err = filepath.Abs(f.out); err != nil {
			c.errorf("--out: %v", err)
			return exitUsage
		}
	}
	req := app.RenderRequest{Here: f.here, Path: paths[0], Frames: f.frames, Format: f.format, OutDir: outDir, NoPack: f.noPack}
	return c.renderStart(f.on, req, f.detach, f.jsonOutput)
}

// openRenderBackend opens the running core for a render command, else (unless
// running is set: a job that must outlive the command, or one of the app's jobs) an
// ephemeral one.
func (c *cli) openRenderBackend(running bool) (context.Context, context.CancelFunc, backend, bool) {
	dir, err := c.dir()
	if err != nil {
		c.errorf("%v", err)
		return nil, nil, nil, false
	}
	ctx, stop := signalContext()
	var b backend
	if running {
		var client *app.LocalClient
		if client, _, err = findRunningOrWait(ctx, dir); err == nil {
			b = client
		} else if errors.Is(err, app.ErrNotRunning) {
			err = errNotRunningRender
		}
	} else {
		b, err = c.openBackend(ctx, dir)
	}
	if err != nil {
		stop()
		c.errorf("%v", err)
		return nil, nil, nil, false
	}
	return ctx, stop, b, true
}

// errNotRunningRender: --detach, --watch and --cancel need the running app.
var errNotRunningRender = errors.New("ChimeraLink isn't running: start it, then try again")

// renderStart starts a render job and follows it to its end (or returns its ID).
func (c *cli) renderStart(targets []string, req app.RenderRequest, detach, jsonOutput bool) int {
	ctx, stop, b, ok := c.openRenderBackend(detach)
	if !ok {
		return exitFail
	}
	defer stop()
	defer b.Close()
	for _, target := range targets {
		peer, _, err := findTarget(ctx, b, target, targetWait)
		if err != nil {
			c.errorf("%v", err)
			return exitFail
		}
		req.PeerIDs = append(req.PeerIDs, peer.ID)
	}
	id, err := b.Render(ctx, req)
	if err != nil {
		c.errorf("couldn't start the render: %s", apiMessage(err))
		return exitFail
	}
	if detach {
		if jsonOutput {
			data, _ := json.Marshal(map[string]string{"job_id": id})
			c.printf("%s\n", data)
		} else {
			c.printf("%s\n", id)
		}
		return exitOK
	}
	code, interrupted := c.followRender(ctx, b, id, jsonOutput)
	if interrupted {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = b.RenderCancel(cctx, id)
		cancel()
		c.errorf("cancelled")
		return exitFail
	}
	return code
}

// renderWatch follows a job of the running core; Ctrl-C only stops watching.
func (c *cli) renderWatch(prefix string, jsonOutput bool) int {
	ctx, stop, b, ok := c.openRenderBackend(true)
	if !ok {
		return exitFail
	}
	defer stop()
	defer b.Close()
	id, err := findRenderJob(ctx, b, prefix)
	if err != nil {
		c.errorf("%v", err)
		return exitFail
	}
	code, interrupted := c.followRender(ctx, b, id, jsonOutput)
	if interrupted {
		fmt.Fprintln(c.stderr, "Stopped watching; the render goes on.")
		return exitFail
	}
	return code
}

// renderCancel cancels a job of the running core.
func (c *cli) renderCancel(prefix string) int {
	ctx, stop, b, ok := c.openRenderBackend(true)
	if !ok {
		return exitFail
	}
	defer stop()
	defer b.Close()
	id, err := findRenderJob(ctx, b, prefix)
	if err != nil {
		c.errorf("%v", err)
		return exitFail
	}
	if err := b.RenderCancel(ctx, id); err != nil {
		c.errorf("%s", apiMessage(err))
		return exitFail
	}
	c.printf("Cancelled.\n")
	return exitOK
}

// findRenderJob resolves a job ID or the start of one among the core's jobs.
func findRenderJob(ctx context.Context, b backend, prefix string) (string, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if prefix == "" {
		return "", errors.New("give a render job's ID")
	}
	st, err := b.State(ctx)
	if err != nil {
		return "", errors.New(apiMessage(err))
	}
	var found []string
	for _, v := range st.Renders {
		if strings.HasPrefix(v.ID, prefix) {
			found = append(found, v.ID)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no render job %q in ChimeraLink", prefix)
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("%q matches %d render jobs; give more of the ID", prefix, len(found))
}

// followRender shows a job until it ends. interrupted reports Ctrl-C.
func (c *cli) followRender(ctx context.Context, b backend, id string, jsonOutput bool) (code int, interrupted bool) {
	update := func(v render.JobView) {
		data, _ := json.Marshal(v)
		c.printf("%s\n", data)
	}
	var p *renderProgress
	if !jsonOutput {
		p = newRenderProgress(c.stdout, c.stderr, isTerminal(c.stdout))
		update = p.update
	}
	last, err := watchRender(ctx, b, id, update)
	if p != nil {
		p.finish()
	}
	if ctx.Err() != nil {
		return exitFail, true
	}
	if err != nil {
		c.errorf("lost track of the render: %v", err)
		return exitFail, false
	}
	switch last.State {
	case render.JobDone:
		if !jsonOutput {
			c.printf("%s\n", renderOutcome(last))
		}
		return exitOK, false
	case render.JobCancelled:
		c.errorf("the render was cancelled")
		return exitFail, false
	}
	reason := app.SafeText(last.Reason, 600)
	if reason == "" {
		reason = "unknown error"
	}
	c.errorf("%s", reason)
	if last.FramesSaved > 0 && last.OutDir != "" {
		fmt.Fprintf(c.stderr, "%d of %d frames were saved in %s\n", last.FramesSaved, last.FramesTotal, last.OutDir)
	}
	return exitFail, false
}

// errRenderWatchDone stops the event stream once the job ended.
var errRenderWatchDone = errors.New("render finished")

// watchRender follows one render job through the event stream until it ends,
// ignoring views older than one already seen.
func watchRender(ctx context.Context, b backend, id string, update func(render.JobView)) (render.JobView, error) {
	var last render.JobView
	var rev uint64
	err := b.Events(ctx, func(name string, data []byte) error {
		v, ok := renderFromEvent(name, data, id)
		if !ok {
			return nil
		}
		switch {
		case name == "hello":
			rev = v.Rev
		case v.Rev != 0 && v.Rev < rev:
			return nil // stale
		default:
			rev = max(rev, v.Rev)
		}
		last = v
		update(v)
		if v.State.Final() {
			return errRenderWatchDone
		}
		return nil
	})
	if errors.Is(err, errRenderWatchDone) {
		return last, nil
	}
	return last, err
}

// renderFromEvent extracts job id from a "hello" or "render" event.
func renderFromEvent(name string, data []byte, id string) (render.JobView, bool) {
	switch name {
	case "hello":
		var st app.State
		if json.Unmarshal(data, &st) != nil {
			return render.JobView{}, false
		}
		for _, v := range st.Renders {
			if v.ID == id {
				return v, true
			}
		}
	case "render":
		var v render.JobView
		if json.Unmarshal(data, &v) == nil && v.ID == id {
			return v, true
		}
	}
	return render.JobView{}, false
}

// renderProgress prints a render job: one line per stage, the notes on stderr, and the
// frames as they arrive (a redrawn line on a terminal, else one line per saved frame).
type renderProgress struct {
	w, notes io.Writer
	tty      bool

	state    render.JobState
	prepared bool            // the "Preparing … with Blender …" line was printed
	header   bool            // the "Rendering frames … on …" line was printed
	laneLine map[string]bool // lanes whose "… renders with …" line was printed
	saved    int
	notesN   int
	lastDraw time.Time
	lastLen  int
	open     bool
}

func newRenderProgress(w, notes io.Writer, tty bool) *renderProgress {
	return &renderProgress{w: w, notes: notes, tty: tty, saved: -1, laneLine: map[string]bool{}}
}

func (p *renderProgress) update(v render.JobView) {
	for ; p.notesN < len(v.Notes); p.notesN++ {
		p.endLine()
		fmt.Fprintf(p.notes, "Note: %s\n", app.SafeText(v.Notes[p.notesN], 400))
	}
	file := app.SafeText(v.File, 100)
	if v.State == render.JobPreparing && v.LocalBlender != "" && !p.prepared {
		p.prepared = true
		p.line(fmt.Sprintf("Preparing %s with Blender %s...", file, app.SafeText(v.LocalBlender, 20)))
	}
	if v.State != p.state {
		p.state = v.State
		if v.State == render.JobSending {
			if remote := remoteLanes(v); remote != "" {
				p.line(fmt.Sprintf("Sending %s (%s) to %s...", file, app.FormatBytes(v.BytesTotal), remote))
			}
		}
	}
	if v.State.Final() {
		return
	}
	switch v.State {
	case render.JobSending:
		if p.tty && remoteLanes(v) != "" {
			p.redraw(sendingLine(v, file))
		}
	case render.JobRendering:
		p.lanesStarted(v)
		if p.tty {
			p.redraw(frameLine(v))
		} else if v.FramesSaved != p.saved {
			if v.FramesSaved > 0 {
				p.line(fmt.Sprintf("Saved %d of %d frames", v.FramesSaved, v.FramesTotal))
			}
		}
		p.saved = v.FramesSaved
	}
}

// lanesStarted prints what renders where, once each lane's Blender is known: one line
// with one lane, else a header and a line per lane.
func (p *renderProgress) lanesStarted(v render.JobView) {
	known := func(l render.LaneView) bool {
		return l.Device != "" || l.CurrentFrame != nil || l.FramesSaved > 0
	}
	if len(v.Lanes) == 1 {
		if l := v.Lanes[0]; !p.header && known(l) {
			p.header = true
			p.line(fmt.Sprintf("Rendering %s on %s%s", framesLabel(v), laneName(l), laneWith(l, " (%s)")))
		}
		return
	}
	if !p.header {
		p.header = true
		names := make([]string, 0, len(v.Lanes))
		for _, l := range v.Lanes {
			names = append(names, laneName(l))
		}
		p.line(fmt.Sprintf("Rendering %s on %s", framesLabel(v), joinLabels(names)))
	}
	for _, l := range v.Lanes {
		if !p.laneLine[l.ID] && known(l) {
			p.laneLine[l.ID] = true
			p.line(fmt.Sprintf("  %s renders with %s", laneName(l), laneWith(l, "%s")))
		}
	}
}

// line prints a line of its own (ending an open progress line first).
func (p *renderProgress) line(s string) {
	p.endLine()
	fmt.Fprintln(p.w, s)
}

// redraw replaces the progress line on a terminal (at most every 100 ms).
func (p *renderProgress) redraw(s string) {
	if time.Since(p.lastDraw) < progressInterval && p.open {
		return
	}
	n := utf8.RuneCountInString(s)
	fmt.Fprintf(p.w, "\r%s%s", s, strings.Repeat(" ", max(p.lastLen-n, 0)))
	p.lastLen, p.lastDraw, p.open = n, time.Now(), true
}

func (p *renderProgress) endLine() {
	if p.open {
		fmt.Fprintln(p.w)
		p.open, p.lastLen = false, 0
	}
}

func (p *renderProgress) finish() { p.endLine() }

// laneName is a lane's name, with "(this computer)" for this one.
func laneName(l render.LaneView) string {
	name := app.SafeText(l.Name, 64)
	if l.Here {
		name += " (this computer)"
	}
	return name
}

// laneWith describes a lane's Blender and device in format (one %s), or "".
func laneWith(l render.LaneView, format string) string {
	var with []string
	if l.Blender != "" {
		with = append(with, "Blender "+app.SafeText(l.Blender, 20))
	}
	if l.Device != "" {
		with = append(with, app.SafeText(l.Device, 160))
	}
	if len(with) == 0 {
		return ""
	}
	return fmt.Sprintf(format, strings.Join(with, ", "))
}

// remoteLanes names the lanes that aren't this computer.
func remoteLanes(v render.JobView) string {
	var names []string
	for _, l := range v.Lanes {
		if !l.Here {
			names = append(names, app.SafeText(l.Name, 64))
		}
	}
	return joinLabels(names)
}

// joinLabels lists names: "A", "A and B", "A, B and C".
func joinLabels(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// framesLabel is "frames 1-240" (or "frame 7").
func framesLabel(v render.JobView) string {
	if v.FramesTotal == 1 {
		return "frame " + app.SafeText(v.Frames, 80)
	}
	return "frames " + app.SafeText(v.Frames, 80)
}

// sendingLine describes the upload: every remote lane's bytes together.
func sendingLine(v render.JobView, file string) string {
	var sent, total int64
	var speed float64
	for _, l := range v.Lanes {
		if !l.Here {
			sent += l.BytesSent
			total += v.BytesTotal
			speed += l.BytesPerSec
		}
	}
	line := fmt.Sprintf("Sending %s (%s) to %s", file, app.FormatBytes(v.BytesTotal), remoteLanes(v))
	if total > 0 {
		line += fmt.Sprintf("  %d%%", min(max(sent*100/total, 0), 100))
	}
	if speed > 0 {
		line += "  " + app.FormatBytes(int64(speed)) + "/s"
	}
	return line
}

// frameLine is the redrawn progress line while frames render.
func frameLine(v render.JobView) string {
	line := fmt.Sprintf("%d of %d frames saved", v.FramesSaved, v.FramesTotal)
	if len(v.Lanes) == 1 {
		if l := v.Lanes[0]; l.CurrentFrame != nil {
			line += fmt.Sprintf("  rendering frame %d", *l.CurrentFrame)
			if l.FrameProgress > 0 {
				line += fmt.Sprintf(" (%d%%)", int(l.FrameProgress*100))
			}
		}
		return line
	}
	parts := make([]string, 0, len(v.Lanes))
	for _, l := range v.Lanes {
		parts = append(parts, fmt.Sprintf("%s %d", app.SafeText(l.Name, 32), l.FramesSaved))
	}
	return line + "  (" + strings.Join(parts, ", ") + ")"
}

// renderOutcome describes a finished job.
func renderOutcome(v render.JobView) string {
	took := ""
	if v.FinishedAt != nil {
		took = " in " + formatDuration(v.FinishedAt.Sub(v.StartedAt))
	}
	frames := fmt.Sprintf("%d frames", v.FramesSaved)
	if v.FramesSaved == 1 {
		frames = "1 frame"
	}
	var names []string
	for _, l := range v.Lanes {
		if l.FramesSaved > 0 || len(v.Lanes) == 1 {
			names = append(names, app.SafeText(l.Name, 64))
		}
	}
	return fmt.Sprintf("Rendered %s on %s%s. Saved in %s", frames, joinLabels(names), took, v.OutDir)
}

// formatDuration writes a duration as "45 s", "3 min 20 s" or "1 h 2 min".
func formatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0:
		return fmt.Sprintf("%d h %d min", h, m)
	case m > 0:
		return fmt.Sprintf("%d min %d s", m, s)
	}
	return fmt.Sprintf("%d s", s)
}

// renderCheck prints what a computer renders with ("" for this one).
func (c *cli) renderCheck(target string) int {
	ctx, stop, b, ok := c.openRenderBackend(false)
	if !ok {
		return exitFail
	}
	defer stop()
	defer b.Close()
	peerID := ""
	if target != "" {
		peer, _, err := findTarget(ctx, b, target, targetWait)
		if err != nil {
			c.errorf("%v", err)
			return exitFail
		}
		peerID = peer.ID
	}
	check, err := b.RenderCheck(ctx, peerID)
	if err != nil {
		c.errorf("%s", apiMessage(err))
		return exitFail
	}
	name := app.SafeText(check.Name, 64)
	switch {
	case check.Self && check.Enabled:
		c.printf("This computer (%s) renders for your trusted devices.\n", name)
	case check.Self:
		c.printf("This computer (%s): %s\n", name, app.SafeText(check.Reason, 300))
	case check.Enabled:
		c.printf("%s renders for this computer.\n", name)
	default:
		c.printf("%s doesn't render for this computer: %s\n", name, app.SafeText(check.Reason, 300))
	}
	c.printBlenders(check)
	if check.Busy {
		c.printf("It is rendering now.\n")
	}
	if check.Enabled {
		return exitOK
	}
	return exitFail
}

// printBlenders prints a check's Blender versions and GPUs.
func (c *cli) printBlenders(check app.RenderCheck) {
	for i, bl := range check.Blenders {
		label := "Blender:"
		if i > 0 {
			label = ""
		}
		line := app.SafeText(bl.Version, 40)
		if bl.Path != "" {
			line += " (" + bl.Path + ")"
		}
		c.printf("%-9s %s\n", label, line)
	}
	if len(check.Blenders) > 0 {
		gpu := "none: Cycles renders on the CPU"
		if len(check.Devices) > 0 {
			gpu = app.SafeText(strings.Join(check.Devices, ", "), 300)
		}
		c.printf("%-9s %s\n", "GPU:", gpu)
	}
}

// renderList prints the computers a render can use.
func (c *cli) renderList(jsonOutput bool) int {
	ctx, stop, b, ok := c.openRenderBackend(false)
	if !ok {
		return exitFail
	}
	defer stop()
	defer b.Close()
	if l, ephemeral := b.(localBackend); ephemeral {
		// A core of its own has only just started looking for devices.
		half := defaultDevWait / 2
		if sleepCtx(ctx, half) {
			_ = l.a.Refresh()
			sleepCtx(ctx, defaultDevWait-half)
		}
	}
	list, err := b.RenderCandidates(ctx)
	if err != nil {
		c.errorf("%s", apiMessage(err))
		return exitFail
	}
	if jsonOutput {
		data, _ := json.Marshal(list)
		c.printf("%s\n", data)
		return exitOK
	}
	c.printf("%-24s %-8s %-9s %s\n", "COMPUTER", "RENDERS", "BLENDER", "GPU OR WHY NOT")
	for _, check := range list {
		name := app.SafeText(check.Name, 40)
		if check.Self {
			name += " (this one)"
		}
		renders, blender, detail := "no", "", app.SafeText(check.Reason, 200)
		if check.Enabled {
			renders = "yes"
			detail = "CPU"
			if len(check.Devices) > 0 {
				detail = app.SafeText(strings.Join(check.Devices, ", "), 200)
			}
		}
		if len(check.Blenders) > 0 {
			blender = app.SafeText(check.Blenders[0].Version, 20)
		}
		c.printf("%-24s %-8s %-9s %s\n", name, renders, blender, detail)
	}
	return exitOK
}
