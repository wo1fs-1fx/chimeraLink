package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"chimeralink/internal/platform"
)

// ErrNotRunning means no live ChimeraLink instance owns the config directory.
var ErrNotRunning = errors.New("ChimeraLink is not running")

// ErrForeignListener means that what answers on a ChimeraLink address belongs to another
// user of this computer, for example a program that took the port while ChimeraLink was
// restarting. A LocalClient closes such a connection before it sends anything (the
// token included).
var ErrForeignListener = errors.New("another user's program is answering on ChimeraLink's address")

// Client limits.
const (
	pingTimeout       = time.Second
	maxResponseBytes  = 64 << 20
	maxSSEEventBytes  = 64 << 20
	clientCallTimeout = 30 * time.Second
)

// APIError is an error response of the local API.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

// LocalClient talks to a running instance's local API (127.0.0.1 only).
type LocalClient struct {
	base  string
	token string
	hc    *http.Client
}

// NewLocalClient returns a client for the instance listening on 127.0.0.1:port. Where
// the owner of a loopback socket can be found (Linux), every connection it opens is
// checked first: one whose listening end belongs to another user is closed before the
// request (and the token) is sent, with an error wrapping ErrForeignListener.
func NewLocalClient(port int, token string) *LocalClient {
	return newLocalClient(port, token, defaultListenerCheck)
}

func newLocalClient(port int, token string, check listenerCheck) *LocalClient {
	return &LocalClient{
		base:  "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		token: token,
		hc: &http.Client{Transport: &http.Transport{
			Proxy:              nil, // never route local calls through a proxy
			DialContext:        check.dialer(&net.Dialer{Timeout: 2 * time.Second}),
			MaxIdleConns:       4,
			IdleConnTimeout:    30 * time.Second,
			DisableCompression: true,
		}},
	}
}

// FindRunning reads <dir>/runtime.json and pings the instance it names (1 s
// timeout). It returns ErrNotRunning when there is no live instance; a stale
// runtime.json is ignored.
//
// Nothing is sent anywhere unless a core holds dir's core lock (CoreLockHeld): after
// a core crashed or stopped, the port in its runtime.json may belong to any program,
// which would receive the token with the ping. A program that only answers there
// (another user's cannot lock the private config directory) never counts as a
// running ChimeraLink. On Linux the ping's connection is also checked like every
// LocalClient connection (see NewLocalClient).
func FindRunning(ctx context.Context, dir string) (*LocalClient, RuntimeInfo, error) {
	return findRunning(ctx, dir, defaultListenerCheck)
}

func findRunning(ctx context.Context, dir string, check listenerCheck) (*LocalClient, RuntimeInfo, error) {
	info, err := ReadRuntime(dir)
	if err != nil || info.UIPort <= 0 || info.UIPort > 65535 || !validToken(info.Token) {
		return nil, info, ErrNotRunning
	}
	if _, held := CoreLockHeld(dir); !held {
		return nil, info, ErrNotRunning
	}
	c := newLocalClient(info.UIPort, info.Token, check)
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	p, err := c.Ping(ctx)
	if err != nil || !p.OK {
		c.Close()
		return nil, info, ErrNotRunning
	}
	if p.PID > 0 {
		info.PID = p.PID
	}
	return c, info, nil
}

// ---- checking the other end of a connection ----

// listenerCheck finds out which local user owns the listening end of a connection
// that a LocalClient opened.
type listenerCheck struct {
	// owner is platform.LoopbackPeerUID, called with the client's own local and remote
	// address. The lookup is symmetric: it finds the socket whose local address is the
	// remote one and vice versa, here the server's accepted socket, which belongs to
	// the user that opened the listening socket.
	owner func(local, remote net.Addr) (uid int, ok bool)
	// works is platform.LoopbackPeerUIDWorks: whether owners can normally be found.
	works func() bool
}

// defaultListenerCheck uses the platform's socket owner lookup (Linux only).
var defaultListenerCheck = listenerCheck{owner: platform.LoopbackPeerUID, works: platform.LoopbackPeerUIDWorks}

// ownerRetryDelays are the pauses before looking a listener's owner up again while it
// isn't us: unknown although lookups normally work, or another user. The kernel
// completes a connection before the server process accepts it, and around the accept
// a lookup can fail, or name root, for a moment (about 100 ms in all, and only then).
var ownerRetryDelays = []time.Duration{time.Millisecond, 4 * time.Millisecond, 15 * time.Millisecond, 30 * time.Millisecond, 50 * time.Millisecond}

// dialer wraps d: after connecting, a connection whose listening end belongs to
// another user is closed again and the dial fails with ErrForeignListener, so no
// request (and no token) is ever written to it. An unknown owner is accepted (other
// OSes; a core in another network namespace).
func (lc listenerCheck) dialer(d *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	own := os.Getuid()
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil || lc.owner == nil {
			return conn, err
		}
		if uid, known := lc.listenerOwner(ctx, conn, own); known && uid != own {
			_ = conn.Close()
			return nil, fmt.Errorf("%w (%s, uid %d)", ErrForeignListener, addr, uid)
		}
		return conn, nil
	}
}

// listenerOwner looks up the user that owns conn's listening end. While that isn't own
// (unknown although lookups normally work, or another user) it looks again after each
// of ownerRetryDelays, and stops as soon as the answer is own. A known answer is never
// replaced by an unknown one, so an owner that stays another user's is refused.
func (lc listenerCheck) listenerOwner(ctx context.Context, conn net.Conn, own int) (int, bool) {
	uid, known := lc.owner(conn.LocalAddr(), conn.RemoteAddr())
	for _, d := range ownerRetryDelays {
		if (known && uid == own) || (!known && (lc.works == nil || !lc.works())) {
			break
		}
		if !sleepContext(ctx, d) {
			break
		}
		if again, ok := lc.owner(conn.LocalAddr(), conn.RemoteAddr()); ok || !known {
			uid, known = again, ok
		}
	}
	return uid, known
}

// Close releases idle connections.
func (c *LocalClient) Close() { c.hc.CloseIdleConnections() }

// UIURL is the instance's web UI address including the token fragment. Only for
// in-process hosts that never pass it on a command line, print it or log it (the
// macOS shell); windows opened through another program use LaunchURL.
func (c *LocalClient) UIURL() string { return c.base + "/#token=" + c.token }

// LaunchURL asks the core for a single-use window address
// ("http://127.0.0.1:<port>/#code=<code>", valid for 60 seconds) that is safe to pass
// to a browser on its command line: the page trades the code for the token with POST
// /api/local/redeem (SPEC §4). Every window opened through another program uses it.
func (c *LocalClient) LaunchURL(ctx context.Context) (string, error) {
	var resp launchResponse
	if err := c.do(ctx, http.MethodPost, "/api/local/launch", nil, &resp); err != nil {
		return "", err
	}
	// Only ever open our own core's page (never whatever URL an answer names).
	if code, ok := strings.CutPrefix(resp.URL, c.base+launchFragment); !ok || !validLaunchCode(code) {
		return "", errors.New("unexpected response from ChimeraLink: that isn't a ChimeraLink window address")
	}
	return resp.URL, nil
}

// do performs one JSON call. body and out may be nil.
func (c *LocalClient) do(ctx context.Context, method, path string, body, out any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clientCallTimeout)
		defer cancel()
	}
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set(tokenHeader, c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach ChimeraLink: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("reading the response from ChimeraLink: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("unexpected response from ChimeraLink: %w", err)
		}
	}
	return nil
}

// Ping checks that the instance is alive.
func (c *LocalClient) Ping(ctx context.Context) (PingResponse, error) {
	var p PingResponse
	err := c.do(ctx, http.MethodGet, "/api/local/ping", nil, &p)
	return p, err
}

// State fetches the full state.
func (c *LocalClient) State(ctx context.Context) (State, error) {
	var s State
	err := c.do(ctx, http.MethodGet, "/api/local/state", nil, &s)
	return s, err
}

// Show brings the app's window up.
func (c *LocalClient) Show(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/local/show", nil, nil)
}

// Stage stages local paths in the running app.
func (c *LocalClient) Stage(ctx context.Context, paths []string) (StagedView, error) {
	var v StagedView
	err := c.do(ctx, http.MethodPost, "/api/local/stage", map[string]any{"paths": paths}, &v)
	return v, err
}

// Send starts a transfer and returns its ID.
func (c *LocalClient) Send(ctx context.Context, req SendRequest) (string, error) {
	var resp sendResponse
	err := c.do(ctx, http.MethodPost, "/api/local/send", req, &resp)
	return resp.TransferID, err
}

// AddDevice adds a manual address and returns the device found there.
func (c *LocalClient) AddDevice(ctx context.Context, addr string) (PeerView, error) {
	var p PeerView
	err := c.do(ctx, http.MethodPost, "/api/local/devices/add", map[string]string{"address": addr}, &p)
	return p, err
}

// Refresh asks for an immediate announcement and subnet scan.
func (c *LocalClient) Refresh(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/local/refresh", nil, nil)
}

// Accept accepts a pending incoming transfer.
func (c *LocalClient) Accept(ctx context.Context, id string, trust bool) error {
	return c.do(ctx, http.MethodPost, "/api/local/transfers/"+url.PathEscape(id)+"/accept", map[string]bool{"trust": trust}, nil)
}

// Decline declines a pending incoming transfer.
func (c *LocalClient) Decline(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/local/transfers/"+url.PathEscape(id)+"/decline", nil, nil)
}

// Cancel cancels a transfer.
func (c *LocalClient) Cancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/local/transfers/"+url.PathEscape(id)+"/cancel", nil, nil)
}

// Reveal shows a received item in the file manager.
func (c *LocalClient) Reveal(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/local/transfers/"+url.PathEscape(id)+"/reveal", nil, nil)
}

// SetTrusted trusts or untrusts a device.
func (c *LocalClient) SetTrusted(ctx context.Context, id string, trusted bool) error {
	return c.do(ctx, http.MethodPost, "/api/local/devices/"+url.PathEscape(id)+"/trust", map[string]bool{"trusted": trusted}, nil)
}

// Quit asks the app to shut down.
func (c *LocalClient) Quit(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/local/quit", nil, nil)
}

// PatchSettings changes the settings given in p and returns the new settings.
func (c *LocalClient) PatchSettings(ctx context.Context, p SettingsPatch) (SettingsView, error) {
	var s SettingsView
	err := c.do(ctx, http.MethodPatch, "/api/local/settings", p, &s)
	return s, err
}

// Render starts rendering a .blend file on another device (POST /api/local/render).
func (c *LocalClient) Render(ctx context.Context, req RenderRequest) (string, error) {
	var out renderResponse
	err := c.do(ctx, http.MethodPost, "/api/local/render", req, &out)
	return out.JobID, err
}

// RenderCancel stops a render job this computer started.
func (c *LocalClient) RenderCancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/local/render/"+url.PathEscape(id)+"/cancel", nil, nil)
}

// RenderCandidates lists the computers a render can use (this one first).
func (c *LocalClient) RenderCandidates(ctx context.Context) ([]RenderCheck, error) {
	var out []RenderCheck
	err := c.do(ctx, http.MethodPost, "/api/local/render/candidates", nil, &out)
	return out, err
}

// RenderCheck reports what a device (peerID "" for this computer) renders with.
func (c *LocalClient) RenderCheck(ctx context.Context, peerID string) (RenderCheck, error) {
	var out RenderCheck
	err := c.do(ctx, http.MethodPost, "/api/local/render/check", renderCheckRequest{PeerID: peerID}, &out)
	return out, err
}

// Events streams the SSE events of the instance to fn (starting with "hello")
// until ctx is done, fn returns an error (returned as is) or the stream ends. The
// stream is opened with client=cli, so the core does not count it as a UI window
// (a command-line watcher must not keep show() from opening the window).
func (c *LocalClient) Events(ctx context.Context, fn func(name string, data []byte) error) error {
	return c.events(ctx, "/api/local/events?client="+cliClientParam, fn)
}

// DesktopEvents is Events for a desktop companion (SPEC §8.2): the stream is opened
// with client=desktop, so the core counts it as a desktop client rather than a UI
// window and routes "notify"/"show" to it.
func (c *LocalClient) DesktopEvents(ctx context.Context, fn func(name string, data []byte) error) error {
	return c.events(ctx, "/api/local/events?client="+desktopClientParam, fn)
}

func (c *LocalClient) events(ctx context.Context, path string, fn func(name string, data []byte) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set(tokenHeader, c.token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach ChimeraLink: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &APIError{Status: resp.StatusCode, Message: resp.Status}
	}
	err = readSSE(resp.Body, fn)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// readSSE parses a text/event-stream and calls fn for every event.
func readSSE(r io.Reader, fn func(name string, data []byte) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var name string
	var data bytes.Buffer
	for {
		line, err := readLine(br, maxSSEEventBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errStreamClosed
			}
			return err
		}
		if line == "" {
			if data.Len() > 0 || name != "" {
				if name == "" {
					name = "message"
				}
				if err := fn(name, bytes.Clone(data.Bytes())); err != nil {
					return err
				}
			}
			name = ""
			data.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			if data.Len()+len(value) > maxSSEEventBytes {
				return errors.New("event too large")
			}
			data.WriteString(value)
		}
	}
}

// readLine reads one line (without the line ending) of at most limit bytes.
func readLine(br *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > limit {
			return "", errors.New("event stream line too long")
		}
		if err == nil {
			break
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return "", err
	}
	return strings.TrimRight(string(buf), "\r\n"), nil
}
