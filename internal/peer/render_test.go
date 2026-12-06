package peer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"chimeralink/internal/protocol"
)

// fakeRender is a RenderHandler that records what reaches it.
type fakeRender struct {
	mu        sync.Mutex
	senders   []string
	offers    []*protocol.RenderOffer
	uploaded  []byte
	lastRev   uint64
	lastFrom  int
	added     []protocol.FrameRange
	cancelled []string
	frame     []byte
}

func (f *fakeRender) seen(sender string) {
	f.mu.Lock()
	f.senders = append(f.senders, sender)
	f.mu.Unlock()
}

func (f *fakeRender) RenderInfo(_ context.Context, senderID string) protocol.RenderInfo {
	f.seen(senderID)
	return protocol.RenderInfo{Enabled: true, Blenders: []string{"5.2.5"}, Devices: []string{"GPU with OptiX"}}
}

func (f *fakeRender) HandleRenderOffer(_ context.Context, senderID string, o *protocol.RenderOffer) (int, protocol.OfferResponse) {
	f.seen(senderID)
	f.mu.Lock()
	f.offers = append(f.offers, o)
	f.mu.Unlock()
	if o.Name == "busy.blend" {
		return http.StatusOK, protocol.OfferResponse{Status: protocol.StatusBusy, Reason: "Helper is already rendering."}
	}
	if err := protocol.ValidateRenderOffer(o); err != nil {
		return http.StatusBadRequest, protocol.OfferResponse{Status: protocol.StatusError, Reason: err.Error()}
	}
	return http.StatusOK, protocol.OfferResponse{Status: protocol.StatusAccepted, Token: "tok"}
}

func (f *fakeRender) HandleRenderUpload(_ context.Context, senderID, jobID, token string, body io.Reader, size int64) (int, protocol.RenderStatus) {
	f.seen(senderID)
	if token != "tok" {
		return http.StatusForbidden, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "invalid upload token"}
	}
	data, err := io.ReadAll(body)
	if err != nil || int64(len(data)) != size {
		return http.StatusBadRequest, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "short"}
	}
	f.mu.Lock()
	f.uploaded = data
	f.mu.Unlock()
	return http.StatusOK, protocol.RenderStatus{State: protocol.RenderRendering, Rev: 1, FramesTotal: 2}
}

func (f *fakeRender) HandleRenderAddFrames(_ context.Context, senderID, jobID string, frames []protocol.FrameRange) (int, protocol.RenderStatus) {
	f.seen(senderID)
	if jobID == strings.Repeat("0", 32) {
		return http.StatusNotFound, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "unknown render job"}
	}
	if err := protocol.ValidFrameRanges(frames); err != nil {
		return http.StatusBadRequest, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "invalid frames: " + err.Error()}
	}
	f.mu.Lock()
	f.added = append(f.added, frames...)
	f.mu.Unlock()
	return http.StatusOK, protocol.RenderStatus{State: protocol.RenderRendering, Rev: 9, FramesTotal: 4}
}

func (f *fakeRender) HandleRenderStatus(_ context.Context, senderID, jobID string, rev uint64, from int) (protocol.RenderStatus, bool) {
	f.seen(senderID)
	if jobID == strings.Repeat("0", 32) {
		return protocol.RenderStatus{}, false
	}
	f.mu.Lock()
	f.lastRev, f.lastFrom = rev, from
	f.mu.Unlock()
	cur := 2
	return protocol.RenderStatus{State: protocol.RenderRendering, Rev: rev + 1, FramesTotal: 2, FramesDone: 1, From: from,
		Frames: []protocol.RenderFrame{{Frame: 1, Size: 5, Ext: ".png"}}, CurrentFrame: &cur, Progress: 0.5}, true
}

func (f *fakeRender) OpenRenderFrame(senderID, jobID string, frame int) (io.ReadCloser, int64, bool) {
	f.seen(senderID)
	if frame != 1 {
		return nil, 0, false
	}
	return io.NopCloser(bytes.NewReader(f.frame)), int64(len(f.frame)), true
}

func (f *fakeRender) HandleRenderCancel(senderID, jobID string) bool {
	f.seen(senderID)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, jobID)
	return jobID != strings.Repeat("0", 32)
}

// renderEnv starts a server with rh (nil: no render handler) and a client.
func renderEnv(t *testing.T, rh RenderHandler) (*Client, string, string, string) {
	t.Helper()
	sid, cid := newIdentity(t), newIdentity(t)
	srv := NewServer(sid, &fakeHandler{info: protocol.DeviceInfo{ID: sid.ID, Name: "Server", Protocol: protocol.Version}}, t.Logf)
	if rh != nil {
		srv.SetRenderHandler(rh)
	}
	port, err := srv.Start(0)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(cid)
	t.Cleanup(func() {
		c.CloseIdle()
		_ = srv.Close()
	})
	return c, "127.0.0.1:" + strconv.Itoa(port), sid.ID, cid.ID
}

func TestRenderRoutes(t *testing.T) {
	f := &fakeRender{frame: []byte("12345")}
	c, addr, serverID, clientID := renderEnv(t, f)
	ctx := context.Background()
	job := protocol.NewID()

	info, err := c.RenderInfo(ctx, addr, serverID)
	if err != nil || !info.Enabled || info.Blenders[0] != "5.2.5" {
		t.Fatalf("info: %+v %v", info, err)
	}
	offer := &protocol.RenderOffer{JobID: job, Name: "a.blend", BlendSize: 4, Frames: []protocol.FrameRange{{Start: 1, End: 2}}}
	resp, err := c.RenderOffer(ctx, addr, serverID, offer)
	if err != nil || resp.Status != protocol.StatusAccepted || resp.Token != "tok" {
		t.Fatalf("offer: %+v %v", resp, err)
	}
	busy := *offer
	busy.Name = "busy.blend"
	if resp, err := c.RenderOffer(ctx, addr, serverID, &busy); err != nil || resp.Status != protocol.StatusBusy || resp.Reason == "" {
		t.Fatalf("busy: %+v %v", resp, err)
	}
	bad := *offer
	bad.Frames = nil
	if resp, err := c.RenderOffer(ctx, addr, serverID, &bad); err != nil || resp.Status != protocol.StatusError || resp.Token != "" {
		t.Fatalf("invalid: %+v %v", resp, err)
	}

	st, err := c.RenderUpload(ctx, addr, serverID, job, "tok", strings.NewReader("data"), 4)
	if err != nil || st.State != protocol.RenderRendering || string(f.uploaded) != "data" {
		t.Fatalf("upload: %+v %v (got %q)", st, err, f.uploaded)
	}
	_, err = c.RenderUpload(ctx, addr, serverID, job, "nope", strings.NewReader("data"), 4)
	if ref, ok := errors.AsType[*RenderRefusal](err); !ok || ref.Reason != "invalid upload token" {
		t.Fatalf("refused upload: %v", err)
	}

	st, err = c.RenderAddFrames(ctx, addr, serverID, job, []protocol.FrameRange{{Start: 3, End: 4}})
	if err != nil || st.FramesTotal != 4 || len(f.added) != 1 || f.added[0].End != 4 {
		t.Fatalf("add frames: %+v %v (%v)", st, err, f.added)
	}
	_, err = c.RenderAddFrames(ctx, addr, serverID, job, []protocol.FrameRange{{Start: 4, End: 3}})
	if ref, ok := errors.AsType[*RenderRefusal](err); !ok || !strings.HasPrefix(ref.Reason, "invalid frames") {
		t.Fatalf("invalid frames: %v", err)
	}
	if _, err := c.RenderAddFrames(ctx, addr, serverID, strings.Repeat("0", 32), []protocol.FrameRange{{Start: 1, End: 1}}); !errors.Is(err, ErrRenderJobUnknown) {
		t.Fatalf("add to an unknown job: %v", err)
	}

	st, err = c.RenderStatus(ctx, addr, serverID, job, 7, 3)
	if err != nil || st.Rev != 8 || st.From != 3 || st.CurrentFrame == nil || *st.CurrentFrame != 2 || f.lastRev != 7 || f.lastFrom != 3 {
		t.Fatalf("status: %+v %v", st, err)
	}
	if _, err := c.RenderStatus(ctx, addr, serverID, strings.Repeat("0", 32), 0, 0); !errors.Is(err, ErrRenderJobUnknown) {
		t.Fatalf("unknown job: %v", err)
	}

	r, size, err := c.RenderFrame(ctx, addr, serverID, job, 1)
	if err != nil || size != 5 {
		t.Fatalf("frame: %d %v", size, err)
	}
	data, _ := io.ReadAll(r)
	_ = r.Close()
	if string(data) != "12345" {
		t.Fatalf("frame data %q", data)
	}
	if _, _, err := c.RenderFrame(ctx, addr, serverID, job, 2); !errors.Is(err, ErrRenderJobUnknown) {
		t.Fatalf("missing frame: %v", err)
	}

	if err := c.RenderCancel(ctx, addr, serverID, job); err != nil {
		t.Fatal(err)
	}
	if err := c.RenderCancel(ctx, addr, serverID, strings.Repeat("0", 32)); !errors.Is(err, ErrRenderJobUnknown) {
		t.Fatalf("cancel unknown: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.senders {
		if s != clientID {
			t.Fatalf("the handler saw sender %s, want the client's TLS identity", s)
		}
	}
}

func TestRenderRoutesWithoutHandler(t *testing.T) {
	c, addr, serverID, _ := renderEnv(t, nil)
	ctx := context.Background()
	if _, err := c.RenderInfo(ctx, addr, serverID); !errors.Is(err, ErrRenderUnsupported) {
		t.Fatalf("info: %v", err)
	}
	offer := &protocol.RenderOffer{JobID: protocol.NewID(), Name: "a.blend", BlendSize: 4, Frames: []protocol.FrameRange{{Start: 1, End: 1}}}
	if _, err := c.RenderOffer(ctx, addr, serverID, offer); !errors.Is(err, ErrRenderUnsupported) {
		t.Fatalf("offer: %v", err)
	}
	if _, err := c.RenderStatus(ctx, addr, serverID, offer.JobID, 0, 0); !errors.Is(err, ErrRenderJobUnknown) {
		t.Fatalf("status: %v", err)
	}
}

func TestRenderRequestChecks(t *testing.T) {
	f := &fakeRender{}
	_, addr, _, _ := renderEnv(t, f)
	hc := rawClient(newIdentity(t))
	base := "https://" + addr
	get := func(path string) int {
		resp, err := hc.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	job := protocol.NewID()
	for path, want := range map[string]int{
		protocol.RenderJobPath(job) + "?rev=x":         http.StatusBadRequest,
		protocol.RenderJobPath(job) + "?from=-1":       http.StatusBadRequest,
		protocol.RenderJobPath(job) + "?from=99999999": http.StatusBadRequest,
		protocol.RenderJobPath(job) + "/frames/abc":    http.StatusNotFound,
		protocol.RenderJobPath(job) + "/frames/-3":     http.StatusNotFound,
	} {
		if got := get(path); got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
	// An offer over the size limit is refused before it is read.
	big := bytes.Repeat([]byte(" "), protocol.MaxRenderOfferBytes+1)
	resp, err := hc.Post(base+protocol.PathRenderJobs, "application/json", bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("big offer: %d", resp.StatusCode)
	}
	resp, err = hc.Post(base+protocol.PathRenderJobs, "application/json", strings.NewReader("{nope"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed offer: %d", resp.StatusCode)
	}
	// Uploads need a length.
	req, _ := http.NewRequest(http.MethodPut, base+protocol.RenderBlendPath(job)+"?token=tok", io.NopCloser(strings.NewReader("data")))
	req.ContentLength = -1
	resp, err = hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusLengthRequired {
		t.Errorf("upload without a length: %d", resp.StatusCode)
	}
	// Without a client certificate nothing is answered.
	resp, err = rawClient(nil).Get(base + protocol.PathRender)
	if err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("no certificate: %d", resp.StatusCode)
		}
	}
}
