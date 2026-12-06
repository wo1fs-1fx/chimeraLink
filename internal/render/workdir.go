package render

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// WorkDir returns the folder for the render files of the device with this ID:
// <user cache dir>/ChimeraLink/render-<first 8 hex of the ID> (Linux
// $XDG_CACHE_HOME/chimeralink/…, default ~/.cache/chimeralink/…). Each identity gets its
// own folder, so a test copy never deletes the files of the real one.
func WorkDir(deviceID string) (string, error) {
	if len(deviceID) < 8 {
		return "", errors.New("render: invalid device ID")
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	app := "ChimeraLink"
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		app = "chimeralink"
	}
	return filepath.Join(base, app, "render-"+deviceID[:8]), nil
}
