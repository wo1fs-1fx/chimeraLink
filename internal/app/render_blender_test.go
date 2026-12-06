//go:build unix

package app

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/render"
)

// makeSceneScript builds a small scene that uses an external texture (packing must
// put it into the file) and renders 2 frames with Cycles.
const makeSceneScript = `
import os, sys
import bpy
out = sys.argv[sys.argv.index("--") + 1]
os.makedirs(os.path.join(out, "tex"), exist_ok=True)
img = bpy.data.images.new("checker", 16, 16)
img.generated_type = "COLOR_GRID"
tex = os.path.join(out, "tex", "checker.png")
img.filepath_raw = tex
img.file_format = "PNG"
img.save()
img = bpy.data.images.load(tex)
scene = bpy.context.scene
scene.render.resolution_x, scene.render.resolution_y = 64, 36
scene.frame_start, scene.frame_end = 1, 2
scene.render.engine = "CYCLES"
scene.cycles.samples = 4
mat = bpy.data.materials.new("Tex")
mat.use_nodes = True
node = mat.node_tree.nodes.new("ShaderNodeTexImage")
node.image = img
mat.node_tree.links.new(node.outputs["Color"], mat.node_tree.nodes["Principled BSDF"].inputs["Base Color"])
bpy.data.objects["Cube"].data.materials.append(mat)
bpy.ops.wm.save_as_mainfile(filepath=os.path.join(out, "scene.blend"))
`

// TestTwoAppsRenderRealBlender renders a scene with a real Blender through two cores.
// It runs only with CHIMERALINK_TEST_BLENDER set to Blender's program, such as
// /Applications/Blender.app/Contents/MacOS/Blender.
func TestTwoAppsRenderRealBlender(t *testing.T) {
	blender := os.Getenv("CHIMERALINK_TEST_BLENDER")
	if blender == "" {
		t.Skip("set CHIMERALINK_TEST_BLENDER to a Blender program to run this test")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "make.py")
	if err := os.WriteFile(script, []byte(makeSceneScript), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, blender, "-b", "-Y", "--factory-startup", "--python", script, "--", dir).CombinedOutput(); err != nil {
		t.Fatalf("making the scene: %v\n%s", err, out)
	}
	src := filepath.Join(dir, "scene.blend")

	a, b := twoApps(t)
	if err := a.store.Trust(config.TrustedDevice{ID: b.SelfID(), Name: "Bravo"}); err != nil {
		t.Fatal(err)
	}
	if err := b.store.Trust(config.TrustedDevice{ID: a.SelfID(), Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		app   *App
		patch map[string]any
	}{{a, map[string]any{"blender_path": blender}}, {b, map[string]any{"blender_path": blender, "render_enabled": true}}} {
		if code, body := localCall(t, c.app, "PATCH", "/api/local/settings", c.patch, nil); code != http.StatusOK {
			t.Fatalf("settings: %d %s", code, body)
		}
	}
	var started struct {
		JobID string `json:"job_id"`
	}
	if code, body := localCall(t, a, "POST", "/api/local/render", RenderRequest{PeerID: b.SelfID(), Path: src}, &started); code != http.StatusOK {
		t.Fatalf("render: %d %s", code, body)
	}
	var job render.JobView
	waitUntil(t, "the render to finish", 3*time.Minute, func() bool {
		for _, v := range a.State().Renders {
			if v.ID == started.JobID {
				job = v
				return v.State.Final()
			}
		}
		return false
	})
	t.Logf("job: %+v", job)
	if job.State != render.JobDone || job.FramesSaved != 2 || job.Frames != "1-2" || job.Engine != "CYCLES" || len(job.Lanes) != 1 || job.Lanes[0].Device == "" {
		t.Fatalf("job = %+v", job)
	}
	for _, n := range job.Notes {
		if strings.Contains(n, "packed") {
			t.Errorf("the texture must be packed: %q", n)
		}
	}
	for _, f := range []string{"scene_0001.png", "scene_0002.png"} {
		data, err := os.ReadFile(filepath.Join(job.OutDir, f))
		if err != nil || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
			t.Errorf("%s: %v (%d bytes)", f, err, len(data))
		}
	}
}
