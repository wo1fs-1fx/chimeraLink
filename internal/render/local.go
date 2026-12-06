package render

import (
	"context"
	"io"
	"net/http"

	"chimeralink/internal/peer"
	"chimeralink/internal/protocol"
)

// LocalClient returns a Client that reaches this Helper in the same process, as the
// device selfID: the lane of a render this computer takes part in (docs/SPEC.md §9.5).
// The address arguments are ignored.
func (h *Helper) LocalClient(selfID string) Client { return &localClient{h: h, self: selfID} }

type localClient struct {
	h    *Helper
	self string
}

func (c *localClient) RenderInfo(ctx context.Context, _, _ string) (protocol.RenderInfo, error) {
	return c.h.RenderInfo(ctx, c.self), nil
}

func (c *localClient) RenderOffer(ctx context.Context, _, _ string, o *protocol.RenderOffer) (protocol.OfferResponse, error) {
	code, resp := c.h.HandleRenderOffer(ctx, c.self, o)
	if code != http.StatusOK {
		resp.Status, resp.Token = protocol.StatusError, ""
	}
	return resp, nil
}

func (c *localClient) RenderUpload(ctx context.Context, _, _, job, token string, body io.Reader, size int64) (protocol.RenderStatus, error) {
	code, st := c.h.HandleRenderUpload(ctx, c.self, job, token, body, size)
	switch code {
	case http.StatusOK:
		return st, nil
	case http.StatusNotFound:
		return st, peer.ErrRenderJobUnknown
	}
	return st, &peer.RenderRefusal{Reason: st.Reason}
}

func (c *localClient) RenderAddFrames(ctx context.Context, _, _, job string, frames []protocol.FrameRange) (protocol.RenderStatus, error) {
	code, st := c.h.HandleRenderAddFrames(ctx, c.self, job, frames)
	switch code {
	case http.StatusOK:
		return st, nil
	case http.StatusNotFound:
		return st, peer.ErrRenderJobUnknown
	}
	return st, &peer.RenderRefusal{Reason: st.Reason}
}

func (c *localClient) RenderStatus(ctx context.Context, _, _, job string, rev uint64, from int) (protocol.RenderStatus, error) {
	st, ok := c.h.HandleRenderStatus(ctx, c.self, job, rev, from)
	if !ok {
		return st, peer.ErrRenderJobUnknown
	}
	return st, nil
}

func (c *localClient) RenderFrame(_ context.Context, _, _, job string, frame int) (io.ReadCloser, int64, error) {
	r, size, ok := c.h.OpenRenderFrame(c.self, job, frame)
	if !ok {
		return nil, 0, peer.ErrRenderJobUnknown
	}
	return r, size, nil
}

func (c *localClient) RenderCancel(_ context.Context, _, _, job string) error {
	if !c.h.HandleRenderCancel(c.self, job) {
		return peer.ErrRenderJobUnknown
	}
	return nil
}
