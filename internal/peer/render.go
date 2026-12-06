package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"chimeralink/internal/protocol"
)

// RenderHandler serves render jobs (docs/SPEC.md §9.3–§9.4): a device that lets others
// render Blender files on it. senderID is the authenticated caller. Every method must
// be safe for concurrent use.
type RenderHandler interface {
	// RenderInfo answers GET /api/v1/render.
	RenderInfo(ctx context.Context, senderID string) protocol.RenderInfo
	// HandleRenderOffer decides on a job: the HTTP status code (200 for a decision,
	// 400 invalid) and the answer.
	HandleRenderOffer(ctx context.Context, senderID string, offer *protocol.RenderOffer) (int, protocol.OfferResponse)
	// HandleRenderUpload consumes the job's .blend file (exactly size bytes) and
	// returns the HTTP status code and the job's status.
	HandleRenderUpload(ctx context.Context, senderID, jobID, token string, body io.Reader, size int64) (int, protocol.RenderStatus)
	// HandleRenderAddFrames gives a job more frames: the HTTP status code (200, 400
	// invalid or already given, 404 unknown job, 409 ended job) and the job's status.
	HandleRenderAddFrames(ctx context.Context, senderID, jobID string, frames []protocol.FrameRange) (int, protocol.RenderStatus)
	// HandleRenderStatus answers a status long-poll (rev: the newest revision the
	// caller has seen; from: index of the first finished frame to list). ok is false
	// for an unknown job or one of another device.
	HandleRenderStatus(ctx context.Context, senderID, jobID string, rev uint64, from int) (protocol.RenderStatus, bool)
	// OpenRenderFrame opens a finished frame's file. ok is false when there is none.
	OpenRenderFrame(senderID, jobID string, frame int) (r io.ReadCloser, size int64, ok bool)
	// HandleRenderCancel stops a job and deletes its files; false for an unknown job.
	HandleRenderCancel(senderID, jobID string) bool
}

// SetRenderHandler makes the server answer the render routes with rh. Call it before
// Start; without it every render route answers 404, as an older version does.
func (s *Server) SetRenderHandler(rh RenderHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.render = rh
}

func (s *Server) renderHandler() RenderHandler {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.render
}

// renderRoutes adds the render routes to mux.
func (s *Server) renderRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+protocol.PathRender, s.authed(s.handleRenderInfo))
	mux.HandleFunc("POST "+protocol.PathRenderJobs, s.authed(s.handleRenderOffer))
	mux.HandleFunc("PUT "+protocol.PathRenderJobs+"/{id}/blend", s.authed(s.handleRenderUpload))
	mux.HandleFunc("POST "+protocol.PathRenderJobs+"/{id}/frames", s.authed(s.handleRenderAddFrames))
	mux.HandleFunc("GET "+protocol.PathRenderJobs+"/{id}", s.authed(s.handleRenderStatus))
	mux.HandleFunc("GET "+protocol.PathRenderJobs+"/{id}/frames/{frame}", s.authed(s.handleRenderFrame))
	mux.HandleFunc("DELETE "+protocol.PathRenderJobs+"/{id}", s.authed(s.handleRenderCancel))
}

// reasonUnknownRenderJob answers job routes for unknown jobs.
const reasonUnknownRenderJob = "unknown render job"

func notFound(w http.ResponseWriter) { writeJSON(w, http.StatusNotFound, errorBody("not found")) }

func (s *Server) handleRenderInfo(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	writeJSON(w, http.StatusOK, rh.RenderInfo(r.Context(), senderID))
}

// handleRenderOffer reads a RenderOffer (at most protocol.MaxRenderOfferBytes, with the
// untrusted offers' rolling read deadline) and passes it on.
func (s *Server) handleRenderOffer(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	if r.ContentLength > protocol.MaxRenderOfferBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, protocol.OfferResponse{Status: protocol.StatusError, Reason: "render offer too large"})
		return
	}
	limited := http.MaxBytesReader(w, r.Body, protocol.MaxRenderOfferBytes)
	body := newDeadlineBody(limited, http.NewResponseController(w), s.timing.untrustedOfferIdle, r.ContentLength, s.timing.drainTimeout)
	body.limit = time.Now().Add(s.timing.offerReadLimit)
	var offer protocol.RenderOffer
	err := decodeJSON(body, &offer)
	finishBody(w, body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.OfferResponse{Status: protocol.StatusError, Reason: "invalid render offer: malformed JSON"})
		return
	}
	code, resp := rh.HandleRenderOffer(r.Context(), senderID, &offer)
	writeJSON(w, code, resp)
}

// handleRenderAddFrames reads a RenderAddFrames body like an offer and passes it on.
func (s *Server) handleRenderAddFrames(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	if r.ContentLength > protocol.MaxRenderOfferBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "too many frames"})
		return
	}
	limited := http.MaxBytesReader(w, r.Body, protocol.MaxRenderOfferBytes)
	body := newDeadlineBody(limited, http.NewResponseController(w), s.timing.untrustedOfferIdle, r.ContentLength, s.timing.drainTimeout)
	body.limit = time.Now().Add(s.timing.offerReadLimit)
	var add protocol.RenderAddFrames
	err := decodeJSON(body, &add)
	finishBody(w, body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "invalid frames: malformed JSON"})
		return
	}
	code, st := rh.HandleRenderAddFrames(r.Context(), senderID, r.PathValue("id"), add.Frames)
	writeJSON(w, code, st)
}

func (s *Server) handleRenderUpload(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	body := newDeadlineBody(r.Body, http.NewResponseController(w), stallTimeout, r.ContentLength, s.timing.drainTimeout)
	defer body.finish()
	if r.ContentLength < 0 {
		finishBody(w, body)
		writeJSON(w, http.StatusLengthRequired, protocol.RenderStatus{State: protocol.RenderFailed, Reason: "Content-Length required"})
		return
	}
	code, st := rh.HandleRenderUpload(r.Context(), senderID, r.PathValue("id"), r.URL.Query().Get("token"), body, r.ContentLength)
	finishBody(w, body)
	writeJSON(w, code, st)
}

func (s *Server) handleRenderStatus(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	q := r.URL.Query()
	var rev uint64
	var from int
	var err error
	if v := q.Get("rev"); v != "" {
		if rev, err = strconv.ParseUint(v, 10, 64); err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody("invalid rev"))
			return
		}
	}
	if v := q.Get("from"); v != "" {
		if from, err = strconv.Atoi(v); err != nil || from < 0 || from > protocol.MaxRenderFrames {
			writeJSON(w, http.StatusBadRequest, errorBody("invalid from"))
			return
		}
	}
	st, ok := rh.HandleRenderStatus(r.Context(), senderID, r.PathValue("id"), rev, from)
	if !ok {
		writeJSON(w, http.StatusNotFound, errorBody(reasonUnknownRenderJob))
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// frameWriteTimeout is the rolling write deadline while a frame's file is sent.
const frameWriteTimeout = 60 * time.Second

func (s *Server) handleRenderFrame(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	frame, err := strconv.Atoi(r.PathValue("frame"))
	if err != nil || frame < 0 || frame > protocol.MaxRenderFrame {
		writeJSON(w, http.StatusNotFound, errorBody(reasonUnknownRenderJob))
		return
	}
	f, size, ok := rh.OpenRenderFrame(senderID, r.PathValue("id"), frame)
	if !ok {
		writeJSON(w, http.StatusNotFound, errorBody(reasonUnknownRenderJob))
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	buf := make([]byte, 256<<10)
	var sent int64
	for sent < size {
		n, rerr := f.Read(buf[:min(int64(len(buf)), size-sent)])
		if n > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(frameWriteTimeout))
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			sent += int64(n)
		}
		if rerr != nil {
			return // a short answer: the client sees fewer bytes than Content-Length
		}
	}
}

func (s *Server) handleRenderCancel(w http.ResponseWriter, r *http.Request, senderID string) {
	rh := s.renderHandler()
	if rh == nil {
		notFound(w)
		return
	}
	if !rh.HandleRenderCancel(senderID, r.PathValue("id")) {
		writeJSON(w, http.StatusNotFound, errorBody(reasonUnknownRenderJob))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": string(protocol.StatusCancelled)})
}

// ErrRenderUnsupported means the device has no render routes (an older version, or one
// that doesn't serve render jobs).
var ErrRenderUnsupported = errors.New("peer: the device can't render")

// ErrRenderJobUnknown means the device doesn't know the render job (any more).
var ErrRenderJobUnknown = errors.New("peer: the device doesn't know this render job")

// RenderInfo fetches GET /api/v1/render. A 404 gives ErrRenderUnsupported.
func (c *Client) RenderInfo(ctx context.Context, addr, expectedID string) (protocol.RenderInfo, error) {
	resp, err := c.do(ctx, request{method: http.MethodGet, addr: addr, expectedID: expectedID, path: protocol.PathRender})
	if err != nil {
		return protocol.RenderInfo{}, err
	}
	defer drainClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return protocol.RenderInfo{}, ErrRenderUnsupported
	default:
		return protocol.RenderInfo{}, fmt.Errorf("peer: render info: HTTP %d", resp.StatusCode)
	}
	var out protocol.RenderInfo
	if lost, err := decodeAnswer(ctx, addr, resp, maxResponseBytes, &out); err != nil {
		if lost != nil {
			return protocol.RenderInfo{}, lost
		}
		return protocol.RenderInfo{}, c.bodyErr(ctx, errors.New("peer: invalid render info"))
	}
	return out, nil
}

// RenderOffer posts a render job. Answers with a JSON OfferResponse are returned as
// that answer (status "error" for any HTTP status but 200); a 404 without one gives
// ErrRenderUnsupported. Transport failures are classified as for every call.
func (c *Client) RenderOffer(ctx context.Context, addr, expectedID string, offer *protocol.RenderOffer) (protocol.OfferResponse, error) {
	if offer == nil {
		return protocol.OfferResponse{}, errors.New("peer: nil render offer")
	}
	data, err := json.Marshal(offer)
	if err != nil {
		return protocol.OfferResponse{}, fmt.Errorf("peer: encode render offer: %w", err)
	}
	if len(data) > protocol.MaxRenderOfferBytes {
		return protocol.OfferResponse{}, errors.New("peer: render offer is too large")
	}
	resp, err := c.do(ctx, request{
		method: http.MethodPost, addr: addr, expectedID: expectedID, path: protocol.PathRenderJobs,
		body: bytes.NewReader(data), size: int64(len(data)), contentType: "application/json",
	})
	if err != nil {
		return protocol.OfferResponse{}, err
	}
	defer drainClose(resp.Body)
	var out protocol.OfferResponse
	lost, derr := decodeAnswer(ctx, addr, resp, maxResponseBytes, &out)
	switch {
	case lost != nil:
		return protocol.OfferResponse{}, lost
	case resp.StatusCode == http.StatusNotFound:
		return protocol.OfferResponse{}, ErrRenderUnsupported
	case derr != nil || out.Status == "":
		return protocol.OfferResponse{}, c.bodyErr(ctx, fmt.Errorf("peer: unexpected answer to render offer (HTTP %d)", resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		out.Status = protocol.StatusError
		out.Token = ""
	}
	return out, nil
}

// RenderUpload streams a job's .blend file (exactly size bytes) and returns the job's
// status. A refusal (any HTTP status but 200) gives an error with the helper's reason.
func (c *Client) RenderUpload(ctx context.Context, addr, expectedID, jobID, token string, body io.Reader, size int64) (protocol.RenderStatus, error) {
	if !protocol.ValidID(jobID) {
		return protocol.RenderStatus{}, errors.New("peer: invalid job ID")
	}
	if size <= 0 || body == nil {
		return protocol.RenderStatus{}, errors.New("peer: empty upload")
	}
	resp, err := c.do(ctx, request{
		method: http.MethodPut, addr: addr, expectedID: expectedID,
		path: protocol.RenderBlendPath(jobID), query: url.Values{"token": {token}}.Encode(),
		body: body, size: size, contentType: "application/octet-stream", expectContinue: true,
	})
	if err != nil {
		return protocol.RenderStatus{}, err
	}
	defer drainClose(resp.Body)
	var out protocol.RenderStatus
	lost, derr := decodeAnswer(ctx, addr, resp, maxResponseBytes, &out)
	switch {
	case lost != nil:
		return protocol.RenderStatus{}, lost
	case resp.StatusCode == http.StatusNotFound:
		return protocol.RenderStatus{}, ErrRenderJobUnknown
	case derr != nil:
		return protocol.RenderStatus{}, c.bodyErr(ctx, fmt.Errorf("peer: unexpected answer to the upload (HTTP %d)", resp.StatusCode))
	case resp.StatusCode != http.StatusOK:
		if out.Reason == "" {
			out.Reason = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return out, &RenderRefusal{Reason: out.Reason}
	}
	return out, nil
}

// RenderRefusal is a helper's refusal of a request, with its reason.
type RenderRefusal struct{ Reason string }

func (e *RenderRefusal) Error() string { return "peer: refused: " + e.Reason }

// RenderAddFrames gives a job more frames (POST /api/v1/render/jobs/{id}/frames). A 404
// gives ErrRenderJobUnknown; any other refusal a *RenderRefusal with the reason.
func (c *Client) RenderAddFrames(ctx context.Context, addr, expectedID, jobID string, frames []protocol.FrameRange) (protocol.RenderStatus, error) {
	if !protocol.ValidID(jobID) {
		return protocol.RenderStatus{}, errors.New("peer: invalid job ID")
	}
	data, err := json.Marshal(protocol.RenderAddFrames{Frames: frames})
	if err != nil {
		return protocol.RenderStatus{}, fmt.Errorf("peer: encode frames: %w", err)
	}
	if len(data) > protocol.MaxRenderOfferBytes {
		return protocol.RenderStatus{}, errors.New("peer: too many frames")
	}
	resp, err := c.do(ctx, request{
		method: http.MethodPost, addr: addr, expectedID: expectedID, path: protocol.RenderFramesPath(jobID),
		body: bytes.NewReader(data), size: int64(len(data)), contentType: "application/json",
	})
	if err != nil {
		return protocol.RenderStatus{}, err
	}
	defer drainClose(resp.Body)
	var out protocol.RenderStatus
	lost, derr := decodeAnswer(ctx, addr, resp, maxResponseBytes, &out)
	switch {
	case lost != nil:
		return protocol.RenderStatus{}, lost
	case resp.StatusCode == http.StatusNotFound:
		return protocol.RenderStatus{}, ErrRenderJobUnknown
	case derr != nil:
		return protocol.RenderStatus{}, c.bodyErr(ctx, fmt.Errorf("peer: unexpected answer to new frames (HTTP %d)", resp.StatusCode))
	case resp.StatusCode != http.StatusOK:
		if out.Reason == "" {
			out.Reason = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return out, &RenderRefusal{Reason: out.Reason}
	}
	return out, nil
}

// RenderStatus long-polls GET /api/v1/render/jobs/{id}?rev=…&from=…. A 404 gives
// ErrRenderJobUnknown.
func (c *Client) RenderStatus(ctx context.Context, addr, expectedID, jobID string, rev uint64, from int) (protocol.RenderStatus, error) {
	if !protocol.ValidID(jobID) {
		return protocol.RenderStatus{}, errors.New("peer: invalid job ID")
	}
	q := url.Values{"rev": {strconv.FormatUint(rev, 10)}, "from": {strconv.Itoa(max(from, 0))}}
	resp, err := c.do(ctx, request{method: http.MethodGet, addr: addr, expectedID: expectedID, path: protocol.RenderJobPath(jobID), query: q.Encode()})
	if err != nil {
		return protocol.RenderStatus{}, err
	}
	defer drainClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return protocol.RenderStatus{}, ErrRenderJobUnknown
	default:
		return protocol.RenderStatus{}, fmt.Errorf("peer: render status: HTTP %d", resp.StatusCode)
	}
	var out protocol.RenderStatus
	if lost, err := decodeAnswer(ctx, addr, resp, maxResponseBytes, &out); err != nil || out.State == "" {
		if lost != nil {
			return protocol.RenderStatus{}, lost
		}
		return protocol.RenderStatus{}, c.bodyErr(ctx, errors.New("peer: invalid render status"))
	}
	return out, nil
}

// RenderFrame starts downloading a finished frame: the caller reads exactly size bytes
// from r and closes it. A 404 gives ErrRenderJobUnknown.
func (c *Client) RenderFrame(ctx context.Context, addr, expectedID, jobID string, frame int) (r io.ReadCloser, size int64, err error) {
	if !protocol.ValidID(jobID) {
		return nil, 0, errors.New("peer: invalid job ID")
	}
	resp, err := c.do(ctx, request{method: http.MethodGet, addr: addr, expectedID: expectedID, path: protocol.RenderFramePath(jobID, frame)})
	if err != nil {
		return nil, 0, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		drainClose(resp.Body)
		return nil, 0, ErrRenderJobUnknown
	case resp.StatusCode != http.StatusOK:
		drainClose(resp.Body)
		return nil, 0, fmt.Errorf("peer: render frame: HTTP %d", resp.StatusCode)
	case resp.ContentLength < 0:
		drainClose(resp.Body)
		return nil, 0, errors.New("peer: render frame without a length")
	}
	return resp.Body, resp.ContentLength, nil
}

// RenderCancel sends DELETE /api/v1/render/jobs/{id}. A 404 gives ErrRenderJobUnknown.
func (c *Client) RenderCancel(ctx context.Context, addr, expectedID, jobID string) error {
	if !protocol.ValidID(jobID) {
		return errors.New("peer: invalid job ID")
	}
	resp, err := c.do(ctx, request{method: http.MethodDelete, addr: addr, expectedID: expectedID, path: protocol.RenderJobPath(jobID)})
	if err != nil {
		return err
	}
	drainClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return ErrRenderJobUnknown
	default:
		return fmt.Errorf("peer: render cancel: HTTP %d", resp.StatusCode)
	}
}
