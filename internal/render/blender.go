// Package render renders Blender files on another device (docs/SPEC.md §9): it finds
// Blender, runs it with ChimeraLink's own scripts, serves render jobs to devices that
// may use this computer (Helper) and drives jobs on other devices (Requests).
package render

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is a Blender version.
type Version struct{ Major, Minor, Patch int }

// String is "5.2.5".
func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// Short is "5.2", the version a .blend file records.
func (v Version) Short() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// compare orders versions; patch counts only when both have one.
func (v Version) compare(o Version) int {
	if c := cmp.Compare(v.Major, o.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(v.Minor, o.Minor); c != 0 {
		return c
	}
	return cmp.Compare(v.Patch, o.Patch)
}

// sameSeries reports whether v and o are the same X.Y.
func (v Version) sameSeries(o Version) bool { return v.Major == o.Major && v.Minor == o.Minor }

// ParseShortVersion reads "X.Y".
func ParseShortVersion(s string) (Version, bool) {
	major, minor, ok := strings.Cut(s, ".")
	if !ok {
		return Version{}, false
	}
	a, err1 := strconv.Atoi(major)
	b, err2 := strconv.Atoi(minor)
	if err1 != nil || err2 != nil || a < 0 || b < 0 {
		return Version{}, false
	}
	return Version{Major: a, Minor: b}, true
}

// Install is a Blender installation that ran with --version.
type Install struct {
	Path    string  // the program
	Version Version // from --version
	Label   string  // the rest of the version line, such as "5.2.2 LTS"
}

// versionLine matches the line of `blender --version` that names the version.
var versionLine = regexp.MustCompile(`^Blender (\d{1,3})\.(\d{1,3})(?:\.(\d{1,3}))?(.*)$`)

// parseVersionOutput finds Blender's version in the output of --version.
func parseVersionOutput(out []byte) (Version, string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	for sc.Scan() {
		m := versionLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil {
			continue
		}
		v := Version{}
		v.Major, _ = strconv.Atoi(m[1])
		v.Minor, _ = strconv.Atoi(m[2])
		if m[3] != "" {
			v.Patch, _ = strconv.Atoi(m[3])
		}
		label := strings.TrimSpace(strings.TrimPrefix(m[0], "Blender "))
		if len(label) > 64 {
			label = label[:64]
		}
		return v, label, true
	}
	return Version{}, "", false
}

// Timeouts of Blender runs that only answer a question.
const (
	versionTimeout = 20 * time.Second
	probeTimeout   = 90 * time.Second
	finderMaxAge   = time.Minute // installs are searched again after this
)

// Finder finds Blender installations (docs/SPEC.md §9.2). Safe for concurrent use.
type Finder struct {
	setting func() string // the blender_path setting

	// Overridable for tests.
	candidates func() []string
	runVersion func(ctx context.Context, program string) ([]byte, error)
	runProbe   func(ctx context.Context, program string) ([]byte, error)

	mu        sync.Mutex
	versions  map[string]cachedVersion // by program path
	devices   map[string]cachedDevices // by program path
	installs  []Install
	foundAt   time.Time
	foundWith string // the setting the installs were found with
}

type cachedVersion struct {
	size    int64
	modTime time.Time
	inst    Install
	err     error
}

type cachedDevices struct {
	size    int64
	modTime time.Time
	devices []string
}

// NewFinder returns a Finder that honours the blender_path setting.
func NewFinder(setting func() string) *Finder {
	if setting == nil {
		setting = func() string { return "" }
	}
	return &Finder{
		setting:    setting,
		candidates: defaultCandidates,
		runVersion: func(ctx context.Context, program string) ([]byte, error) {
			return runQuiet(ctx, program, versionTimeout, "--version")
		},
		runProbe: func(ctx context.Context, program string) ([]byte, error) {
			script, err := writeScript("probe.py")
			if err != nil {
				return nil, err
			}
			defer os.RemoveAll(filepath.Dir(script))
			return runQuiet(ctx, program, probeTimeout, "-b", "-Y", "--factory-startup", "--python", script)
		},
		versions: make(map[string]cachedVersion),
		devices:  make(map[string]cachedDevices),
	}
}

// ErrNoBlender means no Blender was found.
var ErrNoBlender = errors.New("Blender isn't installed")

// Installs returns the Blender installations, newest version first. With the
// blender_path setting set, only that program is used: when it doesn't run, the error
// says why. With nothing found it returns ErrNoBlender.
func (f *Finder) Installs(ctx context.Context) ([]Install, error) {
	setting := f.setting()
	f.mu.Lock()
	if f.installs != nil && setting == f.foundWith && time.Since(f.foundAt) < finderMaxAge {
		out := slices.Clone(f.installs)
		f.mu.Unlock()
		return out, nil
	}
	f.mu.Unlock()

	var found []Install
	if setting != "" {
		inst, err := f.Check(ctx, setting)
		if err != nil {
			return nil, fmt.Errorf("the Blender set in blender_path doesn't run: %w", err)
		}
		found = []Install{inst}
	} else {
		seen := make(map[string]bool)
		for _, c := range f.candidates() {
			key := c
			if real, err := filepath.EvalSymlinks(c); err == nil {
				key = real
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			if inst, err := f.Check(ctx, c); err == nil {
				found = append(found, inst)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}
	slices.SortStableFunc(found, func(a, b Install) int { return b.Version.compare(a.Version) })
	if len(found) == 0 {
		return nil, ErrNoBlender
	}
	f.mu.Lock()
	f.installs, f.foundAt, f.foundWith = slices.Clone(found), time.Now(), setting
	f.mu.Unlock()
	return found, nil
}

// Forget drops the cached list of installations (the next Installs searches again).
func (f *Finder) Forget() {
	f.mu.Lock()
	f.installs = nil
	f.mu.Unlock()
}

// Check runs program with --version and returns the installation it is. On macOS an
// app bundle means its Contents/MacOS/Blender.
func (f *Finder) Check(ctx context.Context, program string) (Install, error) {
	program = bundleProgram(program)
	fi, err := os.Stat(program)
	if err != nil {
		return Install{}, errors.New("there's no program at that path")
	}
	if !fi.Mode().IsRegular() {
		return Install{}, errors.New("that isn't a program")
	}
	f.mu.Lock()
	if c, ok := f.versions[program]; ok && c.size == fi.Size() && c.modTime.Equal(fi.ModTime()) {
		f.mu.Unlock()
		return c.inst, c.err
	}
	f.mu.Unlock()

	out, runErr := f.runVersion(ctx, program)
	inst := Install{Path: program}
	var err2 error
	if v, label, ok := parseVersionOutput(out); ok {
		inst.Version, inst.Label = v, label
	} else if runErr != nil {
		err2 = runErr
	} else {
		err2 = errors.New("it didn't say which Blender version it is")
	}
	if ctx.Err() != nil {
		return Install{}, ctx.Err() // don't cache an interrupted check
	}
	f.mu.Lock()
	f.versions[program] = cachedVersion{size: fi.Size(), modTime: fi.ModTime(), inst: inst, err: err2}
	f.mu.Unlock()
	if err2 != nil {
		return Install{}, err2
	}
	return inst, nil
}

// Devices returns the GPUs that in's Cycles renders with ("<name> with <kind>"),
// cached per program. An empty list means the CPU.
func (f *Finder) Devices(ctx context.Context, in Install) ([]string, error) {
	fi, err := os.Stat(in.Path)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	if c, ok := f.devices[in.Path]; ok && c.size == fi.Size() && c.modTime.Equal(fi.ModTime()) {
		f.mu.Unlock()
		return slices.Clone(c.devices), nil
	}
	f.mu.Unlock()
	out, runErr := f.runProbe(ctx, in.Path)
	devices, ok := parseDevices(out)
	if !ok {
		if runErr == nil {
			runErr = errors.New("Blender didn't list its devices")
		}
		return nil, runErr
	}
	f.mu.Lock()
	f.devices[in.Path] = cachedDevices{size: fi.Size(), modTime: fi.ModTime(), devices: devices}
	f.mu.Unlock()
	return slices.Clone(devices), nil
}

// parseDevices reads the probe script's "CHIMERALINK DEVICES [...]" line.
func parseDevices(out []byte) ([]string, bool) {
	for line := range strings.SplitSeq(string(out), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "CHIMERALINK DEVICES ")
		if !ok {
			continue
		}
		var devices []string
		if json.Unmarshal([]byte(rest), &devices) != nil {
			return nil, false
		}
		out := make([]string, 0, len(devices))
		for _, d := range devices {
			if d = cleanLine(d, 120); d != "" && len(out) < 16 {
				out = append(out, d)
			}
		}
		return out, true
	}
	return nil, false
}

// Pick chooses the installation for a file saved by Blender file.Short() (known =
// false when the file's version is unknown): the newest install of that series, else
// the newest install of the oldest newer series, else the newest install. older
// reports that the pick is older than the file. installs must be sorted newest first
// and not be empty.
func Pick(installs []Install, file Version, known bool) (pick Install, older bool) {
	if !known {
		return installs[0], false
	}
	series := file
	found := false
	for _, in := range installs {
		if in.Version.sameSeries(file) {
			found = true
			break
		}
	}
	if !found {
		for i := len(installs) - 1; i >= 0; i-- {
			if installs[i].Version.compare(Version{Major: file.Major, Minor: file.Minor, Patch: 1 << 20}) > 0 {
				series, found = installs[i].Version, true
				break
			}
		}
	}
	if !found {
		return installs[0], true
	}
	for _, in := range installs {
		if in.Version.sameSeries(series) {
			return in, false
		}
	}
	return installs[0], false // not reached: series comes from installs
}

// ReadBlendVersion returns the Blender version (X.Y) that saved a .blend file, from its
// header: "BLENDER-v405" before 5.0, "BLENDER17-01v0502" from 5.0 on, also inside a
// gzip-compressed file. A zstd-compressed file's version is unknown (ok = false).
func ReadBlendVersion(path string) (Version, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Version{}, false
	}
	defer f.Close()
	var head [32]byte
	n, _ := io.ReadFull(f, head[:])
	data := head[:n]
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return Version{}, false
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			return Version{}, false
		}
		defer zr.Close()
		n, _ = io.ReadFull(zr, head[:])
		data = head[:n]
	}
	return parseBlendHeader(data)
}

// parseBlendHeader reads the version from the start of an uncompressed .blend file.
func parseBlendHeader(h []byte) (Version, bool) {
	rest, ok := bytes.CutPrefix(h, []byte("BLENDER"))
	if !ok || len(rest) < 5 {
		return Version{}, false
	}
	digits := func(b []byte) (int, bool) {
		if len(b) == 0 {
			return 0, false
		}
		n := 0
		for _, c := range b {
			if c < '0' || c > '9' {
				return 0, false
			}
			n = n*10 + int(c-'0')
		}
		return n, true
	}
	switch rest[0] {
	case '_', '-': // BLENDER-v405: pointer size, endianness, 3 digits
		if (rest[1] != 'v' && rest[1] != 'V') || len(rest) < 5 {
			return Version{}, false
		}
		v, ok := digits(rest[2:5])
		return Version{Major: v / 100, Minor: v % 100}, ok
	}
	// BLENDER17-01v0502: header size, '-', format version, endianness, 4 digits.
	if len(rest) < 10 || rest[2] != '-' || (rest[5] != 'v' && rest[5] != 'V') {
		return Version{}, false
	}
	if _, ok := digits(rest[0:2]); !ok {
		return Version{}, false
	}
	v, ok := digits(rest[6:10])
	return Version{Major: v / 100, Minor: v % 100}, ok
}

// bundleProgram maps a macOS app bundle to its program.
func bundleProgram(p string) string {
	if runtime.GOOS == "darwin" && strings.HasSuffix(strings.ToLower(p), ".app") {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return filepath.Join(p, "Contents", "MacOS", "Blender")
		}
	}
	return p
}

// defaultCandidates lists the places where Blender usually is (docs/SPEC.md §9.2).
func defaultCandidates() []string {
	home, _ := os.UserHomeDir()
	return candidatesFor(runtime.GOOS, home, exec.LookPath, filepath.Glob, os.Getenv)
}

func candidatesFor(goos, home string, lookPath func(string) (string, error), glob func(string) ([]string, error), getenv func(string) string) []string {
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	globDirs := func(pattern, program string) {
		matches, _ := glob(pattern)
		slices.Sort(matches)
		for _, m := range matches {
			if fi, err := os.Stat(m); err == nil && fi.IsDir() {
				add(filepath.Join(m, program))
			}
		}
	}
	switch goos {
	case "darwin":
		dirs := []string{"/Applications"}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, "Applications"))
		}
		for _, d := range dirs {
			globDirs(filepath.Join(d, "Blender*.app"), filepath.Join("Contents", "MacOS", "Blender"))
		}
	case "windows":
		if p, err := lookPath("blender.exe"); err == nil {
			add(p)
		}
		if pf := getenv("ProgramFiles"); pf != "" {
			globDirs(filepath.Join(pf, "Blender Foundation", "Blender*"), "blender.exe")
		}
	default:
		if p, err := lookPath("blender"); err == nil {
			add(p)
		}
		for _, p := range []string{"/usr/bin/blender", "/usr/local/bin/blender", "/snap/bin/blender"} {
			add(p)
		}
		patterns := []string{"/opt/blender*"}
		if home != "" {
			add(filepath.Join(home, ".local", "bin", "blender"))
			patterns = append(patterns,
				filepath.Join(home, "blender*"),
				filepath.Join(home, "Applications", "blender*"),
				filepath.Join(home, ".local", "opt", "blender*"),
				filepath.Join(home, "Downloads", "blender*"))
		}
		for _, p := range patterns {
			globDirs(p, "blender")
		}
	}
	return out
}

// cleanLine makes a line from Blender safe to show: valid UTF-8 without control
// characters, trimmed to at most max bytes.
func cleanLine(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut]) + "…"
	}
	return s
}

func utf8RuneStart(b byte) bool { return b&0xc0 != 0x80 }
