package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"chimeralink/internal/app"
	"chimeralink/internal/render"
	"chimeralink/internal/render/fakeblender"
)

func TestRenderArgumentErrors(t *testing.T) {
	dir := t.TempDir()
	blend := filepath.Join(dir, "a.blend")
	if err := os.WriteFile(blend, []byte("BLENDER17-01v0502"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"render", blend}, // no --on or --here
		{"render", "--list", "--on", "PC"},
		{"render", "--watch", "ab", blend},
		{"render", "--watch", "ab", "--cancel", "cd"},
		{"render", "--cancel", "ab", "--json"},
		{"render", "--check", "--on", "A", "--on", "B"},
		{"render", "--on", "PC"},                                // no file
		{"render", "--on", "PC", blend, blend},                  // two files
		{"render", "--on", "PC", "--frames", "5-1", blend},      // bad frames
		{"render", "--on", "PC", "--frames", "-3", blend},       // negative frames
		{"render", "--on", "PC", "--format", "gif", blend},      // bad format
		{"render", "--on", "PC", filepath.Join(dir, "x.blend")}, // missing file
		{"render", "--check", blend},                            // --check takes no file
		{"render", "--check", "--frames", "1-2"},
		{"render", "--bogus"},
	} {
		if code, _, errOut := runCLI(t, append([]string{"--config-dir", dir}, args...)...); code != exitUsage || errOut == "" {
			t.Errorf("%v = %d %q, want a usage error", args, code, errOut)
		}
	}
	if code, out, _ := runCLI(t, "help"); code != exitOK || !strings.Contains(out, "chimeralink render --on DEVICE FILE.blend") {
		t.Errorf("help lacks render:\n%s", out)
	}
}

// TestRenderNeedsRunningApp: a detached job must outlive the command, and --watch and
// --cancel act on the app's jobs, so none of them starts an ephemeral core.
func TestRenderNeedsRunningApp(t *testing.T) {
	dir := t.TempDir()
	blend := filepath.Join(dir, "a.blend")
	if err := os.WriteFile(blend, []byte("BLENDER17-01v0502"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"render", "--on", "PC", "--detach", blend},
		{"render", "--watch", "ab"},
		{"render", "--cancel", "ab"},
	} {
		code, out, errOut := runCLI(t, append([]string{"--config-dir", dir}, args...)...)
		if code != exitFail || out != "" || errOut != "chimeralink: ChimeraLink isn't running: start it, then try again\n" {
			t.Errorf("%v = %d %q %q", args, code, out, errOut)
		}
	}
}

func TestRenderConfigKeys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chimeralink")
	code, out, errOut := runCLI(t, "--config-dir", dir, "config")
	if code != exitOK || !strings.Contains(out, "render_enabled           false") || !strings.Contains(out, "blender_path             auto") {
		t.Fatalf("config = %d %q %q", code, out, errOut)
	}
	if code, out, errOut := runCLI(t, "--config-dir", dir, "config", "set", "render_enabled", "on"); code != exitOK || !strings.HasPrefix(out, "render_enabled = true") {
		t.Fatalf("set render_enabled = %d %q %q", code, out, errOut)
	}
	if runtime.GOOS == "windows" {
		return
	}
	blender, err := fakeblender.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A relative path is made absolute where the command runs.
	t.Chdir(filepath.Dir(blender))
	if code, out, errOut := runCLI(t, "--config-dir", dir, "config", "set", "blender_path", "blender"); code != exitOK || !strings.Contains(out, "blender_path = "+blender) {
		t.Fatalf("set blender_path = %d %q %q", code, out, errOut)
	}
	if code, out, _ := runCLI(t, "--config-dir", dir, "config", "get", "blender_path"); code != exitOK || out != blender+"\n" {
		t.Fatalf("get blender_path = %d %q", code, out)
	}
	notBlender := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(notBlender, []byte("#!/bin/sh\necho hello\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI(t, "--config-dir", dir, "config", "set", "blender_path", notBlender); code != exitFail || !strings.Contains(errOut, "That isn't a Blender program") {
		t.Fatalf("set a program that isn't Blender = %d %q", code, errOut)
	}
	if code, out, _ := runCLI(t, "--config-dir", dir, "config", "set", "blender_path", "auto"); code != exitOK || !strings.HasPrefix(out, "blender_path = auto") {
		t.Fatalf("back to auto = %d %q", code, out)
	}
}

// scriptedBackend replays render events to watchRender and answers State.
type scriptedBackend struct {
	backend
	events []render.JobView
	state  app.State
}

func (s scriptedBackend) State(context.Context) (app.State, error) { return s.state, nil }

func (s scriptedBackend) Events(ctx context.Context, fn func(name string, data []byte) error) error {
	hello, _ := json.Marshal(app.State{Renders: []render.JobView{s.events[0]}})
	if err := fn("hello", hello); err != nil {
		return err
	}
	for _, v := range s.events[1:] {
		data, _ := json.Marshal(v)
		if err := fn("render", data); err != nil {
			return err
		}
		other, _ := json.Marshal(render.JobView{ID: "someone else's", State: render.JobFailed, Rev: 99})
		if err := fn("render", other); err != nil {
			return err
		}
	}
	return errors.New("stream ended")
}

func TestWatchRenderAndProgress(t *testing.T) {
	start := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	end := start.Add(62*time.Minute + 5*time.Second)
	cur := 2
	lane := render.LaneView{ID: "l1", Name: "Linux PC", State: render.LaneStarting}
	base := render.JobView{ID: "job", File: "orbit.blend", Frames: "1-3", FramesTotal: 3, StartedAt: start, Lanes: []render.LaneView{lane}}
	step := func(rev uint64, fn func(v *render.JobView)) render.JobView {
		v := base
		v.Lanes = []render.LaneView{lane}
		v.Rev = rev
		fn(&v)
		return v
	}
	note := []string{"1 file isn't packed, so Linux PC won't have them: /a.vdb"}
	events := []render.JobView{
		step(1, func(v *render.JobView) { v.State = render.JobPreparing }),
		step(2, func(v *render.JobView) { v.State, v.LocalBlender = render.JobPreparing, "5.2.2" }),
		step(3, func(v *render.JobView) {
			v.State, v.LocalBlender, v.BytesTotal, v.Notes = render.JobSending, "5.2.2", 2_000_000, note
		}),
		step(2, func(v *render.JobView) { v.State = render.JobPreparing }), // stale: ignored
		step(4, func(v *render.JobView) {
			v.State, v.Notes = render.JobRendering, note
			v.Lanes[0].Blender, v.Lanes[0].Device, v.Lanes[0].CurrentFrame = "5.2.5", "RTX with OptiX", &cur
		}),
		step(5, func(v *render.JobView) {
			v.State, v.FramesSaved, v.OutDir, v.Notes = render.JobRendering, 2, "/out/orbit frames", note
			v.Lanes[0].FramesSaved = 2
		}),
		step(6, func(v *render.JobView) {
			v.State, v.FramesSaved, v.OutDir, v.FinishedAt = render.JobDone, 3, "/out/orbit frames", &end
			v.Lanes[0].FramesSaved = 3
		}),
	}
	var out, notes bytes.Buffer
	p := newRenderProgress(&out, &notes, false)
	last, err := watchRender(context.Background(), scriptedBackend{events: events}, "job", p.update)
	p.finish()
	if err != nil || last.State != render.JobDone || last.Rev != 6 {
		t.Fatalf("watchRender = %+v, %v", last, err)
	}
	want := "Preparing orbit.blend with Blender 5.2.2...\n" +
		"Sending orbit.blend (2.0 MB) to Linux PC...\n" +
		"Rendering frames 1-3 on Linux PC (Blender 5.2.5, RTX with OptiX)\n" +
		"Saved 2 of 3 frames\n"
	if out.String() != want {
		t.Errorf("progress:\n%s\nwant:\n%s", out.String(), want)
	}
	if notes.String() != "Note: 1 file isn't packed, so Linux PC won't have them: /a.vdb\n" {
		t.Errorf("notes = %q", notes.String())
	}
	if got := renderOutcome(last); got != "Rendered 3 frames on Linux PC in 1 h 2 min. Saved in /out/orbit frames" {
		t.Errorf("outcome = %q", got)
	}
	for d, want := range map[time.Duration]string{45 * time.Second: "45 s", 200 * time.Second: "3 min 20 s", 3725 * time.Second: "1 h 2 min"} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestProgressWithSeveralComputers(t *testing.T) {
	cur := 7
	here := render.LaneView{ID: "a", Name: "Studio Mac", Here: true, Blender: "5.2.2", Device: "Apple M3 Max with Metal", FramesSaved: 4, CurrentFrame: &cur}
	far := render.LaneView{ID: "b", Name: "Linux PC", Blender: "5.2.5", Device: "RTX with OptiX", FramesSaved: 6}
	v := render.JobView{ID: "job", File: "orbit.blend", Frames: "1-20", FramesTotal: 20, FramesSaved: 10, BytesTotal: 1000,
		State: render.JobSending, Lanes: []render.LaneView{here, far}}
	var out, notes bytes.Buffer
	p := newRenderProgress(&out, &notes, false)
	p.update(v)
	v.State = render.JobRendering
	p.update(v)
	want := "Sending orbit.blend (1.0 KB) to Linux PC...\n" +
		"Rendering frames 1-20 on Studio Mac (this computer) and Linux PC\n" +
		"  Studio Mac (this computer) renders with Blender 5.2.2, Apple M3 Max with Metal\n" +
		"  Linux PC renders with Blender 5.2.5, RTX with OptiX\n" +
		"Saved 10 of 20 frames\n"
	if out.String() != want {
		t.Errorf("progress:\n%s\nwant:\n%s", out.String(), want)
	}
	if got := frameLine(v); got != "10 of 20 frames saved  (Studio Mac 4, Linux PC 6)" {
		t.Errorf("frameLine = %q", got)
	}
	v.State = render.JobDone
	if got := renderOutcome(v); !strings.HasPrefix(got, "Rendered 10 frames on Studio Mac and Linux PC") {
		t.Errorf("outcome = %q", got)
	}
}

func TestFindRenderJob(t *testing.T) {
	b := scriptedBackend{state: app.State{Renders: []render.JobView{{ID: "abcd1234"}, {ID: "abff5678"}}}}
	if id, err := findRenderJob(context.Background(), b, "ABCD"); err != nil || id != "abcd1234" {
		t.Errorf("unique prefix: %q %v", id, err)
	}
	if _, err := findRenderJob(context.Background(), b, "ab"); err == nil || !strings.Contains(err.Error(), "matches 2") {
		t.Errorf("ambiguous: %v", err)
	}
	if _, err := findRenderJob(context.Background(), b, "ff"); err == nil {
		t.Error("no match must fail")
	}
}
