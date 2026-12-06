//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/render"
	"chimeralink/internal/render/fakeblender"
)

// localCall calls a core's local API; out may be nil. It returns the status code and
// the body.
func localCall(t *testing.T, a *App, method, path string, body, out any) (int, string) {
	t.Helper()
	var r io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		r = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", a.UIPort(), path), r)
	req.Header.Set(tokenHeader, a.Token())
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v (%s)", method, path, err, data)
		}
	}
	return resp.StatusCode, string(data)
}

// TestTwoAppsRender renders a .blend file from core A on core B with the fake Blender,
// through A's local API and the peer API (docs/SPEC.md §9).
func TestTwoAppsRender(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	a, b := twoApps(t)
	blender, err := fakeblender.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "orbit.blend")
	if err := os.WriteFile(src, []byte("BLENDER17-01v0502REND scene"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Rendering needs trust on both sides.
	code, body := localCall(t, a, "POST", "/api/local/render", RenderRequest{PeerID: b.SelfID(), Path: src}, nil)
	if code != http.StatusBadRequest || !strings.Contains(body, "isn't a trusted device") {
		t.Fatalf("untrusted: %d %s", code, body)
	}
	if err := a.store.Trust(config.TrustedDevice{ID: b.SelfID(), Name: "Bravo"}); err != nil {
		t.Fatal(err)
	}
	if err := b.store.Trust(config.TrustedDevice{ID: a.SelfID(), Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}

	// blender_path is checked by running it.
	if code, body := localCall(t, a, "PATCH", "/api/local/settings", map[string]any{"blender_path": "/bin/ls"}, nil); code != http.StatusBadRequest || !strings.Contains(body, "That isn't a Blender program") {
		t.Fatalf("bad blender_path: %d %s", code, body)
	}
	if code, body := localCall(t, a, "PATCH", "/api/local/settings", map[string]any{"blender_path": "relative/blender"}, nil); code != http.StatusBadRequest {
		t.Fatalf("relative blender_path: %d %s", code, body)
	}
	var settings SettingsView
	if code, body := localCall(t, a, "PATCH", "/api/local/settings", map[string]any{"blender_path": blender}, &settings); code != 200 || settings.BlenderPath != blender || settings.RenderEnabled {
		t.Fatalf("A's settings: %d %s", code, body)
	}

	// B renders only once its user turns rendering on.
	var check RenderCheck
	if code, body := localCall(t, a, "POST", "/api/local/render/check", map[string]string{"peer_id": b.SelfID()}, &check); code != 200 || check.Enabled || !strings.Contains(check.Reason, "render_enabled on") {
		t.Fatalf("check while off: %d %s", code, body)
	}
	if code, body := localCall(t, b, "PATCH", "/api/local/settings", map[string]any{"render_enabled": true, "blender_path": blender}, nil); code != 200 {
		t.Fatalf("B's settings: %d %s", code, body)
	}
	if code, body := localCall(t, a, "POST", "/api/local/render/check", map[string]string{"peer_id": b.SelfID()}, &check); code != 200 || !check.Enabled || check.Self ||
		len(check.Blenders) != 1 || check.Blenders[0].Version != "5.2.5" || check.Blenders[0].Path != "" || len(check.Devices) != 1 {
		t.Fatalf("check: %d %s", code, body)
	}
	if code, body := localCall(t, b, "POST", "/api/local/render/check", nil, &check); code != 200 || !check.Self || !check.Enabled || check.Blenders[0].Path != blender {
		t.Fatalf("self check: %d %s", code, body)
	}

	for _, bad := range []RenderRequest{
		{PeerID: b.SelfID(), Path: src, Frames: "x"},
		{PeerID: b.SelfID(), Path: src, Format: "gif"},
		{PeerID: b.SelfID(), Path: "orbit.blend"},
		{PeerID: "nope", Path: src},
	} {
		if code, body := localCall(t, a, "POST", "/api/local/render", bad, nil); code != http.StatusBadRequest {
			t.Errorf("%+v: %d %s", bad, code, body)
		}
	}

	var started struct {
		JobID string `json:"job_id"`
	}
	if code, body := localCall(t, a, "POST", "/api/local/render", RenderRequest{PeerID: b.SelfID(), Path: src, Frames: "1-3", Format: "png"}, &started); code != 200 || started.JobID == "" {
		t.Fatalf("render: %d %s", code, body)
	}
	var job render.JobView
	waitUntil(t, "the render to finish", 60*time.Second, func() bool {
		for _, v := range a.State().Renders {
			if v.ID == started.JobID {
				job = v
				return v.State.Final()
			}
		}
		return false
	})
	if job.State != render.JobDone || job.FramesSaved != 3 || len(job.Lanes) != 1 || job.Lanes[0].Name != "Bravo" || job.Lanes[0].Blender != "5.2.5" {
		t.Fatalf("job = %+v", job)
	}
	want := filepath.Join(a.store.DownloadDir(), "orbit frames")
	if job.OutDir != want {
		t.Errorf("out = %q, want %q", job.OutDir, want)
	}
	for _, f := range []string{"orbit_0001.png", "orbit_0002.png", "orbit_0003.png"} {
		if _, err := os.Stat(filepath.Join(want, f)); err != nil {
			t.Error(err)
		}
	}
	waitUntil(t, "B to forget the job", 10*time.Second, func() bool { return !b.helper.Active() && !a.renderActive() })
	if code, _ := localCall(t, a, "POST", "/api/local/render/"+started.JobID+"/cancel", nil, nil); code != 200 {
		t.Errorf("cancelling a finished job: %d", code)
	}
	if code, _ := localCall(t, a, "POST", "/api/local/render/0123456789abcdef0123456789abcdef/cancel", nil, nil); code != http.StatusBadRequest {
		t.Errorf("cancelling an unknown job: %d", code)
	}
}

// TestTwoAppsRenderTogether splits a render between core A (here) and core B, and
// covers the Render view's endpoints: candidates, inspect, reveal and Env.Blender.
func TestTwoAppsRenderTogether(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	t.Setenv("FAKE_END", "20")
	t.Setenv("FAKE_SLEEP", "0.05")
	a, b := twoApps(t)
	blender, err := fakeblender.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.Trust(config.TrustedDevice{ID: b.SelfID(), Name: "Bravo"}); err != nil {
		t.Fatal(err)
	}
	if err := b.store.Trust(config.TrustedDevice{ID: a.SelfID(), Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	// A renders its own frames without render_enabled (that setting is for others).
	if code, body := localCall(t, a, "PATCH", "/api/local/settings", map[string]any{"blender_path": blender}, nil); code != 200 {
		t.Fatalf("A's settings: %d %s", code, body)
	}
	if code, body := localCall(t, b, "PATCH", "/api/local/settings", map[string]any{"render_enabled": true, "blender_path": blender}, nil); code != 200 {
		t.Fatalf("B's settings: %d %s", code, body)
	}
	waitUntil(t, "A to find Blender", 10*time.Second, func() bool { return a.env().Blender })

	var list []RenderCheck
	if code, body := localCall(t, a, "POST", "/api/local/render/candidates", nil, &list); code != 200 || len(list) != 2 {
		t.Fatalf("candidates: %d %s", code, body)
	}
	if !list[0].Self || !list[0].Enabled || list[0].ID != a.SelfID() || list[1].ID != b.SelfID() || !list[1].Enabled || list[1].Name != "Bravo" {
		t.Fatalf("candidates = %+v", list)
	}

	src := filepath.Join(t.TempDir(), "orbit.blend")
	if err := os.WriteFile(src, []byte("BLENDER17-01v0502REND scene"), 0o644); err != nil {
		t.Fatal(err)
	}
	var scene render.Scene
	if code, body := localCall(t, a, "POST", "/api/local/render/inspect", map[string]string{"path": src}, &scene); code != 200 || scene.FrameEnd != 20 || scene.File != "orbit.blend" {
		t.Fatalf("inspect: %d %s", code, body)
	}
	if code, _ := localCall(t, a, "POST", "/api/local/render/inspect", map[string]string{"path": "orbit.blend"}, nil); code != http.StatusBadRequest {
		t.Errorf("inspect a relative path: %d", code)
	}

	var started struct {
		JobID string `json:"job_id"`
	}
	req := RenderRequest{PeerIDs: []string{b.SelfID()}, Here: true, Path: src}
	if code, body := localCall(t, a, "POST", "/api/local/render", req, &started); code != 200 {
		t.Fatalf("render: %d %s", code, body)
	}
	var job render.JobView
	waitUntil(t, "the render to finish", 60*time.Second, func() bool {
		for _, v := range a.State().Renders {
			if v.ID == started.JobID {
				job = v
				return v.State.Final()
			}
		}
		return false
	})
	if job.State != render.JobDone || job.FramesSaved != 20 || len(job.Lanes) != 2 || !job.Lanes[0].Here || job.Lanes[1].Name != "Bravo" {
		t.Fatalf("job = %+v", job)
	}
	if job.Lanes[0].FramesSaved == 0 || job.Lanes[1].FramesSaved == 0 || job.Lanes[0].FramesSaved+job.Lanes[1].FramesSaved != 20 {
		t.Errorf("both computers render: %d and %d frames", job.Lanes[0].FramesSaved, job.Lanes[1].FramesSaved)
	}
	entries, _ := os.ReadDir(job.OutDir)
	if len(entries) != 20 {
		t.Errorf("%d files in %s", len(entries), job.OutDir)
	}
	if code, _ := localCall(t, a, "POST", "/api/local/render/"+started.JobID+"/reveal", nil, nil); code != 200 {
		t.Errorf("reveal: %d", code)
	}
	waitUntil(t, "both computers to be free", 10*time.Second, func() bool {
		return !a.renderActive() && !b.helper.Active()
	})
}
