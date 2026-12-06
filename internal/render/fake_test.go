//go:build unix

package render

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"chimeralink/internal/peer"
	"chimeralink/internal/protocol"
	"chimeralink/internal/render/fakeblender"
)

// writeFakeBlender writes the fake Blender into a new folder and returns its path.
func writeFakeBlender(t *testing.T) string {
	t.Helper()
	p, err := fakeblender.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// writeFakeBlend writes a small .blend-like file with a Blender 5.2 header.
func writeFakeBlend(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("BLENDER17-01v0502REND some scene data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// testPolicy is a HelperPolicy for tests.
type testPolicy struct {
	enabled atomic.Bool
	mu      sync.Mutex
	trusted map[string]bool
}

func newTestPolicy(trusted ...string) *testPolicy {
	p := &testPolicy{trusted: make(map[string]bool)}
	p.enabled.Store(true)
	for _, id := range trusted {
		p.trusted[id] = true
	}
	return p
}

func (p *testPolicy) RenderEnabled() bool { return p.enabled.Load() }
func (p *testPolicy) DeviceName() string  { return "Helper" }
func (p *testPolicy) IsTrusted(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.trusted[id]
}

// Device IDs used in the tests.
var (
	requesterID = strings.Repeat("a1", 32)
	strangerID  = strings.Repeat("b2", 32)
	helperID    = strings.Repeat("c3", 32)
)

// eventLog records a Helper's events.
type eventLog struct {
	mu     sync.Mutex
	events []HelperEvent
}

func (l *eventLog) add(ev HelperEvent) { l.mu.Lock(); l.events = append(l.events, ev); l.mu.Unlock() }

func (l *eventLog) list() []HelperEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]HelperEvent(nil), l.events...)
}

// newTestHelper starts a Helper that uses the fake Blender and trusts requesterID.
func newTestHelper(t *testing.T, blender string) (*Helper, *testPolicy, *eventLog) {
	t.Helper()
	policy := newTestPolicy(requesterID)
	finder := NewFinder(func() string { return blender })
	events := &eventLog{}
	h := NewHelper(HelperOptions{
		Finder: finder, Policy: policy, WorkDir: t.TempDir(), OnEvent: events.add,
		Logf: func(f string, a ...any) { t.Logf("helper: "+f, a...) },
	})
	h.pollWait = 2 * time.Second
	h.freeSpace = func(string) (uint64, error) { return 1 << 40, nil }
	h.Start()
	t.Cleanup(h.Close)
	return h, policy, events
}

// routedClient sends each call to the in-process Helper of the device it is meant for
// (its expected ID), as the device requesterID; a device without a Helper is
// unreachable.
type routedClient struct {
	mu      sync.Mutex
	helpers map[string]Client
	calls   map[string]int // calls per device, for the tests
}

func newRoutedClient() *routedClient {
	return &routedClient{helpers: make(map[string]Client), calls: make(map[string]int)}
}

func (rc *routedClient) add(deviceID string, h *Helper) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.helpers[deviceID] = h.LocalClient(requesterID)
}

func (rc *routedClient) to(id string) (Client, error) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.calls[id]++
	c := rc.helpers[id]
	if c == nil {
		return nil, peer.ErrUnreachable
	}
	return c, nil
}

func (rc *routedClient) RenderInfo(ctx context.Context, addr, id string) (protocol.RenderInfo, error) {
	c, err := rc.to(id)
	if err != nil {
		return protocol.RenderInfo{}, err
	}
	return c.RenderInfo(ctx, addr, id)
}

func (rc *routedClient) RenderOffer(ctx context.Context, addr, id string, o *protocol.RenderOffer) (protocol.OfferResponse, error) {
	c, err := rc.to(id)
	if err != nil {
		return protocol.OfferResponse{}, err
	}
	return c.RenderOffer(ctx, addr, id, o)
}

func (rc *routedClient) RenderUpload(ctx context.Context, addr, id, job, token string, body io.Reader, size int64) (protocol.RenderStatus, error) {
	c, err := rc.to(id)
	if err != nil {
		return protocol.RenderStatus{}, err
	}
	return c.RenderUpload(ctx, addr, id, job, token, body, size)
}

func (rc *routedClient) RenderAddFrames(ctx context.Context, addr, id, job string, frames []protocol.FrameRange) (protocol.RenderStatus, error) {
	c, err := rc.to(id)
	if err != nil {
		return protocol.RenderStatus{}, err
	}
	return c.RenderAddFrames(ctx, addr, id, job, frames)
}

func (rc *routedClient) RenderStatus(ctx context.Context, addr, id, job string, rev uint64, from int) (protocol.RenderStatus, error) {
	c, err := rc.to(id)
	if err != nil {
		return protocol.RenderStatus{}, err
	}
	return c.RenderStatus(ctx, addr, id, job, rev, from)
}

func (rc *routedClient) RenderFrame(ctx context.Context, addr, id, job string, frame int) (io.ReadCloser, int64, error) {
	c, err := rc.to(id)
	if err != nil {
		return nil, 0, err
	}
	return c.RenderFrame(ctx, addr, id, job, frame)
}

func (rc *routedClient) RenderCancel(ctx context.Context, addr, id, job string) error {
	c, err := rc.to(id)
	if err != nil {
		return err
	}
	return c.RenderCancel(ctx, addr, id, job)
}

// waitFor polls cond every 20 ms for up to d.
func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
