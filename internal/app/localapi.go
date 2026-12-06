package app

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/discovery"
	"chimeralink/internal/peer"
	"chimeralink/internal/platform"
	"chimeralink/internal/protocol"
	"chimeralink/internal/transfer"
	"chimeralink/internal/version"
	"chimeralink/web"
)

// Local API limits and names.
const (
	maxJSONBody      = 4 << 20
	maxURLLength     = 8 << 10
	tokenHeader      = "X-ChimeraLink-Token"
	addDeviceTimeout = 10 * time.Second
)

// uiCSP restricts the embedded UI to its own origin (inline script/style allowed for
// a build-step-free UI; no external resources, no framing).
const uiCSP = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// handler builds the local UI/API handler: the loopback and peer-user checks and the
// Host check on everything, token + Origin checks and no-store headers on /api/ (only
// POST /api/local/redeem and GET /api/local/proof go without the token), static UI
// files elsewhere.
func (a *App) handler() http.Handler {
	api := http.NewServeMux()
	for pattern, h := range a.routes() {
		api.HandleFunc(pattern, h)
	}
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	root := http.NewServeMux()
	root.Handle("/api/", a.apiGuard(api))
	// A window opened with a launch URL trades its code for the token here.
	root.Handle("POST /api/local/redeem", a.originGuard(http.HandlerFunc(a.handleRedeem)))
	// A window checks here that the server knows the token before it sends it.
	root.Handle("GET /api/local/proof", a.originGuard(http.HandlerFunc(a.handleProof)))
	root.Handle("/", newStaticHandler(web.Static()))
	return a.peerCheck(a.hostCheck(root))
}

// routes maps Go 1.22 ServeMux patterns to handlers (SPEC §4.2).
func (a *App) routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /api/local/ping":                          a.handlePing,
		"GET /api/local/state":                         a.handleState,
		"GET /api/local/events":                        a.handleEvents,
		"POST /api/local/send":                         a.handleSend,
		"POST /api/local/send-browser":                 a.handleSendBrowser,
		"POST /api/local/transfers/{id}/files/{index}": a.handleSupplyFile,
		"POST /api/local/transfers/{id}/accept":        a.handleAccept,
		"POST /api/local/transfers/{id}/decline":       a.transferAction(func(id string) error { return a.mgr.Decline(id) }),
		"POST /api/local/transfers/{id}/cancel":        a.transferAction(func(id string) error { return a.mgr.Cancel(id) }),
		"POST /api/local/transfers/{id}/reveal":        a.transferAction(a.revealTransfer),
		"POST /api/local/transfers/{id}/open":          a.transferAction(a.openTransfer),
		"POST /api/local/transfers/{id}/copy":          a.transferAction(a.copyTransfer),
		"DELETE /api/local/transfers":                  a.handleClearTransfers,
		"PATCH /api/local/settings":                    a.handlePatchSettings,
		"POST /api/local/devices/{id}/trust":           a.handleTrust,
		"POST /api/local/devices/add":                  a.handleAddDevice,
		"POST /api/local/devices/remove-manual":        a.handleRemoveManual,
		"POST /api/local/refresh":                      a.handleRefresh,
		"POST /api/local/stage":                        a.handleStage,
		"DELETE /api/local/stage":                      a.handleUnstage,
		"POST /api/local/pick":                         a.handlePick,
		"POST /api/local/pick-download-dir":            a.handlePickDownloadDir,
		"POST /api/local/open-download-dir":            a.handleOpenDownloadDir,
		"POST /api/local/open-url":                     a.handleOpenURL,
		"POST /api/local/share-app":                    a.handleShareApp,
		"POST /api/local/integrations":                 a.handleIntegrations,
		"POST /api/local/repair-firewall":              a.handleRepairFirewall,
		"GET /api/local/diagnostics":                   a.handleDiagnostics,
		"POST /api/local/first-run":                    a.handleFirstRun,
		"POST /api/local/show":                         a.handleShow,
		"POST /api/local/launch":                       a.handleLaunch,
		"POST /api/local/quit":                         a.handleQuit,
		"POST /api/local/render":                       a.handleRender,
		"POST /api/local/render/{id}/cancel":           a.handleRenderCancel,
		"POST /api/local/render/check":                 a.handleRenderCheck,
		"POST /api/local/render/candidates":            a.handleRenderCandidates,
		"POST /api/local/render/inspect":               a.handleRenderInspect,
		"POST /api/local/render/{id}/reveal":           a.handleRenderReveal,
		"POST /api/local/render/addon":                 a.handleRenderAddon,
	}
}

// ---- middleware ----

// hostCheck rejects requests whose Host is not 127.0.0.1:<port> or localhost:<port>
// (DNS-rebinding defence).
func (a *App) hostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.allowedHost(r.Host) {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) allowedHost(host string) bool {
	port := strconv.Itoa(a.uiPort)
	return strings.EqualFold(host, "127.0.0.1:"+port) || strings.EqualFold(host, "localhost:"+port)
}

// apiGuard adds no-store headers and requires the token (header, or ?token= on GET)
// and, when an Origin header is present, our own origin. It never adds CORS headers.
func (a *App) apiGuard(next http.Handler) http.Handler {
	return a.originGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// originGuard adds the API's no-store headers and rejects a request whose Origin
// header, when present, is not our own origin.
func (a *App) originGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if origin := r.Header.Get("Origin"); origin != "" && !a.allowedOrigin(origin) {
			writeError(w, http.StatusForbidden, "forbidden origin")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) allowedOrigin(origin string) bool {
	port := strconv.Itoa(a.uiPort)
	return strings.EqualFold(origin, "http://127.0.0.1:"+port) || strings.EqualFold(origin, "http://localhost:"+port)
}

// authorized compares the request token with ours in constant time.
func (a *App) authorized(r *http.Request) bool {
	tok := r.Header.Get(tokenHeader)
	if tok == "" && r.Method == http.MethodGet {
		tok = r.URL.Query().Get("token")
	}
	return tok != "" && a.token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(a.token)) == 1
}

// ---- static files ----

// staticTypes pins content types so a misconfigured OS MIME registry (a classic on
// Windows) cannot break the UI.
var staticTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".webmanifest": "application/manifest+json",
	".txt":         "text/plain; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".wasm":        "application/wasm",
}

func contentTypeFor(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := staticTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

// newStaticHandler serves the embedded UI (index.html for directories).
func newStaticHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		f, name, err := openStatic(fsys, r.URL.Path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", contentTypeFor(name))
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasSuffix(name, ".html") {
			h.Set("Content-Security-Policy", uiCSP)
			h.Set("X-Frame-Options", "DENY")
		}
		if rs, ok := f.(io.ReadSeeker); ok {
			http.ServeContent(w, r, name, st.ModTime(), rs)
			return
		}
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, f)
		}
	})
}

// openStatic opens the file for a URL path, using index.html for directories.
func openStatic(fsys fs.FS, urlPath string) (fs.File, string, error) {
	name := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if name == "" {
		name = "index.html"
	}
	f, err := fsys.Open(name)
	if err != nil {
		return nil, "", err
	}
	if st, err := f.Stat(); err == nil && st.IsDir() {
		_ = f.Close()
		name = path.Join(name, "index.html")
		f, err = fsys.Open(name)
		if err != nil {
			return nil, "", err
		}
	}
	return f, name, nil
}

// ---- JSON helpers and errors ----

// apiError is an error with an HTTP status and a message meant for people.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func newError(status int, format string, args ...any) error {
	return &apiError{status: status, msg: fmt.Sprintf(format, args...)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		status, data = http.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeErr(w http.ResponseWriter, err error) {
	if e, ok := errors.AsType[*apiError](err); ok {
		writeError(w, e.status, e.msg)
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

var empty = struct{}{}

// decodeJSON reads a JSON body of at most 4 MiB into v. An empty body is allowed
// when optional (v keeps its zero value).
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, optional bool) error {
	return decodeJSONLimit(w, r, v, optional, maxJSONBody, "The request is too large.")
}

// decodeJSONLimit is decodeJSON for a body of at most limit bytes; a larger body is
// answered 413 with tooLarge.
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, optional bool, limit int64, tooLarge string) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		switch {
		case errors.Is(err, io.EOF):
			if optional {
				return nil
			}
			return newError(http.StatusBadRequest, "The request body is empty.")
		case isMaxBytes(err):
			return newError(http.StatusRequestEntityTooLarge, "%s", tooLarge)
		default:
			return newError(http.StatusBadRequest, "Invalid request: %v", err)
		}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return newError(http.StatusBadRequest, "Invalid request: unexpected data after the JSON body.")
	}
	return nil
}

func isMaxBytes(err error) bool {
	_, ok := errors.AsType[*http.MaxBytesError](err)
	return ok
}

func isNotImplemented(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not implemented")
}

// sendError maps transfer manager errors from starting a send.
func sendError(err error) error {
	switch {
	case err == nil:
		return nil
	case isAPIError(err):
		return err
	case errors.Is(err, transfer.ErrUnknownPeer):
		return newError(http.StatusNotFound, "That device isn't available right now. Make sure ChimeraLink is open on it and both computers are on the same network.")
	case errors.Is(err, transfer.ErrNothingToSend):
		return newError(http.StatusBadRequest, "There's nothing to send.")
	case isNotImplemented(err):
		return newError(http.StatusNotImplemented, "%s", err.Error())
	default:
		return newError(http.StatusBadRequest, "%s", err.Error())
	}
}

// transferError maps transfer manager errors from controlling a transfer.
func transferError(err error) error {
	switch {
	case err == nil:
		return nil
	case isAPIError(err):
		return err
	case errors.Is(err, transfer.ErrNotFound):
		return newError(http.StatusNotFound, "That transfer doesn't exist any more.")
	case errors.Is(err, transfer.ErrBadState):
		return newError(http.StatusConflict, "That's no longer possible for this transfer.")
	case isNotImplemented(err):
		return newError(http.StatusNotImplemented, "%s", err.Error())
	default:
		return newError(http.StatusInternalServerError, "%s", err.Error())
	}
}

// osError maps an OS integration error; what completes "Couldn't …".
func osError(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case isAPIError(err):
		return err
	case errors.Is(err, platform.ErrUnsupported):
		return newError(http.StatusNotImplemented, "unsupported")
	default:
		return newError(http.StatusInternalServerError, "Couldn't %s: %v", what, err)
	}
}

func isAPIError(err error) bool {
	_, ok := errors.AsType[*apiError](err)
	return ok
}

// parseDeviceID validates a device ID from a request.
func parseDeviceID(s string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(s))
	if !protocol.ValidDeviceID(id) {
		return "", newError(http.StatusBadRequest, "Missing or invalid device ID.")
	}
	return id, nil
}

// requireNetworking fails while Windows first-run setup defers networking.
func (a *App) requireNetworking() error {
	if !a.networking.Load() {
		return newError(http.StatusConflict, "ChimeraLink is still being set up. Finish the setup first.")
	}
	return nil
}

// requireDiscovery fails when discovery is not running.
func (a *App) requireDiscovery() error {
	if err := a.requireNetworking(); err != nil {
		return err
	}
	if !a.discStarted.Load() {
		return newError(http.StatusServiceUnavailable, "Device discovery isn't running on this computer.")
	}
	return nil
}

// ---- handlers ----

// PingResponse answers GET /api/local/ping.
type PingResponse struct {
	OK      bool   `json:"ok"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

func (a *App) handlePing(w http.ResponseWriter, r *http.Request) {
	if a.closing.Load() {
		writeError(w, http.StatusServiceUnavailable, "ChimeraLink is shutting down")
		return
	}
	writeJSON(w, http.StatusOK, PingResponse{OK: true, PID: os.Getpid(), Version: version.Version})
}

func (a *App) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.State())
}

// SendRequest is the body of POST /api/local/send: exactly one of Paths, Staged,
// Text or Clipboard.
type SendRequest struct {
	PeerID    string   `json:"peer_id"`
	Paths     []string `json:"paths,omitempty"`
	Staged    bool     `json:"staged,omitempty"`
	Text      *string  `json:"text,omitempty"`
	Clipboard bool     `json:"clipboard,omitempty"`
}

// sendResponse answers the send endpoints.
type sendResponse struct {
	TransferID string `json:"transfer_id"`
}

func (a *App) handleSend(w http.ResponseWriter, r *http.Request) {
	var req SendRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	id, err := a.Send(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sendResponse{TransferID: id})
}

// Send starts a transfer described by req and returns its ID.
func (a *App) Send(req SendRequest) (string, error) {
	if err := a.requireNetworking(); err != nil {
		return "", err
	}
	peerID, err := parseDeviceID(req.PeerID)
	if err != nil {
		return "", err
	}
	sources := 0
	for _, set := range []bool{len(req.Paths) > 0, req.Staged, req.Text != nil, req.Clipboard} {
		if set {
			sources++
		}
	}
	if sources != 1 {
		return "", newError(http.StatusBadRequest, "Send exactly one of: paths, staged, text or clipboard.")
	}
	switch {
	case len(req.Paths) > 0:
		paths, err := cleanLocalPaths(req.Paths)
		if err != nil {
			return "", err
		}
		id, err := a.mgr.SendPaths(peerID, paths)
		return id, sendError(err)
	case req.Staged:
		return a.sendStaged(peerID)
	case req.Text != nil:
		id, err := a.mgr.SendText(peerID, *req.Text)
		return id, sendError(err)
	default:
		return a.sendClipboard(peerID)
	}
}

// sendClipboard sends the clipboard text.
func (a *App) sendClipboard(peerID string) (string, error) {
	text, err := a.sys.readClipboard()
	if err != nil {
		return "", osError(err, "read the clipboard")
	}
	if strings.TrimSpace(text) == "" {
		return "", newError(http.StatusBadRequest, "The clipboard doesn't contain any text.")
	}
	id, err := a.mgr.SendText(peerID, text)
	return id, sendError(err)
}

// browserManifestTooLarge answers a browser send whose file list is larger than
// protocol.MaxOfferBytes (the UI checks the size before posting, so this is rare).
const browserManifestTooLarge = "This folder has too many files to send from the window. " +
	"Send it with “Send with ChimeraLink” in your file manager, or in a terminal with: chimeralink send --to DEVICE FOLDER"

// handleSendBrowser takes the manifest of a browser upload. It may be as large as an
// offer (protocol.MaxOfferBytes: up to protocol.MaxFiles entries), unlike the other
// endpoints' 4 MiB.
func (a *App) handleSendBrowser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PeerID string               `json:"peer_id"`
		Files  []protocol.FileEntry `json:"files"`
	}
	if err := decodeJSONLimit(w, r, &req, false, protocol.MaxOfferBytes, browserManifestTooLarge); err != nil {
		writeErr(w, err)
		return
	}
	id, err := a.sendBrowser(req.PeerID, req.Files)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sendResponse{TransferID: id})
}

func (a *App) sendBrowser(peer string, files []protocol.FileEntry) (string, error) {
	if err := a.requireNetworking(); err != nil {
		return "", err
	}
	peerID, err := parseDeviceID(peer)
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", newError(http.StatusBadRequest, "There's nothing to send.")
	}
	if len(files) > protocol.MaxFiles {
		return "", newError(http.StatusBadRequest, "Too many files (at most %d).", protocol.MaxFiles)
	}
	id, err := a.mgr.SendBrowser(peerID, files)
	return id, sendError(err)
}

// handleSupplyFile streams the bytes of one manifest entry of a browser transfer.
// The body is not size-limited here: the engine consumes exactly the entry's size.
func (a *App) handleSupplyFile(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(r.PathValue("id"))
	if !protocol.ValidID(id) {
		writeError(w, http.StatusNotFound, "That transfer doesn't exist.")
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 || index >= protocol.MaxFiles {
		writeError(w, http.StatusBadRequest, "Invalid file index.")
		return
	}
	if err := a.mgr.SupplyBrowserFile(r.Context(), id, index, r.Body); err != nil {
		if errors.Is(err, transfer.ErrNotFound) {
			writeError(w, http.StatusNotFound, "That transfer doesn't exist any more.")
			return
		}
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (a *App) handleAccept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Trust bool `json:"trust"`
	}
	if err := decodeJSON(w, r, &req, true); err != nil {
		writeErr(w, err)
		return
	}
	a.transferAction(func(id string) error { return a.mgr.Accept(id, req.Trust) })(w, r)
}

// transferAction runs fn for the {id} of the request.
func (a *App) transferAction(fn func(id string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.ToLower(r.PathValue("id"))
		if !protocol.ValidID(id) {
			writeError(w, http.StatusNotFound, "That transfer doesn't exist.")
			return
		}
		if err := fn(id); err != nil {
			writeErr(w, transferError(err))
			return
		}
		writeJSON(w, http.StatusOK, empty)
	}
}

// savedPath returns the first saved item of a finished incoming transfer.
func (a *App) savedPath(id string) (string, error) {
	s, ok := a.mgr.Get(id)
	if !ok {
		return "", transfer.ErrNotFound
	}
	if s.Direction != transfer.Incoming || s.State != transfer.StateDone || len(s.SavedPaths) == 0 {
		return "", newError(http.StatusConflict, "Nothing was saved for this transfer.")
	}
	p := s.SavedPaths[0]
	if _, err := os.Stat(p); err != nil {
		return "", newError(http.StatusNotFound, "%s was moved or deleted.", p)
	}
	return p, nil
}

func (a *App) revealTransfer(id string) error {
	p, err := a.savedPath(id)
	if err != nil {
		return err
	}
	return osError(a.sys.reveal(p), "show the item")
}

func (a *App) openTransfer(id string) error {
	p, err := a.savedPath(id)
	if err != nil {
		return err
	}
	return osError(a.sys.openPath(p), "open the item")
}

func (a *App) copyTransfer(id string) error {
	s, ok := a.mgr.Get(id)
	if !ok {
		return transfer.ErrNotFound
	}
	if s.Kind != protocol.KindText {
		return newError(http.StatusConflict, "Only text can be copied.")
	}
	return osError(a.sys.copyToClipboard(s.Text), "copy the text")
}

func (a *App) handleClearTransfers(w http.ResponseWriter, r *http.Request) {
	a.mgr.ClearFinished()
	// Queued behind earlier transfer events so the UI never re-adds a cleared one.
	a.events.push(queuedEvent{cleared: true})
	writeJSON(w, http.StatusOK, empty)
}

// SettingsPatch is the body of PATCH /api/local/settings: nil (absent) fields are
// unchanged.
type SettingsPatch struct {
	DeviceName          *string               `json:"device_name,omitempty"`
	DownloadDir         *string               `json:"download_dir,omitempty"`
	ReceiveMode         *protocol.ReceiveMode `json:"receive_mode,omitempty"`
	AutoAcceptTrusted   *bool                 `json:"auto_accept_trusted,omitempty"`
	CopyTextToClipboard *bool                 `json:"copy_text_to_clipboard,omitempty"`
	OpenWindowOnRequest *bool                 `json:"open_window_on_request,omitempty"`
	Notifications       *bool                 `json:"notifications,omitempty"`
	LaunchAtLogin       *bool                 `json:"launch_at_login,omitempty"`
	RenderEnabled       *bool                 `json:"render_enabled,omitempty"`
	BlenderPath         *string               `json:"blender_path,omitempty"`
}

func (p SettingsPatch) apply(s *config.Settings) {
	setIf(&s.DeviceName, p.DeviceName)
	setIf(&s.DownloadDir, p.DownloadDir)
	setIf(&s.ReceiveMode, p.ReceiveMode)
	setIf(&s.AutoAcceptTrusted, p.AutoAcceptTrusted)
	setIf(&s.CopyTextToClipboard, p.CopyTextToClipboard)
	setIf(&s.OpenWindowOnRequest, p.OpenWindowOnRequest)
	setIf(&s.Notifications, p.Notifications)
	setIf(&s.LaunchAtLogin, p.LaunchAtLogin)
	setIf(&s.RenderEnabled, p.RenderEnabled)
	setIf(&s.BlenderPath, p.BlenderPath)
}

func setIf[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func (a *App) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	var p SettingsPatch
	if err := decodeJSON(w, r, &p, false); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.applySettingsPatch(p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, newSettingsView(s))
}

// applySettingsPatch validates p, performs the OS side effects (download folder
// creation, login item) and saves. Name/receive-mode side effects (announce, SSE,
// tray, shell) run from onSettingsChanged. The login item is compared with the OS,
// not with the stored flag: `chimeralink install` may have added it.
func (a *App) applySettingsPatch(p SettingsPatch) (config.Settings, error) {
	a.firstRunMu.Lock() // also serialises login-item changes with first-run setup
	defer a.firstRunMu.Unlock()

	cur := a.store.Get()
	check := cur.Clone()
	p.apply(&check)
	if err := check.Validate(); err != nil {
		return cur, newError(http.StatusBadRequest, "%s", capitalize(err.Error()))
	}
	if p.DeviceName != nil {
		if err := checkOwnName(check.DeviceName); err != nil {
			return cur, err
		}
	}
	if p.DownloadDir != nil && check.DownloadDir != cur.DownloadDir {
		if err := ensureWritableDir(check.DownloadDir); err != nil {
			return cur, newError(http.StatusBadRequest, "%s", err.Error())
		}
	}
	if p.BlenderPath != nil && check.BlenderPath != cur.BlenderPath {
		if err := a.checkBlenderPath(check.BlenderPath); err != nil {
			return cur, err
		}
	}
	if p.LaunchAtLogin != nil && !a.shellOwnsLoginItem() && *p.LaunchAtLogin != a.sys.launchAtLogin() {
		if err := a.sys.setLaunchAtLogin(*p.LaunchAtLogin); err != nil {
			if errors.Is(err, platform.ErrUnsupported) {
				return cur, newError(http.StatusNotImplemented, "Opening ChimeraLink at login isn't supported on this computer.")
			}
			return cur, newError(http.StatusInternalServerError, "Couldn't change the login item: %v", err)
		}
	}
	s, err := a.store.Update(p.apply)
	if err != nil {
		return cur, newError(http.StatusInternalServerError, "Couldn't save the settings: %v", err)
	}
	return s, nil
}

// idLikeNameMessage refuses a name for this device that looks like a device ID.
const idLikeNameMessage = "Pick a name that doesn't look like a device ID."

// checkOwnName refuses a new name for this device that looks like a device ID or a
// short ID (config.LooksLikeDeviceID): devices are also picked by ID ("chimeralink send
// --to 6178-89A9"), so such a name could be taken for another device's ID. Other
// devices show announced names like that as "Device <name>".
func checkOwnName(name string) error {
	if clean, err := config.CleanDeviceName(name); err == nil && config.LooksLikeDeviceID(clean) {
		return newError(http.StatusBadRequest, "%s", idLikeNameMessage)
	}
	return nil
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (a *App) handleTrust(w http.ResponseWriter, r *http.Request) {
	id, err := parseDeviceID(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Trusted *bool `json:"trusted"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	if req.Trusted == nil {
		writeError(w, http.StatusBadRequest, `Missing "trusted".`)
		return
	}
	if err := a.SetTrusted(id, *req.Trusted); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// SetTrusted trusts or untrusts a device. Trusting needs the device online (its
// current name and platform are recorded) or already trusted.
func (a *App) SetTrusted(id string, trusted bool) error {
	id = strings.ToLower(id)
	if !trusted {
		return storeError(a.store.Untrust(id))
	}
	if a.discStarted.Load() {
		if p, ok := a.disc.Lookup(id); ok {
			return storeError(a.store.Trust(config.TrustedDevice{ID: id, Name: p.Info.Name, Platform: p.Info.Platform}))
		}
	}
	if a.store.IsTrusted(id) {
		return nil
	}
	return newError(http.StatusNotFound, "That device isn't online right now. You can trust it once it appears nearby.")
}

func storeError(err error) error {
	if err == nil {
		return nil
	}
	return newError(http.StatusInternalServerError, "Couldn't save the settings: %v", err)
}

func (a *App) handleAddDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	pv, err := a.AddDevice(r.Context(), req.Address)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

// AddDevice remembers a manual address (also in the settings) and probes it. It
// returns 502 when no ChimeraLink device answers; the address is kept so the device can
// come online later.
func (a *App) AddDevice(ctx context.Context, address string) (PeerView, error) {
	if err := a.requireDiscovery(); err != nil {
		return PeerView{}, err
	}
	norm, err := config.NormalizeManualPeer(address)
	if err != nil {
		return PeerView{}, newError(http.StatusBadRequest, "%s", capitalize(err.Error()))
	}
	ctx, cancel := context.WithTimeout(ctx, addDeviceTimeout)
	defer cancel()
	p, probeErr := a.disc.AddManual(ctx, norm)
	if !a.ephemeral { // a CLI core's "send --to ip" is not remembered
		if err := a.store.AddManual(norm); err != nil {
			a.logf("saving manual address %s: %v", norm, err)
		}
	}
	if probeErr != nil {
		return PeerView{}, newError(http.StatusBadGateway, "No ChimeraLink device answered at %s: %s", norm, probeReason(probeErr))
	}
	if p.Info.ID == a.selfID {
		return PeerView{}, newError(http.StatusBadRequest, "%s is this computer.", norm)
	}
	return a.peerView(p), nil
}

// probeReason explains a failed probe.
func probeReason(err error) string {
	switch {
	case errors.Is(err, peer.ErrIdentityMismatch):
		return "the device's identity didn't match."
	case errors.Is(err, peer.ErrUnreachable), errors.Is(err, peer.ErrConnectionLost), errors.Is(err, context.DeadlineExceeded):
		return "no answer. Check that ChimeraLink is open on that computer and that its firewall allows it."
	default:
		return err.Error()
	}
}

func (a *App) handleRemoveManual(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	addr := strings.TrimSpace(req.Address)
	if addr == "" {
		writeError(w, http.StatusBadRequest, "Missing address.")
		return
	}
	if norm, err := config.NormalizeManualPeer(addr); err == nil {
		addr = norm
	}
	if a.discStarted.Load() {
		a.disc.RemoveManual(addr)
	}
	if err := a.store.RemoveManual(addr); err != nil {
		writeErr(w, storeError(err))
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (a *App) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if err := a.Refresh(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// Refresh announces this device now and starts a subnet scan.
func (a *App) Refresh() error {
	if err := a.requireDiscovery(); err != nil {
		return err
	}
	a.disc.Refresh()
	return nil
}

// Cancel cancels a transfer.
func (a *App) Cancel(id string) error {
	return transferError(a.mgr.Cancel(strings.ToLower(id)))
}

func (a *App) handleStage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.Stage(req.Paths)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *App) handleUnstage(w http.ResponseWriter, r *http.Request) {
	a.Unstage()
	writeJSON(w, http.StatusOK, empty)
}

// pickResponse answers POST /api/local/pick.
type pickResponse struct {
	Paths      []string `json:"paths"`
	TransferID string   `json:"transfer_id,omitempty"`
}

func (a *App) handlePick(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode   string `json:"mode"`
		PeerID string `json:"peer_id"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	if a.mode != ModeBrowser {
		writeError(w, http.StatusNotImplemented, "unsupported") // the macOS shell UI uses its bridge
		return
	}
	var pick func() ([]string, error)
	pathsOnly := false // the render view's pickers only want a path
	switch req.Mode {
	case "files":
		pick = a.sys.pickFiles
	case "folder":
		pick = a.sys.pickFolders
	case "render-file":
		pick, pathsOnly = a.sys.pickFiles, true
	case "render-folder":
		pick, pathsOnly = a.sys.pickFolders, true
	default:
		writeError(w, http.StatusBadRequest, `"mode" must be "files", "folder", "render-file" or "render-folder".`)
		return
	}
	peerID := ""
	if req.PeerID != "" {
		id, err := parseDeviceID(req.PeerID)
		if err != nil {
			writeErr(w, err)
			return
		}
		peerID = id
	}
	paths, err := a.runPicker(pick)
	if err != nil {
		writeErr(w, err)
		return
	}
	resp := pickResponse{Paths: paths}
	switch {
	case pathsOnly:
		if len(paths) > 1 {
			resp.Paths = paths[:1]
		}
	case len(paths) == 0:
	case peerID != "":
		id, err := a.Send(SendRequest{PeerID: peerID, Paths: paths})
		if err != nil {
			writeErr(w, err)
			return
		}
		resp.TransferID = id
	default:
		if _, err := a.Stage(paths); err != nil {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// runPicker shows one native picker at a time. ErrUnsupported becomes 501
// {"error":"unsupported"}; a cancelled picker returns an empty list.
func (a *App) runPicker(pick func() ([]string, error)) ([]string, error) {
	if !a.pickMu.TryLock() {
		return nil, newError(http.StatusConflict, "A file picker is already open.")
	}
	defer a.pickMu.Unlock()
	paths, err := pick()
	if err != nil {
		return nil, osError(err, "show the file picker")
	}
	if paths == nil {
		paths = []string{}
	}
	return paths, nil
}

func (a *App) handlePickDownloadDir(w http.ResponseWriter, r *http.Request) {
	if a.mode != ModeBrowser {
		writeError(w, http.StatusNotImplemented, "unsupported")
		return
	}
	if !a.pickMu.TryLock() {
		writeError(w, http.StatusConflict, "A file picker is already open.")
		return
	}
	dir, err := a.sys.pickDirectory("Choose where ChimeraLink saves received files")
	a.pickMu.Unlock()
	if err != nil {
		writeErr(w, osError(err, "show the folder picker"))
		return
	}
	if dir != "" {
		if _, err := a.applySettingsPatch(SettingsPatch{DownloadDir: &dir}); err != nil {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": dir})
}

func (a *App) handleOpenDownloadDir(w http.ResponseWriter, r *http.Request) {
	if err := a.openDownloadDir(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// openDownloadDir creates (if needed) and opens the download folder.
func (a *App) openDownloadDir() error {
	dir := a.store.DownloadDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return newError(http.StatusInternalServerError, "Can't create %s: %v", dir, err)
	}
	return osError(a.sys.openPath(dir), "open the download folder")
}

func (a *App) openDownloadDirLogged() {
	if err := a.openDownloadDir(); err != nil {
		a.logf("opening the download folder: %v", err)
	}
}

// pickAndStageFromTray handles the tray's "Send Files…".
func (a *App) pickAndStageFromTray() {
	paths, err := a.runPicker(a.sys.pickFiles)
	if err != nil {
		a.logf("tray file picker: %v", err)
	} else if len(paths) > 0 {
		if _, err := a.Stage(paths); err != nil {
			a.logf("staging picked files: %v", err)
		}
	}
	if err != nil || len(paths) > 0 {
		a.show()
	}
}

// setReceiveMode handles the tray's "Receive From" menu.
func (a *App) setReceiveMode(m protocol.ReceiveMode) {
	if _, err := a.store.Update(func(s *config.Settings) { s.ReceiveMode = m }); err != nil {
		a.logf("changing the receive mode: %v", err)
	}
}

func (a *App) handleOpenURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	u, err := checkExternalURL(req.URL)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := osError(a.sys.openURL(u), "open the link"); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// checkExternalURL accepts absolute http(s) URLs only.
func checkExternalURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxURLLength || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", newError(http.StatusBadRequest, "That isn't a valid link.")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", newError(http.StatusBadRequest, "That isn't a valid link.")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return "", newError(http.StatusBadRequest, "Only http and https links can be opened.")
	}
	return u.String(), nil
}

func (a *App) handleShareApp(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, `Missing "enabled".`)
		return
	}
	if !*req.Enabled {
		writeJSON(w, http.StatusOK, a.share.disable(true))
		return
	}
	info, err := a.share.enable()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// integrationsResponse answers POST /api/local/integrations.
type integrationsResponse struct {
	Installed []string `json:"installed"`
	Notes     []string `json:"notes"`
}

func (a *App) handleIntegrations(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	resp := integrationsResponse{Installed: []string{}, Notes: []string{}}
	switch req.Action {
	case "install":
		res, err := a.sys.installIntegrations()
		if err != nil {
			writeErr(w, osError(err, "add the right-click menu"))
			return
		}
		resp.Installed = append(resp.Installed, res.Installed...)
		resp.Notes = append(resp.Notes, res.Notes...)
	case "remove":
		if err := a.sys.removeIntegrations(); err != nil {
			writeErr(w, osError(err, "remove the right-click menu"))
			return
		}
		resp.Notes = append(resp.Notes, "Removed the right-click menu integration.")
	default:
		writeError(w, http.StatusBadRequest, `"action" must be "install" or "remove".`)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleRepairFirewall(w http.ResponseWriter, r *http.Request) {
	if err := a.sys.repairFirewall(); err != nil {
		writeErr(w, osError(err, "repair the firewall rules"))
		return
	}
	a.refreshWarningsAsync()
	writeJSON(w, http.StatusOK, empty)
}

// Diagnostics answers GET /api/local/diagnostics.
type Diagnostics struct {
	ConfigDir  string                    `json:"config_dir"`
	LogFile    string                    `json:"log_file"`
	PeerPort   int                       `json:"peer_port"`
	UIPort     int                       `json:"ui_port"`
	UDPPort    int                       `json:"udp_port"`
	Interfaces []discovery.InterfaceAddr `json:"interfaces"`
	Discovery  discovery.Stats           `json:"discovery"`
	Warnings   []string                  `json:"warnings"`
	Version    string                    `json:"version"`
	OS         protocol.Platform         `json:"os"`
}

func (a *App) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	a.refreshWarnings()
	d := Diagnostics{
		ConfigDir:  a.dir,
		LogFile:    a.log.path(),
		PeerPort:   a.PeerPort(),
		UIPort:     a.uiPort,
		Interfaces: a.localAddrs(),
		Warnings:   a.env().Warnings,
		Version:    version.Version,
		OS:         a.osName,
	}
	if a.discStarted.Load() {
		d.Discovery = a.disc.Stats()
		d.UDPPort = d.Discovery.UDPPort
	}
	if d.Interfaces == nil {
		d.Interfaces = []discovery.InterfaceAddr{}
	}
	if d.Discovery.Interfaces == nil {
		d.Discovery.Interfaces = []string{}
	}
	writeJSON(w, http.StatusOK, d)
}

func (a *App) handleShow(w http.ResponseWriter, r *http.Request) {
	a.show()
	writeJSON(w, http.StatusOK, empty)
}

// handleQuit serves POST /api/local/quit (the window's Quit, `chimeralink quit`): a quit on
// request, which also stops systemd's chimeralink.socket when the core serves its socket
// (quitOnRequest).
func (a *App) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, empty)
	a.logf("quit requested")
	if a.shell != nil {
		a.shell.send(shellSimple{Type: "quit"})
	}
	a.quitOnRequest()
}
