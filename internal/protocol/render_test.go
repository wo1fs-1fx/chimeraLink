package protocol

import (
	"slices"
	"strings"
	"testing"
)

func TestParseFrames(t *testing.T) {
	good := []struct {
		spec   string
		frames []int
		format string
	}{
		{"1-4", []int{1, 2, 3, 4}, "1-4"},
		{" 7 ", []int{7}, "7"},
		{"0", []int{0}, "0"},
		{"1-9x4", []int{1, 5, 9}, "1-9x4"},
		{"1-10X5", []int{1, 6}, "1-10x5"},
		{"5,1-3,3", []int{1, 2, 3, 5}, "5,1-3,3"},
		{"1048574", []int{1048574}, "1048574"},
	}
	for _, c := range good {
		rs, err := ParseFrames(c.spec)
		if err != nil {
			t.Errorf("ParseFrames(%q): %v", c.spec, err)
			continue
		}
		if got := FrameList(rs); !slices.Equal(got, c.frames) {
			t.Errorf("FrameList(ParseFrames(%q)) = %v, want %v", c.spec, got, c.frames)
		}
		if got := FormatFrames(rs); got != c.format {
			t.Errorf("FormatFrames(ParseFrames(%q)) = %q, want %q", c.spec, got, c.format)
		}
	}
	bad := []string{"", " ", "x", "1-", "-1", "-5-3", "3-1", "1-3x0", "1x2", "1,,2", "1048575", "12345678", "1.5", "a-b", "1-3x"}
	for _, spec := range bad {
		if rs, err := ParseFrames(spec); err == nil {
			t.Errorf("ParseFrames(%q) = %v, want an error", spec, rs)
		}
	}
}

func TestValidFrameRanges(t *testing.T) {
	if err := ValidFrameRanges(nil); err == nil {
		t.Error("no ranges must be refused")
	}
	if err := ValidFrameRanges([]FrameRange{{Start: 0, End: MaxRenderFrames - 1}}); err != nil {
		t.Errorf("exactly MaxRenderFrames frames: %v", err)
	}
	if err := ValidFrameRanges([]FrameRange{{Start: 0, End: MaxRenderFrames}}); err == nil {
		t.Error("one frame too many must be refused")
	}
	// A frame listed twice counts twice, so overlapping ranges can't make the helper
	// walk more than MaxRenderFrames frames.
	twice := []FrameRange{{Start: 0, End: 60000}, {Start: 0, End: 60000}}
	if err := ValidFrameRanges(twice); err == nil {
		t.Error("overlapping ranges over the limit must be refused")
	}
	many := make([]FrameRange, MaxRenderRanges+1)
	if err := ValidFrameRanges(many); err == nil || !strings.Contains(err.Error(), "ranges") {
		t.Errorf("too many ranges: %v", err)
	}
	for _, r := range []FrameRange{
		{Start: -1, End: 3}, {Start: 3, End: 1}, {Start: 1, End: MaxRenderFrame + 1}, {Start: 1, End: 3, Step: -2},
		{Start: 1, End: 3, Step: MaxRenderFrame + 1},
	} {
		if err := ValidFrameRanges([]FrameRange{r}); err == nil {
			t.Errorf("range %+v must be refused", r)
		}
	}
	// Step 0 means 1.
	if got := FrameList([]FrameRange{{Start: 2, End: 4}}); !slices.Equal(got, []int{2, 3, 4}) {
		t.Errorf("step 0 frames = %v", got)
	}
}

func TestRenderFormat(t *testing.T) {
	for in, want := range map[string]string{"": "", "png": "PNG", " PNG ": "PNG", "jpg": "JPEG", "jpeg": "JPEG", "exr": "OPEN_EXR", "OPEN_EXR": "OPEN_EXR", "tif": "TIFF", "tiff": "TIFF"} {
		got, err := RenderFormat(in)
		if err != nil || got != want {
			t.Errorf("RenderFormat(%q) = %q, %v; want %q", in, got, err, want)
		}
		if !ValidRenderFormat(got) {
			t.Errorf("ValidRenderFormat(%q) = false", got)
		}
	}
	for _, in := range []string{"gif", "FFMPEG", "png;rm"} {
		if _, err := RenderFormat(in); err == nil {
			t.Errorf("RenderFormat(%q) must fail", in)
		}
	}
	if ValidRenderFormat("FFMPEG") || ValidRenderFormat("png") {
		t.Error("ValidRenderFormat takes Blender's names only")
	}
}

func TestValidRenderName(t *testing.T) {
	for _, n := range []string{"scene.blend", "Orbit Shot.BLEND", "ü.blend"} {
		if !ValidRenderName(n) {
			t.Errorf("%q must be valid", n)
		}
	}
	for _, n := range []string{"", ".blend", "scene.blend1", "scene.txt", "bad\x00.blend", "bad\n.blend", strings.Repeat("a", 250) + ".blend", "\xff.blend"} {
		if ValidRenderName(n) {
			t.Errorf("%q must be invalid", n)
		}
	}
}

func TestValidateRenderOffer(t *testing.T) {
	valid := func() *RenderOffer {
		return &RenderOffer{JobID: NewID(), Name: "orbit.blend", BlendSize: 100, BlendVersion: "5.2",
			Frames: []FrameRange{{Start: 1, End: 10, Step: 1}}, Format: RenderFormatPNG}
	}
	if err := ValidateRenderOffer(valid()); err != nil {
		t.Fatalf("valid offer: %v", err)
	}
	for name, mutate := range map[string]func(*RenderOffer){
		"job id":      func(o *RenderOffer) { o.JobID = "nope" },
		"name":        func(o *RenderOffer) { o.Name = "orbit.txt" },
		"empty file":  func(o *RenderOffer) { o.BlendSize = 0 },
		"huge file":   func(o *RenderOffer) { o.BlendSize = MaxRenderBlendBytes + 1 },
		"version":     func(o *RenderOffer) { o.BlendVersion = "5" },
		"version2":    func(o *RenderOffer) { o.BlendVersion = "5.2.1" },
		"format":      func(o *RenderOffer) { o.Format = "FFMPEG" },
		"no frames":   func(o *RenderOffer) { o.Frames = nil },
		"neg frames":  func(o *RenderOffer) { o.Frames = []FrameRange{{Start: -3, End: 2}} },
		"many frames": func(o *RenderOffer) { o.Frames = []FrameRange{{Start: 0, End: MaxRenderFrame}} },
	} {
		o := valid()
		mutate(o)
		if err := ValidateRenderOffer(o); err == nil {
			t.Errorf("%s: offer %+v must be refused", name, o)
		}
	}
	if err := ValidateRenderOffer(nil); err == nil {
		t.Error("nil offer must be refused")
	}
	o := valid()
	o.BlendVersion = ""
	o.Format = ""
	if err := ValidateRenderOffer(o); err != nil {
		t.Errorf("unknown version and the scene's format: %v", err)
	}
}

func TestRenderPaths(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef"
	if got := RenderJobPath(id); got != "/api/v1/render/jobs/"+id {
		t.Error(got)
	}
	if got := RenderBlendPath(id); got != "/api/v1/render/jobs/"+id+"/blend" {
		t.Error(got)
	}
	if got := RenderFramePath(id, 12); got != "/api/v1/render/jobs/"+id+"/frames/12" {
		t.Error(got)
	}
}
