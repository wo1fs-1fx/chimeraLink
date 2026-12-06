package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"chimeralink/internal/protocol"
)

// Store holds the current settings and persists every change. Safe for concurrent
// use.
type Store struct {
	path string
	// readOnly stores never touch the disk: Update changes the settings in memory only.
	readOnly bool

	// updateMu serialises Update calls together with their change notifications, so
	// subscribers observe changes in the order they were made.
	updateMu sync.Mutex

	mu   sync.RWMutex // guards cur and subs
	cur  Settings
	subs []func(old, cur Settings)
}

// Open loads <dir>/config.json, creating dir (0700) if needed. Missing fields take
// their value from defaults, unknown fields are ignored and invalid values fall back
// to the defaults. A file that is not valid JSON is renamed to config.json.bad and
// replaced by the defaults. defaults must contain an absolute DownloadDir; an
// invalid DeviceName is replaced by FallbackDeviceName.
func Open(dir string, defaults Settings) (*Store, error) {
	if dir == "" {
		return nil, errors.New("config: no config directory")
	}
	defaults, err := sanitizeDefaults(defaults)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("config: creating %s: %w", dir, err)
	}
	st := &Store{path: filepath.Join(dir, FileName)}
	s, save, err := load(st.path, defaults, true)
	if err != nil {
		return nil, err
	}
	if save {
		if err := st.write(s); err != nil {
			return nil, err
		}
	}
	st.cur = s
	return st, nil
}

// OpenReadOnly loads <dir>/config.json like Open but never writes anything: the
// directory is not created, a missing or corrupt file yields the defaults (a corrupt
// file is left where it is), and Update validates and applies changes in memory only
// (subscribers are still notified). It is used by short-lived CLI cores and by
// "chimeralink config" when it only reads, so they never race with a running core over
// the file.
func OpenReadOnly(dir string, defaults Settings) (*Store, error) {
	if dir == "" {
		return nil, errors.New("config: no config directory")
	}
	defaults, err := sanitizeDefaults(defaults)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	st := &Store{path: filepath.Join(dir, FileName), readOnly: true}
	s, _, err := load(st.path, defaults, false)
	if err != nil {
		return nil, err
	}
	st.cur = s
	return st, nil
}

// load reads and repairs the settings file. save reports whether the file has to be
// (re)written because it was missing or corrupt. A corrupt file is moved aside to
// config.json.bad only when repair is set.
func load(path string, defaults Settings, repair bool) (s Settings, save bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return defaults.Clone(), true, nil
	}
	if err != nil {
		return Settings{}, false, fmt.Errorf("config: reading %s: %w", path, err)
	}
	s = defaults.Clone()
	if err := json.Unmarshal(data, &s); err != nil {
		// A field with the wrong type is skipped by encoding/json, which still decodes
		// the rest; anything else (syntax errors, a non-object document) is corrupt.
		typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err)
		if !ok || typeErr.Field == "" {
			if repair {
				_ = os.Remove(path + ".bad")
				_ = os.Rename(path, path+".bad")
			}
			return defaults.Clone(), true, nil
		}
	}
	sanitizeLoaded(&s, defaults)
	return s, false, nil
}

// Path returns the location of the settings file.
func (st *Store) Path() string { return st.path }

// ReadOnly reports whether the store was opened with OpenReadOnly.
func (st *Store) ReadOnly() bool { return st.readOnly }

// Get returns a deep copy of the current settings.
func (st *Store) Get() Settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.Clone()
}

// OnChange registers fn to be called after every successful change with deep copies
// of the previous and the new settings. Calls happen on the goroutine that made the
// change, in change order; fn must not call Update (directly or indirectly).
func (st *Store) OnChange(fn func(old, cur Settings)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.subs = append(st.subs, fn)
}

// Update applies fn to a copy of the current settings, validates and normalises the
// result (see Settings.Validate), saves it atomically and notifies OnChange
// subscribers. It returns the new settings, or the unchanged settings and an error
// when validation or saving fails. An update that changes nothing is not saved and
// notifies nobody.
func (st *Store) Update(fn func(*Settings)) (Settings, error) {
	st.updateMu.Lock()
	defer st.updateMu.Unlock()

	old := st.Get()
	next := old.Clone()
	fn(&next)
	if err := next.Validate(); err != nil {
		return old, err
	}
	oldJSON, _ := json.Marshal(old)
	nextJSON, _ := json.Marshal(next)
	if bytes.Equal(oldJSON, nextJSON) {
		return next, nil
	}
	if err := st.write(next); err != nil {
		return old, err
	}

	st.mu.Lock()
	st.cur = next.Clone()
	subs := slices.Clone(st.subs)
	st.mu.Unlock()

	for _, sub := range subs {
		sub(old.Clone(), next.Clone())
	}
	return next, nil
}

// write saves s to the settings file (nothing for a read-only store).
func (st *Store) write(s Settings) error {
	if st.readOnly {
		return nil
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encoding settings: %w", err)
	}
	if err := WriteFileAtomic(st.path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("config: saving settings: %w", err)
	}
	return nil
}

// DeviceName returns the current device name.
func (st *Store) DeviceName() string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.DeviceName
}

// DownloadDir returns the current download folder.
func (st *Store) DownloadDir() string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.DownloadDir
}

// ReceiveMode returns the current receive mode.
func (st *Store) ReceiveMode() protocol.ReceiveMode {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.ReceiveMode
}

// AutoAcceptTrusted reports whether transfers from trusted devices are accepted
// without asking.
func (st *Store) AutoAcceptTrusted() bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.AutoAcceptTrusted
}

// RenderEnabled reports whether trusted devices may render on this computer.
func (st *Store) RenderEnabled() bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.RenderEnabled
}

// BlenderPath returns the blender_path setting ("" finds Blender).
func (st *Store) BlenderPath() string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.BlenderPath
}

// IsTrusted reports whether the device ID is in the trusted list.
func (st *Store) IsTrusted(id string) bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.cur.TrustedIndex(id) >= 0
}

// Trust adds d to the trusted devices, or refreshes the name and platform of an
// existing entry (keeping its AddedAt). AddedAt defaults to now.
func (st *Store) Trust(d TrustedDevice) error {
	d.ID = strings.ToLower(strings.TrimSpace(d.ID))
	if !protocol.ValidDeviceID(d.ID) {
		return fmt.Errorf("invalid device ID %q", d.ID)
	}
	if d.AddedAt.IsZero() {
		d.AddedAt = time.Now().UTC().Truncate(time.Second)
	}
	_, err := st.Update(func(s *Settings) {
		if i := s.TrustedIndex(d.ID); i >= 0 {
			if d.Name != "" {
				s.TrustedDevices[i].Name = d.Name
			}
			if d.Platform != "" {
				s.TrustedDevices[i].Platform = d.Platform
			}
			return
		}
		s.TrustedDevices = append(s.TrustedDevices, d)
	})
	return err
}

// RenameTrusted records the names under which trusted devices present themselves now,
// so a trusted device that renamed itself keeps being shown, listed and picked by its
// current name. names maps device IDs to a name that the device itself vouched for (a
// signed discovery announcement or device info verified over TLS). IDs that are not
// trusted are ignored, and a name that is empty after cleaning keeps the stored one.
// It reports whether a stored name changed; when none differs nothing is written. It
// is cheap to call with unchanged names.
func (st *Store) RenameTrusted(names map[string]string) (bool, error) {
	renames := st.trustedRenames(names)
	if len(renames) == 0 {
		return false, nil
	}
	changed := false
	_, err := st.Update(func(s *Settings) {
		for id, name := range renames {
			if i := s.TrustedIndex(id); i >= 0 && s.TrustedDevices[i].Name != name {
				s.TrustedDevices[i].Name = name
				changed = true
			}
		}
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// trustedRenames returns, by trusted device ID, the cleaned names in names that
// differ from the stored ones.
func (st *Store) trustedRenames(names map[string]string) map[string]string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	var out map[string]string
	for id, name := range names {
		i := st.cur.TrustedIndex(id)
		if i < 0 {
			continue
		}
		clean, err := CleanDeviceName(truncateRunes(cleanNameRunes(name), protocol.MaxDeviceNameRunes))
		if err != nil || clean == st.cur.TrustedDevices[i].Name {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[st.cur.TrustedDevices[i].ID] = clean
	}
	return out
}

// Untrust removes a device from the trusted list (no error if it was not trusted).
func (st *Store) Untrust(id string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	_, err := st.Update(func(s *Settings) {
		s.TrustedDevices = slices.DeleteFunc(s.TrustedDevices, func(d TrustedDevice) bool { return d.ID == id })
	})
	return err
}

// AddManual remembers a manual peer address (normalised with NormalizeManualPeer).
func (st *Store) AddManual(addr string) error {
	n, err := NormalizeManualPeer(addr)
	if err != nil {
		return err
	}
	_, err = st.Update(func(s *Settings) {
		if !slices.Contains(s.ManualPeers, n) {
			s.ManualPeers = append(s.ManualPeers, n)
		}
	})
	return err
}

// RemoveManual forgets a manual peer address (normalised like AddManual; an
// address that cannot be normalised is matched literally).
func (st *Store) RemoveManual(addr string) error {
	n, err := NormalizeManualPeer(addr)
	if err != nil {
		n = strings.TrimSpace(addr)
	}
	_, err = st.Update(func(s *Settings) {
		s.ManualPeers = slices.DeleteFunc(s.ManualPeers, func(p string) bool { return p == n })
	})
	return err
}

// WriteFileAtomic writes data to path through a temporary file in the same directory
// that is synced and then renamed over path, so readers never see a partial file.
// The file gets mode perm (on Windows only the read-only bit is honoured).
func WriteFileAtomic(path string, data []byte, perm fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := renameReplace(tmp, path); err != nil {
		return err
	}
	tmp = ""
	return nil
}

// renameReplace renames src over dst. On Windows a destination that is briefly
// opened by another process (virus scanners, indexers) makes the rename fail, so it
// is retried a few times.
func renameReplace(src, dst string) error {
	var err error
	for attempt := range 5 {
		if err = os.Rename(src, dst); err == nil || runtime.GOOS != "windows" {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	return err
}
