package render

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"chimeralink/internal/fsutil"
	"chimeralink/internal/peer"
	"chimeralink/internal/protocol"
)

// jobRun holds what one job's goroutine and its lanes work with.
type jobRun struct {
	*reqJob
	base     string // the file's name without .blend, for frame names
	helpers  string // the lanes' names, for the log
	sendPath string
	sendSize int64
	version  string
	frames   []protocol.FrameRange
	tempDir  string
	sched    *scheduler

	outMu   sync.Mutex
	outDir  string
	partial string

	failMu   sync.Mutex
	failures []string // why lanes ended early, one sentence each
}

// remoteNames lists the lanes that aren't this computer ("" when there are none).
func (jr *jobRun) remoteNames() string {
	var names []string
	for _, l := range jr.snapshot().Lanes {
		if !l.Here {
			names = append(names, l.Name)
		}
	}
	return joinNames(names)
}

func (jr *jobRun) addFailure(reason string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	if !strings.HasSuffix(reason, ".") && !strings.HasSuffix(reason, "…") {
		reason += "."
	}
	jr.failMu.Lock()
	jr.failures = append(jr.failures, reason)
	jr.failMu.Unlock()
}

// failure says why a job failed: the reasons of its lanes, one after the other.
func (jr *jobRun) failure() string {
	jr.failMu.Lock()
	defer jr.failMu.Unlock()
	if len(jr.failures) == 0 {
		return "The render stopped before every frame was rendered."
	}
	return strings.Join(jr.failures, " ")
}

// ensureOut creates the folder the frames go into, the first time a frame arrives.
func (r *Requests) ensureOut(jr *jobRun) (string, string, error) {
	jr.outMu.Lock()
	defer jr.outMu.Unlock()
	if jr.outDir != "" {
		return jr.outDir, jr.partial, nil
	}
	out := jr.req.OutDir
	if out == "" {
		parent := r.o.DownloadDir()
		if err := ensureDir(parent); err != nil {
			return "", "", fmt.Errorf("Can't save frames in %s: %v", parent, err)
		}
		name, err := fsutil.UniqueName(parent, jr.base+" frames", true, nil)
		if err != nil {
			return "", "", fmt.Errorf("Can't save frames in %s: %v", parent, err)
		}
		out = filepath.Join(parent, name)
		if err := os.Mkdir(out, 0o755); err != nil {
			return "", "", fmt.Errorf("Can't save frames in %s: %v", parent, err)
		}
	}
	partial := filepath.Join(out, ".chimeralink-partial-"+jr.id)
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return "", "", fmt.Errorf("Can't save frames in %s: %v", out, err)
	}
	jr.outDir, jr.partial = out, partial
	r.update(jr.reqJob, true, func(v *JobView) { v.OutDir = out })
	return out, partial, nil
}

// lane is one computer's part of a job.
type lane struct {
	idx      int
	id       string // the device ID (this device's own for here)
	here     bool
	name     string
	client   Client
	addr     string // the address that answered ("" for here)
	jobID    string // the job's ID on the helper (every lane has its own)
	accepted bool   // the helper took the job: it is deleted at the end

	// Guarded by scheduler.mu.
	given   []int // frames given to it and not saved yet
	ended   bool
	spf     float64   // seconds per frame so far (0: not known yet)
	chunkAt time.Time // when it started on the frames it has
	chunkN  int
	saved   rangeSet
}

// scheduler hands out a job's frames to its lanes (docs/SPEC.md §9.5).
type scheduler struct {
	mu        sync.Mutex
	pending   []int // frames given to nobody, sorted
	done      map[int]bool
	total     int
	lanes     []*lane
	chunkTime float64       // seconds of rendering per handout
	wake      chan struct{} // closed and replaced on every change
}

func newScheduler(frames []int, lanes []*lane, chunkTime float64) *scheduler {
	return &scheduler{
		pending: slices.Clone(frames), done: make(map[int]bool, len(frames)), total: len(frames),
		lanes: lanes, chunkTime: chunkTime, wake: make(chan struct{}),
	}
}

func (s *scheduler) changedLocked() {
	close(s.wake)
	s.wake = make(chan struct{})
}

// complete reports whether every frame is saved.
func (s *scheduler) complete() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.done) == s.total
}

// next gives l its next frames. complete means every frame is saved (nothing more
// will come). With nothing to give now, chunk is nil and wait closes on the next
// change (frames coming back, or the job completing).
func (s *scheduler) next(l *lane) (chunk []int, complete bool, wait <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.done) == s.total {
		return nil, true, nil
	}
	if len(s.pending) == 0 || l.ended {
		return nil, false, s.wake
	}
	n := s.sizeLocked(l)
	chunk = slices.Clone(s.pending[:n])
	s.pending = s.pending[n:]
	l.given = append(l.given, chunk...)
	l.chunkAt, l.chunkN = time.Now(), len(chunk)
	return chunk, false, nil
}

// sizeLocked is how many frames l gets now: everything with one lane left, else 2 at
// first, then chunkTime seconds' worth at its pace (1 to 50), never more than half of
// its share of the frames left.
func (s *scheduler) sizeLocked(l *lane) int {
	n := len(s.pending)
	live := 0
	for _, x := range s.lanes {
		if !x.ended {
			live++
		}
	}
	if live <= 1 {
		return n
	}
	size := 2
	if l.spf > 0 {
		size = min(max(int(math.Round(s.chunkTime/l.spf)), 1), 50)
	}
	share := max(n/(2*live), 1)
	return max(min(size, share, n), 1)
}

// started notes that l began on its frames now (after the upload).
func (s *scheduler) started(l *lane) {
	s.mu.Lock()
	l.chunkAt = time.Now()
	s.mu.Unlock()
}

// paced notes that l rendered every frame it was given: its pace is updated.
func (s *scheduler) paced(l *lane) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.chunkN == 0 {
		return
	}
	d := time.Since(l.chunkAt).Seconds() / float64(l.chunkN)
	if l.spf == 0 {
		l.spf = d
	} else {
		l.spf = 0.5*l.spf + 0.5*d
	}
	l.chunkN = 0
}

// saved records a frame of l as saved.
func (s *scheduler) saved(l *lane, frame int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done[frame] {
		return
	}
	s.done[frame] = true
	if i := slices.Index(l.given, frame); i >= 0 {
		l.given = slices.Delete(l.given, i, i+1)
	}
	l.saved.add(frame)
	if len(s.done) == s.total {
		s.changedLocked()
	}
}

// end notes that l stopped: the frames it was given and didn't save go back to the
// others.
func (s *scheduler) end(l *lane) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.ended {
		return
	}
	l.ended = true
	if len(l.given) > 0 {
		s.pending = append(s.pending, l.given...)
		slices.Sort(s.pending)
		l.given = nil
	}
	s.changedLocked()
}

// laneInfo describes l for its view.
func (s *scheduler) laneInfo(l *lane) (saved, chunk string, count int, spf float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	given := slices.Clone(l.given)
	slices.Sort(given)
	return protocol.FormatFrames(l.saved.ranges), protocol.FormatFrames(rangesOf(given)), l.saved.count, l.spf
}

// rangeSet is a set of frames kept as sorted runs of consecutive frames.
type rangeSet struct {
	ranges []protocol.FrameRange // Step 1, sorted, not touching
	count  int
}

func (rs *rangeSet) add(f int) {
	i := sort.Search(len(rs.ranges), func(i int) bool { return rs.ranges[i].End >= f-1 })
	switch {
	case i < len(rs.ranges) && rs.ranges[i].Start <= f && f <= rs.ranges[i].End:
		return // already in
	case i < len(rs.ranges) && rs.ranges[i].End == f-1:
		rs.ranges[i].End = f
		if i+1 < len(rs.ranges) && rs.ranges[i+1].Start == f+1 {
			rs.ranges[i].End = rs.ranges[i+1].End
			rs.ranges = slices.Delete(rs.ranges, i+1, i+2)
		}
	case i < len(rs.ranges) && rs.ranges[i].Start == f+1:
		rs.ranges[i].Start = f
	default:
		rs.ranges = slices.Insert(rs.ranges, i, protocol.FrameRange{Start: f, End: f, Step: 1})
	}
	rs.count++
}

// rangesOf turns sorted distinct frames into runs of consecutive frames.
func rangesOf(frames []int) []protocol.FrameRange {
	var out []protocol.FrameRange
	for i := 0; i < len(frames); {
		j := i
		for j+1 < len(frames) && frames[j+1] == frames[j]+1 {
			j++
		}
		out = append(out, protocol.FrameRange{Start: frames[i], End: frames[j], Step: 1})
		i = j + 1
	}
	return out
}

// setLane changes a lane's view and the job's totals.
func (r *Requests) setLane(jr *jobRun, l *lane, force bool, fn func(v *LaneView)) {
	saved, chunk, count, spf := jr.sched.laneInfo(l)
	r.update(jr.reqJob, force, func(v *JobView) {
		lv := &v.Lanes[l.idx]
		fn(lv)
		lv.Saved, lv.Chunk, lv.FramesSaved, lv.SecPerFrame = saved, chunk, count, math.Round(spf*100)/100
		rendered, savedAll, busy := 0, 0, false
		for _, x := range v.Lanes {
			rendered += x.FramesRendered
			savedAll += x.FramesSaved
			busy = busy || x.State == LaneRendering || x.State == LaneIdle || x.State == LaneDone
		}
		v.FramesRendered, v.FramesSaved = min(rendered, v.FramesTotal), savedAll
		if busy && v.State == JobSending {
			v.State = JobRendering
		}
	})
}

// runLane does one computer's part of a job (its own goroutine).
func (r *Requests) runLane(ctx context.Context, jr *jobRun, l *lane) {
	state, reason := r.laneWork(ctx, jr, l)
	if l.accepted {
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = l.client.RenderCancel(cctx, l.addr, l.id, l.jobID)
		cancel()
	}
	jr.sched.end(l)
	if ctx.Err() != nil {
		return // the job was cancelled: run gives every lane its final state
	}
	if state == LaneFailed {
		jr.addFailure(reason)
		if len(jr.sched.lanes) > 1 && !jr.sched.complete() {
			r.addNote(jr.reqJob, fmt.Sprintf("%s stopped: %s", l.name, reason))
		}
		r.o.Logf("render: %s stopped: %s", l.name, reason)
	}
	r.setLane(jr, l, true, func(v *LaneView) {
		v.State, v.Reason, v.CurrentFrame, v.BytesPerSec = state, reason, nil, 0
	})
}

// laneWork offers, sends and renders a lane's frames until the job is complete or
// the lane stops. It returns the lane's final state and why it failed.
func (r *Requests) laneWork(ctx context.Context, jr *jobRun, l *lane) (LaneState, string) {
	// The first frames: a lane may get none when the others took them all.
	var chunk []int
	for chunk == nil {
		c, complete, wait := jr.sched.next(l)
		switch {
		case complete:
			return LaneDone, ""
		case c != nil:
			chunk = c
		default:
			select {
			case <-wait:
			case <-ctx.Done():
				return LaneFailed, ""
			}
		}
	}
	r.setLane(jr, l, true, func(v *LaneView) { v.State = LaneStarting })
	token, err := r.offerLane(ctx, jr, l, chunk)
	if err != nil {
		return LaneFailed, err.Error()
	}
	if err := r.uploadLane(ctx, jr, l, token); err != nil {
		return LaneFailed, err.Error()
	}
	jr.sched.started(l)
	return r.watchLane(ctx, jr, l)
}

// offerLane offers the job with its first frames: at the helper's addresses in turn,
// or to this computer's own Helper.
func (r *Requests) offerLane(ctx context.Context, jr *jobRun, l *lane, chunk []int) (string, error) {
	l.jobID = protocol.NewID()
	o := &protocol.RenderOffer{
		JobID: l.jobID, Name: filepath.Base(jr.req.Path), BlendSize: jr.sendSize,
		BlendVersion: jr.version, Frames: rangesOf(chunk), Format: jr.req.Format,
	}
	addrs := []string{""}
	if !l.here {
		_, addrs, _ = r.o.Lookup(l.id)
		if len(addrs) == 0 {
			return "", fmt.Errorf("%s isn't online.", l.name)
		}
	}
	var lastErr error
	for _, addr := range addrs {
		resp, err := l.client.RenderOffer(ctx, addr, l.id, o)
		switch {
		case err == nil:
		case errors.Is(err, peer.ErrUnreachable) || errors.Is(err, peer.ErrIdentityMismatch):
			lastErr = err
			continue
		case errors.Is(err, peer.ErrRenderUnsupported):
			return "", fmt.Errorf("%s has an older ChimeraLink that can't render. Update it there.", l.name)
		case ctx.Err() != nil:
			return "", ctx.Err()
		default:
			return "", fmt.Errorf("Lost the connection to %s.", l.name)
		}
		switch resp.Status {
		case protocol.StatusAccepted:
			if resp.Token == "" {
				return "", fmt.Errorf("%s answered without a token.", l.name)
			}
			l.addr, l.accepted = addr, true
			return resp.Token, nil
		case protocol.StatusDeclined, protocol.StatusBusy:
			if resp.Reason == "" {
				resp.Reason = l.name + " is busy - try again in a moment"
			}
			return "", errors.New(cleanLine(resp.Reason, 300))
		default:
			return "", fmt.Errorf("%s refused the render: %s", l.name, cleanLine(resp.Reason, 300))
		}
	}
	if errors.Is(lastErr, peer.ErrIdentityMismatch) {
		return "", fmt.Errorf("Security check failed: %s's identity has changed.", l.name)
	}
	return "", fmt.Errorf("Couldn't reach %s.", l.name)
}

// uploadLane sends the file with progress.
func (r *Requests) uploadLane(ctx context.Context, jr *jobRun, l *lane, token string) error {
	r.setLane(jr, l, true, func(v *LaneView) { v.State = LaneSending })
	f, err := os.Open(jr.sendPath)
	if err != nil {
		return fmt.Errorf("Can't read the file: %v", err)
	}
	defer f.Close()
	body := &countingReader{r: io.LimitReader(f, jr.sendSize)}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		last, lastAt := int64(0), time.Now()
		var speed float64
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				n := body.n.Load()
				if dt := now.Sub(lastAt).Seconds(); dt > 0 {
					inst := float64(n-last) / dt
					if speed == 0 {
						speed = inst
					} else {
						speed = 0.7*speed + 0.3*inst
					}
				}
				last, lastAt = n, now
				r.setLane(jr, l, false, func(v *LaneView) { v.BytesSent, v.BytesPerSec = n, speed })
			}
		}
	})
	st, err := l.client.RenderUpload(ctx, l.addr, l.id, l.jobID, token, body, jr.sendSize)
	close(done)
	wg.Wait()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ref, ok := errors.AsType[*peer.RenderRefusal](err); ok {
			return errors.New(cleanLine(ref.Reason, 300))
		}
		return fmt.Errorf("Sending the file to %s failed.", l.name)
	}
	r.setLane(jr, l, true, func(v *LaneView) { v.BytesSent, v.BytesPerSec, v.State = jr.sendSize, 0, LaneRendering })
	r.absorb(jr, l, st)
	return nil
}

// absorb copies a helper's status into its lane's view.
func (r *Requests) absorb(jr *jobRun, l *lane, st protocol.RenderStatus) {
	several := len(jr.sched.lanes) > 1
	var notes []string
	for _, n := range st.Notes {
		if n = cleanLine(n, 300); n != "" {
			if several {
				n = l.name + ": " + n
			}
			notes = append(notes, n)
		}
	}
	r.setLane(jr, l, false, func(v *LaneView) {
		if st.Blender != "" {
			v.Blender = cleanLine(st.Blender, 40)
		}
		if st.Device != "" {
			v.Device = cleanLine(st.Device, 160)
		}
		v.FramesRendered = st.FramesDone
		v.CurrentFrame = nil
		if st.CurrentFrame != nil {
			f := *st.CurrentFrame
			v.CurrentFrame = &f
		}
		v.FrameProgress = min(max(st.Progress, 0), 1)
		switch st.State {
		case protocol.RenderRendering:
			v.State = LaneRendering
		case protocol.RenderIdle:
			v.State = LaneIdle
		}
	})
	if len(notes) > 0 || st.Engine != "" {
		r.update(jr.reqJob, false, func(v *JobView) {
			if v.Engine == "" && st.Engine != "" {
				v.Engine = cleanLine(st.Engine, 40)
			}
			for _, n := range notes {
				if !slices.Contains(v.Notes, n) && len(v.Notes) < 20 {
					v.Notes = append(v.Notes, n)
				}
			}
		})
	}
}

// watchLane long-polls the helper, fetches every finished frame and gives the helper
// more frames whenever it has rendered its own, until the job is complete or the lane
// stops.
func (r *Requests) watchLane(ctx context.Context, jr *jobRun, l *lane) (LaneState, string) {
	var rev uint64
	from := 0
	lastOK := time.Now()
	for {
		pctx, cancel := context.WithTimeout(ctx, r.pollTimeout)
		st, err := l.client.RenderStatus(pctx, l.addr, l.id, l.jobID, rev, from)
		cancel()
		if ctx.Err() != nil {
			return LaneFailed, ""
		}
		if err != nil {
			if errors.Is(err, peer.ErrRenderJobUnknown) {
				return LaneFailed, l.name + " stopped the render."
			}
			if time.Since(lastOK) > r.retryFor {
				return LaneFailed, "Lost the connection to " + l.name + "."
			}
			if !sleepCtx(ctx, r.retryEvery) {
				return LaneFailed, ""
			}
			r.refreshAddr(l)
			continue
		}
		lastOK = time.Now()
		rev = st.Rev
		r.absorb(jr, l, st)
		if st.From == from {
			for _, fr := range st.Frames {
				if err := r.fetchFrame(ctx, jr, l, fr); err != nil {
					if ctx.Err() != nil {
						return LaneFailed, ""
					}
					return LaneFailed, err.Error()
				}
				from++
			}
		}
		if from < st.FramesDone {
			rev = 0 // more finished frames wait: ask again at once
			continue
		}
		switch st.State {
		case protocol.RenderFailed:
			reason := cleanLine(st.Reason, 300)
			if reason == "" {
				reason = "Blender stopped."
			}
			return LaneFailed, "Rendering failed on " + l.name + ": " + reason
		case protocol.RenderCancelled:
			reason := cleanLine(st.Reason, 300)
			if reason == "" {
				reason = l.name + " stopped the render."
			}
			return LaneFailed, reason
		case protocol.RenderIdle:
			jr.sched.paced(l)
			chunk, complete, wait := jr.sched.next(l)
			switch {
			case complete:
				return LaneDone, ""
			case chunk != nil:
				if _, err := l.client.RenderAddFrames(ctx, l.addr, l.id, l.jobID, rangesOf(chunk)); err != nil {
					if ctx.Err() != nil {
						return LaneFailed, ""
					}
					if ref, ok := errors.AsType[*peer.RenderRefusal](err); ok {
						return LaneFailed, cleanLine(ref.Reason, 300)
					}
					return LaneFailed, "Lost the connection to " + l.name + "."
				}
				jr.sched.started(l)
				r.setLane(jr, l, true, func(v *LaneView) { v.State = LaneRendering })
			default:
				r.setLane(jr, l, true, func(v *LaneView) { v.State = LaneIdle })
				timer := time.NewTimer(r.idleCheck)
				select {
				case <-wait:
				case <-timer.C: // keeps the helper from forgetting the job
				case <-ctx.Done():
					timer.Stop()
					return LaneFailed, ""
				}
				timer.Stop()
			}
			rev = 0
		}
	}
}

// refreshAddr picks up a new address of a helper after a network failure.
func (r *Requests) refreshAddr(l *lane) {
	if l.here {
		return
	}
	if _, addrs, ok := r.o.Lookup(l.id); ok && len(addrs) > 0 && !slices.Contains(addrs, l.addr) {
		l.addr = addrs[0]
	}
}

// extPattern is a frame file's extension as the helper reports it.
var extPattern = regexp.MustCompile(`^\.[a-z0-9]{1,8}$`)

// fetchFrame downloads one finished frame into the output folder, retrying network
// failures for up to retryFor.
func (r *Requests) fetchFrame(ctx context.Context, jr *jobRun, l *lane, fr protocol.RenderFrame) error {
	if !extPattern.MatchString(fr.Ext) || fr.Frame < 0 || fr.Frame > protocol.MaxRenderFrame {
		return fmt.Errorf("%s sent an invalid frame.", l.name)
	}
	name := fmt.Sprintf("%s_%04d%s", jr.base, fr.Frame, fr.Ext)
	first := time.Now()
	for {
		err := r.downloadFrame(ctx, jr, l, fr, name)
		if err == nil {
			jr.sched.saved(l, fr.Frame)
			r.setLane(jr, l, true, func(*LaneView) {})
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, peer.ErrRenderJobUnknown) {
			return fmt.Errorf("%s stopped the render.", l.name)
		}
		if local, ok := errors.AsType[*localError](err); ok {
			return local
		}
		if time.Since(first) > r.retryFor {
			return fmt.Errorf("Lost the connection to %s.", l.name)
		}
		r.o.Logf("render: frame %d from %s: %v; trying again", fr.Frame, l.name, err)
		if !sleepCtx(ctx, r.retryEvery) {
			return ctx.Err()
		}
		r.refreshAddr(l)
	}
}

// downloadFrame fetches a frame into the partial folder and moves it into place.
func (r *Requests) downloadFrame(ctx context.Context, jr *jobRun, l *lane, fr protocol.RenderFrame, name string) error {
	out, partial, err := r.ensureOut(jr)
	if err != nil {
		return &localError{err.Error()}
	}
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	body, size, err := l.client.RenderFrame(dctx, l.addr, l.id, l.jobID, fr.Frame)
	if err != nil {
		return err
	}
	defer body.Close()
	if size != fr.Size {
		return fmt.Errorf("frame %d: %d bytes instead of %d", fr.Frame, size, fr.Size)
	}
	part := filepath.Join(partial, name+".part")
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return &localError{fmt.Sprintf("Can't save frames in %s: %v", out, err)}
	}
	// A helper that stops sending in the middle of a frame is given up on.
	stall := time.AfterFunc(r.stallTimeout, cancel)
	n, err := io.Copy(f, &stallReader{r: io.LimitReader(body, size), timer: stall, d: r.stallTimeout})
	stall.Stop()
	if cerr := f.Close(); err == nil && cerr != nil {
		_ = os.Remove(part)
		return &localError{fmt.Sprintf("Can't save frames in %s: %v", out, cerr)}
	}
	if err != nil || n != size {
		_ = os.Remove(part)
		if err == nil {
			err = fmt.Errorf("frame %d arrived incomplete", fr.Frame)
		}
		return err
	}
	if err := replaceFile(part, filepath.Join(out, name)); err != nil {
		_ = os.Remove(part)
		return &localError{fmt.Sprintf("Can't save frames in %s: %v", out, err)}
	}
	return nil
}
