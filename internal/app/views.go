package app

import (
	"slices"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/discovery"
	"chimeralink/internal/identity"
	"chimeralink/internal/protocol"
	"chimeralink/internal/render"
	"chimeralink/internal/transfer"
)

// SelfView describes this device (SPEC §4.1). Fingerprint is protocol.Fingerprint of
// its ID, which other devices show for it, to compare out of band.
type SelfView struct {
	ID          string               `json:"id"`
	ShortID     string               `json:"short_id"`
	Fingerprint string               `json:"fingerprint"`
	Name        string               `json:"name"`
	Platform    protocol.Platform    `json:"platform"`
	Kind        string               `json:"kind"`
	Version     string               `json:"version"`
	Port        int                  `json:"port"`
	Receive     protocol.ReceiveMode `json:"receive"`
	Addresses   []string             `json:"addresses"`
}

// PeerView describes an online device (SPEC §4.1). Fingerprint is protocol.Fingerprint
// of its ID: the device itself shows the same one (SelfView) under Settings → About.
type PeerView struct {
	ID          string               `json:"id"`
	ShortID     string               `json:"short_id"`
	Fingerprint string               `json:"fingerprint"`
	Name        string               `json:"name"`
	Platform    protocol.Platform    `json:"platform"`
	Kind        string               `json:"kind"`
	Version     string               `json:"version"`
	Receive     protocol.ReceiveMode `json:"receive"`
	Trusted     bool                 `json:"trusted"`
	Source      string               `json:"source"`
	Address     string               `json:"address"`
	LastSeen    time.Time            `json:"last_seen"`
}

// SettingsView is the "Settings" JSON of the local API (internal fields omitted).
type SettingsView struct {
	DeviceName          string                 `json:"device_name"`
	DownloadDir         string                 `json:"download_dir"`
	ReceiveMode         protocol.ReceiveMode   `json:"receive_mode"`
	AutoAcceptTrusted   bool                   `json:"auto_accept_trusted"`
	CopyTextToClipboard bool                   `json:"copy_text_to_clipboard"`
	OpenWindowOnRequest bool                   `json:"open_window_on_request"`
	Notifications       bool                   `json:"notifications"`
	LaunchAtLogin       bool                   `json:"launch_at_login"`
	TrustedDevices      []config.TrustedDevice `json:"trusted_devices"`
	ManualPeers         []string               `json:"manual_peers"`
	RenderEnabled       bool                   `json:"render_enabled"`
	BlenderPath         string                 `json:"blender_path"`
}

// StagedView describes the staged items (SPEC §4.1).
type StagedView struct {
	Items      []protocol.ItemSummary `json:"items"`
	FileCount  int                    `json:"file_count"`
	TotalBytes int64                  `json:"total_bytes"`
	Paths      []string               `json:"paths"`
}

// ShareInfo describes the "Get ChimeraLink" download page (SPEC §4.1).
type ShareInfo struct {
	Enabled   bool        `json:"enabled"`
	URLs      []string    `json:"urls"`
	ExpiresAt *time.Time  `json:"expires_at,omitempty"`
	Files     []ShareFile `json:"files"`
}

// ShareFile is one downloadable build.
type ShareFile struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Size  int64  `json:"size"`
	// SHA256 is the build's SHA-256 in lowercase hex (64 characters), so the computer
	// that downloads it can check it against the value this one shows.
	SHA256 string `json:"sha256,omitempty"`
}

// Env describes the runtime environment (SPEC §4.1).
type Env struct {
	OS      protocol.Platform `json:"os"`
	Shell   string            `json:"shell"`
	Version string            `json:"version"`
	// Instance identifies the core process: 16 random hex characters, new at every
	// start. A window that waits for a restarted core (the first-run relaunch) knows it
	// is connected to the new one once Instance differs.
	Instance       string   `json:"instance"`
	UIPort         int      `json:"ui_port"`
	PeerPort       int      `json:"peer_port"`
	FirstRun       bool     `json:"first_run"`
	CanSelfInstall bool     `json:"can_self_install"`
	Installed      bool     `json:"installed"`
	NativePick     bool     `json:"native_pick"`
	Warnings       []string `json:"warnings"`
	Networking     bool     `json:"networking"`
	// Service is true for a headless core started by systemd (the Linux background
	// service, docs/SPEC.md §8.1): quitting it stops receiving until the service is
	// started again, so the UI hides its Quit button.
	Service bool `json:"service"`
	// Blender is true when Blender was found on this computer (docs/SPEC.md §9.6).
	Blender bool `json:"blender"`
}

// State is the full UI state (GET /api/local/state and the SSE "hello" event).
type State struct {
	Self      SelfView            `json:"self"`
	Settings  SettingsView        `json:"settings"`
	Peers     []PeerView          `json:"peers"`
	Transfers []transfer.Snapshot `json:"transfers"`
	Staged    *StagedView         `json:"staged"`
	Share     ShareInfo           `json:"share"`
	Env       Env                 `json:"env"`
	Renders   []render.JobView    `json:"renders"` // docs/SPEC.md §9.6
}

// attention asks the UI to draw the user's attention.
type attention struct {
	Reason     string `json:"reason"` // request | staged | show | text
	TransferID string `json:"transfer_id,omitempty"`
}

// State returns the full UI state.
func (a *App) State() State {
	return State{
		Self:      a.selfView(),
		Settings:  newSettingsView(a.store.Get()),
		Peers:     a.peerViews(),
		Transfers: a.transferList(),
		Staged:    a.currentStaged(),
		Share:     a.share.info(),
		Env:       a.env(),
		Renders:   a.renderList(),
	}
}

func (a *App) selfView() SelfView {
	info := a.selfInfo()
	addrs := []string{}
	for _, ia := range a.localAddrs() {
		if !slices.Contains(addrs, ia.IP) {
			addrs = append(addrs, ia.IP)
		}
	}
	return SelfView{
		ID:          info.ID,
		ShortID:     identity.ShortID(info.ID),
		Fingerprint: protocol.Fingerprint(info.ID),
		Name:        info.Name,
		Platform:    info.Platform,
		Kind:        info.Kind,
		Version:     info.Version,
		Port:        info.Port,
		Receive:     info.Receive,
		Addresses:   addrs,
	}
}

func newSettingsView(s config.Settings) SettingsView {
	return SettingsView{
		DeviceName:          s.DeviceName,
		DownloadDir:         s.DownloadDir,
		ReceiveMode:         s.ReceiveMode,
		AutoAcceptTrusted:   s.AutoAcceptTrusted,
		CopyTextToClipboard: s.CopyTextToClipboard,
		OpenWindowOnRequest: s.OpenWindowOnRequest,
		Notifications:       s.Notifications,
		LaunchAtLogin:       s.LaunchAtLogin,
		TrustedDevices:      append([]config.TrustedDevice{}, s.TrustedDevices...),
		ManualPeers:         append([]string{}, s.ManualPeers...),
		RenderEnabled:       s.RenderEnabled,
		BlenderPath:         s.BlenderPath,
	}
}

// peerViews lists the online peers (never nil).
func (a *App) peerViews() []PeerView { return a.peerViewsOf(a.onlinePeers()) }

// onlinePeers returns the devices that discovery knows, without this device and
// entries with an invalid ID (nil while discovery isn't running).
func (a *App) onlinePeers() []discovery.Peer {
	if !a.discStarted.Load() {
		return nil
	}
	return slices.DeleteFunc(a.disc.Peers(), func(p discovery.Peer) bool {
		return p.Info.ID == a.selfID || !protocol.ValidDeviceID(p.Info.ID)
	})
}

// peerViewsOf describes peers (never nil).
func (a *App) peerViewsOf(peers []discovery.Peer) []PeerView {
	out := make([]PeerView, 0, len(peers))
	for _, p := range peers {
		out = append(out, a.peerView(p))
	}
	return out
}

// followTrustedRenames stores the current name of every trusted device among peers
// whose name changed (config.Store.RenameTrusted). Discovery only holds names that
// the device itself vouched for — signed announcements and device info verified over
// TLS — so the name people see, script with and pick devices by stays the trusted
// device's after it renamed itself, even while it is away.
func (a *App) followTrustedRenames(peers []discovery.Peer) {
	var names map[string]string
	for _, p := range peers {
		if a.store.IsTrusted(p.Info.ID) {
			if names == nil {
				names = make(map[string]string)
			}
			names[p.Info.ID] = p.Info.Name
		}
	}
	if len(names) == 0 {
		return
	}
	if changed, err := a.store.RenameTrusted(names); err != nil {
		a.logf("saving the new name of a trusted device: %v", err)
	} else if changed {
		a.logf("a trusted device has a new name; the trusted devices list follows it")
	}
}

func (a *App) peerView(p discovery.Peer) PeerView {
	addr := ""
	if len(p.Addrs) > 0 {
		addr = p.Addrs[0]
	}
	return PeerView{
		ID:          p.Info.ID,
		ShortID:     identity.ShortID(p.Info.ID),
		Fingerprint: protocol.Fingerprint(p.Info.ID),
		Name:        p.Info.Name,
		Platform:    p.Info.Platform,
		Kind:        p.Info.Kind,
		Version:     p.Info.Version,
		Receive:     p.Info.Receive,
		Trusted:     a.store.IsTrusted(p.Info.ID),
		Source:      p.Source,
		Address:     addr,
		LastSeen:    p.LastSeen.UTC(),
	}
}

// transferList returns all transfers, newest first (never nil).
func (a *App) transferList() []transfer.Snapshot {
	list := a.mgr.List()
	if list == nil {
		list = []transfer.Snapshot{}
	}
	return list
}
