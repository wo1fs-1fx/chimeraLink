package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/platform"
	"chimeralink/internal/protocol"
	"chimeralink/internal/tray"
	"chimeralink/internal/version"
)

// Files and limits of the runtime state.
const (
	runtimeFileName = "runtime.json"
	tokenFileName   = "ui-token"
	logMaxBytes     = 5 << 20

	// uiPortRetry is how long a busy preferred UI port is retried before falling back
	// to an OS-assigned port (a previous instance may still be shutting down).
	uiPortRetry       = 2 * time.Second
	relaunchPortRetry = 6 * time.Second
	// relaunchEnv marks a process started by the first-run self-install relaunch.
	relaunchEnv = RelaunchEnv
)

// RelaunchEnv is set in the environment of the process that the first-run
// self-install starts from the install location ("<exe> --background"). That process
// may have to wait for the old one: for the UI port, the core lock and on Linux the
// desktop lock.
const RelaunchEnv = "CHIMERALINK_RELAUNCHED"

// osFuncs is the OS integration used by the app. Tests replace entries so they never
// show notifications, touch the clipboard or open windows.
type osFuncs struct {
	notify              func(platform.Notification) error
	openAppWindow       func(url string) error
	openURL             func(url string) error
	reveal              func(path string) error
	openPath            func(path string) error
	copyToClipboard     func(text string) error
	readClipboard       func() (string, error)
	pickFiles           func() ([]string, error)
	pickFolders         func() ([]string, error)
	pickDirectory       func(title string) (string, error)
	keepAwake           func(on bool)
	setLaunchAtLogin    func(enabled bool) error
	launchAtLogin       func() bool
	installIntegrations func() (platform.InstallResult, error)
	removeIntegrations  func() error
	selfInstallWith     func(platform.InstallOptions) (platform.InstallResult, error)
	installOptions      func() platform.InstallOptions
	desktopReachable    func() bool
	repairFirewall      func() error
	networkWarnings     func() []string
	startDetached       func(exe string, args []string) error
	isInstalled         func() bool
	installLocation     func() string
	executablePath      func() (string, error)
	appBundlePath       func() string
	traySetBusy         func(busy bool)
	traySetReceiveMode  func(mode protocol.ReceiveMode)
	trayQuit            func()
	// loopbackPeerUID reports the local user that opened a local API connection
	// (platform.LoopbackPeerUID: Linux only, ok == false elsewhere).
	loopbackPeerUID func(local, remote net.Addr) (uid int, ok bool)
	// loopbackPeerUIDWorks reports whether loopbackPeerUID knows this process's own
	// connections on this system (platform.LoopbackPeerUIDWorks), so that an unknown
	// owner is suspicious.
	loopbackPeerUIDWorks func() bool
	// configDir is the config directory a ChimeraLink started without --config-dir uses
	// (platform.ConfigDir: $CHIMERALINK_HOME or the system location).
	configDir func() (string, error)
	// stopUISocket stops systemd's chimeralink.socket (platform.StopUISocket), so that a
	// core that quits on request isn't started again by the next connection to its
	// port (socket activation).
	stopUISocket func() error
}

// defaultOS returns the real OS integration.
func defaultOS() *osFuncs {
	return &osFuncs{
		notify:               platform.Notify,
		openAppWindow:        platform.OpenAppWindow,
		openURL:              platform.OpenURL,
		reveal:               platform.Reveal,
		openPath:             platform.OpenPath,
		copyToClipboard:      platform.CopyToClipboard,
		readClipboard:        platform.ReadClipboard,
		pickFiles:            platform.PickFiles,
		pickFolders:          platform.PickFolders,
		pickDirectory:        platform.PickDirectory,
		keepAwake:            platform.KeepAwake,
		setLaunchAtLogin:     platform.SetLaunchAtLogin,
		launchAtLogin:        platform.LaunchAtLogin,
		installIntegrations:  platform.InstallIntegrations,
		removeIntegrations:   platform.RemoveIntegrations,
		selfInstallWith:      platform.SelfInstallWith,
		installOptions:       platform.DefaultInstallOptions,
		desktopReachable:     platform.DesktopReachable, // own display, or a live session borrowed by the service
		repairFirewall:       platform.RepairFirewall,
		networkWarnings:      platform.NetworkWarnings,
		startDetached:        platform.StartDetached,
		isInstalled:          platform.IsInstalled,
		installLocation:      platform.InstallLocation,
		executablePath:       platform.ExecutablePath,
		appBundlePath:        platform.AppBundlePath,
		traySetBusy:          tray.SetBusy,
		traySetReceiveMode:   tray.SetReceiveMode,
		trayQuit:             tray.Quit,
		loopbackPeerUID:      platform.LoopbackPeerUID,
		loopbackPeerUIDWorks: platform.LoopbackPeerUIDWorks,
		configDir:            platform.ConfigDir,
		stopUISocket:         platform.StopUISocket,
	}
}

// ---- logging ----

// logger writes timestamped lines to <configDir>/chimeralink.log (rotated at 5 MB to
// chimeralink.log.1) and optionally mirrors them to another writer. Control characters
// in messages (which often contain names from the network) are escaped so a line
// can never be forged, and launch codes or UI tokens in addresses are blanked out.
type logger struct {
	file     *rotatingFile // nil if the log file could not be opened
	filePath string
	mirror   io.Writer
	mu       sync.Mutex // serialises writes to both outputs
}

// newLogger logs to path (no file when path is "") and mirror (may be nil).
func newLogger(path string, mirror io.Writer) *logger {
	l := &logger{mirror: mirror, filePath: path}
	if path == "" {
		return l
	}
	f, err := openRotating(path, logMaxBytes)
	if err != nil {
		if mirror == nil {
			l.mirror = os.Stderr
		}
		fmt.Fprintf(l.mirror, "chimeralink: cannot open log file: %v\n", err)
	} else {
		l.file = f
	}
	return l
}

func (l *logger) printf(format string, args ...any) {
	msg := escapeControl(redactURLSecrets(fmt.Sprintf(format, args...)))
	l.write([]byte(time.Now().Format("2006-01-02 15:04:05.000 ") + msg + "\n"))
}

func (l *logger) write(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_, _ = l.file.Write(p)
	}
	if l.mirror != nil {
		_, _ = l.mirror.Write(p)
	}
}

// path returns the log file location.
func (l *logger) path() string { return l.filePath }

// std returns a *log.Logger (for http.Server.ErrorLog) writing through l.
func (l *logger) std(prefix string) *log.Logger {
	return log.New(logWriter{l: l, prefix: prefix}, "", 0)
}

func (l *logger) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

type logWriter struct {
	l      *logger
	prefix string
}

func (w logWriter) Write(p []byte) (int, error) {
	w.l.printf("%s%s", w.prefix, strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// escapeControl replaces control characters (except tab) with Go escapes.
func escapeControl(s string) string {
	if !strings.ContainsFunc(s, isEscapable) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isEscapable(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isEscapable(r rune) bool {
	return r != '\t' && (r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029)
}

// rotatingFile is an append-only file that is renamed to "<path>.1" when it would
// grow beyond max bytes.
type rotatingFile struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func openRotating(path string, max int64) (*rotatingFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	var size int64
	if fi, err := f.Stat(); err == nil {
		size = fi.Size()
	}
	return &rotatingFile{path: path, max: max, f: f, size: size}, nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.max {
		r.rotate()
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate moves the current file to "<path>.1" and starts a new one. If the rename
// fails (Windows: another process has the file open) it keeps appending to the
// current file and tries again after another max bytes.
func (r *rotatingFile) rotate() {
	_ = r.f.Close()
	_ = os.Remove(r.path + ".1")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if err := os.Rename(r.path, r.path+".1"); err == nil {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(r.path, flags, 0o600)
	if err != nil {
		r.f = nil // logging to the file stops; the mirror (if any) still works
		return
	}
	r.f, r.size = f, 0
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// ---- token and runtime.json ----

// randomHex returns n random bytes as lowercase hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (it panics on catastrophic errors)
	return hex.EncodeToString(b)
}

// validToken reports whether t looks like a UI token (32 random bytes, hex).
func validToken(t string) bool {
	if len(t) != 64 {
		return false
	}
	_, err := hex.DecodeString(t)
	return err == nil && strings.ToLower(t) == t
}

// loadOrCreateToken returns the persisted UI token, creating it (0600) when it is
// missing or malformed. Reusing it across restarts lets open windows reconnect.
func loadOrCreateToken(dir string) (string, error) {
	path := filepath.Join(dir, tokenFileName)
	if data, err := os.ReadFile(path); err == nil {
		if t := strings.TrimSpace(string(data)); validToken(t) {
			return t, nil
		}
	}
	t := randomHex(32)
	if err := config.WriteFileAtomic(path, []byte(t+"\n"), 0o600); err != nil {
		return "", err
	}
	return t, nil
}

// RuntimeInfo is the content of runtime.json, which tells new invocations how to
// reach the running instance.
type RuntimeInfo struct {
	PID       int       `json:"pid"`
	UIPort    int       `json:"ui_port"`
	Token     string    `json:"token"`
	PeerPort  int       `json:"peer_port"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
}

// ReadRuntime reads <dir>/runtime.json.
func ReadRuntime(dir string) (RuntimeInfo, error) {
	var info RuntimeInfo
	data, err := os.ReadFile(filepath.Join(dir, runtimeFileName))
	if err != nil {
		return info, err
	}
	if len(data) > 64<<10 {
		return info, errors.New("runtime.json is too large")
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return info, fmt.Errorf("runtime.json: %w", err)
	}
	return info, nil
}

// writeRuntime (re)writes runtime.json for this process.
func (a *App) writeRuntime() {
	info := RuntimeInfo{
		PID:       os.Getpid(),
		UIPort:    a.uiPort,
		Token:     a.token,
		PeerPort:  int(a.peerPort.Load()),
		Version:   version.Version,
		StartedAt: a.startedAt.UTC(),
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err == nil {
		err = config.WriteFileAtomic(filepath.Join(a.dir, runtimeFileName), append(data, '\n'), 0o600)
	}
	if err != nil {
		a.logf("writing runtime.json: %v", err)
		return
	}
	a.wroteRuntime.Store(true)
}

// removeRuntime deletes runtime.json if it still describes this process (a newer
// instance may already have replaced it).
func (a *App) removeRuntime() {
	if !a.wroteRuntime.Swap(false) {
		return
	}
	if info, err := ReadRuntime(a.dir); err == nil && info.PID != os.Getpid() {
		return
	}
	if err := os.Remove(filepath.Join(a.dir, runtimeFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.logf("removing runtime.json: %v", err)
	}
}

// ---- listening ----

// listenUI binds 127.0.0.1:port. A busy specific port is retried for up to retry
// (a previous instance may still be releasing it) before an OS-assigned port is used.
func listenUI(port int, retry time.Duration) (net.Listener, error) {
	if port <= 0 {
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(retry)
	for {
		ln, err := net.Listen("tcp4", addr)
		if err == nil {
			return ln, nil
		}
		if !isAddrInUse(err) || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return net.Listen("tcp4", "127.0.0.1:0")
}

// isAddrInUse reports EADDRINUSE (unix) / WSAEADDRINUSE (Windows).
func isAddrInUse(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	errno, ok := errors.AsType[syscall.Errno](err)
	return ok && errno == 10048 // WSAEADDRINUSE
}

// ensureWritableDir creates dir if needed and checks that files can be created in it.
func ensureWritableDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the folder must be an absolute path (got %q)", dir)
	}
	if fi, err := os.Stat(dir); err == nil && !fi.IsDir() {
		return fmt.Errorf("%s is a file, not a folder", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("can't create %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".chimeralink-write-test-*")
	if err != nil {
		return fmt.Errorf("ChimeraLink can't save files in %s: %w", dir, err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// ---- environment ----

// computeInstallState caches install-related environment facts.
func (a *App) computeInstallState() {
	installed := a.sys.isInstalled()
	canInstall := a.sys.installLocation() != "" && !installed
	pick := nativePickAvailable(a.mode)
	a.mu.Lock()
	a.installed, a.canSelfInstall, a.nativePick = installed, canInstall, pick
	a.mu.Unlock()
}

// nativePickAvailable reports whether POST /api/local/pick can show a native picker.
func nativePickAvailable(mode Mode) bool {
	if mode != ModeBrowser {
		return false
	}
	switch runtime.GOOS {
	case "windows", "darwin":
		return true
	case "linux":
		for _, tool := range []string{"zenity", "kdialog"} {
			if _, err := exec.LookPath(tool); err == nil {
				return true
			}
		}
	}
	return false
}

// env builds the Env view.
func (a *App) env() Env {
	firstRun := !a.store.Get().FirstRunDone
	a.mu.Lock()
	warnings := slices.Clone(a.warnings)
	if a.discWarning != "" {
		warnings = append(warnings, a.discWarning)
	}
	e := Env{
		OS:             a.osName,
		Shell:          string(a.mode),
		Version:        version.Version,
		Instance:       a.instance,
		UIPort:         a.uiPort,
		PeerPort:       int(a.peerPort.Load()),
		FirstRun:       firstRun,
		CanSelfInstall: a.canSelfInstall,
		Installed:      a.installed,
		NativePick:     a.nativePick,
		Networking:     a.networking.Load(),
		// systemd sets INVOCATION_ID for every unit it starts.
		Service: a.mode == ModeHeadless && os.Getenv("INVOCATION_ID") != "",
		Blender: a.hasBlender,
	}
	a.mu.Unlock()
	if warnings == nil {
		warnings = []string{}
	}
	e.Warnings = warnings
	return e
}

// refreshWarnings recomputes the network warnings (may take a second or two) and
// emits "env" if they changed.
func (a *App) refreshWarnings() []string {
	w := a.sys.networkWarnings()
	if w == nil {
		w = []string{}
	}
	a.mu.Lock()
	changed := !slices.Equal(w, a.warnings)
	a.warnings = w
	a.mu.Unlock()
	if changed {
		a.markDirty(dirtyEnv)
	}
	return w
}

func (a *App) refreshWarningsAsync() {
	a.goBackground(func() { a.refreshWarnings() })
}

// shellOwnsLoginItem reports whether the macOS shell manages launch at login.
func (a *App) shellOwnsLoginItem() bool {
	return a.mode == ModeShell && a.goos == "darwin"
}

// reconcileLaunchAtLogin brings the stored launch_at_login and the OS login item
// together at startup, in every mode (Linux and Windows; not during Windows first-run
// setup). The OS state is the truth: a login item that exists (for example one that
// `chimeralink install` added) turns the setting on; a setting that is on while the login
// item is missing (for example after the executable moved during self-install)
// registers it again. macOS is left alone: the shell owns the login item there.
func (a *App) reconcileLaunchAtLogin() {
	if a.ephemeral || a.goos == "darwin" {
		return
	}
	a.mu.Lock()
	setup := a.setupMode
	a.mu.Unlock()
	if setup {
		return
	}
	a.firstRunMu.Lock() // serialised with the settings PATCH and first-run setup
	defer a.firstRunMu.Unlock()
	on, stored := a.sys.launchAtLogin(), a.store.Get().LaunchAtLogin
	switch {
	case on && !stored:
		if _, err := a.store.Update(func(s *config.Settings) { s.LaunchAtLogin = true }); err != nil {
			a.logf("saving launch at login: %v", err)
		}
	case !on && stored:
		if err := a.sys.setLaunchAtLogin(true); err != nil && !errors.Is(err, platform.ErrUnsupported) {
			a.logf("re-registering launch at login: %v", err)
		}
	}
}
