//go:build unix

package render

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"chimeralink/internal/protocol"
)

func testOffer(frames string) *protocol.RenderOffer {
	rs, err := protocol.ParseFrames(frames)
	if err != nil {
		panic(err)
	}
	return &protocol.RenderOffer{JobID: protocol.NewID(), Name: "orbit.blend", BlendSize: 30, BlendVersion: "5.2", Frames: rs}
}

// startJob offers and uploads a job as requesterID and returns its ID.
func startJob(t *testing.T, h *Helper, frames string) string {
	t.Helper()
	o := testOffer(frames)
	code, resp := h.HandleRenderOffer(context.Background(), requesterID, o)
	if code != 200 || resp.Status != protocol.StatusAccepted || resp.Token == "" {
		t.Fatalf("offer: %d %+v", code, resp)
	}
	body := bytes.Repeat([]byte("b"), int(o.BlendSize))
	code, st := h.HandleRenderUpload(context.Background(), requesterID, o.JobID, resp.Token, bytes.NewReader(body), o.BlendSize)
	if code != 200 || st.State != protocol.RenderRendering {
		t.Fatalf("upload: %d %+v", code, st)
	}
	return o.JobID
}

// waitDone long-polls a job until it has rendered every frame it was given (idle) or
// ended.
func waitDone(t *testing.T, h *Helper, id string) protocol.RenderStatus {
	t.Helper()
	var rev uint64
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		st, ok := h.HandleRenderStatus(context.Background(), requesterID, id, rev, 0)
		if !ok {
			t.Fatal("the job disappeared")
		}
		if st.State.Final() || st.State == protocol.RenderIdle {
			return st
		}
		rev = st.Rev
	}
	t.Fatal("the job didn't end")
	return protocol.RenderStatus{}
}

func TestHelperRendersFrames(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_NOTE", "Hello from the fake")
	h, _, events := newTestHelper(t, blender)
	id := startJob(t, h, "1-3,5")
	if !h.Active() {
		t.Error("a rendering helper is active")
	}
	st := waitDone(t, h, id)
	if st.State != protocol.RenderIdle || st.FramesDone != 4 || st.FramesTotal != 4 {
		t.Fatalf("status = %+v", st)
	}
	if st.Blender != "5.2.5" || st.Device != "Fake GPU with OptiX" || st.Engine != "CYCLES" || len(st.Notes) != 1 {
		t.Errorf("details = %+v", st)
	}
	var frames []int
	for _, f := range st.Frames {
		frames = append(frames, f.Frame)
		if f.Ext != ".png" || f.Size != int64(len("picture ")+1) {
			t.Errorf("frame %+v", f)
		}
	}
	if len(frames) != 4 || frames[3] != 5 {
		t.Errorf("frames = %v", frames)
	}
	r, size, ok := h.OpenRenderFrame(requesterID, id, 5)
	if !ok {
		t.Fatal("frame 5 can't be opened")
	}
	data, _ := io.ReadAll(r)
	_ = r.Close()
	if string(data) != "picture 5" || size != int64(len(data)) {
		t.Errorf("frame 5 = %q (%d)", data, size)
	}
	if _, _, ok := h.OpenRenderFrame(strangerID, id, 5); ok {
		t.Error("another device must not get the frames")
	}
	if _, _, ok := h.OpenRenderFrame(requesterID, id, 4); ok {
		t.Error("frame 4 wasn't asked for")
	}
	// Only the requester sees the job; "from" pages through the finished frames.
	if _, ok := h.HandleRenderStatus(context.Background(), strangerID, id, 0, 0); ok {
		t.Error("another device must not see the job")
	}
	if st, _ := h.HandleRenderStatus(context.Background(), requesterID, id, 0, 3); st.From != 3 || len(st.Frames) != 1 || st.Frames[0].Frame != 5 {
		t.Errorf("from 3: %+v", st)
	}
	if h.Active() {
		t.Error("an idle job isn't active")
	}
	dir := filepath.Join(h.jobsDir, id)
	if !h.HandleRenderCancel(requesterID, id) {
		t.Fatal("delete failed")
	}
	waitFor(t, "the start and end events", 5*time.Second, func() bool { return len(events.list()) == 2 })
	ev := events.list()
	if !ev[0].Started || ev[1].Started || ev[1].State != protocol.RenderCancelled || ev[0].Requester != requesterID || ev[0].File != "orbit.blend" {
		t.Errorf("events = %+v", ev)
	}
	waitFor(t, "the job's folder to go", 5*time.Second, func() bool {
		_, err := os.Stat(dir)
		return os.IsNotExist(err)
	})
	if h.HandleRenderCancel(requesterID, id) {
		t.Error("a deleted job is unknown")
	}
}

func TestHelperPolicy(t *testing.T) {
	blender := writeFakeBlender(t)
	h, policy, _ := newTestHelper(t, blender)
	ctx := context.Background()

	if code, resp := h.HandleRenderOffer(ctx, requesterID, &protocol.RenderOffer{JobID: "x"}); code != http.StatusBadRequest || resp.Status != protocol.StatusError {
		t.Errorf("invalid offer: %d %+v", code, resp)
	}
	if _, resp := h.HandleRenderOffer(ctx, strangerID, testOffer("1")); resp.Status != protocol.StatusDeclined || !strings.Contains(resp.Reason, "only renders for trusted devices") {
		t.Errorf("stranger: %+v", resp)
	}
	if info := h.RenderInfo(ctx, strangerID); info.Enabled || len(info.Blenders) != 0 || !strings.Contains(info.Reason, "trusted") {
		t.Errorf("a stranger learns nothing: %+v", info)
	}
	info := h.RenderInfo(ctx, requesterID)
	if !info.Enabled || len(info.Blenders) != 1 || info.Blenders[0] != "5.2.5" || len(info.Devices) != 1 {
		t.Errorf("info = %+v", info)
	}
	h.freeSpace = func(string) (uint64, error) { return 100, nil }
	if _, resp := h.HandleRenderOffer(ctx, requesterID, testOffer("1")); resp.Status != protocol.StatusDeclined || !strings.Contains(resp.Reason, "disk space") {
		t.Errorf("full disk: %+v", resp)
	}
	h.freeSpace = func(string) (uint64, error) { return 1 << 40, nil }

	policy.enabled.Store(false)
	if _, resp := h.HandleRenderOffer(ctx, requesterID, testOffer("1")); resp.Status != protocol.StatusDeclined || !strings.Contains(resp.Reason, "render_enabled on") {
		t.Errorf("off: %+v", resp)
	}
	if info := h.RenderInfo(ctx, requesterID); info.Enabled || info.Reason == "" || len(info.Blenders) != 1 {
		t.Errorf("off, info = %+v", info)
	}
	policy.enabled.Store(true)

	// One job at a time: a second offer is busy while the first waits for its file.
	o := testOffer("1")
	if _, resp := h.HandleRenderOffer(ctx, requesterID, o); resp.Status != protocol.StatusAccepted {
		t.Fatalf("first: %+v", resp)
	}
	if code, resp := h.HandleRenderOffer(ctx, requesterID, o); code != http.StatusBadRequest {
		t.Errorf("same job ID again: %d %+v", code, resp)
	}
	if _, resp := h.HandleRenderOffer(ctx, requesterID, testOffer("1")); resp.Status != protocol.StatusBusy || !strings.Contains(resp.Reason, "already rendering") {
		t.Errorf("second: %+v", resp)
	}
	if info := h.RenderInfo(ctx, requesterID); !info.Busy {
		t.Error("info must say busy")
	}
	// Uploads need the token, the right size and the right device.
	body := func() io.Reader { return bytes.NewReader(bytes.Repeat([]byte("b"), 30)) }
	if code, _ := h.HandleRenderUpload(ctx, requesterID, o.JobID, "wrong", body(), 30); code != http.StatusForbidden {
		t.Errorf("wrong token: %d", code)
	}
	if code, _ := h.HandleRenderUpload(ctx, strangerID, o.JobID, "x", body(), 30); code != http.StatusNotFound {
		t.Errorf("another device: %d", code)
	}

	// A job whose file doesn't come in time is dropped.
	h.uploadWait = 0
	h.sweep(time.Now().Add(time.Second))
	if _, ok := h.HandleRenderStatus(ctx, requesterID, o.JobID, 0, 0); ok {
		t.Error("the job must be gone")
	}
	if _, resp := h.HandleRenderOffer(ctx, requesterID, testOffer("1")); resp.Status != protocol.StatusAccepted {
		t.Errorf("free again: %+v", resp)
	}
}

func TestHelperNoBlender(t *testing.T) {
	h, _, _ := newTestHelper(t, "")
	h.o.Finder.candidates = func() []string { return nil }
	if _, resp := h.HandleRenderOffer(context.Background(), requesterID, testOffer("1")); resp.Status != protocol.StatusDeclined || resp.Reason != "Blender isn't installed on Helper." {
		t.Errorf("no Blender: %+v", resp)
	}
	if info := h.RenderInfo(context.Background(), requesterID); info.Enabled || info.Reason != "Blender isn't installed on Helper." {
		t.Errorf("info = %+v", info)
	}
}

func TestHelperFailures(t *testing.T) {
	blender := writeFakeBlender(t)
	h, _, _ := newTestHelper(t, blender)

	t.Setenv("FAKE_FAIL_AT", "2")
	st := waitDone(t, h, startJob(t, h, "1-3"))
	if st.State != protocol.RenderFailed || st.Reason != "Error: the fake GPU broke" || st.FramesDone != 1 {
		t.Errorf("failed frame: %+v", st)
	}

	t.Setenv("FAKE_FAIL_AT", "")
	t.Setenv("FAKE_SKIP", "2")
	st = waitDone(t, h, startJob(t, h, "1-3"))
	// Blender's harmless memory report is never the reason.
	if st.State != protocol.RenderFailed || st.Reason != "Blender didn't render frame 2." {
		t.Errorf("missing frame: %+v", st)
	}
}

func TestHelperBatches(t *testing.T) {
	blender := writeFakeBlender(t)
	log := filepath.Join(t.TempDir(), "runs.log")
	t.Setenv("FAKE_LOG", log)
	h, _, _ := newTestHelper(t, blender)
	h.maxFrameArg = 4 // "1..3" fits, "1..3,5" doesn't
	st := waitDone(t, h, startJob(t, h, "1-3,5,7"))
	if st.State != protocol.RenderIdle || st.FramesDone != 5 {
		t.Fatalf("status = %+v", st)
	}
	data, _ := os.ReadFile(log)
	if got := strings.Fields(string(data)); strings.Join(got, " ") != "1..3 5,7" {
		t.Errorf("Blender runs = %q", got)
	}
}

func TestHelperCancelStopsBlender(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_SLEEP", "5")
	h, policy, _ := newTestHelper(t, blender)
	id := startJob(t, h, "1-100")
	waitFor(t, "Blender to start frame 1", 10*time.Second, func() bool {
		st, _ := h.HandleRenderStatus(context.Background(), requesterID, id, 0, 0)
		return st.CurrentFrame != nil
	})
	// Turning rendering off ends the job with a reason the requester sees.
	policy.enabled.Store(false)
	h.SettingsChanged()
	st, _ := h.HandleRenderStatus(context.Background(), requesterID, id, 0, 0)
	if st.State != protocol.RenderCancelled || !strings.Contains(st.Reason, "turned off") {
		t.Fatalf("status = %+v", st)
	}
	start := time.Now()
	h.mu.Lock()
	finished := h.jobs[id].finished
	h.mu.Unlock()
	select {
	case <-finished:
	case <-time.After(killGrace + 5*time.Second):
		t.Fatal("Blender kept running")
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("stopping took %v (SIGINT should end the fake at once)", time.Since(start))
	}
	if h.Active() {
		t.Error("nothing renders now")
	}
}

func TestHelperForgetsAbandonedJobs(t *testing.T) {
	blender := writeFakeBlender(t)
	h, _, _ := newTestHelper(t, blender)
	id := startJob(t, h, "1")
	waitDone(t, h, id)
	h.sweep(time.Now().Add(h.idleLimit + time.Minute))
	if _, ok := h.HandleRenderStatus(context.Background(), requesterID, id, 0, 0); ok {
		t.Error("a job nobody asked about for 30 minutes must be gone")
	}
}

func TestHelperStatusLongPoll(t *testing.T) {
	blender := writeFakeBlender(t)
	h, _, _ := newTestHelper(t, blender)
	o := testOffer("1")
	_, resp := h.HandleRenderOffer(context.Background(), requesterID, o)
	h.pollWait = 300 * time.Millisecond
	st, _ := h.HandleRenderStatus(context.Background(), requesterID, o.JobID, 0, 0)
	start := time.Now()
	st2, ok := h.HandleRenderStatus(context.Background(), requesterID, o.JobID, st.Rev, 0)
	if !ok || st2.Rev != st.Rev || time.Since(start) < 250*time.Millisecond {
		t.Errorf("an unchanged job answers after the wait (%v, %+v)", time.Since(start), st2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	h.pollWait = time.Minute
	start = time.Now()
	if _, ok := h.HandleRenderStatus(ctx, requesterID, o.JobID, st.Rev, 0); !ok || time.Since(start) > 5*time.Second {
		t.Error("a long-poll ends with its request")
	}
	// A change answers a waiting long-poll at once.
	done := make(chan protocol.RenderStatus, 1)
	go func() {
		st, _ := h.HandleRenderStatus(context.Background(), requesterID, o.JobID, st.Rev, 0)
		done <- st
	}()
	time.Sleep(100 * time.Millisecond)
	if code, _ := h.HandleRenderUpload(context.Background(), requesterID, o.JobID, resp.Token, bytes.NewReader(make([]byte, 30)), 30); code != 200 {
		t.Fatal("upload failed")
	}
	select {
	case got := <-done:
		if got.Rev <= st.Rev {
			t.Errorf("rev %d after %d", got.Rev, st.Rev)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the long-poll didn't answer the change")
	}
}

func TestHelperAddFrames(t *testing.T) {
	blender := writeFakeBlender(t)
	log := filepath.Join(t.TempDir(), "runs.log")
	t.Setenv("FAKE_LOG", log)
	h, _, _ := newTestHelper(t, blender)
	ctx := context.Background()
	id := startJob(t, h, "1-2")
	if st := waitDone(t, h, id); st.State != protocol.RenderIdle || st.FramesDone != 2 {
		t.Fatalf("first frames: %+v", st)
	}
	// More frames render in a new run, after the ones the job had.
	code, st := h.HandleRenderAddFrames(ctx, requesterID, id, []protocol.FrameRange{{Start: 5, End: 6}})
	if code != 200 || st.FramesTotal != 4 || st.State != protocol.RenderRendering {
		t.Fatalf("add: %d %+v", code, st)
	}
	if st := waitDone(t, h, id); st.State != protocol.RenderIdle || st.FramesDone != 4 || st.Frames[3].Frame != 6 {
		t.Fatalf("after adding: %+v", st)
	}
	data, _ := os.ReadFile(log)
	if got := strings.Fields(string(data)); strings.Join(got, " ") != "1..2 5..6" {
		t.Errorf("Blender runs = %q", got)
	}
	for name, c := range map[string]struct {
		sender, job string
		frames      []protocol.FrameRange
		want        int
	}{
		"given already": {requesterID, id, []protocol.FrameRange{{Start: 2, End: 3}}, http.StatusBadRequest},
		"invalid":       {requesterID, id, []protocol.FrameRange{{Start: 3, End: 1}}, http.StatusBadRequest},
		"none":          {requesterID, id, nil, http.StatusBadRequest},
		"another":       {strangerID, id, []protocol.FrameRange{{Start: 9, End: 9}}, http.StatusNotFound},
		"unknown job":   {requesterID, protocol.NewID(), []protocol.FrameRange{{Start: 9, End: 9}}, http.StatusNotFound},
	} {
		if code, _ := h.HandleRenderAddFrames(ctx, c.sender, c.job, c.frames); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	// Frames queued while the file is on its way render once it has arrived.
	o := testOffer("1")
	h.HandleRenderCancel(requesterID, id)
	waitFor(t, "the helper to be free", 5*time.Second, func() bool { return !h.busy() })
	_, resp := h.HandleRenderOffer(ctx, requesterID, o)
	if code, _ := h.HandleRenderAddFrames(ctx, requesterID, o.JobID, []protocol.FrameRange{{Start: 2, End: 2}}); code != 200 {
		t.Fatalf("add while waiting: %d", code)
	}
	if code, _ := h.HandleRenderUpload(ctx, requesterID, o.JobID, resp.Token, strings.NewReader(strings.Repeat("b", 30)), 30); code != 200 {
		t.Fatal("upload failed")
	}
	if st := waitDone(t, h, o.JobID); st.FramesDone != 2 {
		t.Fatalf("queued while waiting: %+v", st)
	}
	// An ended job takes no frames.
	t.Setenv("FAKE_FAIL_AT", "3")
	h.HandleRenderCancel(requesterID, o.JobID)
	waitFor(t, "the helper to be free", 5*time.Second, func() bool { return !h.busy() })
	failed := startJob(t, h, "3")
	waitDone(t, h, failed)
	if code, _ := h.HandleRenderAddFrames(ctx, requesterID, failed, []protocol.FrameRange{{Start: 4, End: 4}}); code != http.StatusConflict {
		t.Errorf("ended job: %d", code)
	}
}

func TestHelperOwnRenders(t *testing.T) {
	blender := writeFakeBlender(t)
	policy := newTestPolicy() // trusts nobody
	policy.enabled.Store(false)
	h := NewHelper(HelperOptions{
		Finder: NewFinder(func() string { return blender }), Policy: policy, WorkDir: t.TempDir(), SelfID: helperID,
		Logf: func(f string, a ...any) { t.Logf("helper: "+f, a...) },
	})
	h.freeSpace = func(string) (uint64, error) { return 1 << 40, nil }
	h.Start()
	t.Cleanup(h.Close)
	ctx := context.Background()
	// Others are refused while rendering is off…
	if _, resp := h.HandleRenderOffer(ctx, strangerID, testOffer("1")); resp.Status != protocol.StatusDeclined {
		t.Fatalf("stranger: %+v", resp)
	}
	// …but this device's own render (through LocalClient) goes ahead.
	c := h.LocalClient(helperID)
	if info, _ := c.RenderInfo(ctx, "", ""); !info.Enabled {
		t.Errorf("own info: %+v", info)
	}
	o := testOffer("1-2")
	resp, err := c.RenderOffer(ctx, "", "", o)
	if err != nil || resp.Status != protocol.StatusAccepted {
		t.Fatalf("own offer: %+v %v", resp, err)
	}
	if _, err := c.RenderUpload(ctx, "", "", o.JobID, resp.Token, strings.NewReader(strings.Repeat("b", 30)), 30); err != nil {
		t.Fatal(err)
	}
	var st protocol.RenderStatus
	waitFor(t, "the frames", 20*time.Second, func() bool {
		st, err = c.RenderStatus(ctx, "", "", o.JobID, 0, 0)
		return err == nil && st.State == protocol.RenderIdle
	})
	r, _, err := c.RenderFrame(ctx, "", "", o.JobID, 2)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(r)
	_ = r.Close()
	if string(data) != "picture 2" {
		t.Errorf("frame 2 = %q", data)
	}
	// Rendering for others stays off: neither the sweep nor a change of settings ends
	// this device's own render, which goes on with more frames.
	h.sweep(time.Now())
	h.SettingsChanged()
	if st, err = c.RenderStatus(ctx, "", "", o.JobID, 0, 0); err != nil || st.State != protocol.RenderIdle {
		t.Fatalf("after a sweep: %+v %v", st, err)
	}
	if _, err := c.RenderAddFrames(ctx, "", "", o.JobID, []protocol.FrameRange{{Start: 3, End: 3}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "frame 3", 20*time.Second, func() bool {
		st, err = c.RenderStatus(ctx, "", "", o.JobID, 0, 0)
		return err == nil && st.State == protocol.RenderIdle && st.FramesDone == 3
	})
	if err := c.RenderCancel(ctx, "", "", o.JobID); err != nil {
		t.Fatal(err)
	}
}
