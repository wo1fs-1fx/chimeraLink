package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/platform"
	"chimeralink/internal/render"
)

// DefaultSettings returns the settings a new installation starts with on this
// computer (the OS device name and Downloads folder).
func DefaultSettings() config.Settings {
	d := config.Defaults()
	d.DeviceName = platform.DeviceName()
	if config.LooksLikeDeviceID(d.DeviceName) {
		// A host name such as a container's "87096016ef04" would be refused as a device
		// name (it looks like a device ID), so the default gets a word in front.
		d.DeviceName = "Device " + d.DeviceName
	}
	d.DownloadDir = defaultDownloadDir()
	return d
}

// ReadSettings returns the settings saved in dir without starting ChimeraLink and
// without writing anything (the defaults while there is no config.json).
func ReadSettings(dir string) (SettingsView, error) {
	st, err := config.OpenReadOnly(dir, DefaultSettings())
	if err != nil {
		return SettingsView{}, err
	}
	return newSettingsView(st.Get()), nil
}

// SaveSettings applies p to the settings saved in dir while no core runs ("chimeralink
// config set" without a running ChimeraLink). It holds the core lock meanwhile, so no
// core can start with the old settings and overwrite the change; when a core holds
// the lock it fails with a *CoreRunningError (use the core's local API instead).
// Values are validated like PATCH /api/local/settings (a device name that looks like
// a device ID is refused too) and a new download folder must be usable.
// launch_at_login needs a running core (it changes the login item).
func SaveSettings(dir string, p SettingsPatch) (SettingsView, error) {
	if p.LaunchAtLogin != nil {
		return SettingsView{}, errors.New("launch_at_login can only be changed while ChimeraLink runs")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SettingsView{}, fmt.Errorf("creating the config directory: %w", err)
	}
	path := coreLockPath(dir)
	lock, err := TryLockFile(path)
	if errors.Is(err, ErrLocked) {
		return SettingsView{}, &CoreRunningError{PID: corePID(dir, readPIDFile(path))}
	}
	if err != nil {
		return SettingsView{}, fmt.Errorf("locking %s: %w", path, err)
	}
	defer lock.Release()

	st, err := config.Open(dir, DefaultSettings())
	if err != nil {
		return SettingsView{}, err
	}
	cur := st.Get()
	check := cur.Clone()
	p.apply(&check)
	if err := check.Validate(); err != nil {
		return SettingsView{}, errors.New(capitalize(err.Error()))
	}
	if p.DeviceName != nil {
		if err := checkOwnName(check.DeviceName); err != nil {
			return SettingsView{}, err
		}
	}
	if p.DownloadDir != nil && check.DownloadDir != cur.DownloadDir {
		if err := ensureWritableDir(check.DownloadDir); err != nil {
			return SettingsView{}, err
		}
	}
	if p.BlenderPath != nil && check.BlenderPath != "" && check.BlenderPath != cur.BlenderPath {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := render.NewFinder(nil).Check(ctx, check.BlenderPath)
		cancel()
		if err != nil {
			return SettingsView{}, fmt.Errorf("That isn't a Blender program: %v.", err)
		}
	}
	s, err := st.Update(p.apply)
	if err != nil {
		return SettingsView{}, fmt.Errorf("couldn't save the settings: %w", err)
	}
	return newSettingsView(s), nil
}
