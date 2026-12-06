package render

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"chimeralink/internal/peer"
	"chimeralink/internal/protocol"
)

// JobState is the state of a render job this computer started.
type JobState string

const (
	JobPreparing JobState = "preparing" // reading and packing the file
	JobSending   JobState = "sending"   // the file goes to the computers
	JobRendering JobState = "rendering" // a computer renders; frames arrive
	JobDone      JobState = "done"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

// Final reports whether s is a final state.
func (s JobState) Final() bool { return s == JobDone || s == JobFailed || s == JobCancelled }

// LaneState is the state of one computer's part of a render job.
type LaneState string

const (
	LaneStarting  LaneState = "starting"  // waiting for its first frames, or offering them
	LaneSending   LaneState = "sending"   // the file goes to the computer
	LaneRendering LaneState = "rendering" // it renders frames
	LaneIdle      LaneState = "idle"      // its frames are rendered; it waits for more
	LaneDone      LaneState = "done"      // the render is complete
	LaneFailed    LaneState = "failed"    // it stopped; its unsaved frames went to the others
)

// Final reports whether s is a final state.
func (s LaneState) Final() bool { return s == LaneDone || s == LaneFailed }

// LaneView describes one computer's part of a render job.
type LaneView struct {
	ID             string            `json:"id"` // the device ID
	Name           string            `json:"name"`
	Platform       protocol.Platform `json:"platform"`
	Here           bool              `json:"here"` // this computer
	State          LaneState         `json:"state"`
	Reason         string            `json:"reason,omitempty"`
	Blender        string            `json:"blender,omitempty"`
	Device         string            `json:"device,omitempty"`
	FramesRendered int               `json:"frames_rendered"`
	FramesSaved    int               `json:"frames_saved"`
	CurrentFrame   *int              `json:"current_frame,omitempty"`
	FrameProgress  float64           `json:"frame_progress"`
	BytesSent      int64             `json:"bytes_sent"`
	BytesPerSec    float64           `json:"bytes_per_sec"`
	SecPerFrame    float64           `json:"sec_per_frame"`
	Saved          string            `json:"saved"` // frames saved from it (protocol.FormatFrames)
	Chunk          string            `json:"chunk"` // frames it has been given and not yet saved
}

// JobView describes a render job this computer started (the RenderJobView of
// docs/SPEC.md §9.6).
type JobView struct {
	ID             string     `json:"id"`
	File           string     `json:"file"`
	Path           string     `json:"path"`
	Frames         string     `json:"frames"` // "1-240", once known
	State          JobState   `json:"state"`
	Reason         string     `json:"reason,omitempty"`
	FramesTotal    int        `json:"frames_total"`
	FramesRendered int        `json:"frames_rendered"`
	FramesSaved    int        `json:"frames_saved"`
	BytesTotal     int64      `json:"bytes_total"`
	OutDir         string     `json:"out_dir,omitempty"`
	LocalBlender   string     `json:"local_blender,omitempty"`
	Engine         string     `json:"engine,omitempty"`
	Notes          []string   `json:"notes"`
	Lanes          []LaneView `json:"lanes"`
	StartedAt      time.Time  `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	Rev            uint64     `json:"rev"`
}

// Request asks for a render on other computers (and this one).
type Request struct {
	PeerIDs []string              // the helpers
	Here    bool                  // this computer renders too
	Path    string                // the .blend file (absolute)
	Frames  []protocol.FrameRange // nil: the scene's frames
	Format  string                // a protocol.RenderFormat* name, or "" for the scene's
	OutDir  string                // "" makes "<download dir>/<name> frames"
	NoPack  bool                  // send the file as it is
}

// InputError is a problem with a Request (HTTP 400 in the local API).
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

func inputErr(format string, args ...any) error {
	return &InputError{Msg: fmt.Sprintf(format, args...)}
}

// Client is the part of *peer.Client that a requester uses (and LocalClient, which
// reaches this computer's own Helper).
type Client interface {
	RenderInfo(ctx context.Context, addr, expectedID string) (protocol.RenderInfo, error)
	RenderOffer(ctx context.Context, addr, expectedID string, offer *protocol.RenderOffer) (protocol.OfferResponse, error)
	RenderUpload(ctx context.Context, addr, expectedID, jobID, token string, body io.Reader, size int64) (protocol.RenderStatus, error)
	RenderAddFrames(ctx context.Context, addr, expectedID, jobID string, frames []protocol.FrameRange) (protocol.RenderStatus, error)
	RenderStatus(ctx context.Context, addr, expectedID, jobID string, rev uint64, from int) (protocol.RenderStatus, error)
	RenderFrame(ctx context.Context, addr, expectedID, jobID string, frame int) (io.ReadCloser, int64, error)
	RenderCancel(ctx context.Context, addr, expectedID, jobID string) error
}

var _ Client = (*peer.Client)(nil)

// RequestsOptions configures Requests.
type RequestsOptions struct {
	Finder *Finder
	Client Client // other devices, over the network
	// Local reaches this computer's own Helper (Helper.LocalClient); nil when this core
	// can't render itself (an ephemeral core).
	Local       Client
	SelfID      string
	Self        func() (name string, platform protocol.Platform)
	Lookup      func(id string) (protocol.DeviceInfo, []string, bool) // online devices
	IsTrusted   func(id string) bool
	DownloadDir func() string
	WorkDir     string        // packed copies go in <WorkDir>/requests
	OnChange    func(JobView) // every change (progress at most 4 times a second); may be nil
	Logf        func(string, ...any)
}

// Requests runs the render jobs this computer starts. Safe for concurrent use.
type Requests struct {
	o RequestsOptions

	// Timings (tests shorten them).
	retryFor     time.Duration // network failures are retried this long
	retryEvery   time.Duration
	pollTimeout  time.Duration // one status long-poll
	stallTimeout time.Duration // a frame download that receives nothing this long fails
	idleCheck    time.Duration // how often a lane without frames checks on its helper
	chunkTime    float64       // seconds of rendering a lane is given at a time

	mu     sync.Mutex
	jobs   map[string]*reqJob
	order  []string // oldest first
	closed bool
	wg     sync.WaitGroup
}

type reqJob struct {
	id     string
	req    Request
	cancel context.CancelFunc

	cancelled atomic.Bool

	mu        sync.Mutex
	view      JobView
	published time.Time
	trailing  *time.Timer // publishes a change that came too soon after the last one
}

// NewRequests returns an empty Requests.
func NewRequests(o RequestsOptions) *Requests {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Self == nil {
		o.Self = func() (string, protocol.Platform) { return "This computer", protocol.PlatformOther }
	}
	return &Requests{
		o:            o,
		retryFor:     5 * time.Minute,
		retryEvery:   2 * time.Second,
		pollTimeout:  45 * time.Second,
		stallTimeout: 60 * time.Second,
		idleCheck:    60 * time.Second,
		chunkTime:    90,
		jobs:         make(map[string]*reqJob),
	}
}

// CleanStale removes packed copies older than two days that a crash left behind.
func (r *Requests) CleanStale() {
	dir := filepath.Join(r.o.WorkDir, "requests")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 48*time.Hour {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// Start checks req and starts the job; it returns the job's ID.
func (r *Requests) Start(req Request) (string, error) {
	var lanes []LaneView
	seen := map[string]bool{}
	for _, id := range req.PeerIDs {
		switch {
		case !protocol.ValidDeviceID(id):
			return "", inputErr("That isn't a device ID.")
		case id == r.o.SelfID:
			req.Here = true // this computer, named as a helper
			continue
		case seen[id]:
			continue
		}
		seen[id] = true
		info, _, online := r.o.Lookup(id)
		if !online {
			return "", inputErr("That device isn't online.")
		}
		name := info.Name
		if name == "" {
			name = "That device"
		}
		if !r.o.IsTrusted(id) {
			return "", inputErr("%s isn't a trusted device. Rendering uses only trusted devices: run chimeralink trust %q here, and trust this computer there.", name, name)
		}
		lanes = append(lanes, LaneView{ID: id, Name: name, Platform: info.Platform, State: LaneStarting})
	}
	if req.Here {
		if r.o.Local == nil {
			return "", inputErr("This computer can't render from here: start the ChimeraLink app, then try again.")
		}
		name, platform := r.o.Self()
		lanes = append([]LaneView{{ID: r.o.SelfID, Name: name, Platform: platform, Here: true, State: LaneStarting}}, lanes...)
	}
	if len(lanes) == 0 {
		return "", inputErr("Choose at least one computer to render on.")
	}
	if !filepath.IsAbs(req.Path) {
		return "", inputErr("Give the file's full path.")
	}
	base := filepath.Base(req.Path)
	if !protocol.ValidRenderName(base) {
		return "", inputErr("%s isn't a Blender file (its name must end in .blend).", base)
	}
	fi, err := os.Stat(req.Path)
	switch {
	case err != nil:
		return "", inputErr("Can't open %s.", base)
	case !fi.Mode().IsRegular():
		return "", inputErr("%s isn't a file.", base)
	case fi.Size() < 1:
		return "", inputErr("%s is empty.", base)
	case fi.Size() > protocol.MaxRenderBlendBytes:
		return "", inputErr("%s is larger than 64 GB.", base)
	}
	if req.Frames != nil {
		if err := protocol.ValidFrameRanges(req.Frames); err != nil {
			return "", inputErr("%s.", capitalize(err.Error()))
		}
	}
	if !protocol.ValidRenderFormat(req.Format) {
		return "", inputErr("Unknown image format.")
	}
	if req.OutDir != "" {
		if !filepath.IsAbs(req.OutDir) {
			return "", inputErr("Give the output folder's full path.")
		}
		if err := ensureDir(req.OutDir); err != nil {
			return "", inputErr("Can't save frames in %s: %v", req.OutDir, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	j := &reqJob{id: protocol.NewID(), req: req, cancel: cancel}
	j.view = JobView{
		ID: j.id, File: base, Path: req.Path, State: JobPreparing, OutDir: req.OutDir,
		Notes: []string{}, Lanes: lanes, StartedAt: time.Now(),
	}
	if req.Frames != nil {
		j.view.Frames = protocol.FormatFrames(req.Frames)
		j.view.FramesTotal = len(protocol.FrameList(req.Frames))
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		cancel()
		return "", errors.New("ChimeraLink is stopping")
	}
	r.jobs[j.id] = j
	r.order = append(r.order, j.id)
	r.wg.Add(1)
	r.mu.Unlock()
	r.publish(j, true)
	go func() {
		defer r.wg.Done()
		r.run(ctx, j)
	}()
	return j.id, nil
}

// Cancel stops a job (the helpers delete its files); frames already saved stay.
func (r *Requests) Cancel(id string) error {
	r.mu.Lock()
	j := r.jobs[id]
	r.mu.Unlock()
	if j == nil {
		return inputErr("That render doesn't exist any more.")
	}
	j.cancelled.Store(true)
	j.cancel()
	return nil
}

// List returns every job, newest first.
func (r *Requests) List() []JobView {
	r.mu.Lock()
	jobs := make([]*reqJob, 0, len(r.order))
	for i := len(r.order) - 1; i >= 0; i-- {
		jobs = append(jobs, r.jobs[r.order[i]])
	}
	r.mu.Unlock()
	out := make([]JobView, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.snapshot())
	}
	return out
}

// Get returns one job.
func (r *Requests) Get(id string) (JobView, bool) {
	r.mu.Lock()
	j := r.jobs[id]
	r.mu.Unlock()
	if j == nil {
		return JobView{}, false
	}
	return j.snapshot(), true
}

// Active reports whether a job runs.
func (r *Requests) Active() bool {
	r.mu.Lock()
	jobs := make([]*reqJob, 0, len(r.jobs))
	for _, j := range r.jobs {
		jobs = append(jobs, j)
	}
	r.mu.Unlock()
	for _, j := range jobs {
		j.mu.Lock()
		final := j.view.State.Final()
		j.mu.Unlock()
		if !final {
			return true
		}
	}
	return false
}

// Close cancels every job and waits (up to 10 s) until the helpers were told.
func (r *Requests) Close() {
	r.mu.Lock()
	r.closed = true
	for _, j := range r.jobs {
		j.cancelled.Store(true)
		j.cancel()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

func (j *reqJob) snapshot() JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snapshotLocked()
}

func (j *reqJob) snapshotLocked() JobView {
	v := j.view
	v.Notes = slices.Clone(j.view.Notes)
	v.Lanes = slices.Clone(j.view.Lanes)
	for i := range v.Lanes {
		if f := v.Lanes[i].CurrentFrame; f != nil {
			c := *f
			v.Lanes[i].CurrentFrame = &c
		}
	}
	return v
}

// publishGap is the least time between two published views of a job, except for
// forced ones (state changes, saved frames).
const publishGap = 250 * time.Millisecond

// update changes a job's view; force publishes it at once, else at most every
// publishGap (a change that comes sooner is published when the gap is over).
func (r *Requests) update(j *reqJob, force bool, fn func(v *JobView)) {
	j.mu.Lock()
	fn(&j.view)
	j.mu.Unlock()
	r.publish(j, force)
}

func (r *Requests) publish(j *reqJob, force bool) {
	j.mu.Lock()
	if wait := publishGap - time.Since(j.published); !force && wait > 0 {
		if j.trailing == nil {
			j.trailing = time.AfterFunc(wait, func() { r.publish(j, true) })
		}
		j.mu.Unlock()
		return
	}
	if j.trailing != nil {
		j.trailing.Stop()
		j.trailing = nil
	}
	j.published = time.Now()
	j.view.Rev++
	v := j.snapshotLocked()
	j.mu.Unlock()
	if r.o.OnChange != nil {
		r.o.OnChange(v)
	}
}

func (r *Requests) addNote(j *reqJob, note string) {
	r.update(j, true, func(v *JobView) {
		if note != "" && !slices.Contains(v.Notes, note) && len(v.Notes) < 20 {
			v.Notes = append(v.Notes, note)
		}
	})
}

// run drives a job to its end (its own goroutine): the file is prepared once, then
// every lane works at the same time.
func (r *Requests) run(ctx context.Context, j *reqJob) {
	jr := &jobRun{reqJob: j}
	name := filepath.Base(j.req.Path)
	jr.base = shortName(name[:len(name)-len(filepath.Ext(name))], 200)
	views := j.snapshot().Lanes
	names := make([]string, 0, len(views))
	for _, l := range views {
		names = append(names, l.Name)
	}
	jr.helpers = joinNames(names)
	r.o.Logf("render: starting %s on %s", cleanLine(name, 100), jr.helpers)

	state, reason := r.drive(ctx, jr)
	if state != JobDone && (j.cancelled.Load() || ctx.Err() != nil) {
		state, reason = JobCancelled, ""
	}
	if jr.partial != "" {
		_ = os.RemoveAll(jr.partial)
	}
	if jr.tempDir != "" {
		_ = os.RemoveAll(jr.tempDir)
	}
	now := time.Now()
	r.update(j, true, func(v *JobView) {
		v.State, v.Reason, v.FinishedAt = state, reason, &now
		for i := range v.Lanes {
			l := &v.Lanes[i]
			l.CurrentFrame, l.BytesPerSec = nil, 0
			if !l.State.Final() {
				if state == JobDone {
					l.State = LaneDone
				} else {
					l.State = LaneFailed
				}
			}
		}
	})
	switch state {
	case JobDone:
		r.o.Logf("render: %s rendered on %s", cleanLine(name, 100), jr.helpers)
	default:
		r.o.Logf("render: %s on %s ended (%s): %s", cleanLine(name, 100), jr.helpers, state, reason)
	}
}

// drive prepares the file and runs the lanes; it returns the job's final state.
func (r *Requests) drive(ctx context.Context, jr *jobRun) (JobState, string) {
	if err := r.prepare(ctx, jr); err != nil {
		return JobFailed, err.Error()
	}
	r.update(jr.reqJob, true, func(v *JobView) { v.State = JobSending })
	views := jr.snapshot().Lanes
	lanes := make([]*lane, 0, len(views))
	for i, v := range views {
		l := &lane{idx: i, id: v.ID, here: v.Here, name: v.Name, client: r.o.Client}
		if v.Here {
			l.client = r.o.Local
		}
		lanes = append(lanes, l)
	}
	jr.sched = newScheduler(protocol.FrameList(jr.frames), lanes, r.chunkTime)
	var wg sync.WaitGroup
	for _, l := range lanes {
		wg.Go(func() { r.runLane(ctx, jr, l) })
	}
	wg.Wait()
	if jr.sched.complete() {
		return JobDone, ""
	}
	if ctx.Err() != nil {
		return JobCancelled, ""
	}
	return JobFailed, jr.failure()
}

// joinNames lists names: "A", "A and B", "A, B and C".
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
