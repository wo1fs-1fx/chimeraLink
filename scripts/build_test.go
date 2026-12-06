//go:build unix

// Tests of the release scripts that need nothing but bash: build.sh runs with
// --dry-run (it only prints its commands) and a stand-in for the go command.
package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeGo writes a stand-in for the go command that answers "go version" and
// "go env GOHOSTOS/GOHOSTARCH", all a dry run of build.sh asks it.
func fakeGo(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "go")
	script := "#!/bin/sh\ncase \"$1 $2\" in\n" +
		"'version '*) echo 'go version go1.27.4 fake/fake' ;;\n" +
		"'env GOHOSTOS') echo linux ;;\n" +
		"'env GOHOSTARCH') echo amd64 ;;\n" +
		"*) echo \"fake go: $*\" >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// dryRun runs build.sh --dry-run with args and returns its output.
func dryRun(t *testing.T, goCmd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("bash", append([]string{"build.sh", "--dry-run"}, args...)...)
	cmd.Env = append(os.Environ(), "GO="+goCmd, "NO_COLOR=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build.sh --dry-run %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// goModVersion returns the Go version go.mod requires (its go line).
func goModVersion(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^go (\S+)$`).FindSubmatch(data)
	if m == nil {
		t.Fatal("no go line in go.mod")
	}
	return string(m[1])
}

// TestBuildShipsLicenseFiles: LICENSE and THIRD_PARTY_NOTICES.md are copied next to the
// builds and covered by SHA256SUMS.txt.
func TestBuildShipsLicenseFiles(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dist")
	text := dryRun(t, fakeGo(t), "--no-mac", "--skip-tests", "--out", out)
	for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.md"} {
		if !strings.Contains(text, "$ cp "+name+" "+out+"/"+name+"\n") {
			t.Errorf("no copy of %s into the output folder:\n%s", name, text)
		}
		if !regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(name) + `\s+\S`).MatchString(text) {
			t.Errorf("%s is not in the list of files a build writes", name)
		}
	}
	sums := regexp.MustCompile(`(?m)^.*> SHA256SUMS\.txt.*$`).FindString(text)
	if !strings.Contains(sums, " LICENSE THIRD_PARTY_NOTICES.md ") {
		t.Errorf("SHA256SUMS.txt doesn't cover the license files: %q", sums)
	}
}

// TestBuildZipsTheBlenderAddon: the Blender add-on's zip is made for the host (not a
// cross target), listed and covered by SHA256SUMS.txt.
func TestBuildZipsTheBlenderAddon(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dist")
	text := dryRun(t, fakeGo(t), "--no-mac", "--skip-tests", "--out", out)
	if !regexp.MustCompile(`\$ env GOOS=linux GOARCH=amd64 \S+ run ./blender/zipaddon ` + regexp.QuoteMeta(out) + `/chimeralink-blender\.zip\n`).MatchString(text) {
		t.Errorf("no zip of the Blender add-on:\n%s", text)
	}
	if !regexp.MustCompile(`(?m)^\s+chimeralink-blender\.zip\s+Blender add-on`).MatchString(text) {
		t.Errorf("chimeralink-blender.zip is not in the list of files a build writes:\n%s", text)
	}
	sums := regexp.MustCompile(`(?m)^.*> SHA256SUMS\.txt.*$`).FindString(text)
	if !strings.Contains(sums, " chimeralink-blender.zip ") {
		t.Errorf("SHA256SUMS.txt doesn't cover the add-on: %q", sums)
	}
}

// TestBuildNamesTheGoVersion: build.sh asks for the Go version go.mod requires (older
// 1.27 releases have known vulnerabilities), in its help and when go is missing.
func TestBuildNamesTheGoVersion(t *testing.T) {
	want := "Go " + goModVersion(t) + " or newer"
	help, err := exec.Command("bash", "build.sh", "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("build.sh --help: %v\n%s", err, help)
	}
	if !strings.Contains(string(help), want) {
		t.Errorf("--help doesn't say %q:\n%s", want, help)
	}
	missing := dryRun(t, filepath.Join(t.TempDir(), "no-such-go"), "--no-mac", "--skip-tests", "--out", t.TempDir())
	if !strings.Contains(missing, "install "+want) {
		t.Errorf("without go, the hint doesn't say %q:\n%s", "install "+want, missing)
	}
}

// TestCopyrightMatchesLicense: the Mac app's About box names the copyright holder of
// LICENSE and its license.
func TestCopyrightMatchesLicense(t *testing.T) {
	license, err := os.ReadFile(filepath.Join("..", "LICENSE"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(license), "\n")
	holder := regexp.MustCompile(`(?m)^Copyright \(c\) (\d{4} .+)$`).FindStringSubmatch(string(license))
	if len(lines) == 0 || lines[0] != "MIT License" || holder == nil {
		t.Fatalf("LICENSE doesn't start with \"MIT License\" and a copyright line:\n%s", license)
	}
	plist, err := os.ReadFile(filepath.Join("..", "macos", "Info.plist"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`<key>NSHumanReadableCopyright</key>\s*<string>([^<]*)</string>`).FindSubmatch(plist)
	if m == nil {
		t.Fatal("macos/Info.plist has no NSHumanReadableCopyright")
	}
	if want := "Copyright © " + holder[1] + ". MIT License."; string(m[1]) != want {
		t.Errorf("macos/Info.plist NSHumanReadableCopyright = %q, want %q", m[1], want)
	}
}
