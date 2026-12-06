package app

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"chimeralink/blender"
	"chimeralink/internal/config"
	"chimeralink/internal/platform"
	"chimeralink/internal/protocol"
	"chimeralink/internal/transfer"
	"chimeralink/internal/version"
)

func TestAuthHostAndOriginChecks(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	port := strconv.Itoa(e.a.uiPort)
	tests := []struct {
		name   string
		method string
		path   string
		opts   []func(*http.Request)
		want   int
	}{
		{"no token", "GET", "/api/local/ping", []func(*http.Request){noToken}, 401},
		{"wrong token", "GET", "/api/local/ping", []func(*http.Request){withHeader(tokenHeader, strings.Repeat("0", 64))}, 401},
		{"query token on GET", "GET", "/api/local/ping?token=" + e.a.token, []func(*http.Request){noToken}, 200},
		{"query token on POST", "POST", "/api/local/show?token=" + e.a.token, []func(*http.Request){noToken}, 401},
		{"bad host", "GET", "/api/local/ping", []func(*http.Request){withHost("evil.example:" + port)}, 403},
		{"rebinding host", "GET", "/api/local/ping", []func(*http.Request){withHost("127.0.0.1.evil.example:" + port)}, 403},
		{"localhost host", "GET", "/api/local/ping", []func(*http.Request){withHost("localhost:" + port)}, 200},
		{"bad host static", "GET", "/", []func(*http.Request){noToken, withHost("evil.example")}, 403},
		{"foreign origin", "POST", "/api/local/show", []func(*http.Request){withHeader("Origin", "http://evil.example")}, 403},
		{"own origin", "POST", "/api/local/show", []func(*http.Request){withHeader("Origin", "http://127.0.0.1:"+port)}, 200},
		{"unknown api path", "GET", "/api/local/nope", nil, 404},
		{"unknown api path no token", "GET", "/api/local/nope", []func(*http.Request){noToken}, 401},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, body, h := e.request(tc.method, tc.path, nil, tc.opts...)
			if code != tc.want {
				t.Fatalf("status = %d (%s), want %d", code, body, tc.want)
			}
			if h.Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("CORS headers must never be sent")
			}
			if strings.HasPrefix(tc.path, "/api/") && code != 403 && h.Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q", h.Get("Cache-Control"))
			}
			if code >= 400 {
				var e struct{ Error string }
				if json.Unmarshal(body, &e) != nil || e.Error == "" {
					t.Fatalf("error body %q is not {\"error\":...}", body)
				}
			}
		})
	}
}

func TestPing(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	var p PingResponse
	e.call("GET", "/api/local/ping", nil, 200, &p)
	if !p.OK || p.PID != os.Getpid() || p.Version != version.Version {
		t.Fatalf("ping = %+v", p)
	}
}

func TestStaticFiles(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	code, body, h := e.request("GET", "/", nil, noToken)
	if code != 200 || !strings.Contains(strings.ToLower(string(body)), "<html") {
		t.Fatalf("GET / = %d %q", code, body)
	}
	if ct := h.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if h.Get("Content-Security-Policy") == "" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing security headers")
	}
	if code, _, h := e.request("GET", "/favicon.png", nil, noToken); code != 200 || h.Get("Content-Type") != "image/png" {
		t.Fatalf("favicon = %d %q", code, h.Get("Content-Type"))
	}
	if code, _, _ := e.request("GET", "/missing.js", nil, noToken); code != 404 {
		t.Fatalf("missing file = %d", code)
	}
	if code, _, _ := e.request("POST", "/", nil, noToken); code != 405 {
		t.Fatalf("POST / = %d", code)
	}
	if got := contentTypeFor("app.js"); got != "text/javascript; charset=utf-8" {
		t.Fatalf("js type = %q", got)
	}
}

func TestStateShape(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	e.disc.setPeers(testPeer("192.168.1.40:47474"))
	if err := e.a.store.Trust(config.TrustedDevice{ID: testPeerID, Name: "Gaming PC"}); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	e.call("GET", "/api/local/state", nil, 200, &raw)
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range raw {
			if !yield(k) {
				return
			}
		}
	})
	if want := []string{"env", "peers", "renders", "self", "settings", "share", "staged", "transfers"}; !slices.Equal(keys, want) {
		t.Fatalf("state keys = %v, want %v", keys, want)
	}
	if string(raw["staged"]) != "null" || string(raw["transfers"]) != "[]" || string(raw["renders"]) != "[]" {
		t.Fatalf("staged = %s, transfers = %s, renders = %s", raw["staged"], raw["transfers"], raw["renders"])
	}

	var settings map[string]any
	if err := json.Unmarshal(raw["settings"], &settings); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"first_run_done", "port", "ui_port"} {
		if _, ok := settings[k]; ok {
			t.Errorf("internal field %q leaked into the API", k)
		}
	}
	if settings["device_name"] != "Test Mac" || settings["receive_mode"] != "everyone" {
		t.Errorf("settings = %v", settings)
	}

	var st State
	e.call("GET", "/api/local/state", nil, 200, &st)
	if st.Self.ID != testSelfID || st.Self.Name != "Test Mac" || st.Self.Port != 40000 || st.Self.Fingerprint != "1111 1111 1111 1111 1111" ||
		st.Self.Version != version.Version || !slices.Equal(st.Self.Addresses, []string{"192.168.1.23"}) {
		t.Errorf("self = %+v", st.Self)
	}
	if len(st.Peers) != 1 {
		t.Fatalf("peers = %+v", st.Peers)
	}
	p := st.Peers[0]
	if p.ID != testPeerID || p.Name != "Gaming PC" || !p.Trusted || p.Address != "192.168.1.40:47474" ||
		p.Fingerprint != "2222 2222 2222 2222 2222" || p.ShortID == "" || p.Source != "broadcast" {
		t.Errorf("peer = %+v", p)
	}
	// A device has a fingerprint, no verification code: codes belong to transfers.
	var peers []map[string]any
	if err := json.Unmarshal(raw["peers"], &peers); err != nil || len(peers) != 1 {
		t.Fatalf("peers JSON %s: %v", raw["peers"], err)
	}
	if _, ok := peers[0]["verify_code"]; ok || peers[0]["fingerprint"] != "2222 2222 2222 2222 2222" {
		t.Errorf("peer JSON %s", raw["peers"])
	}
	var self map[string]any
	if err := json.Unmarshal(raw["self"], &self); err != nil || self["fingerprint"] != "1111 1111 1111 1111 1111" {
		t.Errorf("self JSON %s: %v", raw["self"], err)
	}
	if st.Env.Shell != "headless" || st.Env.UIPort != e.a.uiPort || st.Env.PeerPort != 40000 || !st.Env.Networking ||
		st.Env.FirstRun != true || st.Env.Warnings == nil || st.Env.Version != version.Version {
		t.Errorf("env = %+v", st.Env)
	}
	if st.Share.Enabled || st.Share.URLs == nil || st.Share.Files == nil {
		t.Errorf("share = %+v", st.Share)
	}
}

func TestPatchSettings(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	newDir := filepath.Join(e.dir, "Inbox")
	var got SettingsView
	e.call("PATCH", "/api/local/settings", map[string]any{
		"device_name":            "  Studio Mac  ",
		"receive_mode":           "trusted",
		"notifications":          false,
		"download_dir":           newDir,
		"launch_at_login":        true,
		"trusted_devices":        []any{map[string]string{"id": testPeerID}}, // not patchable: ignored
		"copy_text_to_clipboard": false,
	}, 200, &got)
	if got.DeviceName != "Studio Mac" || got.ReceiveMode != protocol.ReceiveTrusted || got.Notifications ||
		got.DownloadDir != newDir || !got.LaunchAtLogin || got.CopyTextToClipboard || len(got.TrustedDevices) != 0 {
		t.Fatalf("settings = %+v", got)
	}
	if fi, err := os.Stat(newDir); err != nil || !fi.IsDir() {
		t.Fatalf("download dir not created: %v", err)
	}
	if s := e.sys.snapshot(); !slices.Equal(s.loginCalls, []bool{true}) {
		t.Fatalf("login calls = %v", s.loginCalls)
	}
	eventually(t, "announce after rename", func() bool {
		e.disc.mu.Lock()
		defer e.disc.mu.Unlock()
		return e.disc.announces > 0
	})
	if s := e.a.store.Get(); s.DeviceName != "Studio Mac" || s.ReceiveMode != protocol.ReceiveTrusted {
		t.Fatalf("not persisted: %+v", s)
	}

	bad := []map[string]any{
		{"device_name": " "},
		{"device_name": strings.Repeat("x", 65)},
		{"receive_mode": "sometimes"},
		{"download_dir": "relative/dir"},
		{"download_dir": writeFile(t, filepath.Join(e.dir, "afile"), "x")},
		{"notifications": "yes"},
	}
	for _, b := range bad {
		if code, body, _ := e.request("PATCH", "/api/local/settings", b); code != 400 {
			t.Errorf("PATCH %v = %d %s, want 400", b, code, body)
		}
	}
	if code, _, _ := e.request("PATCH", "/api/local/settings", ""); code != 400 {
		t.Errorf("empty body = %d", code)
	}
	huge := `{"device_name":"` + strings.Repeat("a", maxJSONBody) + `"}`
	if code, _, _ := e.request("PATCH", "/api/local/settings", huge); code != 413 {
		t.Errorf("huge body = %d, want 413", code)
	}
	if s := e.a.store.Get(); s.DeviceName != "Studio Mac" {
		t.Fatalf("failed patches changed settings: %+v", s)
	}

	e.sys.mu.Lock()
	e.sys.setLoginErr = platform.ErrUnsupported
	e.sys.mu.Unlock()
	if code, _, _ := e.request("PATCH", "/api/local/settings", map[string]any{"launch_at_login": false}); code != 501 {
		t.Fatalf("unsupported login item = %d, want 501", code)
	}
	if !e.a.store.Get().LaunchAtLogin {
		t.Fatal("setting changed although the login item failed")
	}
}

func TestShellModeSettingsAndProtocol(t *testing.T) {
	e := newTestEnv(t, ModeShell)
	e.call("PATCH", "/api/local/settings", map[string]any{"receive_mode": "off", "launch_at_login": true}, 200, nil)
	eventually(t, "receive_mode message", func() bool {
		return strings.Contains(e.out.String(), `CHIMERALINK {"type":"receive_mode","mode":"off"}`+"\n")
	})
	if runtime.GOOS == "darwin" {
		if s := e.sys.snapshot(); len(s.loginCalls) != 0 {
			t.Fatalf("the macOS shell owns the login item, got calls %v", s.loginCalls)
		}
	}
	if !e.a.store.Get().LaunchAtLogin {
		t.Fatal("launch_at_login must still be stored")
	}
	// The shell UI uses the native bridge for pickers.
	if code, body, _ := e.request("POST", "/api/local/pick", map[string]string{"mode": "files"}); code != 501 || !strings.Contains(string(body), `"unsupported"`) {
		t.Fatalf("pick in shell mode = %d %s", code, body)
	}
	e.call("POST", "/api/local/show", nil, 200, nil)
	eventually(t, "show message", func() bool { return strings.Contains(e.out.String(), `CHIMERALINK {"type":"show"}`) })
	for _, line := range strings.Split(strings.TrimSpace(e.out.String()), "\n") {
		if !strings.HasPrefix(line, "CHIMERALINK {") {
			t.Fatalf("non-protocol line on stdout: %q", line)
		}
	}
}

func TestStageAndUnstage(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	src := t.TempDir()
	a := writeFile(t, filepath.Join(src, "a.txt"), "hello")
	writeFile(t, filepath.Join(src, "Photos", "1.jpg"), "1234567890")
	writeFile(t, filepath.Join(src, "Photos", "sub", "2.jpg"), "12345")
	photos := filepath.Join(src, "Photos")

	ctx := t.Context()
	events := e.openEvents(ctx)
	if name, _, err := events.next(); err != nil || name != "hello" {
		t.Fatalf("first event = %q, %v", name, err)
	}

	var v StagedView
	e.call("POST", "/api/local/stage", map[string]any{"paths": []string{a, photos, a}}, 200, &v)
	if len(v.Items) != 2 || len(v.Paths) != 2 || v.Paths[0] != a || v.Paths[1] != photos {
		t.Fatalf("staged = %+v", v)
	}
	if v.Items[0] != (protocol.ItemSummary{Name: "a.txt", Size: 5, Dir: false, Files: 1}) {
		t.Fatalf("item 0 = %+v", v.Items[0])
	}
	if it := v.Items[1]; it.Name != "Photos" || !it.Dir || it.Files != 2 || it.Size != 15 {
		t.Fatalf("item 1 = %+v", it)
	}
	if v.FileCount != 3 || v.TotalBytes != 20 {
		t.Fatalf("totals = %d files, %d bytes", v.FileCount, v.TotalBytes)
	}
	if d := events.nextNamed(t, "staged"); !strings.Contains(d, `"a.txt"`) {
		t.Fatalf("staged event = %s", d)
	}
	if d := events.nextNamed(t, "attention"); d != `{"reason":"staged"}` {
		t.Fatalf("attention = %s", d)
	}

	var st State
	e.call("GET", "/api/local/state", nil, 200, &st)
	if st.Staged == nil || len(st.Staged.Paths) != 2 {
		t.Fatalf("state staged = %+v", st.Staged)
	}
	for _, bad := range [][]string{{"relative.txt"}, {filepath.Join(src, "missing")}, {}} {
		if code, body, _ := e.request("POST", "/api/local/stage", map[string]any{"paths": bad}); code != 400 {
			t.Errorf("stage %v = %d %s", bad, code, body)
		}
	}
	e.call("DELETE", "/api/local/stage", nil, 200, nil)
	if d := events.nextNamed(t, "staged"); d != "null" {
		t.Fatalf("unstage event = %s", d)
	}
	e.call("GET", "/api/local/state", nil, 200, &st)
	if st.Staged != nil {
		t.Fatalf("still staged: %+v", st.Staged)
	}
}

func TestSendRequests(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	file := writeFile(t, filepath.Join(t.TempDir(), "doc.pdf"), "%PDF")
	bad := []map[string]any{
		{},
		{"peer_id": "nope", "text": "x"},
		{"peer_id": testPeerID},
		{"peer_id": testPeerID, "text": "hi", "paths": []string{file}},
		{"peer_id": testPeerID, "paths": []string{"relative"}},
		{"peer_id": testPeerID, "staged": true},
	}
	for _, b := range bad {
		if code, body, _ := e.request("POST", "/api/local/send", b); code != 400 {
			t.Errorf("send %v = %d %s, want 400", b, code, body)
		}
	}

	var resp struct {
		TransferID string `json:"transfer_id"`
	}
	e.call("POST", "/api/local/send", map[string]any{"peer_id": strings.ToUpper(testPeerID), "text": "hello"}, 200, &resp)
	if resp.TransferID != testXferID || !slices.Equal(e.mgr.sentTexts, []string{"hello"}) {
		t.Fatalf("text send: %+v %v", resp, e.mgr.sentTexts)
	}

	e.call("POST", "/api/local/stage", map[string]any{"paths": []string{file}}, 200, nil)
	e.call("POST", "/api/local/send", map[string]any{"peer_id": testPeerID, "staged": true}, 200, &resp)
	if len(e.mgr.sentPaths) != 1 || !slices.Equal(e.mgr.sentPaths[0], []string{file}) {
		t.Fatalf("staged send paths = %v", e.mgr.sentPaths)
	}
	if e.a.currentStaged() != nil {
		t.Fatal("staging must be cleared after sending it")
	}

	e.sys.mu.Lock()
	e.sys.clipboard = "from the clipboard"
	e.sys.mu.Unlock()
	e.call("POST", "/api/local/send", map[string]any{"peer_id": testPeerID, "clipboard": true}, 200, nil)
	if e.mgr.sentTexts[len(e.mgr.sentTexts)-1] != "from the clipboard" {
		t.Fatalf("clipboard send = %v", e.mgr.sentTexts)
	}
	e.sys.mu.Lock()
	e.sys.clipboard = "  \n"
	e.sys.mu.Unlock()
	if code, _, _ := e.request("POST", "/api/local/send", map[string]any{"peer_id": testPeerID, "clipboard": true}); code != 400 {
		t.Fatalf("empty clipboard = %d", code)
	}

	e.mgr.mu.Lock()
	e.mgr.sendErr = transfer.ErrUnknownPeer
	e.mgr.mu.Unlock()
	if code, _, _ := e.request("POST", "/api/local/send", map[string]any{"peer_id": testPeerID, "paths": []string{file}}); code != 404 {
		t.Fatalf("unknown peer = %d, want 404", code)
	}
	e.mgr.mu.Lock()
	e.mgr.sendErr = nil
	e.mgr.mu.Unlock()

	e.call("POST", "/api/local/send-browser", map[string]any{"peer_id": testPeerID, "files": []protocol.FileEntry{{Path: "a.txt", Size: 3}}}, 200, &resp)
	if code, _, _ := e.request("POST", "/api/local/send-browser", map[string]any{"peer_id": testPeerID, "files": []any{}}); code != 400 {
		t.Fatalf("empty browser send = %d", code)
	}
	e.call("POST", "/api/local/transfers/"+testXferID+"/files/0", "abc", 200, nil)
	if code, _, _ := e.request("POST", "/api/local/transfers/"+testXferID+"/files/-1", "abc"); code != 400 {
		t.Fatalf("bad index = %d", code)
	}
	e.mgr.mu.Lock()
	e.mgr.actionErr = errors.New("transfer was declined")
	e.mgr.mu.Unlock()
	if code, _, _ := e.request("POST", "/api/local/transfers/"+testXferID+"/files/1", "abc"); code != 409 {
		t.Fatalf("unusable supply = %d, want 409", code)
	}
}

func TestTransferActions(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	saved := writeFile(t, filepath.Join(e.dir, "Downloads", "got.txt"), "x")
	e.mgr.put(transfer.Snapshot{ID: testXferID, Direction: transfer.Incoming, Kind: protocol.KindFiles, State: transfer.StateDone, SavedPaths: []string{saved}})
	textID := strings.Repeat("ab", 16)
	e.mgr.put(transfer.Snapshot{ID: textID, Direction: transfer.Incoming, Kind: protocol.KindText, State: transfer.StateDone, Text: "copy me"})

	e.call("POST", "/api/local/transfers/"+testXferID+"/accept", map[string]bool{"trust": true}, 200, nil)
	e.call("POST", "/api/local/transfers/"+textID+"/accept", nil, 200, nil)
	if !e.mgr.accepted[testXferID] || e.mgr.accepted[textID] {
		t.Fatalf("accepted = %v", e.mgr.accepted)
	}
	e.call("POST", "/api/local/transfers/"+testXferID+"/decline", nil, 200, nil)
	e.call("POST", "/api/local/transfers/"+testXferID+"/cancel", nil, 200, nil)
	if len(e.mgr.declined) != 1 || len(e.mgr.cancelled) != 1 {
		t.Fatalf("declined %v cancelled %v", e.mgr.declined, e.mgr.cancelled)
	}
	e.call("POST", "/api/local/transfers/"+testXferID+"/reveal", nil, 200, nil)
	e.call("POST", "/api/local/transfers/"+testXferID+"/open", nil, 200, nil)
	e.call("POST", "/api/local/transfers/"+textID+"/copy", nil, 200, nil)
	s := e.sys.snapshot()
	if !slices.Equal(s.revealed, []string{saved}) || !slices.Equal(s.opened, []string{saved}) || s.clipboard != "copy me" {
		t.Fatalf("os calls = %+v", s)
	}
	if code, _, _ := e.request("POST", "/api/local/transfers/"+testXferID+"/copy", nil); code != 409 {
		t.Fatalf("copy of files = %d", code)
	}
	if code, _, _ := e.request("POST", "/api/local/transfers/"+textID+"/reveal", nil); code != 409 {
		t.Fatalf("reveal of text = %d", code)
	}
	if err := os.Remove(saved); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.request("POST", "/api/local/transfers/"+testXferID+"/reveal", nil); code != 404 {
		t.Fatalf("reveal of deleted file = %d", code)
	}
	if code, _, _ := e.request("POST", "/api/local/transfers/not-an-id/accept", nil); code != 404 {
		t.Fatalf("bad id = %d", code)
	}
	missing := strings.Repeat("cd", 16)
	if code, _, _ := e.request("POST", "/api/local/transfers/"+missing+"/reveal", nil); code != 404 {
		t.Fatalf("unknown transfer = %d", code)
	}
	for err, want := range map[error]int{transfer.ErrNotFound: 404, transfer.ErrBadState: 409} {
		e.mgr.mu.Lock()
		e.mgr.actionErr = err
		e.mgr.mu.Unlock()
		if code, _, _ := e.request("POST", "/api/local/transfers/"+testXferID+"/accept", nil); code != want {
			t.Errorf("%v = %d, want %d", err, code, want)
		}
	}

	events := e.openEvents(t.Context())
	events.nextNamed(t, "hello")
	e.call("DELETE", "/api/local/transfers", nil, 200, nil)
	if d := events.nextNamed(t, "transfers_cleared"); d != "{}" {
		t.Fatalf("transfers_cleared = %s", d)
	}
	if e.mgr.cleared != 1 {
		t.Fatalf("cleared = %d", e.mgr.cleared)
	}
}

func TestTrustAndDevices(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	path := "/api/local/devices/" + testPeerID + "/trust"
	if code, _, _ := e.request("POST", path, map[string]bool{"trusted": true}); code != 404 {
		t.Fatalf("trusting an offline device = %d, want 404", code)
	}
	e.disc.setPeers(testPeer("192.168.1.40:47474"))
	e.call("POST", path, map[string]bool{"trusted": true}, 200, nil)
	if s := e.a.store.Get(); len(s.TrustedDevices) != 1 || s.TrustedDevices[0].Name != "Gaming PC" ||
		s.TrustedDevices[0].Platform != protocol.PlatformWindows {
		t.Fatalf("trusted = %+v", s.TrustedDevices)
	}
	e.disc.setPeers()
	e.call("POST", path, map[string]bool{"trusted": true}, 200, nil) // already trusted, offline
	e.call("POST", path, map[string]bool{"trusted": false}, 200, nil)
	if e.a.store.IsTrusted(testPeerID) {
		t.Fatal("still trusted")
	}
	if code, _, _ := e.request("POST", path, map[string]any{}); code != 400 {
		t.Fatalf("missing field = %d", code)
	}
	if code, _, _ := e.request("POST", "/api/local/devices/xyz/trust", map[string]bool{"trusted": true}); code != 400 {
		t.Fatalf("bad id = %d", code)
	}

	var pv PeerView
	e.call("POST", "/api/local/devices/add", map[string]string{"address": " 192.168.1.40 "}, 200, &pv)
	if pv.ID != testPeerID || pv.Address != "192.168.1.40:47474" {
		t.Fatalf("added = %+v", pv)
	}
	if m := e.a.store.Get().ManualPeers; !slices.Equal(m, []string{"192.168.1.40:47474"}) {
		t.Fatalf("manual peers = %v", m)
	}
	e.disc.mu.Lock()
	e.disc.addErr = errors.New("peer: device unreachable")
	e.disc.mu.Unlock()
	if code, body, _ := e.request("POST", "/api/local/devices/add", map[string]string{"address": "10.0.0.7:5000"}); code != 502 ||
		!strings.Contains(string(body), "10.0.0.7:5000") {
		t.Fatalf("unreachable = %d %s", code, body)
	}
	if m := e.a.store.Get().ManualPeers; !slices.Contains(m, "10.0.0.7:5000") {
		t.Fatalf("unreachable address must still be remembered: %v", m)
	}
	if code, _, _ := e.request("POST", "/api/local/devices/add", map[string]string{"address": "not an address"}); code != 400 {
		t.Fatalf("invalid address = %d", code)
	}
	e.call("POST", "/api/local/devices/remove-manual", map[string]string{"address": "192.168.1.40"}, 200, nil)
	if m := e.a.store.Get().ManualPeers; slices.Contains(m, "192.168.1.40:47474") {
		t.Fatalf("not removed: %v", m)
	}
	e.call("POST", "/api/local/refresh", nil, 200, nil)
	if e.disc.refreshes != 1 {
		t.Fatalf("refreshes = %d", e.disc.refreshes)
	}
}

func TestPickAndOpenURL(t *testing.T) {
	e := newTestEnv(t, ModeBrowser)
	file := writeFile(t, filepath.Join(t.TempDir(), "pic.png"), "png")
	e.sys.mu.Lock()
	e.sys.pickPaths = []string{file}
	e.sys.mu.Unlock()
	var resp pickResponse
	e.call("POST", "/api/local/pick", map[string]string{"mode": "files"}, 200, &resp)
	if !slices.Equal(resp.Paths, []string{file}) || resp.TransferID != "" || e.a.currentStaged() == nil {
		t.Fatalf("pick = %+v", resp)
	}
	e.call("POST", "/api/local/pick", map[string]string{"mode": "folder", "peer_id": testPeerID}, 200, &resp)
	if resp.TransferID != testXferID {
		t.Fatalf("pick and send = %+v", resp)
	}
	e.sys.mu.Lock()
	e.sys.pickPaths, e.sys.pickErr = nil, platform.ErrUnsupported
	e.sys.mu.Unlock()
	if code, body, _ := e.request("POST", "/api/local/pick", map[string]string{"mode": "files"}); code != 501 || !strings.Contains(string(body), `"unsupported"`) {
		t.Fatalf("unsupported pick = %d %s", code, body)
	}
	if code, _, _ := e.request("POST", "/api/local/pick", map[string]string{"mode": "everything"}); code != 400 {
		t.Fatalf("bad mode = %d", code)
	}

	e.call("POST", "/api/local/open-url", map[string]string{"url": "https://example.com/a?b=c"}, 200, nil)
	for _, u := range []string{"javascript:alert(1)", "file:///etc/passwd", "https://", "chimeralink://open", ""} {
		if code, _, _ := e.request("POST", "/api/local/open-url", map[string]string{"url": u}); code != 400 {
			t.Errorf("open-url %q = %d", u, code)
		}
	}
	if s := e.sys.snapshot(); !slices.Equal(s.urls, []string{"https://example.com/a?b=c"}) {
		t.Fatalf("opened urls = %v", s.urls)
	}
	e.call("POST", "/api/local/open-download-dir", nil, 200, nil)
	if s := e.sys.snapshot(); len(s.opened) != 1 || s.opened[0] != e.a.store.DownloadDir() {
		t.Fatalf("opened = %v", s.opened)
	}
}

func TestDiagnosticsAndMisc(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	e.sys.mu.Lock()
	e.sys.warnings = []string{"Your network is Public"}
	e.sys.mu.Unlock()
	var d map[string]any
	e.call("GET", "/api/local/diagnostics", nil, 200, &d)
	for _, k := range []string{"config_dir", "log_file", "peer_port", "ui_port", "udp_port", "interfaces", "discovery", "warnings", "version", "os"} {
		if _, ok := d[k]; !ok {
			t.Errorf("diagnostics missing %q", k)
		}
	}
	if w, _ := d["warnings"].([]any); len(w) != 1 {
		t.Errorf("warnings = %v", d["warnings"])
	}
	if code, _, _ := e.request("POST", "/api/local/repair-firewall", nil); code != 501 {
		t.Errorf("repair-firewall = %d, want 501", code)
	}
	var ir integrationsResponse
	e.call("POST", "/api/local/integrations", map[string]string{"action": "install"}, 200, &ir)
	if !slices.Equal(ir.Installed, []string{"menu"}) {
		t.Errorf("integrations = %+v", ir)
	}
	e.call("POST", "/api/local/integrations", map[string]string{"action": "remove"}, 200, &ir)
	if code, _, _ := e.request("POST", "/api/local/integrations", map[string]string{"action": "x"}); code != 400 {
		t.Errorf("bad action = %d", code)
	}
}

func TestQuitEndpoint(t *testing.T) {
	e := newTestEnv(t, ModeShell)
	e.call("POST", "/api/local/quit", nil, 200, nil)
	select {
	case <-e.a.Done():
	default:
		t.Fatal("quit did not request shutdown")
	}
	if !strings.Contains(e.out.String(), `CHIMERALINK {"type":"quit"}`) {
		t.Fatalf("no quit message: %q", e.out.String())
	}
}

func TestRuntimeFileAndFindRunning(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	info, err := ReadRuntime(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != os.Getpid() || info.UIPort != e.a.uiPort || info.Token != e.a.token || info.PeerPort != 40000 || info.Version != version.Version {
		t.Fatalf("runtime = %+v", info)
	}
	if fi, err := os.Stat(filepath.Join(e.dir, runtimeFileName)); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("runtime.json mode: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(e.dir, tokenFileName)); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("ui-token: %v %v", fi, err)
	}
	c, got, err := FindRunning(t.Context(), e.dir)
	if err != nil {
		t.Fatalf("FindRunning: %v", err)
	}
	defer c.Close()
	if got.PID != os.Getpid() {
		t.Fatalf("pid = %d", got.PID)
	}
	st, err := c.State(t.Context())
	if err != nil || st.Self.ID != testSelfID {
		t.Fatalf("State via client: %+v %v", st.Self, err)
	}
	if err := c.SetTrusted(t.Context(), testPeerID, true); err == nil {
		t.Fatal("expected an error for an offline device")
	} else if ae, ok := errors.AsType[*APIError](err); !ok || ae.Status != 404 {
		t.Fatalf("error = %#v", err)
	}

	token := e.a.token
	_ = e.a.Close()
	if _, err := os.Stat(filepath.Join(e.dir, runtimeFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime.json not removed: %v", err)
	}
	if _, _, err := FindRunning(t.Context(), e.dir); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("after close: %v", err)
	}
	stale := RuntimeInfo{PID: 1, UIPort: e.a.uiPort, Token: token}
	data, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(e.dir, runtimeFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FindRunning(t.Context(), e.dir); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stale runtime.json: %v", err)
	}
	if tok2, err := loadOrCreateToken(e.dir); err != nil || tok2 != token {
		t.Fatalf("token must be reused: %v", err)
	}
}

func TestFirstRun(t *testing.T) {
	e := newTestEnv(t, ModeBrowser)
	var resp firstRunResponse
	if code, _, _ := e.request("POST", "/api/local/first-run", map[string]any{"device_name": "\x00"}); code != 400 {
		t.Fatalf("bad name = %d", code)
	}
	e.call("POST", "/api/local/first-run", map[string]any{
		"device_name": "Desk", "launch_at_login": true, "integrations": true, "self_install": true,
	}, 200, &resp)
	if resp.Relaunching || !slices.Contains(resp.Notes, "integrated") {
		t.Fatalf("resp = %+v", resp)
	}
	s := e.a.store.Get()
	if !s.FirstRunDone || s.DeviceName != "Desk" || !s.LaunchAtLogin {
		t.Fatalf("settings = %+v", s)
	}
	snap := e.sys.snapshot()
	if snap.integrations != 1 || !slices.Equal(snap.loginCalls, []bool{true}) || len(snap.started) != 0 {
		t.Fatalf("os calls = %+v", snap)
	}
	if e.a.env().FirstRun {
		t.Fatal("env.first_run still true")
	}
}

func TestFirstRunSelfInstallRelaunches(t *testing.T) {
	e := newTestEnv(t, ModeBrowser, func(o *Options, s *fakeSys) {
		s.installed, s.location = false, "/home/u/.local/bin/chimeralink"
		s.selfInstall = platform.InstallResult{Installed: []string{"copied"}, Relaunch: "/home/u/.local/bin/chimeralink"}
	})
	if env := e.a.env(); !env.CanSelfInstall || env.Installed {
		t.Fatalf("env = %+v", env)
	}
	var resp firstRunResponse
	e.call("POST", "/api/local/first-run", map[string]any{"device_name": "Laptop", "launch_at_login": true, "self_install": true}, 200, &resp)
	if !resp.Relaunching {
		t.Fatalf("resp = %+v", resp)
	}
	snap := e.sys.snapshot()
	// The test's config directory isn't the default one: it is passed on.
	if len(snap.started) != 1 || snap.started[0].exe != "/home/u/.local/bin/chimeralink" ||
		!slices.Equal(snap.started[0].args, []string{"--background", "--config-dir", e.a.dir}) {
		t.Fatalf("started = %+v", snap.started)
	}
	if len(snap.loginCalls) != 0 {
		t.Fatalf("the relaunched copy registers the login item, got %v", snap.loginCalls)
	}
	if _, err := os.Stat(filepath.Join(e.dir, runtimeFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("runtime.json must be removed before relaunching")
	}
	if s := e.a.store.Get(); !s.FirstRunDone || !s.LaunchAtLogin {
		t.Fatalf("settings = %+v", s)
	}
	eventually(t, "relaunch quit", func() bool {
		select {
		case <-e.a.Done():
			return true
		default:
			return false
		}
	})
}

func TestShareApp(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	if code, body, _ := e.request("POST", "/api/local/share-app", map[string]bool{"enabled": true}); code != 409 {
		t.Fatalf("share without installers = %d %s", code, body)
	}
	inst := e.a.share.sourceDir
	writeFile(t, filepath.Join(inst, "ChimeraLink-Windows-x64.exe"), "MZ windows build")
	writeFile(t, filepath.Join(inst, "chimeralink-linux-x64"), "ELF linux build")
	writeFile(t, filepath.Join(inst, "secret.txt"), "not shared")

	events := e.openEvents(t.Context())
	events.nextNamed(t, "hello")
	var info ShareInfo
	e.call("POST", "/api/local/share-app", map[string]bool{"enabled": true}, 200, &info)
	// Linux is listed first (SPEC §8.5); Windows is kept but marked untested.
	if !info.Enabled || len(info.URLs) != 1 || info.ExpiresAt == nil || len(info.Files) != 2 ||
		info.Files[0] != (ShareFile{Name: "chimeralink-linux-x64", Label: "Linux (x86-64)", Size: 15, SHA256: sha256Hex("ELF linux build")}) ||
		info.Files[1] != (ShareFile{Name: "ChimeraLink-Windows-x64.exe", Label: "Windows (64-bit, untested)", Size: 16, SHA256: sha256Hex("MZ windows build")}) {
		t.Fatalf("share info = %+v", info)
	}
	if d := events.nextNamed(t, "share"); !strings.Contains(d, `"enabled":true`) {
		t.Fatalf("share event = %s", d)
	}
	base := strings.TrimSuffix(info.URLs[0], "/")
	hc := &http.Client{Transport: &http.Transport{Proxy: nil}}
	get := func(path, ua string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header.Set("User-Agent", ua)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	code, page, h := get("/", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	if code != 200 || !strings.Contains(h.Get("Content-Type"), "text/html") || h.Get("Content-Security-Policy") == "" {
		t.Fatalf("page = %d %v", code, h)
	}
	rec := strings.Index(page, "Recommended for this computer")
	win := strings.Index(page, "Windows (64-bit, untested)")
	lin := strings.Index(page, "Linux (x86-64)")
	if rec < 0 || win < rec || lin < win || strings.Count(page, "Recommended for this computer") != 1 {
		t.Fatalf("windows build not highlighted first:\n%s", page)
	}
	text := html.UnescapeString(page)
	for _, want := range []string{"More info", "Run anyway", "Private networks", "chmod +x chimeralink-linux-x64 && ./chimeralink-linux-x64 install", "Test Mac"} {
		if !strings.Contains(text, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "secret.txt") || strings.Contains(page, "<script") {
		t.Error("page must only list catalogued builds and contain no script")
	}
	if _, page, _ := get("/", "Mozilla/5.0 (X11; Linux x86_64)"); strings.Index(page, "Recommended") > strings.Index(page, "Linux (x86-64)") {
		t.Error("linux build not recommended for a Linux browser")
	}

	code, body, h := get("/download/ChimeraLink-Windows-x64.exe", "")
	if code != 200 || body != "MZ windows build" || h.Get("Content-Type") != "application/octet-stream" ||
		h.Get("Content-Disposition") != `attachment; filename=ChimeraLink-Windows-x64.exe` {
		t.Fatalf("download = %d %q %v", code, body, h)
	}
	for _, p := range []string{"/download/secret.txt", "/download/", "/download/..%2Fsecret.txt", "/download/chimeralink-linux-x64/x", "/installers/secret.txt", "/config.json"} {
		if code, _, _ := get(p, ""); code != 404 {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}

	e.call("POST", "/api/local/share-app", map[string]bool{"enabled": false}, 200, &info)
	if info.Enabled || len(info.Files) != 0 {
		t.Fatalf("disabled info = %+v", info)
	}
	hc.CloseIdleConnections()
	if _, err := hc.Get(base + "/"); err == nil {
		t.Fatal("the page must be gone after disabling")
	}
}

func TestShareHelpers(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, want string }{
		{"windows", "amd64", "ChimeraLink-Windows-x64.exe"}, {"linux", "amd64", "chimeralink-linux-x64"},
		{"linux", "arm64", "chimeralink-linux-arm64"}, {"darwin", "arm64", ""}, {"windows", "arm64", ""},
	} {
		if got := selfBuildName(tc.goos, tc.goarch); got != tc.want {
			t.Errorf("selfBuildName(%s/%s) = %q", tc.goos, tc.goarch, got)
		}
	}
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Edg/120":          "windows",
		"Mozilla/5.0 (X11; Linux x86_64) Firefox/120":                "linux-x64",
		"Mozilla/5.0 (X11; Linux aarch64) Chromium":                  "linux-arm64",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Safari":        "macos",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)":     "",
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) Chrome/120 Mobile": "",
		"curl/8.0": "",
		"Mozilla/5.0 (X11; CrOS x86_64 15633.69.0) AppleWebKit/537.36 (KH": "linux-x64",
	} {
		if got := recommendFor(ua); got != want {
			t.Errorf("recommendFor(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestStateIgnoresSelfAndInvalidPeers(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	self := testPeer("10.0.0.1:47474")
	self.Info.ID = testSelfID
	bogus := testPeer("10.0.0.2:47474")
	bogus.Info.ID = "not-an-id"
	e.disc.setPeers(self, bogus, testPeer("10.0.0.3:47474"))
	if got := e.a.peerViews(); len(got) != 1 || got[0].ID != testPeerID {
		t.Fatalf("peers = %+v", got)
	}
}

// TestSaveBlenderAddon: POST /api/local/render/addon saves the add-on's zip in the
// download folder (replacing an earlier copy) and shows it.
func TestSaveBlenderAddon(t *testing.T) {
	e := newTestEnv(t, ModeHeadless)
	want := filepath.Join(e.a.store.DownloadDir(), blender.ZipName)
	if err := os.WriteFile(want, []byte("an older copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got addonResponse
	e.call("POST", "/api/local/render/addon", nil, 200, &got)
	if got.Path != want {
		t.Fatalf("path = %q, want %q", got.Path, want)
	}
	data, err := os.ReadFile(want)
	zip, _ := blender.Zip()
	if err != nil || string(data) != string(zip) {
		t.Fatalf("the saved file isn't the add-on's zip (%v)", err)
	}
	if s := e.sys.snapshot(); !slices.Equal(s.revealed, []string{want}) {
		t.Errorf("revealed = %q", s.revealed)
	}
	entries, _ := os.ReadDir(e.a.store.DownloadDir())
	if len(entries) != 1 {
		t.Errorf("the download folder holds %d files, want only the add-on", len(entries))
	}
}
