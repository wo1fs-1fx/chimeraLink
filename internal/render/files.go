package render

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// stallReader pushes back a timer on every read that returns data.
type stallReader struct {
	r     io.Reader
	timer *time.Timer
	d     time.Duration
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.timer.Reset(s.d)
	}
	return n, err
}

// localError is a problem on this computer (not worth retrying).
type localError struct{ msg string }

func (e *localError) Error() string { return e.msg }

// shortName cuts name to at most max bytes without splitting a character, so that
// the names made from it stay within protocol.MaxNameBytes.
func shortName(name string, max int) string {
	if len(name) <= max {
		return name
	}
	cut := max
	for cut > 0 && !utf8RuneStart(name[cut]) {
		cut--
	}
	return strings.TrimSpace(name[:cut])
}

// replaceFile moves src to dst, replacing a file (never a folder) of that name.
func replaceFile(src, dst string) error {
	if fi, err := os.Lstat(dst); err == nil && fi.IsDir() {
		return fmt.Errorf("%s is a folder", filepath.Base(dst))
	}
	return os.Rename(src, dst)
}

// ensureDir creates dir (0755) when it is missing and checks that files can be
// created in it.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".chimeralink-check-")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// ensureSubdir returns <parent>/<name>, created (0700) when possible.
func ensureSubdir(parent, name string) string {
	dir := filepath.Join(parent, name)
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// sleepCtx waits for d or until ctx ends (false).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
