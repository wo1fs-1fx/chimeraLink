//go:build unix

package render

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"chimeralink/internal/protocol"
)

// requestsEnv is a requester (the device requesterID) with in-process helpers.
type requestsEnv struct {
	t        *testing.T
	r        *Requests
	client   *routedClient
	download string
	work     string

	mu       sync.Mutex
	online   map[string]protocol.DeviceInfo
	helpers  map[string]*Helper
	policies map[string]*testPolicy
	views    []JobView
}

// newRequestsEnv makes a requester whose own Blender is localBlender ("" for none).
// With here, it also has a Helper of its own (the "here" lane).
func newRequestsEnv(t *testing.T, localBlender string, here bool) *requestsEnv {
	t.Helper()
	e := &requestsEnv{
		t: t, client: newRoutedClient(), download: filepath.Join(t.TempDir(), "Downloads"), work: t.TempDir(),
		online: map[string]protocol.DeviceInfo{}, helpers: map[string]*Helper{}, policies: map[string]*testPolicy{},
	}
	finder := NewFinder(func() string { return localBlender })
	if localBlender == "" {
		finder.candidates = func() []string { return nil }
	}
	var local Client
	if here {
		h := NewHelper(HelperOptions{
			Finder: finder, Policy: newTestPolicy(), WorkDir: t.TempDir(), SelfID: requesterID,
			Logf: func(f string, a ...any) { t.Logf("here: "+f, a...) },
		})
		h.freeSpace = func(string) (uint64, error) { return 1 << 40, nil }
		h.Start()
		t.Cleanup(h.Close)
		local = h.LocalClient(requesterID)
		e.helpers[requesterID] = h
	}
	e.r = NewRequests(RequestsOptions{
		Finder: finder, Client: e.client, Local: local, SelfID: requesterID,
		Self: func() (string, protocol.Platform) { return "Studio Mac", protocol.PlatformMac },
		Lookup: func(id string) (protocol.DeviceInfo, []string, bool) {
			e.mu.Lock()
			defer e.mu.Unlock()
			info, ok := e.online[id]
			if !ok {
				return protocol.DeviceInfo{}, nil, false
			}
			return info, []string{"203.0.113.40:47474"}, true
		},
		IsTrusted: func(id string) bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			_, ok := e.helpers[id]
			return ok
		},
		DownloadDir: func() string { return e.download },
		WorkDir:     e.work,
		OnChange: func(v JobView) {
			e.mu.Lock()
			e.views = append(e.views, v)
			e.mu.Unlock()
		},
		Logf: func(f string, a ...any) { t.Logf("requester: "+f, a...) },
	})
	e.r.retryEvery = 10 * time.Millisecond
	e.r.idleCheck = 200 * time.Millisecond
	t.Cleanup(e.r.Close)
	return e
}

// addHelper puts a trusted helper online, using the Blender program blender.
func (e *requestsEnv) addHelper(id, name, blender string) (*Helper, *testPolicy) {
	e.t.Helper()
	h, policy, _ := newTestHelper(e.t, blender)
	e.mu.Lock()
	e.online[id] = protocol.DeviceInfo{ID: id, Name: name, Platform: protocol.PlatformLinux}
	e.helpers[id] = h
	e.policies[id] = policy
	e.mu.Unlock()
	e.client.add(id, h)
	return h, policy
}

func (e *requestsEnv) wait(id string) JobView {
	e.t.Helper()
	var v JobView
	waitFor(e.t, "the render to end", 60*time.Second, func() bool {
		v, _ = e.r.Get(id)
		return v.State.Final()
	})
	return v
}

// brokenBlender writes a Blender that answers like the fake one but fails every render.
func brokenBlender(t *testing.T, fake string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "blender")
	script := "#!/bin/sh\ncase \"$*\" in *setup.py*) echo \"Error: this GPU is broken\"; exit 1;; esac\nexec '" + fake + "' \"$@\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func frameFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	return names
}

func TestRequestRendersAndSavesFrames(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_END", "4")
	t.Setenv("FAKE_UNPACKED", `"/Users/me/cache/fluid_0001.vdb"`)
	e := newRequestsEnv(t, blender, false)
	h, _ := e.addHelper(helperID, "Linux PC", blender)
	src := writeFakeBlend(t, t.TempDir(), "Orbit Shot.blend")
	before, _ := os.ReadFile(src)

	id, err := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src, Format: protocol.RenderFormatPNG})
	if err != nil {
		t.Fatal(err)
	}
	if !e.r.Active() {
		t.Error("a running job is active")
	}
	v := e.wait(id)
	if v.State != JobDone || v.FramesSaved != 4 || v.FramesTotal != 4 || v.Frames != "1-4" || len(v.Lanes) != 1 {
		t.Fatalf("job = %+v", v)
	}
	l := v.Lanes[0]
	if l.Blender != "5.2.5" || v.LocalBlender != "5.2.5" || l.Device != "Fake GPU with OptiX" || l.Name != "Linux PC" ||
		l.State != LaneDone || l.FramesSaved != 4 || l.Saved != "1-4" || l.Here {
		t.Errorf("lane = %+v", l)
	}
	wantOut := filepath.Join(e.download, "Orbit Shot frames")
	if v.OutDir != wantOut {
		t.Errorf("out = %q, want %q", v.OutDir, wantOut)
	}
	if names := frameFiles(t, wantOut); !slices.Equal(names, []string{"Orbit Shot_0001.png", "Orbit Shot_0002.png", "Orbit Shot_0003.png", "Orbit Shot_0004.png"}) {
		t.Errorf("saved = %v (the partial folder must be gone)", names)
	}
	if data, _ := os.ReadFile(filepath.Join(wantOut, "Orbit Shot_0003.png")); string(data) != "picture 3" {
		t.Errorf("frame 3 = %q", data)
	}
	if !slices.ContainsFunc(v.Notes, func(n string) bool {
		return strings.Contains(n, "1 file isn't packed, so Linux PC won't have them") && strings.Contains(n, "fluid_0001.vdb")
	}) {
		t.Errorf("notes = %q", v.Notes)
	}
	if after, _ := os.ReadFile(src); string(after) != string(before) {
		t.Error("the original file changed")
	}
	waitFor(t, "the helper to forget the job", 5*time.Second, func() bool { return !h.busy() })
	if left, _ := os.ReadDir(filepath.Join(e.work, "requests")); len(left) != 0 {
		t.Errorf("left in requests: %v", left)
	}
	// With one computer, Blender renders every frame in one run.
	id2, err := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src, Frames: []protocol.FrameRange{{Start: 7, End: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	if v := e.wait(id2); v.State != JobDone || v.OutDir != wantOut+" (1)" || v.FramesSaved != 1 || v.Frames != "7" {
		t.Errorf("second job = %+v", v)
	}
	// Views never go backwards.
	e.mu.Lock()
	defer e.mu.Unlock()
	last := map[string]uint64{}
	for _, v := range e.views {
		if v.Rev <= last[v.ID] {
			t.Errorf("rev %d after %d", v.Rev, last[v.ID])
		}
		last[v.ID] = v.Rev
	}
}

func TestRequestSplitsAcrossComputers(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_END", "30")
	t.Setenv("FAKE_SLEEP", "0.05")
	e := newRequestsEnv(t, blender, true)
	e.addHelper(helperID, "Linux PC", blender)
	e.addHelper(strangerID, "Office iMac", blender)
	src := writeFakeBlend(t, t.TempDir(), "orbit.blend")
	id, err := e.r.Start(Request{PeerIDs: []string{helperID, strangerID}, Here: true, Path: src})
	if err != nil {
		t.Fatal(err)
	}
	v := e.wait(id)
	if v.State != JobDone || v.FramesSaved != 30 || len(v.Lanes) != 3 {
		t.Fatalf("job = %+v", v)
	}
	if !v.Lanes[0].Here || v.Lanes[0].Name != "Studio Mac" {
		t.Errorf("this computer's lane comes first: %+v", v.Lanes[0])
	}
	sum := 0
	for _, l := range v.Lanes {
		if l.State != LaneDone || l.FramesSaved == 0 || l.Saved == "" || l.Chunk != "" {
			t.Errorf("lane %+v", l)
		}
		sum += l.FramesSaved
	}
	if sum != 30 {
		t.Errorf("lanes saved %d frames, want 30 (each once)", sum)
	}
	if names := frameFiles(t, v.OutDir); len(names) != 30 {
		t.Errorf("%d files saved: %v", len(names), names)
	}
	// The helpers were given frames more than once (chunks), not everything at the start.
	e.client.mu.Lock()
	defer e.client.mu.Unlock()
	if e.client.calls[helperID] < 4 || e.client.calls[strangerID] < 4 {
		t.Errorf("calls = %v", e.client.calls)
	}
}

func TestRequestLaneFailsOthersFinish(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_END", "12")
	t.Setenv("FAKE_SLEEP", "0.05")
	e := newRequestsEnv(t, blender, false)
	e.addHelper(helperID, "Linux PC", blender)
	e.addHelper(strangerID, "Office iMac", brokenBlender(t, blender))
	src := writeFakeBlend(t, t.TempDir(), "orbit.blend")
	id, _ := e.r.Start(Request{PeerIDs: []string{helperID, strangerID}, Path: src})
	v := e.wait(id)
	if v.State != JobDone || v.FramesSaved != 12 {
		t.Fatalf("job = %+v", v)
	}
	broken := v.Lanes[1]
	if broken.State != LaneFailed || broken.FramesSaved != 0 || !strings.Contains(broken.Reason, "Rendering failed on Office iMac: Error: this GPU is broken") {
		t.Errorf("broken lane = %+v", broken)
	}
	if v.Lanes[0].FramesSaved != 12 {
		t.Errorf("the working lane rendered %d frames", v.Lanes[0].FramesSaved)
	}
	if !slices.ContainsFunc(v.Notes, func(n string) bool { return strings.HasPrefix(n, "Office iMac stopped: ") }) {
		t.Errorf("notes = %q", v.Notes)
	}
}

func TestRequestAllLanesFail(t *testing.T) {
	blender := writeFakeBlender(t)
	broken := brokenBlender(t, blender)
	e := newRequestsEnv(t, blender, false)
	e.addHelper(helperID, "Linux PC", broken)
	_, policy := e.addHelper(strangerID, "Office iMac", blender)
	policy.enabled.Store(false)
	src := writeFakeBlend(t, t.TempDir(), "orbit.blend")
	id, _ := e.r.Start(Request{PeerIDs: []string{helperID, strangerID}, Path: src})
	v := e.wait(id)
	if v.State != JobFailed || !strings.Contains(v.Reason, "Rendering failed on Linux PC: Error: this GPU is broken.") ||
		!strings.Contains(v.Reason, "Helper doesn't render for other devices.") {
		t.Fatalf("job = %+v", v)
	}
	for _, l := range v.Lanes {
		if l.State != LaneFailed || l.Reason == "" {
			t.Errorf("lane %+v", l)
		}
	}
}

func TestRequestHereOnly(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_END", "3")
	e := newRequestsEnv(t, blender, true)
	src := writeFakeBlend(t, t.TempDir(), "orbit.blend")
	id, err := e.r.Start(Request{Here: true, Path: src})
	if err != nil {
		t.Fatal(err)
	}
	v := e.wait(id)
	if v.State != JobDone || v.FramesSaved != 3 || len(v.Lanes) != 1 || !v.Lanes[0].Here {
		t.Fatalf("job = %+v", v)
	}
	for _, n := range v.Notes {
		if strings.Contains(n, "packed") {
			t.Errorf("no note about packing for this computer's own render: %q", n)
		}
	}
	// This computer named as a helper counts as "here".
	id, err = e.r.Start(Request{PeerIDs: []string{requesterID}, Path: src, Frames: []protocol.FrameRange{{Start: 9, End: 9}}})
	if err != nil {
		t.Fatal(err)
	}
	if v := e.wait(id); v.State != JobDone || !v.Lanes[0].Here {
		t.Fatalf("self as a helper: %+v", v)
	}
}

func TestRequestChecks(t *testing.T) {
	blender := writeFakeBlender(t)
	e := newRequestsEnv(t, blender, false)
	e.addHelper(helperID, "Linux PC", blender)
	dir := t.TempDir()
	src := writeFakeBlend(t, dir, "a.blend")
	txt := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(txt, []byte("x"), 0o644)
	empty := filepath.Join(dir, "empty.blend")
	_ = os.WriteFile(empty, nil, 0o644)
	one := []string{helperID}
	for name, req := range map[string]Request{
		"no computer": {Path: src},
		"here only":   {Here: true, Path: src}, // this requester has no Helper of its own
		"bad id":      {PeerIDs: []string{"x"}, Path: src},
		"offline":     {PeerIDs: []string{strangerID}, Path: src},
		"relative":    {PeerIDs: one, Path: "a.blend"},
		"not blend":   {PeerIDs: one, Path: txt},
		"missing":     {PeerIDs: one, Path: filepath.Join(dir, "none.blend")},
		"empty":       {PeerIDs: one, Path: empty},
		"folder":      {PeerIDs: one, Path: dir + ".blend"},
		"bad frames":  {PeerIDs: one, Path: src, Frames: []protocol.FrameRange{{Start: 5, End: 1}}},
		"bad format":  {PeerIDs: one, Path: src, Format: "GIF"},
		"relative to": {PeerIDs: one, Path: src, OutDir: "frames"},
	} {
		if _, err := e.r.Start(req); err == nil {
			t.Errorf("%s: must be refused", name)
		} else if _, ok := err.(*InputError); !ok {
			t.Errorf("%s: %T %v is no InputError", name, err, err)
		}
	}
	e.mu.Lock()
	e.online[strangerID] = protocol.DeviceInfo{ID: strangerID, Name: "Stranger"}
	e.mu.Unlock()
	if _, err := e.r.Start(Request{PeerIDs: []string{strangerID}, Path: src}); err == nil || !strings.Contains(err.Error(), "isn't a trusted device") {
		t.Errorf("untrusted helper: %v", err)
	}
}

func TestRequestDeclined(t *testing.T) {
	blender := writeFakeBlender(t)
	e := newRequestsEnv(t, blender, false)
	_, policy := e.addHelper(helperID, "Linux PC", blender)
	policy.enabled.Store(false)
	src := writeFakeBlend(t, t.TempDir(), "a.blend")
	id, err := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	if err != nil {
		t.Fatal(err)
	}
	v := e.wait(id)
	if v.State != JobFailed || !strings.Contains(v.Reason, "Helper doesn't render for other devices") || v.OutDir != "" {
		t.Fatalf("job = %+v", v)
	}
	if _, err := os.Stat(e.download); !os.IsNotExist(err) {
		t.Error("a declined render makes no folder")
	}
}

func TestRequestWithoutLocalBlender(t *testing.T) {
	blender := writeFakeBlender(t)
	e := newRequestsEnv(t, "", false)
	e.addHelper(helperID, "Linux PC", blender)
	src := writeFakeBlend(t, t.TempDir(), "a.blend")
	id, err := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	if err != nil {
		t.Fatal(err)
	}
	if v := e.wait(id); v.State != JobFailed || !strings.Contains(v.Reason, "--frames") {
		t.Fatalf("without frames: %+v", v)
	}
	out := filepath.Join(t.TempDir(), "mine")
	id, err = e.r.Start(Request{PeerIDs: []string{helperID}, Path: src, Frames: []protocol.FrameRange{{Start: 2, End: 3}}, OutDir: out})
	if err != nil {
		t.Fatal(err)
	}
	v := e.wait(id)
	if v.State != JobDone || v.LocalBlender != "" || v.OutDir != out || v.FramesSaved != 2 {
		t.Fatalf("with frames: %+v", v)
	}
	if !slices.ContainsFunc(v.Notes, func(n string) bool { return strings.Contains(n, "Blender isn't on this computer") }) {
		t.Errorf("notes = %q", v.Notes)
	}
	if _, err := os.Stat(filepath.Join(out, "a_0003.png")); err != nil {
		t.Error(err)
	}
}

func TestRequestHelperFails(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_FAIL_AT", "3")
	t.Setenv("FAKE_END", "5")
	e := newRequestsEnv(t, blender, false)
	e.addHelper(helperID, "Linux PC", blender)
	src := writeFakeBlend(t, t.TempDir(), "a.blend")
	id, err := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	if err != nil {
		t.Fatal(err)
	}
	v := e.wait(id)
	if v.State != JobFailed || v.Reason != "Rendering failed on Linux PC: Error: the fake GPU broke." || v.FramesSaved != 2 {
		t.Fatalf("job = %+v", v)
	}
	if _, err := os.Stat(filepath.Join(v.OutDir, "a_0002.png")); err != nil {
		t.Error("frames rendered before the failure are kept")
	}
}

func TestRequestPackFails(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_PACK_FAIL", "1")
	e := newRequestsEnv(t, blender, false)
	e.addHelper(helperID, "Linux PC", blender)
	src := writeFakeBlend(t, t.TempDir(), "a.blend")
	id, _ := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	if v := e.wait(id); v.State != JobFailed || v.Reason != "Blender couldn't read a.blend: Error: the file is damaged" {
		t.Fatalf("job = %+v", v)
	}
}

func TestRequestCancel(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_SLEEP", "5")
	t.Setenv("FAKE_END", "50")
	e := newRequestsEnv(t, blender, false)
	h, _ := e.addHelper(helperID, "Linux PC", blender)
	src := writeFakeBlend(t, t.TempDir(), "a.blend")
	id, _ := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	waitFor(t, "rendering", 20*time.Second, func() bool {
		v, _ := e.r.Get(id)
		return v.State == JobRendering && v.Lanes[0].CurrentFrame != nil
	})
	if err := e.r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	if v := e.wait(id); v.State != JobCancelled || v.Reason != "" {
		t.Fatalf("job = %+v", v)
	}
	waitFor(t, "the helper to forget the job", 5*time.Second, func() bool { return !h.busy() && !h.Active() })
	if err := e.r.Cancel(protocol.NewID()); err == nil {
		t.Error("an unknown job can't be cancelled")
	}
}

func TestRequestFromScene(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_START", "-2")
	e := newRequestsEnv(t, blender, false)
	e.addHelper(helperID, "Linux PC", blender)
	src := writeFakeBlend(t, t.TempDir(), "a.blend")
	id, _ := e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	if v := e.wait(id); v.State != JobFailed || !strings.Contains(v.Reason, "starts at frame -2") {
		t.Fatalf("negative scene start: %+v", v)
	}
	t.Setenv("FAKE_START", "10")
	t.Setenv("FAKE_END", "14")
	t.Setenv("FAKE_STEP", "2")
	id, _ = e.r.Start(Request{PeerIDs: []string{helperID}, Path: src})
	if v := e.wait(id); v.State != JobDone || v.Frames != "10-14x2" || v.FramesSaved != 3 {
		t.Fatalf("stepped scene: %+v", v)
	}
}

func TestRequestInspect(t *testing.T) {
	blender := writeFakeBlender(t)
	t.Setenv("FAKE_END", "48")
	e := newRequestsEnv(t, blender, false)
	src := writeFakeBlend(t, t.TempDir(), "orbit.blend")
	scene, err := e.r.Inspect(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if scene.File != "orbit.blend" || scene.FrameStart != 1 || scene.FrameEnd != 48 || scene.Engine != "CYCLES" || scene.Version != "5.2" || scene.Blender != "5.2.5" {
		t.Errorf("scene = %+v", scene)
	}
	if _, err := e.r.Inspect(context.Background(), filepath.Join(t.TempDir(), "none.blend")); err == nil {
		t.Error("a missing file must fail")
	}
	t.Setenv("FAKE_PACK_FAIL", "1")
	if _, err := e.r.Inspect(context.Background(), src); err == nil || !strings.Contains(err.Error(), "the file is damaged") {
		t.Errorf("a damaged file: %v", err)
	}
	none := newRequestsEnv(t, "", false)
	if _, err := none.r.Inspect(context.Background(), src); err == nil {
		t.Error("without Blender inspecting must fail")
	}
}

func TestSchedulerSizes(t *testing.T) {
	frames := make([]int, 100)
	for i := range frames {
		frames[i] = i
	}
	a, b := &lane{idx: 0}, &lane{idx: 1}
	s := newScheduler(frames, []*lane{a, b}, 90)
	if c, _, _ := s.next(a); len(c) != 2 || c[0] != 0 {
		t.Fatalf("first handout: %v", c)
	}
	a.spf = 3 // 90 s at 3 s per frame: 30 frames, but at most half of its share
	if c, _, _ := s.next(a); len(c) != 24 {
		t.Fatalf("paced handout: %d frames", len(c))
	}
	s.end(b) // one lane left: everything at once
	if c, _, _ := s.next(a); len(c) != 74 {
		t.Fatalf("last lane: %d frames", len(c))
	}
	if c, complete, wait := s.next(a); c != nil || complete || wait == nil {
		t.Fatalf("nothing left to give: %v %v", c, complete)
	}
	// A lane that stops gives its frames back.
	s2 := newScheduler(frames[:10], []*lane{a, b}, 90)
	a.spf, b.spf = 0, 0
	a.given, b.given, a.ended, b.ended = nil, nil, false, false
	c, _, _ := s2.next(b)
	s2.saved(b, c[0])
	s2.end(b)
	if s2.pending[0] != c[1] || len(s2.pending) != 9 {
		t.Fatalf("pending after the lane stopped: %v", s2.pending)
	}
}

func TestRangeSet(t *testing.T) {
	var rs rangeSet
	for _, f := range []int{5, 1, 2, 7, 6, 3, 9, 3} {
		rs.add(f)
	}
	if got := protocol.FormatFrames(rs.ranges); got != "1-3,5-7,9" || rs.count != 7 {
		t.Fatalf("ranges = %q (%d)", got, rs.count)
	}
	rs.add(4)
	rs.add(8)
	if got := protocol.FormatFrames(rs.ranges); got != "1-9" || rs.count != 9 {
		t.Fatalf("merged = %q (%d)", got, rs.count)
	}
}

func TestShortName(t *testing.T) {
	if got := shortName(strings.Repeat("é", 150), 201); len(got) > 201 || !strings.HasPrefix(strings.Repeat("é", 150), got) {
		t.Errorf("shortName cut a character: %d bytes", len(got))
	}
	if got := shortName("abc", 10); got != "abc" {
		t.Error(got)
	}
}
