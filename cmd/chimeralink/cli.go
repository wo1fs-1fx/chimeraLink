package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"chimeralink/internal/app"
	"chimeralink/internal/platform"
	"chimeralink/internal/version"
)

// Exit codes.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

// Waiting for cores.
var (
	// coreStartWait is how long a command waits for a core that holds the core lock
	// but does not answer yet (starting or stopping), and for a background service
	// that was just started (SPEC §8.1). Tests shorten it.
	coreStartWait    = 10 * time.Second
	corePollInterval = 250 * time.Millisecond
)

// cli holds the global options and output streams of one invocation.
type cli struct {
	stdout, stderr io.Writer

	configDir  string // --config-dir (empty: $CHIMERALINK_HOME or the OS default)
	background bool   // --background / --no-window
	verbose    bool   // --verbose

	// tweakEphemeral adjusts the options of ephemeral cores (tests: loopback only).
	tweakEphemeral func(*app.Options)

	sys *cliSys // OS integration (tests replace it)
}

// cliSys is the OS integration the CLI uses directly.
type cliSys struct {
	goos              string // runtime.GOOS
	hasDesktopSession func() bool
	openAppWindow     func(url string) error
	reveal            func(path string) error
	serviceInstalled  func() bool
	serviceActive     func() bool
	startService      func(restart bool) error
	installOptions    func() platform.InstallOptions
	selfInstallWith   func(platform.InstallOptions) (platform.InstallResult, error)
	setLaunchAtLogin  func(enabled bool) error // false removes ChimeraLink's login item, wherever it points
	uninstall         func() error
	installLocation   func() string
	startDetached     func(exe string, args []string) error
	stopProcess       func(pid int) error // asks a process to quit (SIGTERM)
	desktopLockPath   func(configDir string) string
	runCompanion      func(ctx context.Context, opts app.CompanionOptions) error
	runCore           func(ctx context.Context, opts app.Options) error
	homeDir           func() (string, error) // the user's home directory
	chdir             func(dir string) error // changes this process's working directory
}

func defaultCLISys() *cliSys {
	return &cliSys{
		goos:              runtime.GOOS,
		hasDesktopSession: platform.HasDesktopSession,
		openAppWindow:     platform.OpenAppWindow,
		reveal:            platform.Reveal,
		serviceInstalled:  platform.ServiceInstalled,
		serviceActive:     platform.ServiceActive,
		startService:      platform.StartService,
		installOptions:    platform.DefaultInstallOptions,
		selfInstallWith:   platform.SelfInstallWith,
		setLaunchAtLogin:  platform.SetLaunchAtLogin,
		uninstall:         platform.Uninstall,
		installLocation:   platform.InstallLocation,
		startDetached:     platform.StartDetached,
		stopProcess:       terminateProcess,
		desktopLockPath:   desktopLockPath,
		runCompanion:      app.RunCompanion,
		runCore:           runCore,
		homeDir:           os.UserHomeDir,
		chdir:             os.Chdir,
	}
}

func newCLI(stdout, stderr io.Writer) *cli {
	return &cli{stdout: stdout, stderr: stderr, sys: defaultCLISys()}
}

// coreMemoryLimit is the soft memory limit of a long-running core (GOMEMLIMIT wins when
// set): a backstop that makes the garbage collector return transient peaks, such as
// decoded offers that were turned down, before the process grows large.
const coreMemoryLimit = 1 << 30

// runCore starts a full core with opts and runs it until it quits.
func runCore(ctx context.Context, opts app.Options) error {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(coreMemoryLimit)
	}
	a, err := app.New(opts)
	if err != nil {
		return &startError{err}
	}
	return a.Run(ctx)
}

// startError marks a core that could not start (as opposed to one that failed later).
type startError struct{ err error }

func (e *startError) Error() string { return e.err.Error() }
func (e *startError) Unwrap() error { return e.err }

// run executes one command line and returns the process exit code.
func (c *cli) run(args []string) int {
	rest, err := c.parseGlobals(args)
	if err != nil {
		c.errorf("%v", err)
		c.printUsage(c.stderr)
		return exitUsage
	}
	if len(rest) == 0 {
		return c.launch(app.Options{Mode: app.ModeBrowser, NoWindow: c.background})
	}
	cmd, cargs := rest[0], rest[1:]
	switch cmd {
	case "serve":
		return c.cmdServe(cargs)
	case "send":
		return c.cmdSend(cargs)
	case "render":
		return c.cmdRender(cargs)
	case "devices":
		return c.cmdDevices(cargs)
	case "accept":
		return c.cmdDecide(cargs, true)
	case "decline":
		return c.cmdDecide(cargs, false)
	case "trust":
		return c.cmdTrust(cargs, true)
	case "untrust":
		return c.cmdTrust(cargs, false)
	case "status":
		return c.cmdStatus(cargs)
	case "open":
		return c.cmdOpen(cargs)
	case "quit":
		return c.cmdQuit(cargs)
	case "version":
		return c.cmdVersion(cargs)
	case "open-url":
		return c.cmdOpenURL(cargs)
	case "integrate":
		return c.cmdIntegrate(cargs)
	case "config":
		return c.cmdConfig(cargs)
	case "install":
		return c.cmdInstall(cargs)
	case "uninstall":
		return c.cmdUninstall(cargs)
	case "help":
		c.printUsage(c.stdout)
		return exitOK
	}
	if looksLikePaths(rest) {
		// Files dropped on the executable or "Open with ChimeraLink": stage them.
		return c.cmdSend(rest)
	}
	c.errorf("unknown command %q", cmd)
	c.printUsage(c.stderr)
	return exitUsage
}

// parseGlobals consumes the global options before the command.
func (c *cli) parseGlobals(args []string) ([]string, error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return args[i+1:], nil
		case !strings.HasPrefix(a, "-") || a == "-":
			return args[i:], nil
		case strings.HasPrefix(a, "-psn_"): // added by old macOS launchers
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch name {
		case "config-dir":
			if !hasVal {
				if i+1 >= len(args) {
					return nil, errors.New("--config-dir needs a directory")
				}
				i++
				val = args[i]
			}
			c.configDir = val
		case "background", "no-window":
			b, err := boolValue(val, hasVal)
			if err != nil {
				return nil, fmt.Errorf("--%s: %w", name, err)
			}
			c.background = b
		case "verbose", "v":
			b, err := boolValue(val, hasVal)
			if err != nil {
				return nil, fmt.Errorf("--%s: %w", name, err)
			}
			c.verbose = b
		case "help", "h":
			return []string{"help"}, nil
		case "version":
			return []string{"version"}, nil
		default:
			return nil, fmt.Errorf("unknown option %s", a)
		}
	}
	return nil, nil
}

func boolValue(val string, hasVal bool) (bool, error) {
	if !hasVal {
		return true, nil
	}
	return strconv.ParseBool(val)
}

// looksLikePaths reports whether every argument is an existing file or folder.
func looksLikePaths(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return false
		}
		if _, err := os.Stat(a); err != nil {
			return false
		}
	}
	return len(args) > 0
}

// dir resolves the config directory: --config-dir, $CHIMERALINK_HOME, the platform
// default, then os.UserConfigDir as a last resort.
func (c *cli) dir() (string, error) {
	if c.configDir != "" {
		return filepath.Abs(c.configDir)
	}
	if env := os.Getenv("CHIMERALINK_HOME"); env != "" {
		return filepath.Abs(env)
	}
	if d, err := platform.ConfigDir(); err == nil && d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("can't find a configuration folder: %w", err)
	}
	name := "ChimeraLink"
	if runtime.GOOS == "linux" {
		name = "chimeralink"
	}
	return filepath.Join(base, name), nil
}

// flagSet returns a FlagSet for a subcommand with the shared --config-dir and
// --verbose options.
func (c *cli) flagSet(name, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	fs.StringVar(&c.configDir, "config-dir", c.configDir, "configuration folder (default: $CHIMERALINK_HOME or the system location)")
	fs.BoolVar(&c.verbose, "verbose", c.verbose, "print log messages")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: chimeralink %s\n\nOptions:\n", usage)
		fs.PrintDefaults()
	}
	return fs
}

// parse parses a subcommand's arguments (flags may follow positional arguments).
// ok is false when the caller should return code (help or a usage error, already
// printed by the flag package).
func (c *cli) parse(fs *flag.FlagSet, args []string) (pos []string, code int, ok bool) {
	pos, err := parseArgs(fs, args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return nil, exitOK, false
	case err != nil:
		return nil, exitUsage, false
	}
	return pos, exitOK, true
}

// signalContext is cancelled by Ctrl+C or SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// running returns a client for the running instance or prints why there is none
// ("ChimeraLink is not running").
func (c *cli) running(ctx context.Context) (*app.LocalClient, app.RuntimeInfo, bool) {
	dir, err := c.dir()
	if err != nil {
		c.errorf("%v", err)
		return nil, app.RuntimeInfo{}, false
	}
	client, info, err := findRunningOrWait(ctx, dir)
	if err != nil {
		c.errorf("%v", err)
		return nil, info, false
	}
	return client, info, true
}

// findRunning returns the running core like app.FindRunning, but only while a core
// holds dir's core lock. After a core stopped (a crash, an update, a restart)
// another program may have taken the UI port that runtime.json still names: it must
// get neither a request nor the UI token, and a restarting "serve" must not take it
// for a running ChimeraLink and exit.
func findRunning(ctx context.Context, dir string) (*app.LocalClient, app.RuntimeInfo, error) {
	if _, held := app.CoreLockHeld(dir); !held {
		return nil, app.RuntimeInfo{}, app.ErrNotRunning
	}
	return app.FindRunning(ctx, dir)
}

// findRunningOrWait returns the core running for dir. A core that holds the core
// lock but does not answer yet (it is starting, e.g. a service that was just
// started, or stopping) is waited for up to coreStartWait. It returns
// app.ErrNotRunning when no core holds the lock.
func findRunningOrWait(ctx context.Context, dir string) (*app.LocalClient, app.RuntimeInfo, error) {
	client, info, err := findRunning(ctx, dir)
	if err == nil {
		return client, info, nil
	}
	deadline := time.Now().Add(coreStartWait)
	for {
		pid, held := app.CoreLockHeld(dir)
		if !held {
			return nil, info, app.ErrNotRunning
		}
		if !time.Now().Before(deadline) {
			return nil, info, &coreBusyError{pid: pid}
		}
		if !sleepCtx(ctx, corePollInterval) {
			return nil, info, ctx.Err()
		}
		if client, info, err = findRunning(ctx, dir); err == nil {
			return client, info, nil
		}
	}
}

// coreBusyError: a core holds the core lock but its local API does not answer.
type coreBusyError struct{ pid int }

func (e *coreBusyError) Error() string {
	who := "another ChimeraLink core"
	if e.pid > 0 {
		who += fmt.Sprintf(" (pid %d)", e.pid)
	}
	return who + " is starting or stopping and doesn't answer yet; try again in a moment"
}

// waitGone polls until the instance stops answering (or timeout).
func waitGone(ctx context.Context, client *app.LocalClient, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err := client.Ping(pctx)
		cancel()
		if err != nil {
			return true
		}
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return false
		}
	}
	return false
}

// sleepCtx sleeps for d; it returns false if ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (c *cli) printf(format string, args ...any) { fmt.Fprintf(c.stdout, format, args...) }

func (c *cli) errorf(format string, args ...any) {
	msg := strings.TrimRight(fmt.Sprintf(format, args...), "\n")
	fmt.Fprintln(c.stderr, "chimeralink: "+msg)
}

// logf writes a timestamped diagnostic line to stderr (the desktop companion's log;
// the journal or ~/.xsession-errors when started by the desktop).
func (c *cli) logf(format string, args ...any) {
	msg := strings.TrimRight(fmt.Sprintf(format, args...), "\n")
	fmt.Fprintln(c.stderr, time.Now().Format("2006-01-02 15:04:05 ")+"chimeralink: "+app.SafeText(msg, 2000))
}

// apiMessage extracts the message of a local API error.
func apiMessage(err error) string {
	if e, ok := errors.AsType[*app.APIError](err); ok {
		return e.Message
	}
	return err.Error()
}

// isTerminal reports whether w is a character device (a terminal).
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func (c *cli) printUsage(w io.Writer) {
	fmt.Fprintf(w, `%s %s - send files, folders and text between your computers.

Usage:
  chimeralink                        Open ChimeraLink (or bring its window to the front)
  chimeralink --background           Start ChimeraLink without opening its window
  chimeralink send [--to DEVICE] [--text TEXT | --clipboard] [PATH...]
                                     Send now with --to (a device name, ID or IP
                                     address), or add the items to the ChimeraLink
                                     window
  chimeralink devices [--wait 3s] [--json]
                                     List nearby devices
  chimeralink render --on DEVICE FILE.blend
                                     Render a Blender file's frames on other computers
                                     of yours and get them back (--on again for more
                                     computers, --here to render here too; also
                                     --frames, --format, --out; see render -h)
  chimeralink render --list          Show which computers can render, with which
                                     Blender and GPU (--check --on DEVICE for one)
  chimeralink accept ID [--trust]    Accept an incoming transfer (ID prefix is enough)
  chimeralink decline ID             Decline an incoming transfer
  chimeralink trust DEVICE           Always accept transfers from DEVICE
  chimeralink untrust DEVICE         Ask again before accepting from DEVICE
  chimeralink status                 Show whether ChimeraLink is running
  chimeralink open                   Show the ChimeraLink window
  chimeralink quit                   Quit ChimeraLink
  chimeralink version                Print the version
  chimeralink config                 Show the settings
  chimeralink config get KEY         Print one setting
  chimeralink config set KEY VALUE   %s
  chimeralink open-url [URL]         Handle a chimeralink://open or
                                     chimeralink://reveal/ID link
  chimeralink integrate [--remove]   Add (or remove) "Send with ChimeraLink" in the
                                     file manager
  chimeralink install [--no-service] [--no-autostart | --autostart]
                                     Install or update ChimeraLink for this user (Linux
                                     and Windows). On Linux it also runs ChimeraLink as
                                     a background service that receives while nobody
                                     is logged in, and starts the tray icon at login
                                     unless you turned that off in its settings or with
                                     --no-autostart (both remove the login item;
                                     --autostart turns it back on)
  chimeralink uninstall              Remove the installed copy, service and login item
                                     (settings and received files are kept)
  chimeralink serve [options]        Run the ChimeraLink core (chimeralink serve -h
                                     for options); serve --headless is the background
                                     service mode

Global options:
  --config-dir DIR                   Keep settings in DIR (or set CHIMERALINK_HOME)
`, version.AppName, version.Version, wrapDescription(
		"Change a setting (in the running ChimeraLink, or saved for the next start). Keys: "+
			strings.Join(configKeyNames(), ", "),
		"(yes/no settings take true/false, on/off or yes/no)"))
}

// The descriptions in printUsage start in column usageColumn, and no line is longer
// than usageWidth.
const (
	usageColumn = 37
	usageWidth  = 88
)

// wrapDescription formats the description of a printUsage line: each paragraph starts
// on a line of its own and is wrapped at usageWidth, and every line after the first is
// indented to usageColumn (the first follows the command).
func wrapDescription(paragraphs ...string) string {
	indent := "\n" + strings.Repeat(" ", usageColumn)
	var b strings.Builder
	for i, p := range paragraphs {
		if i > 0 {
			b.WriteString(indent)
		}
		n := 0 // length of the current line's text
		for _, w := range strings.Fields(p) {
			switch {
			case n > 0 && usageColumn+n+1+len(w) > usageWidth:
				b.WriteString(indent)
				n = 0
			case n > 0:
				b.WriteByte(' ')
				n++
			}
			b.WriteString(w)
			n += len(w)
		}
	}
	return b.String()
}
