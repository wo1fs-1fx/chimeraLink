// Package app wires ChimeraLink together: device identity, settings, the peer HTTPS
// server and client, the transfer manager, discovery, OS integration and the tray.
// It serves the local web UI and its API (HTTP + Server-Sent Events) on 127.0.0.1,
// speaks the macOS shell protocol, runs the optional "Get ChimeraLink" download page and
// provides the client used for single-instance handoff (docs/SPEC.md §4–§6).
package app

import (
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/discovery"
	"chimeralink/internal/identity"
	"chimeralink/internal/peer"
	"chimeralink/internal/platform"
	"chimeralink/internal/protocol"
	"chimeralink/internal/render"
	"chimeralink/internal/transfer"
	"chimeralink/internal/tray"
	"chimeralink/internal/version"
)

// Mode selects how the core presents itself.
type Mode string

const (
	// ModeBrowser shows a tray icon (Windows/Linux) and opens the UI in a chromeless
	// browser window. On macOS (developer use) it runs without a tray.
	ModeBrowser Mode = "browser"
	// ModeShell is hosted by the macOS Swift shell (serve --shell=mac): protocol lines
	// on stdout, shutdown when stdin reaches EOF.
	ModeShell Mode = "mac"
	// ModeHeadless has no tray and no window; incoming requests are printed.
	ModeHeadless Mode = "headless"
)

// AnyPort requests an OS-assigned port in Options.Port and Options.UIPort.
const AnyPort = -1

// Files in the config directory.
const (
	historyFileName = "history.json"
	logFileName     = "chimeralink.log"
)

// Options configures an App.
type Options struct {
	// ConfigDir holds identity.pem, config.json, history.json, ui-token, runtime.json
	// and chimeralink.log. Required.
	ConfigDir string
	// Mode defaults to ModeBrowser.
	Mode Mode
	// NoWindow starts without opening the UI window (--background, --no-window).
	NoWindow bool
	// Verbose mirrors the log to Stderr (always done in shell and headless modes).
	Verbose bool
	// Port is the peer TCP port, also used as the discovery UDP port. 0 means the
	// settings value or protocol.DefaultPort. AnyPort gives the peer server an
	// OS-assigned port while discovery keeps the configured UDP port.
	Port int
	// UIPort is the preferred local UI port: 0 means the settings value or
	// protocol.DefaultUIPort (falling back to an OS-assigned port when busy); AnyPort
	// always uses an OS-assigned port.
	UIPort int
	// Name, DownloadDir and Receive are saved to the settings at startup when set.
	Name        string
	DownloadDir string
	Receive     protocol.ReceiveMode
	// ExtraTargets are additional unicast discovery destinations ("ip:port").
	ExtraTargets []string
	// Stage lists local paths to stage right after startup.
	Stage []string
	// Ephemeral creates a short-lived core for CLI sends: no local UI server, no
	// runtime.json, no tray, window or notifications, receive mode forced to "off",
	// a peer server on an OS-assigned port and no automatic subnet scan. It uses the
	// config directory read-only: it does not take the core lock and writes no
	// config.json, history.json, log or runtime file (only a missing identity.pem is
	// created, see ephemeralIdentity), so it can run next to a full core.
	Ephemeral bool
	// Discovery options for tests (see discovery.Options).
	Loopback    bool
	NoMulticast bool
	NoBroadcast bool
	NoAutoScan  bool
	// Stdout receives the shell protocol (ModeShell) and headless output. Default
	// os.Stdout.
	Stdout io.Writer
	// Stdin is the shell's lifetime pipe in ModeShell (EOF quits). Default os.Stdin.
	Stdin io.Reader
	// Stderr receives mirrored log lines. Default os.Stderr.
	Stderr io.Writer

	sys          *osFuncs                             // OS integration override (tests)
	newDiscovery func(discovery.Options) discoveryAPI // discovery override (tests)
	renderDir    string                               // render work folder override (tests)
}

// transferAPI is the part of *transfer.Manager the app uses.
type transferAPI interface {
	SendPaths(peerID string, paths []string) (string, error)
	SendText(peerID string, text string) (string, error)
	SendBrowser(peerID string, files []protocol.FileEntry) (string, error)
	SupplyBrowserFile(ctx context.Context, transferID string, index int, body io.Reader) error
	Accept(transferID string, trust bool) error
	Decline(transferID string) error
	Cancel(transferID string) error
	Get(transferID string) (transfer.Snapshot, bool)
	List() []transfer.Snapshot
	ClearFinished()
	ActiveCount() int
	PendingCount() int
	Close()
}

// discoveryAPI is the part of *discovery.Service the app uses.
type discoveryAPI interface {
	Start(ctx context.Context) error
	Close() error
	Peers() []discovery.Peer
	Lookup(id string) (discovery.Peer, bool)
	AnnounceNow()
	Refresh()
	AddManual(ctx context.Context, addr string) (discovery.Peer, error)
	RemoveManual(addr string)
	SetManual(addrs []string)
	Learn(info protocol.DeviceInfo, remoteIP string)
	Stats() discovery.Stats
}

// peerServer is the part of *peer.Server the app uses.
type peerServer interface {
	Start(port int) (int, error)
	Close() error
}

var (
	_ transferAPI  = (*transfer.Manager)(nil)
	_ discoveryAPI = (*discovery.Service)(nil)
	_ peerServer   = (*peer.Server)(nil)
)

// App is a running ChimeraLink core. Create it with New, then call Run (or, for
// embedded use such as the CLI's ephemeral core, use its methods and Close it).
type App struct {
	opts      Options
	mode      Mode
	dir       string
	ephemeral bool
	// relaunched is set when this process was started by a first-run self-install
	// (the old window may be waiting to reconnect to the same UI port).
	relaunched bool
	sys        *osFuncs
	log        *logger
	osName     protocol.Platform
	kind       string
	startedAt  time.Time
	// instance identifies this core process (Env.Instance): 16 random hex characters.
	instance string
	// goos is runtime.GOOS; tests change it to exercise another OS's login-item rules.
	goos string

	coreLock   *FileLock // <configDir>/core.lock (nil for ephemeral cores)
	store      *config.Store
	selfID     string
	client     *peer.Client // nil in unit tests
	mgr        transferAPI
	server     peerServer
	disc       discoveryAPI
	localAddrs func() []discovery.InterfaceAddr

	finder  *render.Finder   // Blender on this computer
	helper  *render.Helper   // renders for other devices; nil in ephemeral cores
	renders *render.Requests // render jobs this computer started

	hub   *hub
	shell *shellConn // nil unless ModeShell
	share *shareServer

	token  string
	uiPort int
	uiSrv  *http.Server
	// uiInherited is set when the UI listener came from systemd's chimeralink.socket
	// (socket activation, activation.go).
	uiInherited bool
	// quitAsked is set when the core quits because someone asked it to (the window,
	// `chimeralink quit`, the tray), not because it was stopped (a signal).
	quitAsked atomic.Bool
	launch    launchCodes // single-use window codes (launch.go)
	// When refused local API connections were last logged (unix ns; at most once a
	// minute each): another local user's, one from a non-loopback address, one whose
	// owner couldn't be checked.
	foreignLogAt     atomic.Int64
	offLoopbackLogAt atomic.Int64
	unknownLogAt     atomic.Int64

	// ctx is cancelled when shutdown starts; it is the base of every local API request.
	ctx    context.Context
	cancel context.CancelFunc

	netMu         sync.Mutex // serialises startNetworking
	peerPort      atomic.Int32
	discPort      int
	discCancel    context.CancelFunc
	networking    atomic.Bool
	serverStarted atomic.Bool
	discStarted   atomic.Bool
	closing       atomic.Bool
	wroteRuntime  atomic.Bool

	quitCh    chan struct{}
	quitOnce  sync.Once
	closeOnce sync.Once
	loopStop  chan struct{}
	loops     sync.WaitGroup // event, sync and UI server goroutines
	bg        sync.WaitGroup // short-lived background work (notifications, windows)

	events    eventQueue
	dirtyMu   sync.Mutex
	dirtyBits dirtyFlags
	dirtySig  chan struct{}

	stageMu sync.Mutex // guards staged and orders "staged" events
	staged  *StagedView

	pickMu     sync.Mutex // one native picker at a time
	firstRunMu sync.Mutex
	outMu      sync.Mutex // headless stdout

	mu             sync.Mutex // guards the fields below
	hasBlender     bool       // Blender was found on this computer (Env.Blender)
	warnings       []string
	discWarning    string
	lastBadge      int
	busy           bool
	windowOpenedAt time.Time
	installed      bool
	canSelfInstall bool
	nativePick     bool
	setupMode      bool
}

// New builds and starts a ChimeraLink core from opts: it loads (or creates) the identity
// and settings, starts the local UI server, the peer server and discovery (unless
// Windows first-run setup defers networking) and writes runtime.json. Call Run to
// present the UI and block, or Close to stop.
func New(opts Options) (*App, error) {
	a, err := newBase(opts)
	if err != nil {
		return nil, err
	}
	if err := a.attachEngine(); err != nil {
		_ = a.Close()
		return nil, err
	}
	if err := a.start(); err != nil {
		_ = a.Close()
		return nil, err
	}
	return a, nil
}

// newBase creates everything that does not touch the network: config directory and
// core lock, logging, settings and the event plumbing.
func newBase(opts Options) (*App, error) {
	if opts.ConfigDir == "" {
		return nil, errors.New("no config directory given")
	}
	dir, err := filepath.Abs(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("config directory: %w", err)
	}
	if opts.Mode == "" {
		opts.Mode = ModeBrowser
	}
	switch opts.Mode {
	case ModeBrowser, ModeShell, ModeHeadless:
	default:
		return nil, fmt.Errorf("unknown mode %q", opts.Mode)
	}
	var coreLock *FileLock
	if !opts.Ephemeral {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("creating the config directory: %w", err)
		}
		// One full core per config directory (SPEC §8.3); taken before anything in
		// the directory is read or written.
		if coreLock, err = acquireCoreLock(dir); err != nil {
			return nil, err
		}
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	sys := opts.sys
	if sys == nil {
		sys = defaultOS()
	}

	relaunched := os.Getenv(relaunchEnv) != ""
	_ = os.Unsetenv(relaunchEnv) // don't pass it on to processes we start

	ctx, cancel := context.WithCancel(context.Background())
	a := &App{
		opts:       opts,
		mode:       opts.Mode,
		dir:        dir,
		ephemeral:  opts.Ephemeral,
		relaunched: relaunched,
		sys:        sys,
		osName:     platform.OS(),
		startedAt:  time.Now(),
		instance:   randomHex(8),
		goos:       runtime.GOOS,
		localAddrs: discovery.LocalAddrs,
		ctx:        ctx,
		cancel:     cancel,
		quitCh:     make(chan struct{}),
		loopStop:   make(chan struct{}),
		dirtySig:   make(chan struct{}, 1),
		hub:        newHub(),
		coreLock:   coreLock,
	}
	a.events.init()
	var mirror io.Writer
	if opts.Verbose || (!opts.Ephemeral && opts.Mode != ModeBrowser) {
		mirror = opts.Stderr
	}
	logPath := filepath.Join(dir, logFileName)
	if opts.Ephemeral {
		logPath = "" // the running core (if any) owns chimeralink.log and its rotation
	}
	a.log = newLogger(logPath, mirror)
	if a.mode == ModeShell {
		a.shell = newShellConn(opts.Stdout)
	}
	a.share = newShareServer(a)
	a.kind = platform.DeviceKind()

	openStore := config.Open
	if opts.Ephemeral {
		openStore = config.OpenReadOnly
	}
	store, err := openStore(dir, a.defaultSettings())
	if err != nil {
		_ = a.Close()
		return nil, err
	}
	a.store = store
	if err := a.applyOverrides(); err != nil {
		_ = a.Close()
		return nil, err
	}
	store.OnChange(a.onSettingsChanged)
	return a, nil
}

// defaultSettings returns the settings used when no config.json exists yet.
func (a *App) defaultSettings() config.Settings { return DefaultSettings() }

// defaultDownloadDir is the OS Downloads folder, with fallbacks so it is always an
// absolute path.
func defaultDownloadDir() string {
	if d := platform.DefaultDownloadDir(); d != "" && filepath.IsAbs(d) {
		return d
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return filepath.Join(home, "Downloads")
	}
	return filepath.Join(os.TempDir(), "ChimeraLink Downloads")
}

// applyOverrides saves the --name / --download-dir / --receive options.
func (a *App) applyOverrides() error {
	o := a.opts
	if o.Name == "" && o.DownloadDir == "" && o.Receive == "" {
		return nil
	}
	if o.Name != "" {
		if err := checkOwnName(o.Name); err != nil {
			return fmt.Errorf("invalid setting: %w", err)
		}
	}
	if o.DownloadDir != "" && !a.ephemeral { // ephemeral cores never receive
		if err := ensureWritableDir(o.DownloadDir); err != nil {
			return err
		}
	}
	_, err := a.store.Update(func(s *config.Settings) {
		if o.Name != "" {
			s.DeviceName = o.Name
		}
		if o.DownloadDir != "" {
			s.DownloadDir = o.DownloadDir
		}
		if o.Receive != "" {
			s.ReceiveMode = o.Receive
		}
	})
	if err != nil {
		return fmt.Errorf("invalid setting: %w", err)
	}
	return nil
}

// attachEngine creates the identity-bound components: peer client and server,
// transfer manager and discovery (full and ephemeral cores alike).
func (a *App) attachEngine() error {
	var id *identity.Identity
	var err error
	if a.ephemeral {
		id, err = a.ephemeralIdentity()
	} else {
		id, err = identity.LoadOrCreate(a.dir)
	}
	if err != nil {
		return fmt.Errorf("loading this device's identity: %w", err)
	}
	signer, err := identitySigner(id)
	if err != nil {
		return fmt.Errorf("loading this device's identity: %w", err)
	}
	a.selfID = id.ID
	a.client = peer.NewClient(id)

	var policy transfer.Policy = a.store.Policy()
	historyFile := filepath.Join(a.dir, historyFileName)
	if a.ephemeral {
		policy = receiveOffPolicy{policy}
		historyFile = "" // the history belongs to the full core
	}
	mgr := transfer.NewManager(transfer.Options{
		Identity:      id,
		Client:        a.client,
		Policy:        policy,
		Self:          a.selfInfo,
		Lookup:        a.lookupPeer,
		OnEvent:       a.onTransferEvent,
		OnPeerContact: a.onPeerContact,
		HistoryFile:   historyFile,
		Logf:          a.logf,
	})
	a.mgr = mgr
	server := peer.NewServer(id, mgr, a.logf)
	a.attachRender(id.ID, server)
	a.server = server
	a.discPort = a.configuredPort()
	newDiscovery := a.opts.newDiscovery
	if newDiscovery == nil {
		newDiscovery = func(o discovery.Options) discoveryAPI { return discovery.New(o) }
	}
	a.disc = newDiscovery(discovery.Options{
		Port:         a.discPort,
		Self:         a.selfInfo,
		Signer:       signer,            // announcements and byes are signed with the identity key
		Keep:         a.store.IsTrusted, // trusted devices stay in a full peer table (cheap, no discovery calls)
		Probe:        a.probe,
		OnChange:     func() { a.markDirty(dirtyPeers) },
		Logf:         a.logf,
		ExtraTargets: a.opts.ExtraTargets,
		Loopback:     a.opts.Loopback,
		NoMulticast:  a.opts.NoMulticast,
		NoBroadcast:  a.opts.NoBroadcast,
		NoAutoScan:   a.opts.NoAutoScan || a.ephemeral,
	})
	return nil
}

// attachRender creates the Blender finder, the render requests and (in a full core)
// the helper that serves other devices' render jobs (docs/SPEC.md §9).
func (a *App) attachRender(selfID string, server *peer.Server) {
	a.finder = render.NewFinder(a.store.BlenderPath)
	dir := a.opts.renderDir
	if dir == "" {
		var err error
		if dir, err = render.WorkDir(selfID); err != nil {
			dir = filepath.Join(a.dir, "render")
			a.logf("render: no cache folder (%v); using %s", err, dir)
		}
	}
	var local render.Client
	if !a.ephemeral {
		a.helper = render.NewHelper(render.HelperOptions{
			Finder:   a.finder,
			Policy:   a.store,
			WorkDir:  dir,
			PeerName: a.deviceName,
			SelfID:   selfID,
			OnEvent:  a.onHelperEvent,
			Logf:     a.logf,
		})
		a.helper.Start() // before the peer server answers anything
		server.SetRenderHandler(a.helper)
		local = a.helper.LocalClient(selfID)
	}
	a.renders = render.NewRequests(render.RequestsOptions{
		Finder:      a.finder,
		Client:      a.client,
		Local:       local,
		SelfID:      selfID,
		Self:        func() (string, protocol.Platform) { return a.store.DeviceName(), a.osName },
		Lookup:      a.lookupPeer,
		IsTrusted:   a.store.IsTrusted,
		DownloadDir: a.store.DownloadDir,
		WorkDir:     dir,
		OnChange:    a.onRenderChange,
		Logf:        a.logf,
	})
	if !a.ephemeral {
		a.renders.CleanStale()
	}
}

// identitySigner returns the identity's private key, which signs this device's
// discovery datagrams (docs/SPEC.md §2.2): the SHA-256 of its public key's SPKI DER
// is the device ID.
func identitySigner(id *identity.Identity) (crypto.Signer, error) {
	signer, ok := id.Certificate.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, errors.New("the identity key can't sign")
	}
	der, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return nil, fmt.Errorf("the identity key: %w", err)
	}
	if sum := sha256.Sum256(der); hex.EncodeToString(sum[:]) != id.ID {
		return nil, errors.New("the identity key doesn't match the device ID")
	}
	return signer, nil
}

// receiveOffPolicy declines every incoming offer (ephemeral CLI cores).
type receiveOffPolicy struct{ transfer.Policy }

func (receiveOffPolicy) ReceiveMode() protocol.ReceiveMode { return protocol.ReceiveOff }

// configuredPort is the peer/discovery port from the options or the settings.
func (a *App) configuredPort() int {
	if a.opts.Port > 0 {
		return a.opts.Port
	}
	if p := a.store.Get().Port; p > 0 {
		return p
	}
	return protocol.DefaultPort
}

// peerListenPort is the TCP port requested from the peer server (0 = any).
func (a *App) peerListenPort() int {
	if a.opts.Port == AnyPort || a.ephemeral {
		return 0
	}
	return a.configuredPort()
}

// uiListenPort is the preferred local UI port (0 = any).
func (a *App) uiListenPort() int {
	switch {
	case a.opts.UIPort == AnyPort:
		return 0
	case a.opts.UIPort > 0:
		return a.opts.UIPort
	}
	if p := a.store.Get().UIPort; p > 0 {
		return p
	}
	return protocol.DefaultUIPort
}

// start launches the servers and background loops.
func (a *App) start() error {
	a.startLoops()
	a.computeInstallState()
	if !a.ephemeral {
		if err := a.startUI(); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.setupMode = a.needsSetupMode()
	setup := a.setupMode
	a.mu.Unlock()
	if setup {
		a.logf("first run outside the install location: networking starts after setup")
	} else if err := a.startNetworking(); err != nil {
		return err
	}
	if !a.ephemeral {
		a.writeRuntime()
		a.refreshWarningsAsync()
		a.reconcileLaunchAtLogin()
		a.goBackground(a.refreshBlender)
	}
	if len(a.opts.Stage) > 0 {
		if _, err := a.Stage(a.opts.Stage); err != nil {
			a.logf("staging %d item(s) at startup: %v", len(a.opts.Stage), err)
		}
	}
	uiFrom := ""
	if a.uiInherited {
		uiFrom = " (socket of systemd's chimeralink.socket)"
	}
	a.logf("ChimeraLink %s started: mode %s, device %q (%s), peer port %d, UI port %d%s, config %s",
		version.Version, a.mode, a.store.DeviceName(), identity.ShortID(a.selfID), a.peerPort.Load(), a.uiPort, uiFrom, a.dir)
	return nil
}

// needsSetupMode reports whether networking must wait for the Windows first-run
// setup (running from Downloads before being installed).
func (a *App) needsSetupMode() bool {
	return !a.ephemeral && a.mode == ModeBrowser && runtime.GOOS == "windows" &&
		!a.store.Get().FirstRunDone && !a.sys.isInstalled()
}

// startUI creates the UI token and serves the local UI/API on 127.0.0.1.
func (a *App) startUI() error {
	token, err := loadOrCreateToken(a.dir)
	if err != nil {
		return fmt.Errorf("creating the UI token: %w", err)
	}
	a.token = token
	// Whether "owner unknown" is suspicious on this system is settled now, before the
	// first connection, so that no client can influence it (the result is cached).
	if a.sys.loopbackPeerUIDWorks != nil && !a.sys.loopbackPeerUIDWorks() && a.goos == "linux" {
		a.logf("local api: this system doesn't tell which user opens a connection, so other accounts of this computer that have the UI token aren't refused")
	}
	ln := a.inheritUIListener() // the Linux service: the socket of chimeralink.socket
	if ln != nil {
		a.uiInherited = true
	} else {
		retry := uiPortRetry
		if a.relaunched {
			retry = relaunchPortRetry
		}
		if ln, err = listenUI(a.uiListenPort(), retry); err != nil {
			return fmt.Errorf("starting the local UI server: %w", err)
		}
	}
	a.uiPort = ln.Addr().(*net.TCPAddr).Port
	if want := a.uiListenPort(); a.uiInherited && want > 0 && want != a.uiPort {
		// `chimeralink install` writes the socket's port from config.json's ui_port only:
		// a --ui-port in the service's command line never moves it.
		a.logf(`local UI: systemd's chimeralink.socket holds port %d, so ChimeraLink uses it instead of port %d (to move the socket, set "ui_port": %d in %s, then run chimeralink install)`,
			a.uiPort, want, want, filepath.Join(a.dir, config.FileName))
	}
	a.uiSrv = &http.Server{
		Handler:           a.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          a.log.std("local api: "),
		BaseContext:       func(net.Listener) context.Context { return a.ctx },
		ConnContext:       a.connContext, // which local user opened the connection (peerCheck)
	}
	a.loops.Go(func() {
		if err := a.uiSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.logf("local api server stopped: %v", err)
		}
	})
	return nil
}

// startNetworking starts the peer server and discovery (once).
func (a *App) startNetworking() error {
	a.netMu.Lock()
	defer a.netMu.Unlock()
	if a.networking.Load() {
		return nil
	}
	if a.closing.Load() {
		return errors.New("ChimeraLink is shutting down")
	}
	port, err := a.server.Start(a.peerListenPort())
	if err != nil {
		return fmt.Errorf("starting the peer server: %w", err)
	}
	a.serverStarted.Store(true)
	a.peerPort.Store(int32(port))

	ctx, cancel := context.WithCancel(context.Background())
	a.discCancel = cancel
	if err := a.disc.Start(ctx); err != nil {
		a.logf("discovery could not start: %v", err)
		a.mu.Lock()
		a.discWarning = "Automatic discovery isn't working on this computer (" + err.Error() +
			"). You can still add devices by IP address."
		a.mu.Unlock()
	} else {
		a.discStarted.Store(true)
		a.disc.SetManual(a.store.Get().ManualPeers)
	}
	a.networking.Store(true)
	a.markDirty(dirtySelf | dirtyEnv | dirtyPeers)
	return nil
}

// selfInfo is this device's current DeviceInfo.
func (a *App) selfInfo() protocol.DeviceInfo {
	receive := a.store.ReceiveMode()
	if a.ephemeral {
		receive = protocol.ReceiveOff
	}
	return protocol.DeviceInfo{
		ID:       a.selfID,
		Name:     a.store.DeviceName(),
		Platform: a.osName,
		Kind:     a.kind,
		Version:  version.Version,
		Protocol: protocol.Version,
		Port:     int(a.peerPort.Load()),
		Receive:  receive,
	}
}

// lookupPeer implements transfer.Options.Lookup over discovery.
func (a *App) lookupPeer(id string) (protocol.DeviceInfo, []string, bool) {
	if !a.discStarted.Load() {
		return protocol.DeviceInfo{}, nil, false
	}
	p, ok := a.disc.Lookup(id)
	if !ok || len(p.Addrs) == 0 {
		return protocol.DeviceInfo{}, nil, false
	}
	return p.Info, slices.Clone(p.Addrs), true
}

// probe implements discovery.Options.Probe.
func (a *App) probe(ctx context.Context, addr string) (protocol.DeviceInfo, error) {
	return a.client.Info(ctx, addr, "")
}

// onPeerContact teaches discovery about devices that sent us an offer that was
// admitted (shown as a prompt or accepted).
func (a *App) onPeerContact(info protocol.DeviceInfo, remoteIP string) {
	if a.discStarted.Load() {
		a.disc.Learn(info, remoteIP)
	}
}

// onSettingsChanged reacts to every settings change (called by the store in change
// order, outside its locks).
func (a *App) onSettingsChanged(old, cur config.Settings) {
	flags := dirtySettings
	if old.DeviceName != cur.DeviceName || old.ReceiveMode != cur.ReceiveMode {
		flags |= dirtySelf
		if a.discStarted.Load() {
			a.disc.AnnounceNow()
		}
	}
	if old.ReceiveMode != cur.ReceiveMode {
		a.sys.traySetReceiveMode(cur.ReceiveMode)
		if a.shell != nil {
			a.shell.send(shellReceiveMode{Type: "receive_mode", Mode: cur.ReceiveMode})
		}
	}
	if !slices.EqualFunc(old.TrustedDevices, cur.TrustedDevices, func(x, y config.TrustedDevice) bool { return x.ID == y.ID }) {
		flags |= dirtyPeers
	}
	if old.FirstRunDone != cur.FirstRunDone {
		flags |= dirtyEnv
	}
	if old.BlenderPath != cur.BlenderPath && a.finder != nil {
		a.finder.Forget()
		a.goBackground(a.refreshBlender)
	}
	if old.RenderEnabled != cur.RenderEnabled && a.helper != nil {
		a.helper.SettingsChanged()
	}
	a.markDirty(flags)
}

// Run presents the app according to its mode and blocks until ctx is done, the user
// quits (UI, tray, CLI), the macOS shell closes stdin or Close is called. It then
// shuts down gracefully. In ModeBrowser with a tray it must be called from the main
// goroutine.
func (a *App) Run(ctx context.Context) error {
	defer a.Close()
	switch {
	case a.ephemeral:
		a.waitForQuit(ctx)
	case a.mode == ModeShell:
		a.shell.send(shellReady{Type: "ready", Port: a.uiPort, Token: a.token, URL: a.UIURL()})
		a.watchStdin()
		a.waitForQuit(ctx)
	case a.mode == ModeHeadless:
		a.printBanner()
		a.waitForQuit(ctx)
	default:
		if a.openWindowAtStart() {
			a.show()
		}
		if a.useTray() {
			a.runTray(ctx)
		} else {
			a.waitForQuit(ctx)
		}
	}
	return nil
}

// openWindowAtStart decides whether browser mode opens its window immediately.
func (a *App) openWindowAtStart() bool {
	if !a.store.Get().FirstRunDone {
		return true // setup needs the window
	}
	if a.relaunched && a.uiPort != a.uiListenPort() {
		// Relaunched after self-install but the old window's port was not free: the
		// old window cannot reconnect, so open a new one.
		return true
	}
	return !a.opts.NoWindow
}

// useTray reports whether a tray icon is shown.
func (a *App) useTray() bool {
	return a.mode == ModeBrowser && runtime.GOOS != "darwin" && tray.Supported()
}

// runTray shows the tray icon on the calling (main) goroutine until quit.
func (a *App) runTray(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
		case <-a.quitCh:
		}
		tray.Quit()
	}()
	tray.Run(tray.Callbacks{
		OnOpen:          func() { go a.show() },
		OnSendFiles:     func() { go a.pickAndStageFromTray() },
		OnOpenDownloads: func() { go a.openDownloadDirLogged() },
		OnReceiveMode:   func(m protocol.ReceiveMode) { go a.setReceiveMode(m) },
		OnQuit:          func() { go a.quitOnRequest() },
	}, a.store.ReceiveMode())
	a.requestQuit()
}

// watchStdin quits when the macOS shell closes our stdin. The reader goroutine
// ends with the process if stdin never closes.
func (a *App) watchStdin() {
	go func() {
		_, err := io.Copy(io.Discard, a.opts.Stdin)
		if err != nil {
			a.logf("reading the shell pipe: %v", err)
		}
		a.logf("the shell closed its pipe; quitting")
		a.requestQuit()
	}()
}

// waitForQuit blocks until ctx is done or a quit was requested.
func (a *App) waitForQuit(ctx context.Context) {
	select {
	case <-ctx.Done():
		a.logf("stop signal received")
	case <-a.quitCh:
	}
}

// requestQuit asks Run to return (idempotent).
func (a *App) requestQuit() {
	a.quitOnce.Do(func() { close(a.quitCh) })
}

// quitOnRequest quits because someone asked ChimeraLink to: POST /api/local/quit (the
// window, `chimeralink quit`) or the tray's Quit. Unlike a stop (a signal, `systemctl
// --user stop|restart`), such a quit also stops systemd's chimeralink.socket when the UI
// listener came from it (stopUISocketOnQuit).
func (a *App) quitOnRequest() {
	a.quitAsked.Store(true)
	a.requestQuit()
}

// stopUISocketWait bounds how long a quit waits for chimeralink.socket to stop (a variable
// so tests can shorten it): `chimeralink quit` waits for the core to go away.
var stopUISocketWait = 5 * time.Second

// stopUISocketOnQuit runs first in the shutdown of a core that quits on request while
// it serves the socket of systemd's chimeralink.socket (socket activation): it stops that socket
// unit (best effort, logged), so the next connection to the port, from a window that
// reconnects for example, doesn't start the service again. A crash or a restart keeps
// the socket: connections wait in its backlog until the core is back.
func (a *App) stopUISocketOnQuit() {
	if !a.uiInherited || !a.quitAsked.Load() || a.sys.stopUISocket == nil {
		return
	}
	done := make(chan error, 1)
	go func() { done <- a.sys.stopUISocket() }()
	select {
	case err := <-done:
		if err != nil {
			a.logf("couldn't stop chimeralink.socket: %v; a connection to port %d may start ChimeraLink again", err, a.uiPort)
			return
		}
		a.logf("stopped chimeralink.socket: ChimeraLink stays off until it is started again")
	case <-time.After(stopUISocketWait):
		a.logf("chimeralink.socket didn't stop within %v; quitting anyway (a connection to port %d may start ChimeraLink again)", stopUISocketWait, a.uiPort)
	}
}

// Done is closed when the app has been asked to quit.
func (a *App) Done() <-chan struct{} { return a.quitCh }

// Close shuts everything down gracefully (idempotent): runtime.json is removed, the
// share and UI servers stop, discovery says goodbye, transfers are cancelled and
// history saved, the peer server closes, keep-awake is released and the tray quits.
func (a *App) Close() error {
	a.closeOnce.Do(a.shutdown)
	return nil
}

func (a *App) shutdown() {
	a.closing.Store(true)
	a.requestQuit()
	a.logf("shutting down")
	a.stopUISocketOnQuit()
	a.removeRuntime()
	a.cancel()
	a.share.disable(false)
	if a.renders != nil {
		a.renders.Close() // tells the helpers while the network still works
	}
	a.hub.close()
	if a.uiSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		if err := a.uiSrv.Shutdown(ctx); err != nil {
			_ = a.uiSrv.Close()
		}
		cancel()
	}
	// startNetworking refuses to run once closing is set; taking netMu waits for one
	// that is in progress.
	a.netMu.Lock()
	discStarted, serverStarted, discCancel := a.discStarted.Load(), a.serverStarted.Load(), a.discCancel
	a.netMu.Unlock()
	if discStarted {
		if err := a.disc.Close(); err != nil {
			a.logf("closing discovery: %v", err)
		}
	}
	if discCancel != nil {
		discCancel()
	}
	if a.mgr != nil {
		a.mgr.Close()
	}
	if serverStarted {
		if err := a.server.Close(); err != nil {
			a.logf("closing the peer server: %v", err)
		}
	}
	if a.helper != nil {
		a.helper.Close() // stops Blender and deletes the job files
	}
	close(a.loopStop)
	a.loops.Wait()
	if !waitTimeout(&a.bg, 2*time.Second) {
		a.logf("some background tasks were still running at exit")
	}
	a.sys.keepAwake(false)
	a.sys.trayQuit()
	if a.client != nil {
		a.client.CloseIdle()
	}
	a.logf("stopped")
	a.log.close()
	// Last: a core waiting for the lock may start as soon as it is released, and finds
	// the UI port free and the history saved.
	a.coreLock.Release()
}

// waitTimeout waits for wg, giving up after d. It reports whether wg finished.
func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// goBackground runs fn on a tracked goroutine (Close waits briefly for it).
func (a *App) goBackground(fn func()) {
	a.bg.Go(fn)
}

// logf writes a log line.
func (a *App) logf(format string, args ...any) { a.log.printf(format, args...) }

// SelfID returns this device's ID.
func (a *App) SelfID() string { return a.selfID }

// UIPort returns the local UI port (0 for an ephemeral core).
func (a *App) UIPort() int { return a.uiPort }

// PeerPort returns the peer server port (0 until networking started).
func (a *App) PeerPort() int { return int(a.peerPort.Load()) }

// Token returns the local API token ("" for an ephemeral core).
func (a *App) Token() string { return a.token }

// UIURL is the address of the web UI including the token fragment. It is only for the
// macOS shell's ready message (a pipe) and the banner printed to a terminal: a window
// opened through another program gets a single-use launch URL instead (launchURL,
// LocalClient.LaunchURL), and no tokenised URL is ever logged.
func (a *App) UIURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/#token=%s", a.uiPort, a.token)
}
