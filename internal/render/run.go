package render

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed scripts/*.py
var scriptFS embed.FS

// writeScriptTo writes the embedded script name into dir (0600) and returns its path.
func writeScriptTo(dir, name string) (string, error) {
	data, err := scriptFS.ReadFile("scripts/" + name)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// writeScript writes the embedded script name into a new temporary folder; the caller
// removes the folder.
func writeScript(name string) (string, error) {
	dir, err := os.MkdirTemp("", "chimeralink-blender-")
	if err != nil {
		return "", err
	}
	p, err := writeScriptTo(dir, name)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return p, nil
}

// Process limits.
const (
	killGrace     = 10 * time.Second // SIGINT, then SIGKILL this much later
	maxLineBytes  = 64 << 10         // longer output lines are cut
	maxQuietBytes = 1 << 20          // output kept by runQuiet
	readerGrace   = 2 * time.Second  // how long output is read after Blender exited
)

// blenderRun is one run of Blender.
type blenderRun struct {
	program     string
	args        []string
	dir         string       // working directory
	lowPriority bool         // nice 10 (unix)
	onLine      func(string) // every line of standard output and error, in order
}

// errStart wraps a failure to start the program.
var errStart = errors.New("couldn't start Blender")

// run starts Blender and waits for it. Standard output and error are read together,
// line by line; standard input is a pipe held open until Blender exits, so ChimeraLink's
// scripts notice when ChimeraLink goes away. When ctx ends, standard input is closed and
// the process group gets SIGINT, then SIGKILL killGrace later. It returns the exit code
// (-1 when Blender didn't exit normally).
func (b blenderRun) run(ctx context.Context) (int, error) {
	cmd := exec.Command(b.program, b.args...)
	cmd.Dir = b.dir
	cmd.Env = blenderEnv(os.Environ())
	setProcAttrs(cmd)
	pr, pw, err := os.Pipe()
	if err != nil {
		return -1, fmt.Errorf("%w: %v", errStart, err)
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return -1, fmt.Errorf("%w: %v", errStart, err)
	}
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return -1, fmt.Errorf("%w: %v", errStart, err)
	}
	_ = pw.Close() // the child holds its own copy
	if b.lowPriority {
		lowerPriority(cmd.Process.Pid)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		readLines(pr, b.onLine)
	}()
	waited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the exit code is read from ProcessState below
		close(waited)
	}()
	select {
	case <-waited:
	case <-ctx.Done():
		_ = stdin.Close()
		interrupt(cmd)
		select {
		case <-waited:
		case <-time.After(killGrace):
			kill(cmd)
			<-waited
		}
	}
	select {
	case <-read:
	case <-time.After(readerGrace): // a child of Blender still holds the pipe
	}
	_ = pr.Close()
	<-read
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	return code, nil
}

// readLines calls fn for every line of r, splitting at "\n" and "\r"; lines longer
// than maxLineBytes are cut there.
func readLines(r io.Reader, fn func(string)) {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	cut := false
	flush := func() {
		if fn != nil && (len(line) > 0 || cut) {
			fn(string(line))
		}
		line, cut = line[:0], false
	}
	for {
		c, err := br.ReadByte()
		if err != nil {
			flush()
			return
		}
		switch {
		case c == '\n' || c == '\r':
			flush()
		case len(line) < maxLineBytes:
			line = append(line, c)
		default:
			cut = true
		}
	}
}

// blenderEnv is this process's environment without Python variables, which would
// change how Blender's own Python starts.
func blenderEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "PYTHON") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// runQuiet runs program with args for at most timeout and returns its output (at most
// maxQuietBytes of standard output and error together).
func runQuiet(ctx context.Context, program string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out bytes.Buffer
	code, err := blenderRun{program: program, args: args, onLine: func(l string) {
		if out.Len()+len(l)+1 <= maxQuietBytes {
			out.WriteString(l)
			out.WriteByte('\n')
		}
	}}.run(ctx)
	switch {
	case err != nil:
		return out.Bytes(), err
	case ctx.Err() != nil:
		return out.Bytes(), errors.New("Blender didn't answer in time")
	case code != 0:
		return out.Bytes(), fmt.Errorf("Blender stopped (exit code %d)", code)
	}
	return out.Bytes(), nil
}
