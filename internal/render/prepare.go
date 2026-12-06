package render

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"chimeralink/internal/protocol"
)

// packInfo is what pack.py reports about a file.
type packInfo struct {
	Version     string   `json:"version"`
	Scene       string   `json:"scene"`
	FrameStart  int      `json:"frame_start"`
	FrameEnd    int      `json:"frame_end"`
	FrameStep   int      `json:"frame_step"`
	Engine      string   `json:"engine"`
	ResolutionX int      `json:"resolution_x"`
	ResolutionY int      `json:"resolution_y"`
	FPS         float64  `json:"fps"`
	Format      string   `json:"format"`
	MediaType   string   `json:"media_type"`
	Warnings    []string `json:"warnings"`
	Unpacked    []string `json:"unpacked"`
}

// Scene describes a .blend file's active scene (the RenderScene of docs/SPEC.md §9.6).
type Scene struct {
	File        string   `json:"file"`
	Path        string   `json:"path"`
	Version     string   `json:"version"` // the Blender version that saved it, "5.2"
	Scene       string   `json:"scene"`
	FrameStart  int      `json:"frame_start"`
	FrameEnd    int      `json:"frame_end"`
	FrameStep   int      `json:"frame_step"`
	Engine      string   `json:"engine"`
	Format      string   `json:"format"`
	MediaType   string   `json:"media_type"`
	ResolutionX int      `json:"resolution_x"`
	ResolutionY int      `json:"resolution_y"`
	FPS         float64  `json:"fps"`
	Unpacked    []string `json:"unpacked"` // files it uses that aren't inside it (at most 200)
	Blender     string   `json:"blender"`  // the Blender that read it
}

// ErrInspect wraps Blender's reason when it couldn't read a file.
var ErrInspect = errors.New("Blender couldn't read")

// Inspect reads the active scene of the .blend file at path with this computer's
// Blender (pack.py's inspect mode). It returns ErrNoBlender without a Blender, an
// *InputError for a path that isn't a readable .blend file, and an error wrapping
// ErrInspect when Blender couldn't read it.
func (r *Requests) Inspect(ctx context.Context, path string) (Scene, error) {
	base := filepath.Base(path)
	if !filepath.IsAbs(path) {
		return Scene{}, inputErr("Give the file's full path.")
	}
	if !protocol.ValidRenderName(base) {
		return Scene{}, inputErr("%s isn't a Blender file (its name must end in .blend).", base)
	}
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return Scene{}, inputErr("Can't open %s.", base)
	}
	installs, err := r.o.Finder.Installs(ctx)
	if err != nil {
		return Scene{}, err
	}
	fileVersion, known := ReadBlendVersion(path)
	pick, _ := Pick(installs, fileVersion, known)
	tempDir, err := os.MkdirTemp(ensureSubdir(r.o.WorkDir, "requests"), "inspect-")
	if err != nil {
		return Scene{}, fmt.Errorf("couldn't read the file: %v", err)
	}
	defer os.RemoveAll(tempDir)
	info, err := r.runPack(ctx, pick, path, tempDir, "inspect")
	if err != nil {
		return Scene{}, err
	}
	unpacked := make([]string, 0, len(info.Unpacked))
	for _, p := range info.Unpacked {
		unpacked = append(unpacked, cleanLine(p, 500))
	}
	return Scene{
		File: base, Path: path, Version: cleanLine(info.Version, 10), Scene: cleanLine(info.Scene, 100),
		FrameStart: info.FrameStart, FrameEnd: info.FrameEnd, FrameStep: max(info.FrameStep, 1),
		Engine: cleanLine(info.Engine, 40), Format: cleanLine(info.Format, 40), MediaType: cleanLine(info.MediaType, 40),
		ResolutionX: info.ResolutionX, ResolutionY: info.ResolutionY, FPS: info.FPS,
		Unpacked: unpacked, Blender: pick.Version.String(),
	}, nil
}

// prepare reads (and packs) the file with this computer's Blender when there is one.
func (r *Requests) prepare(ctx context.Context, jr *jobRun) error {
	src := jr.req.Path
	jr.sendPath = src
	fileVersion, known := ReadBlendVersion(src)
	if known {
		jr.version = fileVersion.Short()
	}
	installs, err := r.o.Finder.Installs(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if jr.req.Frames == nil {
			return errors.New("Blender isn't on this computer, so ChimeraLink can't read the file's frames. Give them with --frames.")
		}
		jr.frames = jr.req.Frames
		r.addNote(jr.reqJob, "Blender isn't on this computer, so the file goes as it is: the textures and other files it uses must be packed into it.")
		return r.statFile(jr)
	}
	tempDir, err := os.MkdirTemp(ensureSubdir(r.o.WorkDir, "requests"), jr.id+"-")
	if err != nil {
		return fmt.Errorf("Couldn't prepare the file: %v", err)
	}
	jr.tempDir = tempDir
	if !known && len(installs) > 1 {
		// A compressed file: learn its version before the Blender that packs it is
		// chosen (packing saves it in that Blender's format).
		if info, err := r.runPack(ctx, installs[0], src, tempDir, "inspect"); err == nil {
			if v, ok := ParseShortVersion(info.Version); ok {
				fileVersion, known = v, true
			}
		}
	}
	pick, _ := Pick(installs, fileVersion, known)
	r.update(jr.reqJob, true, func(v *JobView) { v.LocalBlender = pick.Version.String() })
	mode := "pack"
	if jr.req.NoPack {
		mode = "inspect"
	}
	info, err := r.runPack(ctx, pick, src, tempDir, mode)
	if err != nil {
		return err
	}
	if v, ok := ParseShortVersion(info.Version); ok {
		jr.version = v.Short()
	}
	if mode == "pack" {
		jr.sendPath = filepath.Join(tempDir, "job.blend")
		jr.version = pick.Version.Short() // the copy is saved by this Blender
	}
	jr.frames = jr.req.Frames
	if jr.frames == nil {
		if info.FrameStart < 0 {
			return fmt.Errorf("The scene starts at frame %d, and only frames 0 and higher can be rendered this way for now. Give the frames with --frames.", info.FrameStart)
		}
		jr.frames = []protocol.FrameRange{{Start: info.FrameStart, End: max(info.FrameEnd, info.FrameStart), Step: max(info.FrameStep, 1)}}
		if err := protocol.ValidFrameRanges(jr.frames); err != nil {
			return fmt.Errorf("The scene's frames can't be rendered: %v.", err)
		}
	}
	for _, w := range info.Warnings {
		r.addNote(jr.reqJob, cleanLine(w, 300))
	}
	if remote := jr.remoteNames(); len(info.Unpacked) > 0 && remote != "" {
		n := len(info.Unpacked)
		names := make([]string, 0, 5)
		for _, p := range info.Unpacked[:min(n, 5)] {
			names = append(names, cleanLine(p, 200))
		}
		what := "1 file isn't"
		if n > 1 {
			what = fmt.Sprintf("%d files aren't", n)
		}
		more := ""
		if n > 5 {
			more = ", …"
		}
		r.addNote(jr.reqJob, fmt.Sprintf("%s packed, so %s won't have them: %s%s", what, remote, strings.Join(names, ", "), more))
	}
	r.update(jr.reqJob, true, func(v *JobView) { v.Engine = cleanLine(info.Engine, 40) })
	return r.statFile(jr)
}

// statFile records the size of the file to send and the frames.
func (r *Requests) statFile(jr *jobRun) error {
	fi, err := os.Stat(jr.sendPath)
	if err != nil {
		return fmt.Errorf("Can't read the file: %v", err)
	}
	if fi.Size() < 1 || fi.Size() > protocol.MaxRenderBlendBytes {
		return errors.New("The file is too large to send (at most 64 GB).")
	}
	jr.sendSize = fi.Size()
	total := len(protocol.FrameList(jr.frames))
	r.update(jr.reqJob, true, func(v *JobView) {
		v.BytesTotal = fi.Size()
		v.Frames = protocol.FormatFrames(jr.frames)
		v.FramesTotal = total
	})
	return nil
}

// runPack runs pack.py on src in mode "pack" (the packed copy goes to
// <tempDir>/job.blend) or "inspect".
func (r *Requests) runPack(ctx context.Context, in Install, src, tempDir, mode string) (packInfo, error) {
	script, err := writeScriptTo(tempDir, "pack.py")
	if err != nil {
		return packInfo{}, fmt.Errorf("Couldn't prepare the file: %v", err)
	}
	infoPath := filepath.Join(tempDir, "info-"+mode+".json")
	out := filepath.Join(tempDir, "job.blend")
	var tail []string
	var lastError string
	code, err := blenderRun{
		program: in.Path,
		args: []string{"-b", "-Y", "--factory-startup", src,
			"--python-exit-code", "3", "--python", script, "--", mode, out, infoPath},
		dir: tempDir,
		onLine: func(l string) {
			l = cleanLine(l, 300)
			if l == "" {
				return
			}
			tail = append(tail, l)
			if len(tail) > 20 {
				tail = tail[1:]
			}
			if errorWord.MatchString(l) && !strings.Contains(l, "Not freed memory blocks") {
				lastError = l
			}
		},
	}.run(ctx)
	if ctx.Err() != nil {
		return packInfo{}, ctx.Err()
	}
	if err != nil {
		return packInfo{}, fmt.Errorf("Blender didn't start on this computer: %v", err)
	}
	data, rerr := os.ReadFile(infoPath)
	var info packInfo
	if code != 0 || rerr != nil || json.Unmarshal(data, &info) != nil {
		r.o.Logf("render: Blender couldn't read %s (exit code %d):\n%s", cleanLine(filepath.Base(src), 100), code, strings.Join(tail, "\n"))
		if lastError == "" {
			lastError = fmt.Sprintf("exit code %d", code)
		}
		return packInfo{}, fmt.Errorf("%w %s: %s", ErrInspect, filepath.Base(src), lastError)
	}
	return info, nil
}
