package render

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseVersionOutput(t *testing.T) {
	for out, want := range map[string]Version{
		"Blender 5.2.2 LTS\n\tbuild date: x\n":                {5, 2, 2},
		"Blender 4.5.4\n":                                     {4, 5, 4},
		"Color management: x\nBlender 3.6\nsomething\n":       {3, 6, 0},
		"\r\nBlender 2.79 (sub 7)\n":                          {2, 79, 0},
		"Read prefs: x\n  Blender 5.0.1 Alpha\nBlender 9.9\n": {5, 0, 1},
	} {
		v, label, ok := parseVersionOutput([]byte(out))
		if !ok || v != want {
			t.Errorf("parseVersionOutput(%q) = %v %q %v, want %v", out, v, label, ok, want)
		}
	}
	if v, label, _ := parseVersionOutput([]byte("Blender 5.2.2 LTS\n")); label != "5.2.2 LTS" || v.Short() != "5.2" || v.String() != "5.2.2" {
		t.Errorf("label %q, short %q, string %q", label, v.Short(), v.String())
	}
	for _, out := range []string{"", "blender 5.2\n", "Blender x.y\n", "BlenderX 5.2\n", "Not Blender 5.2\n"} {
		if _, _, ok := parseVersionOutput([]byte(out)); ok {
			t.Errorf("parseVersionOutput(%q) must find nothing", out)
		}
	}
}

func TestParseBlendHeader(t *testing.T) {
	for h, want := range map[string]Version{
		"BLENDER-v405REND":      {Major: 4, Minor: 5},
		"BLENDER_v279REND":      {Major: 2, Minor: 79},
		"BLENDER-V300":          {Major: 3, Minor: 0},
		"BLENDER17-01v0502REND": {Major: 5, Minor: 2},
		"BLENDER17-01v1004":     {Major: 10, Minor: 4},
	} {
		v, ok := parseBlendHeader([]byte(h))
		if !ok || v != want {
			t.Errorf("parseBlendHeader(%q) = %v %v, want %v", h, v, ok, want)
		}
	}
	for _, h := range []string{"", "BLENDER", "BLENDER-x405", "BLENDER-v4x5", "BLENDER17-01x0502", "BLENDER1x-01v0502", "GLENDER-v405", "BLENDER17-01v05"} {
		if v, ok := parseBlendHeader([]byte(h)); ok {
			t.Errorf("parseBlendHeader(%q) = %v, want unknown", h, v)
		}
	}
}

func TestReadBlendVersion(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.blend")
	if err := os.WriteFile(plain, []byte("BLENDER17-01v0502RENDdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte("BLENDER-v293RENDdata"))
	_ = zw.Close()
	gzPath := filepath.Join(dir, "old.blend")
	if err := os.WriteFile(gzPath, gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	zstd := filepath.Join(dir, "zstd.blend")
	if err := os.WriteFile(zstd, []byte{0x28, 0xb5, 0x2f, 0xfd, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	if v, ok := ReadBlendVersion(plain); !ok || v.Short() != "5.2" {
		t.Errorf("plain: %v %v", v, ok)
	}
	if v, ok := ReadBlendVersion(gzPath); !ok || v.Short() != "2.93" {
		t.Errorf("gzip: %v %v", v, ok)
	}
	for _, p := range []string{zstd, filepath.Join(dir, "missing.blend")} {
		if v, ok := ReadBlendVersion(p); ok {
			t.Errorf("%s: %v, want unknown", p, v)
		}
	}
}

func TestPick(t *testing.T) {
	installs := []Install{
		{Path: "6.0", Version: Version{6, 0, 0}},
		{Path: "5.2.5", Version: Version{5, 2, 5}},
		{Path: "5.2.2", Version: Version{5, 2, 2}},
		{Path: "4.5", Version: Version{4, 5, 4}},
	}
	cases := []struct {
		file  Version
		known bool
		want  string
		older bool
	}{
		{Version{}, false, "6.0", false},
		{Version{Major: 5, Minor: 2}, true, "5.2.5", false}, // the newest of the series
		{Version{Major: 4, Minor: 5}, true, "4.5", false},
		{Version{Major: 5, Minor: 0}, true, "5.2.5", false}, // the oldest newer series
		{Version{Major: 3, Minor: 6}, true, "4.5", false},
		{Version{Major: 7, Minor: 1}, true, "6.0", true}, // only older ones
	}
	for _, c := range cases {
		got, older := Pick(installs, c.file, c.known)
		if got.Path != c.want || older != c.older {
			t.Errorf("Pick(%v, %v) = %s %v, want %s %v", c.file, c.known, got.Path, older, c.want, c.older)
		}
	}
}

func TestCandidatesFor(t *testing.T) {
	dir := t.TempDir()
	mk := func(p string) string {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatal(err)
		}
		return full
	}
	home := mk("home")
	tarball := mk("home/Downloads/blender-5.2.5-linux-x64")
	mk("home/blender-4.5.4-linux-x64")
	if err := os.WriteFile(filepath.Join(home, "blender-notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lookPath := func(name string) (string, error) {
		if name == "blender" {
			return "/usr/local/bin/blender", nil
		}
		return "", errors.New("not found")
	}
	got := candidatesFor("linux", home, lookPath, filepath.Glob, func(string) string { return "" })
	for _, want := range []string{
		"/usr/local/bin/blender", "/usr/bin/blender", "/snap/bin/blender",
		filepath.Join(home, ".local", "bin", "blender"),
		filepath.Join(tarball, "blender"),
		filepath.Join(home, "blender-4.5.4-linux-x64", "blender"),
	} {
		if !slices.Contains(got, want) {
			t.Errorf("linux candidates %v lack %s", got, want)
		}
	}
	if slices.Contains(got, filepath.Join(home, "blender-notes.txt", "blender")) {
		t.Error("a file matching blender* is not a Blender folder")
	}
	if n := len(got); n != len(slicesCompact(got)) {
		t.Errorf("duplicates in %v", got)
	}

	apps := mk("home/Applications/Blender 2.app")
	got = candidatesFor("darwin", home, lookPath, filepath.Glob, func(string) string { return "" })
	if !slices.Contains(got, filepath.Join(apps, "Contents", "MacOS", "Blender")) {
		t.Errorf("darwin candidates %v lack the app in ~/Applications", got)
	}
	if slices.Contains(got, "/usr/local/bin/blender") {
		t.Error("macOS looks only for app bundles")
	}
}

func slicesCompact(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return slices.Compact(c)
}

func TestFinderInstalls(t *testing.T) {
	dir := t.TempDir()
	progs := map[string]string{}
	for _, name := range []string{"a", "b", "c", "broken"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		progs[name] = p
	}
	link := filepath.Join(dir, "link-to-a")
	if err := os.Symlink(progs["a"], link); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	setting := ""
	f := NewFinder(func() string { return setting })
	f.candidates = func() []string {
		return []string{progs["a"], link, progs["b"], progs["broken"], progs["c"], filepath.Join(dir, "missing")}
	}
	f.runVersion = func(_ context.Context, p string) ([]byte, error) {
		runs.Add(1)
		switch filepath.Base(p) {
		case "a":
			return []byte("Blender 4.5.4\n"), nil
		case "b":
			return []byte("Blender 5.2.5 LTS\n"), nil
		case "c":
			return []byte("Blender 5.2.2\n"), nil
		}
		return []byte("oops"), errors.New("exit status 1")
	}
	got, err := f.Installs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, in := range got {
		versions = append(versions, in.Version.String())
	}
	if !slices.Equal(versions, []string{"5.2.5", "5.2.2", "4.5.4"}) {
		t.Fatalf("versions = %v (a symbolic link to a found Blender counts once)", versions)
	}
	n := runs.Load()
	if _, err := f.Installs(context.Background()); err != nil || runs.Load() != n {
		t.Errorf("a second search within a minute must use the cache (runs %d → %d)", n, runs.Load())
	}

	// blender_path wins, and a broken one says why.
	setting = progs["c"]
	got, err = f.Installs(context.Background())
	if err != nil || len(got) != 1 || got[0].Version.String() != "5.2.2" {
		t.Fatalf("with blender_path: %v, %v", got, err)
	}
	setting = progs["broken"]
	if _, err := f.Installs(context.Background()); err == nil || !strings.Contains(err.Error(), "blender_path") {
		t.Fatalf("a broken blender_path: %v", err)
	}
	setting = ""
	f.Forget()
	f.candidates = func() []string { return nil }
	if _, err := f.Installs(context.Background()); !errors.Is(err, ErrNoBlender) {
		t.Fatalf("nothing found: %v", err)
	}
}

func TestFinderCheckCachesByFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "blender")
	if err := os.WriteFile(p, []byte("1"), 0o755); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	f := NewFinder(nil)
	f.runVersion = func(context.Context, string) ([]byte, error) {
		runs.Add(1)
		return []byte("Blender 5.2.5\n"), nil
	}
	for range 3 {
		if _, err := f.Check(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
	if err := os.WriteFile(p, []byte("22"), 0o755); err != nil { // a new size: an update
		t.Fatal(err)
	}
	if _, err := f.Check(context.Background(), p); err != nil || runs.Load() != 2 {
		t.Fatalf("an updated program must be checked again (runs %d, %v)", runs.Load(), err)
	}
	if _, err := f.Check(context.Background(), filepath.Join(filepath.Dir(p), "none")); err == nil {
		t.Fatal("a missing program must fail")
	}
	if _, err := f.Check(context.Background(), filepath.Dir(p)); err == nil {
		t.Fatal("a folder must fail")
	}
}

func TestParseDevices(t *testing.T) {
	d, ok := parseDevices([]byte("noise\nCHIMERALINK DEVICES [\"NVIDIA RTX with OptiX\", \"bad\\u0007name\"]\n"))
	if !ok || !slices.Equal(d, []string{"NVIDIA RTX with OptiX", "badname"}) {
		t.Fatalf("devices = %q %v", d, ok)
	}
	if d, ok := parseDevices([]byte("CHIMERALINK DEVICES []\n")); !ok || len(d) != 0 {
		t.Fatalf("no GPU: %v %v", d, ok)
	}
	if _, ok := parseDevices([]byte("CHIMERALINK DEVICES {oops\n")); ok {
		t.Fatal("bad JSON must fail")
	}
}

func TestCleanLine(t *testing.T) {
	if got := cleanLine("  a\x1b[31mb\u202ec\tok \n", 100); got != "a[31mbcok" {
		t.Errorf("cleanLine = %q", got)
	}
	long := strings.Repeat("é", 100)
	if got := cleanLine(long, 21); !strings.HasSuffix(got, "…") || len(got) > 21+len("…") {
		t.Errorf("cut = %q", got)
	}
}

func TestFrameBatches(t *testing.T) {
	b := frameBatches([]int{1, 2, 3, 5, 7, 8, 10}, 1000)
	if len(b) != 1 || b[0].arg != "1..3,5,7..8,10" || !slices.Equal(b[0].frames, []int{1, 2, 3, 5, 7, 8, 10}) {
		t.Fatalf("batches = %+v", b)
	}
	b = frameBatches([]int{1, 3, 5, 7, 9}, 4)
	var all []int
	for _, x := range b {
		if len(x.arg) > 4 {
			t.Errorf("argument %q longer than the limit", x.arg)
		}
		all = append(all, x.frames...)
	}
	if !slices.Equal(all, []int{1, 3, 5, 7, 9}) || len(b) != 3 {
		t.Fatalf("split batches = %+v", b)
	}
	if b := frameBatches(nil, 10); len(b) != 0 {
		t.Fatalf("no frames: %+v", b)
	}
}
