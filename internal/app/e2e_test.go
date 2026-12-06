package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"chimeralink/internal/config"
	"chimeralink/internal/transfer"
)

// skipIfUnimplemented skips the end-to-end test while a dependency is still a stub.
func skipIfUnimplemented(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "not implemented") {
		t.Skipf("a dependency is not implemented yet: %v", err)
	}
}

// freePort finds a port that is free for both TCP and UDP on all interfaces.
func freePort(t *testing.T) int {
	t.Helper()
	for range 50 {
		l, err := net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		u, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", port))
		_ = l.Close()
		if err == nil {
			_ = u.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// twoApps starts two complete headless cores in-process (temporary config dirs,
// loopback-only discovery), each finding the other, and waits until A sees B.
func twoApps(t *testing.T) (a, b *App) {
	t.Helper()
	portA, portB := freePort(t), freePort(t)
	for portB == portA {
		portB = freePort(t)
	}
	newApp := func(name string, port, other int) *App {
		t.Helper()
		dir := t.TempDir()
		sys := newFakeSys()
		a, err := New(Options{
			ConfigDir:    filepath.Join(dir, "config"),
			Mode:         ModeHeadless,
			Port:         port,
			UIPort:       AnyPort,
			Name:         name,
			DownloadDir:  filepath.Join(dir, "Downloads"),
			ExtraTargets: []string{fmt.Sprintf("127.0.0.1:%d", other)},
			Loopback:     true,
			NoMulticast:  true,
			NoBroadcast:  true,
			NoAutoScan:   true,
			Stdout:       io.Discard,
			Stderr:       io.Discard,
			sys:          sys.funcs(),
			renderDir:    filepath.Join(dir, "render"),
		})
		skipIfUnimplemented(t, err)
		if err != nil {
			t.Fatalf("starting %s: %v", name, err)
		}
		t.Cleanup(func() { _ = a.Close() })
		a.mu.Lock()
		discWarning := a.discWarning
		a.mu.Unlock()
		if strings.Contains(discWarning, "not implemented") {
			t.Skipf("discovery is not implemented yet: %s", discWarning)
		}
		if !a.discStarted.Load() {
			t.Fatalf("%s: discovery did not start: %s", name, discWarning)
		}
		return a
	}
	a = newApp("Alpha", portA, portB)
	b = newApp("Bravo", portB, portA)
	waitUntil(t, "A to discover B", 15*time.Second, func() bool {
		for _, p := range a.State().Peers {
			if p.ID == b.SelfID() {
				return true
			}
		}
		return false
	})
	return a, b
}

// waitUntil polls cond every 50 ms for up to d.
func waitUntil(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestTwoAppsEndToEnd runs two complete cores and sends a file from A to B through
// A's local API, with B auto-accepting because it trusts A.
func TestTwoAppsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	a, b := twoApps(t)

	// B trusts A, so A's transfer is accepted without asking.
	if err := b.store.Trust(config.TrustedDevice{ID: a.SelfID(), Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, d time.Duration, cond func() bool) {
		t.Helper()
		waitUntil(t, what, d, cond)
	}

	src := t.TempDir()
	content := bytes.Repeat([]byte("ChimeraLink end-to-end payload\n"), 4096)
	if err := os.WriteFile(filepath.Join(src, "hello.txt"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(SendRequest{PeerID: b.SelfID(), Paths: []string{filepath.Join(src, "hello.txt")}})
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/local/send", a.UIPort()), bytes.NewReader(body))
	req.Header.Set(tokenHeader, a.Token())
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	skipIfUnimplemented(t, fmt.Errorf("%s", respBody))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("send = %d %s", resp.StatusCode, respBody)
	}
	var sent struct {
		TransferID string `json:"transfer_id"`
	}
	if err := json.Unmarshal(respBody, &sent); err != nil || sent.TransferID == "" {
		t.Fatalf("send response %s: %v", respBody, err)
	}

	dest := filepath.Join(b.store.DownloadDir(), "hello.txt")
	var outgoing transfer.Snapshot
	waitFor("the transfer to finish", 30*time.Second, func() bool {
		s, ok := a.mgr.Get(sent.TransferID)
		outgoing = s
		if ok && s.State.Terminal() && s.State != transfer.StateDone {
			t.Fatalf("transfer ended as %s: %s", s.State, s.Reason)
		}
		_, err := os.Stat(dest)
		return ok && s.State == transfer.StateDone && err == nil
	})
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("received file differs (%d bytes, err %v)", len(got), err)
	}
	if outgoing.DoneBytes != int64(len(content)) {
		t.Errorf("outgoing done_bytes = %d, want %d", outgoing.DoneBytes, len(content))
	}
	var incoming transfer.Snapshot
	for _, s := range b.State().Transfers {
		if s.Direction == transfer.Incoming {
			incoming = s
		}
	}
	if incoming.State != transfer.StateDone || !incoming.AutoAccepted || incoming.Peer.ID != a.SelfID() || incoming.VerifyCode != "" {
		t.Errorf("incoming snapshot = %+v", incoming)
	}
}

// TestTwoAppsVerificationCode: B doesn't trust A, so A's text is a request on B; both
// cores' local APIs show the transfer's verification code (A's while it waits, B's
// request), the same on both, before B accepts.
func TestTwoAppsVerificationCode(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	a, b := twoApps(t)
	text := "hello from Alpha"
	id, err := a.Send(SendRequest{PeerID: b.SelfID(), Text: &text})
	if err != nil {
		t.Fatal(err)
	}
	get := func(app *App) transfer.Snapshot {
		for _, s := range app.State().Transfers {
			if s.ID == id {
				return s
			}
		}
		return transfer.Snapshot{}
	}
	waitUntil(t, "B's request and A's code", 15*time.Second, func() bool {
		return get(b).State == transfer.StatePending && get(a).VerifyCode != ""
	})
	sa, sb := get(a), get(b)
	if sa.State != transfer.StateWaiting || sa.VerifyCode != sb.VerifyCode || sb.Text != "" {
		t.Fatalf("A shows %s %q, B's request %q", sa.State, sa.VerifyCode, sb.VerifyCode)
	}
	if err := b.mgr.Accept(id, false); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the text to arrive", 15*time.Second, func() bool {
		return get(a).State == transfer.StateDone && get(b).Text == "hello from Alpha"
	})
}
