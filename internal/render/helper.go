package render

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"chimeralink/internal/fsutil"
	"chimeralink/internal/protocol"
)

// HelperPolicy is what the Helper needs from the settings. Its methods must be cheap
// and safe for concurrent use.
type HelperPolicy interface {
	RenderEnabled() bool
	IsTrusted(deviceID string) bool
	DeviceName() string
}

// HelperEvent tells about a job that started (its file arrived and Blender runs) or
// ended.
type HelperEvent struct {
	JobID     string
	Requester string // device ID
	File      string // the .blend file's name (from the requester: display only)
	Started   bool
	State     protocol.RenderState // when it ended
	Reason    string
}

// HelperOptions configures a Helper.
type HelperOptions struct {
	Finder   *Finder
	Policy   HelperPolicy
	WorkDir  string                 // jobs go in <WorkDir>/jobs
	PeerName func(id string) string // a device's name for the log; nil: its short ID
	// SelfID is this device's ID: its own renders (through LocalClient) pass the
	// render_enabled and trust checks.
	SelfID  string
	OnEvent func(HelperEvent)    // called without locks held; may be nil
	Logf    func(string, ...any) // may be nil
}

// Helper serves render jobs to the devices that may use this computer (the
// peer.RenderHandler of docs/SPEC.md §9.4). Safe for concurrent use.
type Helper struct {
	o       HelperOptions
	jobsDir string

	// Timings and limits (tests shorten them).
	uploadWait  time.Duration // the upload must start this soon after the offer
	idleLimit   time.Duration // a job without its requester's requests for this long ends
	pollWait    time.Duration // longest long-poll
	sweepEvery  time.Duration
	maxFrameArg int // bytes of one -f argument
	freeSpace   func(dir string) (uint64, error)
	spareBytes  uint64 // free space needed on top of the file

	mu     sync.Mutex
	jobs   map[string]*helperJob
	closed bool
	stop   chan struct{}
	wg     sync.WaitGroup
}

type helperJob struct {
	id, requester, name, token, version, format string
	size                                        int64
	frames                                      []int
	want                                        map[int]bool
	dir                                         string

	// Guarded by Helper.mu.
	queue       []int         // frames given but not yet handed to Blender
	kick        chan struct{} // wakes the worker when frames are queued (buffered 1)
	state       protocol.RenderState
	reason      string
	rev         uint64
	changed     chan struct{} // closed and replaced on every change
	done        []protocol.RenderFrame
	files       map[int]string // finished frame → file name in out/
	current     *int
	progress    float64
	progressAt  time.Time
	blender     string
	device      string
	engine      string
	notes       []string
	lastContact time.Time
	acceptedAt  time.Time
	uploading   bool
	cancel      context.CancelFunc
	finished    chan struct{} // closed when the render goroutine returned
	started     bool          // the "started" event was sent

	// Only the render goroutine uses these.
	lastError string   // from "CHIMERALINK ERROR"
	errorLine string   // the last line mentioning an error
	tail      []string // the last lines of output
}

// NewHelper returns a Helper; call Start before serving.
func NewHelper(o HelperOptions) *Helper {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return &Helper{
		o:           o,
		jobsDir:     filepath.Join(o.WorkDir, "jobs"),
		uploadWait:  2 * time.Minute,
		idleLimit:   30 * time.Minute,
		pollWait:    20 * time.Second,
		sweepEvery:  30 * time.Second,
		maxFrameArg: 16 << 10,
		freeSpace:   fsutil.FreeSpace,
		spareBytes:  1 << 30,
		jobs:        make(map[string]*helperJob),
		stop:        make(chan struct{}),
	}
}

// Start removes the job files a previous run left behind and starts the sweeper.
func (h *Helper) Start() {
	_ = os.RemoveAll(h.jobsDir)
	h.wg.Go(h.sweeper)
}

// Close stops every job, waits for Blender to exit and deletes the job files.
func (h *Helper) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	close(h.stop)
	var waits []chan struct{}
	for _, j := range h.jobs {
		if j.cancel != nil {
			j.cancel()
		}
		if j.finished != nil {
			waits = append(waits, j.finished)
		}
		h.endLocked(j, protocol.RenderCancelled, "ChimeraLink stopped on "+h.name()+".")
	}
	h.mu.Unlock()
	deadline := time.After(killGrace + 5*time.Second)
	for _, w := range waits {
		select {
		case <-w:
		case <-deadline:
		}
	}
	h.wg.Wait()
	_ = os.RemoveAll(h.jobsDir)
}

// Active reports whether a job's file is arriving or Blender renders (an idle job, which
// waits for more frames, doesn't count).
func (h *Helper) Active() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, j := range h.jobs {
		if j.state == protocol.RenderRendering || j.state == protocol.RenderWaiting && j.uploading {
			return true
		}
	}
	return false
}

// SettingsChanged stops the running jobs of other devices when rendering was turned off
// (this device's own renders don't need it on).
func (h *Helper) SettingsChanged() {
	if h.o.Policy.RenderEnabled() {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, j := range h.jobs {
		if !j.state.Final() && !h.own(j) {
			if j.cancel != nil {
				j.cancel()
			}
			h.endLocked(j, protocol.RenderCancelled, "Rendering was turned off on "+h.name()+".")
		}
	}
}

func (h *Helper) name() string { return h.o.Policy.DeviceName() }

// own reports a render this device asked for itself (through LocalClient).
func (h *Helper) own(j *helperJob) bool {
	return h.o.SelfID != "" && j.requester == h.o.SelfID
}

func (h *Helper) peerName(id string) string {
	if h.o.PeerName != nil {
		if n := h.o.PeerName(id); n != "" {
			return n
		}
	}
	if len(id) >= 8 {
		return strings.ToUpper(id[:4] + "-" + id[4:8])
	}
	return id
}

// refusal says why this computer doesn't render for senderID now ("" when it does).
// This device's own renders always may.
func (h *Helper) refusal(senderID string) string {
	switch {
	case h.o.SelfID != "" && senderID == h.o.SelfID:
		return ""
	case !h.o.Policy.RenderEnabled():
		return h.name() + " doesn't render for other devices. Turn on rendering there with: chimeralink config set render_enabled on"
	case !h.o.Policy.IsTrusted(senderID):
		return h.name() + " only renders for trusted devices."
	}
	return ""
}

// noBlender explains a failed search for Blender.
func (h *Helper) noBlender(err error) string {
	if errors.Is(err, ErrNoBlender) {
		return "Blender isn't installed on " + h.name() + "."
	}
	return capitalize(err.Error()) + " (on " + h.name() + ")."
}

// RenderInfo answers GET /api/v1/render.
func (h *Helper) RenderInfo(ctx context.Context, senderID string) protocol.RenderInfo {
	if !h.o.Policy.IsTrusted(senderID) && (h.o.SelfID == "" || senderID != h.o.SelfID) {
		return protocol.RenderInfo{Reason: h.name() + " only renders for trusted devices."}
	}
	info := protocol.RenderInfo{Busy: h.busy()}
	if r := h.refusal(senderID); r != "" {
		info.Reason = r
	}
	installs, err := h.o.Finder.Installs(ctx)
	if err != nil {
		if info.Reason == "" {
			info.Reason = h.noBlender(err)
		}
		return info
	}
	for _, in := range installs {
		info.Blenders = append(info.Blenders, in.Version.String())
	}
	if devices, err := h.o.Finder.Devices(ctx, installs[0]); err == nil {
		info.Devices = devices
	}
	info.Enabled = info.Reason == ""
	return info
}

// busy reports whether a job waits for its file or renders.
func (h *Helper) busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.busyLocked()
}

func (h *Helper) busyLocked() bool {
	for _, j := range h.jobs {
		if !j.state.Final() {
			return true
		}
	}
	return false
}

// HandleRenderOffer decides on a render offer (docs/SPEC.md §9.4).
func (h *Helper) HandleRenderOffer(ctx context.Context, senderID string, offer *protocol.RenderOffer) (int, protocol.OfferResponse) {
	if err := protocol.ValidateRenderOffer(offer); err != nil {
		return http.StatusBadRequest, protocol.OfferResponse{Status: protocol.StatusError, Reason: "invalid render offer: " + err.Error()}
	}
	declined := func(reason string) (int, protocol.OfferResponse) {
		return http.StatusOK, protocol.OfferResponse{Status: protocol.StatusDeclined, Reason: reason}
	}
	if r := h.refusal(senderID); r != "" {
		return declined(r)
	}
	if _, err := h.o.Finder.Installs(ctx); err != nil {
		return declined(h.noBlender(err))
	}
	if err := os.MkdirAll(h.jobsDir, 0o700); err != nil {
		h.o.Logf("render: can't create %s: %v", h.jobsDir, err)
		return declined("Not enough disk space on " + h.name() + ".")
	}
	if free, err := h.freeSpace(h.jobsDir); err == nil && free < uint64(offer.BlendSize)+h.spareBytes {
		return declined("Not enough disk space on " + h.name() + ".")
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return http.StatusOK, protocol.OfferResponse{Status: protocol.StatusBusy, Reason: h.name() + " is busy - try again in a moment"}
	case h.jobs[offer.JobID] != nil:
		return http.StatusBadRequest, protocol.OfferResponse{Status: protocol.StatusError, Reason: "duplicate job ID"}
	case h.busyLocked():
		return http.StatusOK, protocol.OfferResponse{Status: protocol.StatusBusy, Reason: h.name() + " is already rendering."}
	}
	dir := filepath.Join(h.jobsDir, offer.JobID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		h.o.Logf("render: can't create %s: %v", dir, err)
		return declined("Not enough disk space on " + h.name() + ".")
	}
	frames := protocol.FrameList(offer.Frames)
	want := make(map[int]bool, len(frames))
	for _, f := range frames {
		want[f] = true
	}
	now := time.Now()
	j := &helperJob{
		id: offer.JobID, requester: senderID, name: offer.Name, token: protocol.NewID(),
		version: offer.BlendVersion, format: offer.Format, size: offer.BlendSize,
		frames: frames, want: want, dir: dir, queue: slices.Clone(frames), kick: make(chan struct{}, 1),
		state: protocol.RenderWaiting, changed: make(chan struct{}), files: make(map[int]string),
		lastContact: now, acceptedAt: now,
	}
	h.jobs[j.id] = j
	h.o.Logf("render: %s offered %s (%d frames)", h.peerName(senderID), cleanLine(offer.Name, 100), len(frames))
	return http.StatusOK, protocol.OfferResponse{Status: protocol.StatusAccepted, Token: j.token}
}

// jobLocked returns senderID's job id and records the contact; nil when there is none.
func (h *Helper) jobLocked(senderID, id string) *helperJob {
	j := h.jobs[id]
	if j == nil || j.requester != senderID {
		return nil
	}
	j.lastContact = time.Now()
	return j
}

// HandleRenderUpload stores a job's .blend file and starts Blender.
func (h *Helper) HandleRenderUpload(ctx context.Context, senderID, jobID, token string, body io.Reader, size int64) (int, protocol.RenderStatus) {
	fail := func(code int, reason string) (int, protocol.RenderStatus) {
		return code, protocol.RenderStatus{State: protocol.RenderFailed, Reason: reason}
	}
	h.mu.Lock()
	j := h.jobLocked(senderID, jobID)
	switch {
	case j == nil:
		h.mu.Unlock()
		return fail(http.StatusNotFound, "unknown render job")
	case token == "" || token != j.token:
		h.mu.Unlock()
		return fail(http.StatusForbidden, "invalid upload token")
	case j.state != protocol.RenderWaiting || j.uploading:
		h.mu.Unlock()
		return fail(http.StatusConflict, "the file was already sent")
	case size != j.size:
		h.mu.Unlock()
		return fail(http.StatusBadRequest, "the file isn't the size the offer gave")
	}
	j.uploading = true
	h.mu.Unlock()

	path := filepath.Join(j.dir, "job.blend")
	err := receiveFile(path, body, size)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.jobs[jobID] != j || j.state != protocol.RenderWaiting {
		// Cancelled while the file arrived.
		return fail(http.StatusConflict, "the render job was cancelled")
	}
	j.uploading = false
	if err != nil {
		h.o.Logf("render: receiving %s from %s failed: %v", cleanLine(j.name, 100), h.peerName(senderID), err)
		h.endLocked(j, protocol.RenderFailed, "The file didn't arrive completely.")
		return fail(http.StatusBadRequest, "The file didn't arrive completely.")
	}
	rctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.finished = make(chan struct{})
	j.state = protocol.RenderRendering
	h.changedLocked(j)
	go h.worker(rctx, j)
	return http.StatusOK, h.statusLocked(j, 0)
}

// HandleRenderAddFrames gives a job more frames (docs/SPEC.md §9.4): valid frames it
// doesn't have yet, within the per-job limits. The job renders them after the ones it
// has.
func (h *Helper) HandleRenderAddFrames(_ context.Context, senderID, jobID string, frames []protocol.FrameRange) (int, protocol.RenderStatus) {
	fail := func(code int, reason string) (int, protocol.RenderStatus) {
		return code, protocol.RenderStatus{State: protocol.RenderFailed, Reason: reason}
	}
	if err := protocol.ValidFrameRanges(frames); err != nil {
		return fail(http.StatusBadRequest, "invalid frames: "+err.Error())
	}
	list := protocol.FrameList(frames)
	h.mu.Lock()
	defer h.mu.Unlock()
	j := h.jobLocked(senderID, jobID)
	switch {
	case j == nil:
		return fail(http.StatusNotFound, "unknown render job")
	case j.state.Final():
		return fail(http.StatusConflict, "the render job has ended")
	case len(j.frames)+len(list) > protocol.MaxRenderFrames:
		return fail(http.StatusBadRequest, fmt.Sprintf("too many frames (at most %d per job)", protocol.MaxRenderFrames))
	}
	for _, f := range list {
		if j.want[f] {
			return fail(http.StatusBadRequest, fmt.Sprintf("frame %d was given already", f))
		}
	}
	for _, f := range list {
		j.want[f] = true
	}
	j.frames = append(j.frames, list...)
	j.queue = append(j.queue, list...)
	if j.state == protocol.RenderIdle {
		j.state = protocol.RenderRendering
	}
	h.changedLocked(j)
	select {
	case j.kick <- struct{}{}:
	default:
	}
	return http.StatusOK, h.statusLocked(j, len(j.done))
}

// receiveFile writes exactly size bytes of body to a new file at path.
func receiveFile(path string, body io.Reader, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(body, size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("got %d of %d bytes", n, size)
	}
	return err
}

// worker renders a job's frames as they are given (its own goroutine, from the upload
// until the job ends): Blender runs for the queued frames, and the job is idle while
// none are left.
func (h *Helper) worker(ctx context.Context, j *helperJob) {
	defer close(j.finished)
	h.emit(HelperEvent{JobID: j.id, Requester: j.requester, File: j.name, Started: true})
	h.mu.Lock()
	j.started = true
	h.mu.Unlock()
	h.o.Logf("render: rendering %s for %s", cleanLine(j.name, 100), h.peerName(j.requester))

	run, reason := h.prepare(ctx, j)
	for reason == "" {
		h.mu.Lock()
		if j.state.Final() {
			h.mu.Unlock()
			return
		}
		frames := j.queue
		j.queue = nil
		if len(frames) == 0 {
			j.state, j.current = protocol.RenderIdle, nil
			h.changedLocked(j)
		}
		h.mu.Unlock()
		if len(frames) == 0 {
			select {
			case <-j.kick:
				continue
			case <-ctx.Done():
				return
			}
		}
		slices.Sort(frames)
		var state protocol.RenderState
		state, reason = h.renderFrames(ctx, j, run, frames)
		if state == protocol.RenderCancelled {
			return
		}
	}
	h.mu.Lock()
	if !j.state.Final() {
		h.endLocked(j, protocol.RenderFailed, reason)
	}
	h.mu.Unlock()
}

// jobFiles is what every Blender run of a job uses.
type jobFiles struct {
	program, blend, script, cfg string
}

// prepare picks Blender and writes the job's setup files. A non-empty reason means the
// job can't render.
func (h *Helper) prepare(ctx context.Context, j *helperJob) (jobFiles, string) {
	installs, err := h.o.Finder.Installs(ctx)
	if err != nil {
		return jobFiles{}, h.noBlender(err)
	}
	blend := filepath.Join(j.dir, "job.blend")
	fileVersion, known := ParseShortVersion(j.version)
	if !known {
		fileVersion, known = ReadBlendVersion(blend)
	}
	pick, older := Pick(installs, fileVersion, known)
	h.mu.Lock()
	j.blender = pick.Version.String()
	if older {
		j.notes = append(j.notes, fmt.Sprintf("%s has Blender %s, older than the file's %s; it may not open it correctly.",
			h.name(), pick.Version.Short(), fileVersion.Short()))
	}
	h.changedLocked(j)
	h.mu.Unlock()

	failed := "Couldn't prepare the render on " + h.name() + "."
	out, extra := filepath.Join(j.dir, "out"), filepath.Join(j.dir, "extra")
	for _, d := range []string{out, extra} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return jobFiles{}, failed
		}
	}
	script, err := writeScriptTo(j.dir, "setup.py")
	if err != nil {
		return jobFiles{}, failed
	}
	cfg, _ := json.Marshal(map[string]string{"out_dir": out, "extra_dir": extra, "format": j.format})
	cfgPath := filepath.Join(j.dir, "setup.json")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return jobFiles{}, failed
	}
	return jobFiles{program: pick.Path, blend: blend, script: script, cfg: cfgPath}, ""
}

// renderFrames runs Blender for every batch of frames. It returns RenderRendering when
// they were all rendered, RenderCancelled when the job was stopped, else RenderFailed
// with the reason.
func (h *Helper) renderFrames(ctx context.Context, j *helperJob, jf jobFiles, frames []int) (protocol.RenderState, string) {
	for _, batch := range frameBatches(frames, h.maxFrameArg) {
		run := blenderRun{
			program: jf.program,
			args: []string{"-b", "-Y", "--factory-startup", jf.blend,
				"--python-exit-code", "3", "--python", jf.script,
				"-f", batch.arg, "--", jf.cfg},
			dir:         j.dir,
			lowPriority: true,
			onLine:      func(line string) { h.onLine(j, line) },
		}
		code, err := run.run(ctx)
		if ctx.Err() != nil {
			return protocol.RenderCancelled, ""
		}
		if err != nil {
			h.o.Logf("render: %v", err)
			return protocol.RenderFailed, "Blender didn't start on " + h.name() + "."
		}
		missing := h.missing(j, batch.frames)
		if code == 0 && missing < 0 {
			continue
		}
		h.o.Logf("render: Blender stopped with exit code %d; its last lines:\n%s", code, strings.Join(j.tail, "\n"))
		switch {
		case j.lastError != "":
			return protocol.RenderFailed, j.lastError
		case j.errorLine != "":
			return protocol.RenderFailed, j.errorLine
		case code != 0:
			return protocol.RenderFailed, fmt.Sprintf("Blender stopped (exit code %d).", code)
		}
		return protocol.RenderFailed, fmt.Sprintf("Blender didn't render frame %d.", missing)
	}
	return protocol.RenderRendering, ""
}

// missing returns the first of frames that isn't finished, or -1.
func (h *Helper) missing(j *helperJob, frames []int) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, f := range frames {
		if _, ok := j.files[f]; !ok {
			return f
		}
	}
	return -1
}

// Lines Blender prints while it renders.
var (
	fraLine     = regexp.MustCompile(`\bFra:\s*(\d+)`)
	cyclesLine  = regexp.MustCompile(`\bSample (\d+)/(\d+)`)
	eeveeLine   = regexp.MustCompile(`\bRendering (\d+) / (\d+) samples`)
	frameFile   = regexp.MustCompile(`^frame_(\d+)\.([A-Za-z0-9]{1,8})$`)
	errorWord   = regexp.MustCompile(`(?i)\berror\b`)
	tailLines   = 40
	maxNotes    = 10
	progressGap = 250 * time.Millisecond
)

// onLine reads one line of Blender's output.
func (h *Helper) onLine(j *helperJob, raw string) {
	line := cleanLine(raw, 500)
	if line == "" {
		return
	}
	j.tail = append(j.tail, line)
	if len(j.tail) > tailLines {
		j.tail = j.tail[len(j.tail)-tailLines:]
	}
	if rest, ok := strings.CutPrefix(line, "CHIMERALINK "); ok {
		what, arg, _ := strings.Cut(rest, " ")
		h.onChimeraLine(j, what, strings.TrimSpace(arg))
		return
	}
	if errorWord.MatchString(line) && !strings.Contains(line, "Not freed memory blocks") {
		j.errorLine = line
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := false
	if m := fraLine.FindStringSubmatch(line); m != nil {
		if f, err := strconv.Atoi(m[1]); err == nil && j.want[f] && (j.current == nil || *j.current != f) {
			j.current, j.progress, changed = &f, 0, true
		}
	}
	m := cyclesLine.FindStringSubmatch(line)
	if m == nil {
		m = eeveeLine.FindStringSubmatch(line)
	}
	if m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if b > 0 && a >= 0 && a <= b {
			j.progress = float64(a) / float64(b)
			if time.Since(j.progressAt) >= progressGap {
				changed = true
			}
		}
	}
	if changed {
		j.progressAt = time.Now()
		h.changedLocked(j)
	}
}

// onChimeraLine reads a "CHIMERALINK <what> <arg>" line from the setup script.
func (h *Helper) onChimeraLine(j *helperJob, what, arg string) {
	if what == "ERROR" {
		j.lastError = cleanLine(arg, 300)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch what {
	case "DEVICE":
		j.device = cleanLine(arg, 160)
	case "ENGINE":
		j.engine = cleanLine(arg, 40)
	case "NOTE":
		if n := cleanLine(arg, 300); n != "" && !slices.Contains(j.notes, n) && len(j.notes) < maxNotes {
			j.notes = append(j.notes, n)
		}
	case "START":
		if f, err := strconv.Atoi(arg); err == nil && j.want[f] {
			j.current, j.progress = &f, 0
		}
	case "FRAME":
		num, name, _ := strings.Cut(arg, " ")
		f, err := strconv.Atoi(num)
		if err != nil || !j.want[f] {
			return
		}
		if _, dup := j.files[f]; dup {
			return
		}
		m := frameFile.FindStringSubmatch(name)
		if m == nil {
			return
		}
		if n, err := strconv.Atoi(m[1]); err != nil || n != f {
			return
		}
		fi, err := os.Lstat(filepath.Join(j.dir, "out", name))
		if err != nil || !fi.Mode().IsRegular() {
			return
		}
		j.files[f] = name
		j.done = append(j.done, protocol.RenderFrame{Frame: f, Size: fi.Size(), Ext: "." + strings.ToLower(m[2])})
		j.current = nil
	default:
		return
	}
	h.changedLocked(j)
}

// changedLocked marks a change of j: long-polls answer.
func (h *Helper) changedLocked(j *helperJob) {
	j.rev++
	close(j.changed)
	j.changed = make(chan struct{})
}

// endLocked gives j its final state.
func (h *Helper) endLocked(j *helperJob, state protocol.RenderState, reason string) {
	if j.state.Final() {
		return
	}
	j.state, j.reason, j.current, j.uploading = state, reason, nil, false
	h.changedLocked(j)
	h.o.Logf("render: %s for %s ended (%s, %d frames rendered): %s", cleanLine(j.name, 100), h.peerName(j.requester), state, len(j.done), reason)
	if j.started {
		ev := HelperEvent{JobID: j.id, Requester: j.requester, File: j.name, State: state, Reason: reason}
		go h.emit(ev)
	}
}

func (h *Helper) emit(ev HelperEvent) {
	if h.o.OnEvent != nil {
		h.o.OnEvent(ev)
	}
}

// statusLocked describes j with its finished frames from index from on.
func (h *Helper) statusLocked(j *helperJob, from int) protocol.RenderStatus {
	from = min(max(from, 0), len(j.done))
	to := min(from+protocol.MaxRenderStatusFrames, len(j.done))
	st := protocol.RenderStatus{
		State: j.state, Reason: j.reason, Rev: j.rev,
		Blender: j.blender, Device: j.device, Engine: j.engine, Notes: slices.Clone(j.notes),
		FramesTotal: len(j.frames), FramesDone: len(j.done), From: from,
		Frames: slices.Clone(j.done[from:to]), Progress: j.progress,
	}
	if j.current != nil {
		f := *j.current
		st.CurrentFrame = &f
	}
	return st
}

// HandleRenderStatus answers a status long-poll: at once when the job changed after
// rev, else when it changes or after pollWait. ok is false for an unknown job.
func (h *Helper) HandleRenderStatus(ctx context.Context, senderID, jobID string, rev uint64, from int) (protocol.RenderStatus, bool) {
	h.mu.Lock()
	j := h.jobLocked(senderID, jobID)
	if j == nil {
		h.mu.Unlock()
		return protocol.RenderStatus{}, false
	}
	timer := time.NewTimer(h.pollWait)
	defer timer.Stop()
wait:
	for j.rev <= rev {
		ch := j.changed
		h.mu.Unlock()
		select {
		case <-ch:
			h.mu.Lock()
		case <-timer.C:
			h.mu.Lock()
			break wait
		case <-ctx.Done():
			h.mu.Lock()
			break wait
		case <-h.stop:
			h.mu.Lock()
			break wait
		}
		if h.jobs[jobID] != j {
			h.mu.Unlock()
			return protocol.RenderStatus{}, false
		}
	}
	j.lastContact = time.Now()
	st := h.statusLocked(j, from)
	h.mu.Unlock()
	return st, true
}

// OpenRenderFrame opens a finished frame's file for its job's requester.
func (h *Helper) OpenRenderFrame(senderID, jobID string, frame int) (io.ReadCloser, int64, bool) {
	h.mu.Lock()
	j := h.jobLocked(senderID, jobID)
	var name string
	if j != nil {
		name = j.files[frame]
	}
	h.mu.Unlock()
	if name == "" {
		return nil, 0, false
	}
	path := filepath.Join(j.dir, "out", name)
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, 0, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		_ = f.Close()
		return nil, 0, false
	}
	return f, after.Size(), true
}

// HandleRenderCancel stops a job and deletes its files.
func (h *Helper) HandleRenderCancel(senderID, jobID string) bool {
	h.mu.Lock()
	j := h.jobLocked(senderID, jobID)
	if j == nil {
		h.mu.Unlock()
		return false
	}
	delete(h.jobs, jobID)
	h.stopLocked(j, "Cancelled by "+h.peerName(senderID)+".")
	h.mu.Unlock()
	return true
}

// stopLocked ends j if it still runs and deletes its folder once Blender exited.
func (h *Helper) stopLocked(j *helperJob, reason string) {
	if j.cancel != nil {
		j.cancel()
	}
	h.endLocked(j, protocol.RenderCancelled, reason)
	if h.closed {
		return // Close deletes every job's folder once Blender exited
	}
	finished := j.finished
	dir := j.dir
	h.wg.Go(func() {
		if finished != nil {
			select {
			case <-finished:
			case <-time.After(killGrace + 5*time.Second):
			}
		}
		_ = os.RemoveAll(dir)
	})
}

// sweeper drops jobs whose file never came and jobs whose requester went away.
func (h *Helper) sweeper() {
	t := time.NewTicker(h.sweepEvery)
	defer t.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-t.C:
		}
		h.sweep(time.Now())
	}
}

func (h *Helper) sweep(now time.Time) {
	enabled := h.o.Policy.RenderEnabled()
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, j := range h.jobs {
		switch {
		case j.state == protocol.RenderWaiting && !j.uploading && now.Sub(j.acceptedAt) > h.uploadWait:
			delete(h.jobs, id)
			h.stopLocked(j, "The upload did not start in time")
		case now.Sub(j.lastContact) > h.idleLimit:
			delete(h.jobs, id)
			h.stopLocked(j, h.peerName(j.requester)+" went away.")
		case !enabled && !j.state.Final() && !h.own(j):
			if j.cancel != nil {
				j.cancel()
			}
			h.endLocked(j, protocol.RenderCancelled, "Rendering was turned off on "+h.name()+".")
		}
	}
}

// frameBatch is one run of Blender: the -f argument and its frames.
type frameBatch struct {
	arg    string
	frames []int
}

// frameBatches writes sorted frames in Blender's -f syntax ("1..240,250"), split so
// that no argument is longer than limit bytes.
func frameBatches(frames []int, limit int) []frameBatch {
	var out []frameBatch
	var cur frameBatch
	var b strings.Builder
	for i := 0; i < len(frames); {
		j := i
		for j+1 < len(frames) && frames[j+1] == frames[j]+1 {
			j++
		}
		item := strconv.Itoa(frames[i])
		if j > i {
			item += ".." + strconv.Itoa(frames[j])
		}
		if b.Len() > 0 && b.Len()+1+len(item) > limit {
			cur.arg = b.String()
			out = append(out, cur)
			cur, b = frameBatch{}, strings.Builder{}
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(item)
		cur.frames = append(cur.frames, frames[i:j+1]...)
		i = j + 1
	}
	if b.Len() > 0 {
		cur.arg = b.String()
		out = append(out, cur)
	}
	return out
}

// capitalize upper-cases the first letter of s.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
