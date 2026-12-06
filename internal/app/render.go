package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"chimeralink/blender"
	"chimeralink/internal/peer"
	"chimeralink/internal/protocol"
	"chimeralink/internal/render"
	"chimeralink/internal/transfer"
	"chimeralink/internal/version"
)

// RenderRequest is the body of POST /api/local/render (docs/SPEC.md §9.6).
type RenderRequest struct {
	PeerIDs []string `json:"peer_ids,omitempty"` // the helpers
	PeerID  string   `json:"peer_id,omitempty"`  // one helper (also allowed with peer_ids)
	Here    bool     `json:"here,omitempty"`     // this computer renders too
	Path    string   `json:"path"`
	Frames  string   `json:"frames,omitempty"` // "1-240x2,300"; "" means the scene's
	Format  string   `json:"format,omitempty"` // png | jpeg | exr | tiff; "" keeps the scene's
	OutDir  string   `json:"out_dir,omitempty"`
	NoPack  bool     `json:"no_pack,omitempty"`
}

// renderResponse answers POST /api/local/render.
type renderResponse struct {
	JobID string `json:"job_id"`
}

// BlenderView is a Blender installation in a RenderCheck.
type BlenderView struct {
	Version string `json:"version"`
	Path    string `json:"path,omitempty"` // this computer's installs only
}

// RenderCheck answers POST /api/local/render/check: what a computer renders with and
// whether it renders for this one.
type RenderCheck struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Platform protocol.Platform `json:"platform"`
	Self     bool              `json:"self"`
	Enabled  bool              `json:"enabled"`
	Reason   string            `json:"reason,omitempty"`
	Blenders []BlenderView     `json:"blenders"`
	Devices  []string          `json:"devices"`
	Busy     bool              `json:"busy"`
}

// renderCheckRequest is the body of POST /api/local/render/check.
type renderCheckRequest struct {
	PeerID string `json:"peer_id,omitempty"`
}

// renderPathRequest is the body of POST /api/local/render/inspect.
type renderPathRequest struct {
	Path string `json:"path"`
}

func (a *App) handleRender(w http.ResponseWriter, r *http.Request) {
	var req RenderRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	id, err := a.Render(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, renderResponse{JobID: id})
}

func (a *App) handleRenderCancel(w http.ResponseWriter, r *http.Request) {
	if err := a.RenderCancel(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (a *App) handleRenderReveal(w http.ResponseWriter, r *http.Request) {
	if a.renders == nil {
		writeErr(w, errRenderUnavailable)
		return
	}
	v, ok := a.renders.Get(r.PathValue("id"))
	switch {
	case !ok:
		writeError(w, http.StatusNotFound, "That render doesn't exist any more.")
	case v.OutDir == "":
		writeError(w, http.StatusConflict, "No frames have arrived yet.")
	default:
		if err := osError(a.sys.reveal(v.OutDir), "show the folder"); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, empty)
	}
}

// addonResponse answers POST /api/local/render/addon.
type addonResponse struct {
	Path string `json:"path"`
}

// handleRenderAddon saves the Blender add-on (blender.ZipName) in the download folder,
// replacing an earlier copy, and shows it in the file manager (docs/SPEC.md §9.10).
func (a *App) handleRenderAddon(w http.ResponseWriter, r *http.Request) {
	if err := decodeJSON(w, r, &struct{}{}, true); err != nil {
		writeErr(w, err)
		return
	}
	path, err := saveAddon(a.store.DownloadDir())
	if err != nil {
		writeErr(w, osError(err, "save the Blender add-on"))
		return
	}
	if err := a.sys.reveal(path); err != nil {
		a.logf("render: showing %s: %v", path, err) // the answer names the file anyway
	}
	writeJSON(w, http.StatusOK, addonResponse{Path: path})
}

// saveAddon writes the add-on's zip into dir and returns its path; the file appears
// complete or not at all.
func saveAddon(dir string) (string, error) {
	data, err := blender.Zip()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, blender.ZipName)
	tmp, err := os.CreateTemp(dir, ".chimeralink-blender-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return path, os.Rename(tmp.Name(), path)
}

func (a *App) handleRenderCheck(w http.ResponseWriter, r *http.Request) {
	var req renderCheckRequest
	if err := decodeJSON(w, r, &req, true); err != nil {
		writeErr(w, err)
		return
	}
	check, err := a.RenderCheck(r.Context(), req.PeerID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, check)
}

func (a *App) handleRenderCandidates(w http.ResponseWriter, r *http.Request) {
	list, err := a.RenderCandidates(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (a *App) handleRenderInspect(w http.ResponseWriter, r *http.Request) {
	var req renderPathRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeErr(w, err)
		return
	}
	scene, err := a.RenderInspect(r.Context(), req.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, scene)
}

// Render starts rendering a .blend file on other computers (and this one) and returns
// the job's ID.
func (a *App) Render(req RenderRequest) (string, error) {
	if a.renders == nil {
		return "", errRenderUnavailable
	}
	if err := a.requireNetworking(); err != nil {
		return "", err
	}
	var peers []string
	for _, p := range append(slices.Clone(req.PeerIDs), req.PeerID) {
		if strings.TrimSpace(p) == "" {
			continue
		}
		id, err := parseDeviceID(p)
		if err != nil {
			return "", err
		}
		peers = append(peers, id)
	}
	path := strings.TrimSpace(req.Path)
	if path == "" || !filepath.IsAbs(path) {
		return "", newError(http.StatusBadRequest, "Give the .blend file's full path.")
	}
	var frames []protocol.FrameRange
	if strings.TrimSpace(req.Frames) != "" {
		var err error
		if frames, err = protocol.ParseFrames(req.Frames); err != nil {
			return "", newError(http.StatusBadRequest, "%s.", capitalize(err.Error()))
		}
	}
	format, err := protocol.RenderFormat(req.Format)
	if err != nil {
		return "", newError(http.StatusBadRequest, "%s.", capitalize(err.Error()))
	}
	out := strings.TrimSpace(req.OutDir)
	if out != "" && !filepath.IsAbs(out) {
		return "", newError(http.StatusBadRequest, "Give the output folder's full path.")
	}
	id, err := a.renders.Start(render.Request{
		PeerIDs: peers, Here: req.Here, Path: filepath.Clean(path), Frames: frames, Format: format,
		OutDir: cleanOptional(out), NoPack: req.NoPack,
	})
	return id, renderError(err)
}

// RenderCancel stops a render job this computer started.
func (a *App) RenderCancel(id string) error {
	if a.renders == nil {
		return errRenderUnavailable
	}
	return renderError(a.renders.Cancel(id))
}

// errRenderUnavailable answers render requests to a core without the render parts.
var errRenderUnavailable = newError(http.StatusServiceUnavailable, "Rendering isn't available in this ChimeraLink.")

// renderError maps the render package's errors to local API errors.
func renderError(err error) error {
	if err == nil {
		return nil
	}
	if ie, ok := errors.AsType[*render.InputError](err); ok {
		return newError(http.StatusBadRequest, "%s", ie.Msg)
	}
	return newError(http.StatusInternalServerError, "%s", capitalize(err.Error()))
}

func cleanOptional(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// RenderInspect reads the active scene of a .blend file with this computer's Blender.
func (a *App) RenderInspect(ctx context.Context, path string) (render.Scene, error) {
	if a.renders == nil {
		return render.Scene{}, errRenderUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	scene, err := a.renders.Inspect(ctx, strings.TrimSpace(path))
	switch {
	case err == nil:
		return scene, nil
	case errors.Is(err, render.ErrNoBlender):
		return scene, newError(http.StatusConflict, "Blender isn't installed on this computer.")
	case errors.Is(err, render.ErrInspect):
		return scene, newError(http.StatusUnprocessableEntity, "%s", err.Error())
	}
	if _, ok := errors.AsType[*render.InputError](err); ok {
		return scene, renderError(err)
	}
	return scene, newError(http.StatusInternalServerError, "%s", capitalize(err.Error()))
}

// RenderCheck reports what this computer (peerID "") or another device renders with.
func (a *App) RenderCheck(ctx context.Context, peerID string) (RenderCheck, error) {
	if a.finder == nil || a.client == nil {
		return RenderCheck{}, errRenderUnavailable
	}
	if strings.TrimSpace(peerID) == "" {
		return a.selfRenderCheck(ctx), nil
	}
	if err := a.requireNetworking(); err != nil {
		return RenderCheck{}, err
	}
	id, err := parseDeviceID(peerID)
	if err != nil {
		return RenderCheck{}, err
	}
	info, addrs, ok := a.lookupPeer(id)
	if !ok {
		return RenderCheck{}, newError(http.StatusNotFound, "That device isn't online.")
	}
	return a.peerRenderCheck(ctx, info, addrs)
}

// peerRenderCheck asks another device what it renders with.
func (a *App) peerRenderCheck(ctx context.Context, info protocol.DeviceInfo, addrs []string) (RenderCheck, error) {
	name := displayName(transfer.PeerRef{ID: info.ID, Name: info.Name})
	check := RenderCheck{ID: info.ID, Name: name, Platform: info.Platform, Blenders: []BlenderView{}, Devices: []string{}}
	if !a.store.IsTrusted(info.ID) {
		check.Reason = fmt.Sprintf("%s isn't a trusted device. Rendering uses only trusted devices: run chimeralink trust %q here, and trust this computer there.", name, info.Name)
		return check, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var lastErr error
	for _, addr := range addrs {
		ri, err := a.client.RenderInfo(ctx, addr, info.ID)
		if errors.Is(err, peer.ErrRenderUnsupported) {
			check.Reason = name + " has an older ChimeraLink that can't render. Update it there."
			return check, nil
		}
		if err != nil {
			lastErr = err
			if errors.Is(err, peer.ErrUnreachable) {
				continue
			}
			break
		}
		check.Enabled, check.Busy = ri.Enabled, ri.Busy
		check.Reason = SafeText(ri.Reason, 300)
		for _, v := range ri.Blenders {
			if len(check.Blenders) < 16 {
				check.Blenders = append(check.Blenders, BlenderView{Version: SafeText(v, 40)})
			}
		}
		for _, d := range ri.Devices {
			if len(check.Devices) < 16 {
				check.Devices = append(check.Devices, SafeText(d, 160))
			}
		}
		return check, nil
	}
	if ctx.Err() != nil && lastErr == nil {
		lastErr = ctx.Err()
	}
	a.logf("render check of %s: %v", name, lastErr)
	return RenderCheck{}, newError(http.StatusBadGateway, "Couldn't reach %s.", name)
}

// selfRenderCheck describes this computer: whether it renders for other devices.
func (a *App) selfRenderCheck(ctx context.Context) RenderCheck {
	check := RenderCheck{ID: a.selfID, Name: a.store.DeviceName(), Platform: a.osName, Self: true,
		Enabled: a.store.RenderEnabled(), Blenders: []BlenderView{}, Devices: []string{}}
	if a.helper != nil {
		check.Busy = a.helper.Active()
	}
	if !check.Enabled {
		check.Reason = "Rendering for other devices is off. Turn it on with: chimeralink config set render_enabled on"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	installs, err := a.finder.Installs(ctx)
	if err != nil {
		if errors.Is(err, render.ErrNoBlender) {
			check.Reason = "Blender isn't installed on this computer."
		} else {
			check.Reason = capitalize(err.Error()) + "."
		}
		check.Enabled = false
		return check
	}
	for _, in := range installs {
		check.Blenders = append(check.Blenders, BlenderView{Version: in.Version.String(), Path: in.Path})
	}
	if devices, err := a.finder.Devices(ctx, installs[0]); err == nil {
		check.Devices = append(check.Devices, devices...)
	}
	return check
}

// candidateTimeout bounds the check of one device in RenderCandidates.
const candidateTimeout = 20 * time.Second

// RenderCandidates lists the computers a render can use (docs/SPEC.md §9.6): this one
// first (enabled when it has Blender: a render of its own), then every trusted online
// device.
func (a *App) RenderCandidates(ctx context.Context) ([]RenderCheck, error) {
	if a.finder == nil || a.client == nil {
		return nil, errRenderUnavailable
	}
	self := a.selfRenderCheck(ctx)
	self.Enabled, self.Reason = len(self.Blenders) > 0, ""
	if !self.Enabled {
		self.Reason = "Blender isn't installed on this computer."
	} else if a.helper == nil {
		self.Enabled, self.Reason = false, "Start the ChimeraLink app to render on this computer."
	}
	out := []RenderCheck{self}
	var peers []discoveredPeer
	if a.discStarted.Load() {
		for _, p := range a.disc.Peers() {
			if a.store.IsTrusted(p.Info.ID) && len(p.Addrs) > 0 {
				peers = append(peers, discoveredPeer{info: p.Info, addrs: slices.Clone(p.Addrs)})
			}
		}
	}
	slices.SortFunc(peers, func(x, y discoveredPeer) int {
		return strings.Compare(strings.ToLower(x.info.Name), strings.ToLower(y.info.Name))
	})
	checks := make([]RenderCheck, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Go(func() {
			cctx, cancel := context.WithTimeout(ctx, candidateTimeout)
			defer cancel()
			c, err := a.peerRenderCheck(cctx, p.info, p.addrs)
			if err != nil {
				name := displayName(transfer.PeerRef{ID: p.info.ID, Name: p.info.Name})
				c = RenderCheck{ID: p.info.ID, Name: name, Platform: p.info.Platform, Blenders: []BlenderView{}, Devices: []string{},
					Reason: "Couldn't reach " + name + "."}
			}
			checks[i] = c
		})
	}
	wg.Wait()
	return append(out, checks...), nil
}

// discoveredPeer is an online device and its addresses.
type discoveredPeer struct {
	info  protocol.DeviceInfo
	addrs []string
}

// refreshBlender looks Blender up again for Env.Blender.
func (a *App) refreshBlender() {
	if a.finder == nil {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
	defer cancel()
	installs, err := a.finder.Installs(ctx)
	if ctx.Err() != nil {
		return
	}
	has := err == nil && len(installs) > 0
	a.mu.Lock()
	changed := a.hasBlender != has
	a.hasBlender = has
	a.mu.Unlock()
	if changed {
		a.markDirty(dirtyEnv)
	}
}

// checkBlenderPath refuses a blender_path that isn't a Blender program.
func (a *App) checkBlenderPath(p string) error {
	if p == "" {
		return nil
	}
	finder := a.finder
	if finder == nil {
		finder = render.NewFinder(nil)
	}
	base := a.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, 30*time.Second)
	defer cancel()
	if _, err := finder.Check(ctx, p); err != nil {
		return newError(http.StatusBadRequest, "That isn't a Blender program: %v.", err)
	}
	return nil
}

// onRenderChange publishes a job this computer started (render.RequestsOptions.OnChange).
func (a *App) onRenderChange(v render.JobView) {
	a.hub.publish("render", v)
	a.updateCounters()
}

// onHelperEvent tells the user that another device renders here.
func (a *App) onHelperEvent(ev render.HelperEvent) {
	a.updateCounters()
	if !ev.Started || a.closing.Load() || ev.Requester == a.selfID {
		return // this computer's own renders need no notification
	}
	who := a.deviceName(ev.Requester)
	file := SafeText(ev.File, 100)
	a.notify(notification{
		Title:    version.AppName,
		Body:     fmt.Sprintf("%s is rendering %s on this computer", who, file),
		URL:      "chimeralink://open",
		Category: "render",
	})
	a.printf("\n%s is rendering %s on this computer\n", who, file)
}

// deviceName names a device for messages: its online name, else its trusted name,
// else its short ID.
func (a *App) deviceName(id string) string {
	if id == a.selfID {
		return a.store.DeviceName()
	}
	if info, _, ok := a.lookupPeer(id); ok && info.Name != "" {
		return displayName(transfer.PeerRef{ID: info.ID, Name: info.Name})
	}
	s := a.store.Get()
	if i := s.TrustedIndex(id); i >= 0 {
		return SafeText(s.TrustedDevices[i].Name, 64)
	}
	if len(id) >= 8 {
		return strings.ToUpper(id[:4] + "-" + id[4:8])
	}
	return "A device"
}

// renderActive reports whether a render job runs here or for this computer.
func (a *App) renderActive() bool {
	return a.helper != nil && a.helper.Active() || a.renders != nil && a.renders.Active()
}

// renderList returns the render jobs this computer started.
func (a *App) renderList() []render.JobView {
	if a.renders == nil {
		return []render.JobView{}
	}
	return a.renders.List()
}
