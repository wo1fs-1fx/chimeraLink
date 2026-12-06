package protocol

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Peer API paths of rendering Blender files on another device (docs/SPEC.md §9.3).
const (
	PathRender     = "/api/v1/render"
	PathRenderJobs = "/api/v1/render/jobs"
)

// RenderJobPath is the status (GET) / cancel (DELETE) path of a render job.
func RenderJobPath(id string) string { return PathRenderJobs + "/" + id }

// RenderBlendPath is the path (PUT) where the requester uploads a job's .blend file.
func RenderBlendPath(id string) string { return PathRenderJobs + "/" + id + "/blend" }

// RenderFramesPath is the path (POST) where the requester gives a job more frames.
func RenderFramesPath(id string) string { return PathRenderJobs + "/" + id + "/frames" }

// RenderFramePath is the path (GET) of one finished frame of a render job.
func RenderFramePath(id string, frame int) string {
	return PathRenderJobs + "/" + id + "/frames/" + strconv.Itoa(frame)
}

// Render limits.
const (
	MaxRenderOfferBytes   = 1 << 20  // max JSON size of a RenderOffer
	MaxRenderBlendBytes   = 64 << 30 // largest .blend file a job may carry
	MaxRenderFrames       = 100000   // frames per job
	MaxRenderRanges       = 1000     // frame ranges per job
	MaxRenderFrame        = 1048574  // Blender's highest frame number (MAXFRAME)
	MaxRenderStatusFrames = 1000     // finished frames listed in one RenderStatus
)

// RenderInfo answers GET /api/v1/render: whether the device renders for the caller,
// with which Blender versions (newest first) and GPUs.
type RenderInfo struct {
	Enabled  bool     `json:"enabled"`
	Reason   string   `json:"reason,omitempty"` // why not, when Enabled is false
	Blenders []string `json:"blenders,omitempty"`
	Devices  []string `json:"devices,omitempty"`
	Busy     bool     `json:"busy,omitempty"`
}

// FrameRange is an inclusive range of frames: Start, Start+Step, … up to End. Step 0
// means 1.
type FrameRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
	Step  int `json:"step,omitempty"`
}

// step returns the range's step (at least 1).
func (r FrameRange) step() int { return max(r.Step, 1) }

// RenderOffer is the body of POST /api/v1/render/jobs. A job is open-ended: Frames are
// its first frames, the requester adds more with RenderAddFrames, and a job whose
// frames are all rendered is RenderIdle until then.
type RenderOffer struct {
	JobID        string       `json:"job_id"` // NewID() chosen by the requester
	Name         string       `json:"name"`   // the .blend file's name, for display
	BlendSize    int64        `json:"blend_size"`
	BlendVersion string       `json:"blend_version,omitempty"` // "5.2"; "" when unknown
	Frames       []FrameRange `json:"frames"`
	Format       string       `json:"format,omitempty"` // "" keeps the scene's format
}

// RenderAddFrames is the body of POST /api/v1/render/jobs/{id}/frames: more frames
// for a job (frames it doesn't have yet).
type RenderAddFrames struct {
	Frames []FrameRange `json:"frames"`
}

// RenderState is the helper-side state of a render job.
type RenderState string

const (
	RenderWaiting   RenderState = "waiting"   // accepted, waiting for the .blend file
	RenderRendering RenderState = "rendering" // Blender renders the job's frames
	RenderIdle      RenderState = "idle"      // every frame given so far is rendered
	RenderFailed    RenderState = "failed"
	RenderCancelled RenderState = "cancelled"
)

// Final reports whether s is a final state (the job has ended).
func (s RenderState) Final() bool { return s == RenderFailed || s == RenderCancelled }

// RenderFrame is a finished frame of a render job.
type RenderFrame struct {
	Frame int    `json:"frame"`
	Size  int64  `json:"size"`
	Ext   string `json:"ext"` // ".png"
}

// RenderStatus answers the job routes: GET /api/v1/render/jobs/{id} (a long-poll) and
// PUT …/blend.
type RenderStatus struct {
	State       RenderState   `json:"state"`
	Reason      string        `json:"reason,omitempty"`
	Rev         uint64        `json:"rev"`
	Blender     string        `json:"blender,omitempty"` // version that renders
	Device      string        `json:"device,omitempty"`  // "NVIDIA … with OptiX", "CPU"
	Engine      string        `json:"engine,omitempty"`  // "CYCLES", "BLENDER_EEVEE"…
	Notes       []string      `json:"notes,omitempty"`
	FramesTotal int           `json:"frames_total"`
	FramesDone  int           `json:"frames_done"`
	From        int           `json:"from"`             // index of Frames[0] among the finished frames
	Frames      []RenderFrame `json:"frames,omitempty"` // finished frames from index From on
	// CurrentFrame is the frame Blender renders now (nil while none renders) and
	// Progress how far it is, from 0 to 1.
	CurrentFrame *int    `json:"current_frame,omitempty"`
	Progress     float64 `json:"progress"`
}

// Image formats a render job may ask for, by the name Blender gives them.
const (
	RenderFormatPNG  = "PNG"
	RenderFormatJPEG = "JPEG"
	RenderFormatEXR  = "OPEN_EXR"
	RenderFormatTIFF = "TIFF"
)

// RenderFormat returns Blender's name of an image format given as png, jpeg (jpg),
// exr or tiff (tif), in any case, or as Blender's own name. "" stays "" (keep the
// scene's format).
func RenderFormat(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return "", nil
	case "png":
		return RenderFormatPNG, nil
	case "jpeg", "jpg":
		return RenderFormatJPEG, nil
	case "exr", "open_exr", "openexr":
		return RenderFormatEXR, nil
	case "tiff", "tif":
		return RenderFormatTIFF, nil
	}
	return "", fmt.Errorf("unknown image format %q: use png, jpeg, exr or tiff", s)
}

// ValidRenderFormat reports whether f is "" or one of the RenderFormat* names.
func ValidRenderFormat(f string) bool {
	switch f {
	case "", RenderFormatPNG, RenderFormatJPEG, RenderFormatEXR, RenderFormatTIFF:
		return true
	}
	return false
}

// ParseFrames reads a frame list: comma-separated items, each a frame ("12"), a range
// ("1-240") or a range with a step ("1-240x2"). Frames are 0 to MaxRenderFrame.
func ParseFrames(spec string) ([]FrameRange, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("no frames given")
	}
	var out []FrameRange
	for item := range strings.SplitSeq(spec, ",") {
		item = strings.TrimSpace(item)
		r, err := parseFrameItem(item)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := ValidFrameRanges(out); err != nil {
		return nil, err
	}
	return out, nil
}

func parseFrameItem(item string) (FrameRange, error) {
	bad := fmt.Errorf("%q isn't a frame or a range of frames (like 12, 1-240 or 1-240x2)", item)
	if item == "" {
		return FrameRange{}, bad
	}
	rangePart, stepPart, hasStep := strings.Cut(strings.ToLower(item), "x")
	startPart, endPart, isRange := strings.Cut(rangePart, "-")
	start, err := parseFrameNumber(startPart)
	if err != nil {
		return FrameRange{}, bad
	}
	if !isRange {
		if hasStep {
			return FrameRange{}, bad
		}
		return FrameRange{Start: start, End: start, Step: 1}, nil
	}
	end, err := parseFrameNumber(endPart)
	if err != nil {
		return FrameRange{}, bad
	}
	step := 1
	if hasStep {
		if step, err = parseFrameNumber(stepPart); err != nil || step < 1 {
			return FrameRange{}, bad
		}
	}
	if end < start {
		return FrameRange{}, fmt.Errorf("the range %q ends before it starts", item)
	}
	return FrameRange{Start: start, End: end, Step: step}, nil
}

// parseFrameNumber reads a decimal number of at most 7 digits (no sign).
func parseFrameNumber(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 7 {
		return 0, errors.New("bad number")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("bad number")
		}
	}
	return strconv.Atoi(s)
}

// ValidFrameRanges checks the frames of a job: 1 to MaxRenderRanges ranges, each with
// 0 ≤ Start ≤ End ≤ MaxRenderFrame and a Step of 0 (meaning 1) to MaxRenderFrame, and
// at most MaxRenderFrames frames in all (a frame listed twice counts twice).
func ValidFrameRanges(rs []FrameRange) error {
	switch {
	case len(rs) == 0:
		return errors.New("no frames given")
	case len(rs) > MaxRenderRanges:
		return fmt.Errorf("too many frame ranges (at most %d)", MaxRenderRanges)
	}
	total := 0
	for _, r := range rs {
		switch {
		case r.Start < 0 || r.End < 0:
			return errors.New("frames must be 0 or higher")
		case r.Start > MaxRenderFrame || r.End > MaxRenderFrame:
			return fmt.Errorf("frames go up to %d", MaxRenderFrame)
		case r.End < r.Start:
			return errors.New("a frame range ends before it starts")
		case r.Step < 0 || r.Step > MaxRenderFrame:
			return errors.New("invalid frame step")
		}
		total += (r.End-r.Start)/r.step() + 1 // at most 1000 × 1048575: no overflow
	}
	if total > MaxRenderFrames {
		return fmt.Errorf("too many frames (at most %d)", MaxRenderFrames)
	}
	return nil
}

// FrameList returns the frames of rs, sorted, each once. Call it only on ranges that
// ValidFrameRanges accepts.
func FrameList(rs []FrameRange) []int {
	seen := make(map[int]struct{})
	var out []int
	for _, r := range rs {
		for f := r.Start; f <= r.End; f += r.step() {
			if _, ok := seen[f]; !ok {
				seen[f] = struct{}{}
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}

// FormatFrames describes frame ranges the way ParseFrames reads them ("1-240x2,300").
func FormatFrames(rs []FrameRange) string {
	parts := make([]string, 0, len(rs))
	for _, r := range rs {
		switch {
		case r.Start == r.End:
			parts = append(parts, strconv.Itoa(r.Start))
		case r.step() == 1:
			parts = append(parts, fmt.Sprintf("%d-%d", r.Start, r.End))
		default:
			parts = append(parts, fmt.Sprintf("%d-%dx%d", r.Start, r.End, r.step()))
		}
	}
	return strings.Join(parts, ",")
}

// ValidRenderName reports whether name may name a job's file: 1 to MaxNameBytes bytes
// of valid UTF-8 without control characters, ending in ".blend" (any case).
func ValidRenderName(name string) bool {
	if name == "" || len(name) > MaxNameBytes || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return strings.HasSuffix(strings.ToLower(name), ".blend") && len(name) > len(".blend")
}

// ValidBlendVersion reports whether v is "" or a Blender version "X.Y" (1 to 3 digits
// each).
func ValidBlendVersion(v string) bool {
	if v == "" {
		return true
	}
	major, minor, ok := strings.Cut(v, ".")
	return ok && isDigits(major, 3) && isDigits(minor, 3)
}

func isDigits(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ValidateRenderOffer checks a RenderOffer's fields (not the policy) and returns a
// short reason for the first problem.
func ValidateRenderOffer(o *RenderOffer) error {
	switch {
	case o == nil:
		return errors.New("missing offer")
	case !ValidID(o.JobID):
		return errors.New("invalid job ID")
	case !ValidRenderName(o.Name):
		return errors.New("invalid file name")
	case o.BlendSize < 1 || o.BlendSize > MaxRenderBlendBytes:
		return errors.New("invalid file size")
	case !ValidBlendVersion(o.BlendVersion):
		return errors.New("invalid Blender version")
	case !ValidRenderFormat(o.Format):
		return errors.New("invalid image format")
	}
	if err := ValidFrameRanges(o.Frames); err != nil {
		return err
	}
	return nil
}
