package blender

import (
	"archive/zip"
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestZipHoldsTheAddon: the zip holds every file of chimeralink_render (and nothing
// else) at its root, comes out the same every time and says nothing about the computer
// that made it.
func TestZipHoldsTheAddon(t *testing.T) {
	var want []string
	err := filepath.WalkDir(Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(d.Name(), ".") {
			rel, _ := filepath.Rel(Dir, path)
			want = append(want, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := Zip()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Zip()
	if !bytes.Equal(data, again) {
		t.Error("two zips of the same files differ")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range zr.File {
		got = append(got, f.Name)
		if f.Mode() != 0o644 || !f.Modified.Equal(zipTime) || f.Method != zip.Deflate {
			t.Errorf("%s: mode %v, time %v, method %d", f.Name, f.Mode(), f.Modified, f.Method)
		}
		disk, err := os.ReadFile(filepath.Join(Dir, f.Name))
		if err != nil {
			t.Errorf("%s: %v", f.Name, err)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		_, err = body.ReadFrom(rc)
		rc.Close()
		if err != nil || !bytes.Equal(body.Bytes(), disk) {
			t.Errorf("%s in the zip differs from the file (%v)", f.Name, err)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("zip holds %q, want %q (name every file of the add-on in embed.go's go:embed line)", got, want)
	}
	manifest, err := os.ReadFile(filepath.Join(Dir, "blender_manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{`id = "chimeralink_render"`, `type = "add-on"`, `license = ["SPDX:MIT"]`} {
		if !strings.Contains(string(manifest), "\n"+line+"\n") {
			t.Errorf("blender_manifest.toml lacks %s", line)
		}
	}
}

// TestCLIModule runs the plain-Python tests of chimeralink_render/cli.py
// (tests/test_cli.py), when Python 3 is installed.
func TestCLIModule(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the tests' fake chimeralink command is a shell script")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 isn't installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "-m", "unittest", "discover", "-s", "tests", "-p", "test_cli.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 tests/test_cli.py: %v\n%s", err, out)
	}
}

// TestAddonInBlender installs the zip in a Blender with an empty user folder and runs
// tests/test_addon.py there. It runs only with CHIMERALINK_TEST_BLENDER set to
// Blender's program, such as /Applications/Blender.app/Contents/MacOS/Blender.
func TestAddonInBlender(t *testing.T) {
	blender := os.Getenv("CHIMERALINK_TEST_BLENDER")
	if blender == "" {
		t.Skip("set CHIMERALINK_TEST_BLENDER to a Blender program to run this test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the tests' fake chimeralink command is a shell script")
	}
	dir := t.TempDir()
	zipPath := filepath.Join(dir, ZipName)
	data, err := Zip()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	// An empty user folder: the test neither sees nor changes the user's own Blender
	// preferences and extensions.
	env := append(os.Environ(), "BLENDER_USER_RESOURCES="+filepath.Join(dir, "user"), "PYTHONDONTWRITEBYTECODE=1")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	validate := exec.CommandContext(ctx, blender, "--factory-startup", "--command", "extension", "validate", zipPath)
	validate.Env = env
	if out, err := validate.CombinedOutput(); err != nil {
		t.Fatalf("blender --command extension validate: %v\n%s", err, out)
	}
	script, err := filepath.Abs(filepath.Join("tests", "test_addon.py"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.CommandContext(ctx, blender, "-b", "--factory-startup", "--python-exit-code", "1", "--python", script, "--", zipPath)
	run.Env = env
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("tests/test_addon.py in Blender: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("\nOK\n")) {
		t.Fatalf("tests/test_addon.py didn't report OK:\n%s", out)
	}
}
