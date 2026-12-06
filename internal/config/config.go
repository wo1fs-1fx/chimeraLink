// Package config persists ChimeraLink's user settings in <configDir>/config.json: the
// device name, download folder, receive mode, behaviour toggles, trusted devices and
// manually added peer addresses, plus a few internal values (first-run state and port
// overrides).
//
// Every change goes through Store.Update, which validates the new settings, writes
// the file atomically (temp file + rename, mode 0600) and notifies subscribers.
package config

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"chimeralink/internal/protocol"
)

// FileName is the name of the settings file inside the config directory.
const FileName = "config.json"

// Limits that keep config.json bounded.
const (
	MaxTrustedDevices = 1000
	MaxManualPeers    = 100
	maxAddrLen        = 255
	maxHostnameLen    = 253
)

// FallbackDeviceName is used when no usable device name is available.
const FallbackDeviceName = "ChimeraLink device"

// TrustedDevice is a device whose transfers may be accepted automatically.
type TrustedDevice struct {
	ID       string            `json:"id"`       // device ID (64 lowercase hex chars)
	Name     string            `json:"name"`     // name when it was trusted (display only)
	Platform protocol.Platform `json:"platform"` // platform when it was trusted
	AddedAt  time.Time         `json:"added_at"` // when it was trusted
}

// Settings is the persisted configuration. The first group of fields is the
// "Settings" JSON shape of the local API (docs/SPEC.md §4.1); the last group is
// internal and only lives in config.json.
type Settings struct {
	DeviceName          string               `json:"device_name"`
	DownloadDir         string               `json:"download_dir"`
	ReceiveMode         protocol.ReceiveMode `json:"receive_mode"`
	AutoAcceptTrusted   bool                 `json:"auto_accept_trusted"`
	CopyTextToClipboard bool                 `json:"copy_text_to_clipboard"`
	OpenWindowOnRequest bool                 `json:"open_window_on_request"`
	Notifications       bool                 `json:"notifications"`
	LaunchAtLogin       bool                 `json:"launch_at_login"`
	TrustedDevices      []TrustedDevice      `json:"trusted_devices"`
	ManualPeers         []string             `json:"manual_peers"`
	// RenderEnabled lets trusted devices render Blender files on this computer
	// (docs/SPEC.md §9.1); off by default.
	RenderEnabled bool `json:"render_enabled"`
	// BlenderPath is the Blender program to render with; "" finds it.
	BlenderPath string `json:"blender_path"`

	// FirstRunDone is set once the first-run setup has been completed.
	FirstRunDone bool `json:"first_run_done"`
	// Port overrides the peer TCP / discovery UDP port (0 = protocol.DefaultPort).
	Port int `json:"port,omitempty"`
	// UIPort overrides the preferred local UI port (0 = protocol.DefaultUIPort).
	UIPort int `json:"ui_port,omitempty"`
}

// Defaults returns the built-in defaults. DeviceName and DownloadDir are empty: the
// caller fills them with OS-specific values (platform.DeviceName,
// platform.DefaultDownloadDir).
func Defaults() Settings {
	return Settings{
		ReceiveMode:         protocol.ReceiveEveryone,
		AutoAcceptTrusted:   true,
		CopyTextToClipboard: true,
		OpenWindowOnRequest: true,
		Notifications:       true,
		TrustedDevices:      []TrustedDevice{},
		ManualPeers:         []string{},
	}
}

// Clone returns a deep copy of s (slices are never nil in the copy).
func (s Settings) Clone() Settings {
	c := s
	c.TrustedDevices = append(make([]TrustedDevice, 0, len(s.TrustedDevices)), s.TrustedDevices...)
	c.ManualPeers = append(make([]string, 0, len(s.ManualPeers)), s.ManualPeers...)
	return c
}

// TrustedIndex returns the index of the trusted device with the given ID, or -1.
func (s Settings) TrustedIndex(id string) int {
	id = strings.ToLower(id)
	for i, d := range s.TrustedDevices {
		if d.ID == id {
			return i
		}
	}
	return -1
}

// Validate checks s and normalises it in place: the device name is cleaned, the
// download folder cleaned, trusted devices and manual peers deduplicated and
// normalised. It returns a user-facing error for invalid values.
func (s *Settings) Validate() error {
	name, err := CleanDeviceName(s.DeviceName)
	if err != nil {
		return err
	}
	s.DeviceName = name

	dir, err := cleanDownloadDir(s.DownloadDir)
	if err != nil {
		return err
	}
	s.DownloadDir = dir

	if !s.ReceiveMode.Valid() {
		return fmt.Errorf("receive mode must be %q, %q or %q", protocol.ReceiveEveryone, protocol.ReceiveTrusted, protocol.ReceiveOff)
	}
	if s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("port %d is out of range", s.Port)
	}
	if s.UIPort < 0 || s.UIPort > 65535 {
		return fmt.Errorf("UI port %d is out of range", s.UIPort)
	}

	trusted, err := normalizeTrusted(s.TrustedDevices, true)
	if err != nil {
		return err
	}
	s.TrustedDevices = trusted

	peers, err := normalizeManualList(s.ManualPeers, true)
	if err != nil {
		return err
	}
	s.ManualPeers = peers

	blender, err := cleanBlenderPath(s.BlenderPath)
	if err != nil {
		return err
	}
	s.BlenderPath = blender
	return nil
}

// sanitizeLoaded repairs settings read from disk: invalid fields fall back to the
// corresponding default and invalid list entries are dropped, so a single bad value
// never loses the rest of the configuration.
func sanitizeLoaded(s *Settings, defaults Settings) {
	if name, err := CleanDeviceName(truncateRunes(cleanNameRunes(s.DeviceName), protocol.MaxDeviceNameRunes)); err == nil {
		s.DeviceName = name
	} else {
		s.DeviceName = defaults.DeviceName
	}
	if dir, err := cleanDownloadDir(s.DownloadDir); err == nil {
		s.DownloadDir = dir
	} else {
		s.DownloadDir = defaults.DownloadDir
	}
	if !s.ReceiveMode.Valid() {
		s.ReceiveMode = defaults.ReceiveMode
	}
	if s.Port < 0 || s.Port > 65535 {
		s.Port = 0
	}
	if s.UIPort < 0 || s.UIPort > 65535 {
		s.UIPort = 0
	}
	s.TrustedDevices, _ = normalizeTrusted(s.TrustedDevices, false)
	s.ManualPeers, _ = normalizeManualList(s.ManualPeers, false)
	if blender, err := cleanBlenderPath(s.BlenderPath); err == nil {
		s.BlenderPath = blender
	} else {
		s.BlenderPath = ""
	}
}

// sanitizeDefaults makes sure the defaults themselves are usable.
func sanitizeDefaults(d Settings) (Settings, error) {
	d = d.Clone()
	name, err := CleanDeviceName(truncateRunes(cleanNameRunes(d.DeviceName), protocol.MaxDeviceNameRunes))
	if err != nil {
		name = FallbackDeviceName
	}
	d.DeviceName = name
	dir, err := cleanDownloadDir(d.DownloadDir)
	if err != nil {
		return Settings{}, fmt.Errorf("default download folder: %w", err)
	}
	d.DownloadDir = dir
	if !d.ReceiveMode.Valid() {
		d.ReceiveMode = protocol.ReceiveEveryone
	}
	d.TrustedDevices, _ = normalizeTrusted(d.TrustedDevices, false)
	d.ManualPeers, _ = normalizeManualList(d.ManualPeers, false)
	return d, nil
}

// CleanDeviceName validates a user-supplied device name: invalid UTF-8, control
// characters and invisible bidirectional-override characters are removed, surrounding
// whitespace is trimmed, and 1 to protocol.MaxDeviceNameRunes characters must remain.
func CleanDeviceName(name string) (string, error) {
	name = strings.TrimSpace(cleanNameRunes(name))
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		return "", errors.New("device name can't be empty")
	case n > protocol.MaxDeviceNameRunes:
		return "", fmt.Errorf("device name is too long (at most %d characters)", protocol.MaxDeviceNameRunes)
	}
	return name, nil
}

// idLikeName matches device names that look like a device ID or its short form
// ("6178-89A9", "617889a9…", the full 64-character ID): four hex digits, an optional
// dash, then 4 to 64 more (docs/SPEC.md §2.2).
var idLikeName = regexp.MustCompile(`^[0-9A-Fa-f]{4}-?[0-9A-Fa-f]{4,64}$`)

// LooksLikeDeviceID reports whether a device name, after trimming, looks like a device
// ID or a short ID. Such a name could be mistaken for (or deliberately imitate) another
// device's ID wherever devices are listed or picked by ID, so this device never takes
// one as its own name, and other devices that announce one are shown as
// "Device <name>".
func LooksLikeDeviceID(name string) bool {
	return idLikeName.MatchString(strings.TrimSpace(name))
}

// cleanNameRunes drops invalid UTF-8 and unwanted characters without trimming.
func cleanNameRunes(name string) string {
	name = strings.ToValidUTF8(name, "")
	return strings.Map(func(r rune) rune {
		if unwantedRune(r) {
			return -1
		}
		return r
	}, name)
}

// unwantedRune reports characters that must never appear in a displayed name:
// control characters, line/paragraph separators, the BOM and bidi controls (which can
// be used to make a name look like a different one).
func unwantedRune(r rune) bool {
	switch {
	case unicode.IsControl(r):
		return true
	case r == 0x2028, r == 0x2029, r == 0xfeff, r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// truncateRunes cuts s to at most n runes.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// cleanDownloadDir checks that dir is a non-empty absolute path and cleans it.
func cleanDownloadDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", errors.New("download folder can't be empty")
	}
	if strings.ContainsRune(dir, 0) {
		return "", errors.New("download folder contains an invalid character")
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("download folder must be an absolute path (got %q)", dir)
	}
	return filepath.Clean(dir), nil
}

// maxBlenderPathBytes bounds the blender_path setting.
const maxBlenderPathBytes = 4096

// cleanBlenderPath validates the blender_path setting: empty (find Blender) or an
// absolute path, which is cleaned.
func cleanBlenderPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	switch {
	case p == "":
		return "", nil
	case strings.ContainsRune(p, 0) || len(p) > maxBlenderPathBytes:
		return "", errors.New("blender_path isn't a usable path")
	case !filepath.IsAbs(p):
		return "", fmt.Errorf("blender_path must be a full path (got %q)", p)
	}
	return filepath.Clean(p), nil
}

// normalizeTrusted lowercases IDs, cleans names and platforms and removes duplicates
// (the first entry wins, later names refresh it). In strict mode an invalid ID or an
// overlong list is an error; otherwise invalid entries are dropped and the list is
// truncated.
func normalizeTrusted(in []TrustedDevice, strict bool) ([]TrustedDevice, error) {
	out := make([]TrustedDevice, 0, len(in))
	index := make(map[string]int, len(in))
	for _, d := range in {
		d.ID = strings.ToLower(strings.TrimSpace(d.ID))
		if !protocol.ValidDeviceID(d.ID) {
			if strict {
				return nil, fmt.Errorf("invalid trusted device ID %q", d.ID)
			}
			continue
		}
		d.Name = trustedName(d.Name, d.ID)
		d.Platform = normalizePlatform(d.Platform)
		if i, ok := index[d.ID]; ok {
			out[i].Name, out[i].Platform = d.Name, d.Platform
			continue
		}
		index[d.ID] = len(out)
		out = append(out, d)
	}
	if len(out) > MaxTrustedDevices {
		if strict {
			return nil, fmt.Errorf("too many trusted devices (at most %d)", MaxTrustedDevices)
		}
		out = out[:MaxTrustedDevices]
	}
	return out, nil
}

// trustedName returns a displayable name for a trusted device; names come from the
// network, so invalid ones are replaced by the device's short ID instead of failing.
func trustedName(name, id string) string {
	if n, err := CleanDeviceName(truncateRunes(cleanNameRunes(name), protocol.MaxDeviceNameRunes)); err == nil {
		return n
	}
	short := strings.ToUpper(id[:8])
	return short[:4] + "-" + short[4:]
}

// normalizePlatform maps unknown platform strings to protocol.PlatformOther.
func normalizePlatform(p protocol.Platform) protocol.Platform {
	switch p {
	case protocol.PlatformMac, protocol.PlatformWindows, protocol.PlatformLinux, protocol.PlatformOther:
		return p
	}
	return protocol.PlatformOther
}

// normalizeManualList normalises and deduplicates manual peer addresses.
func normalizeManualList(in []string, strict bool) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, a := range in {
		n, err := NormalizeManualPeer(a)
		if err != nil {
			if strict {
				return nil, err
			}
			continue
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	if len(out) > MaxManualPeers {
		if strict {
			return nil, fmt.Errorf("too many manual devices (at most %d)", MaxManualPeers)
		}
		out = out[:MaxManualPeers]
	}
	return out, nil
}

// NormalizeManualPeer canonicalises a manually entered peer address to "host:port":
// surrounding spaces are trimmed, IP addresses are put in canonical form, host names
// are lowercased (not resolved) and protocol.DefaultPort is added when no port is
// given. Empty, overlong or malformed addresses are rejected.
func NormalizeManualPeer(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", errors.New("address can't be empty")
	}
	if len(addr) > maxAddrLen || strings.ContainsFunc(addr, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '/' || r == '\\' || r == '@' }) {
		return "", fmt.Errorf("%q is not a valid address", addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// No port, or a bare IPv6 address.
		host, port = strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]"), strconv.Itoa(protocol.DefaultPort)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "", fmt.Errorf("%q has an invalid port", addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			ip = ip4
		}
		return net.JoinHostPort(ip.String(), strconv.Itoa(p)), nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !validHostname(host) {
		return "", fmt.Errorf("%q is not a valid address", addr)
	}
	return net.JoinHostPort(host, strconv.Itoa(p)), nil
}

// validHostname reports whether h is a plausible DNS host name (letters, digits,
// hyphens and underscores in dot-separated labels of 1–63 characters).
func validHostname(h string) bool {
	if h == "" || len(h) > maxHostnameLen {
		return false
	}
	for label := range strings.SplitSeq(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
