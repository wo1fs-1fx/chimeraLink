package peer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"chimeralink/internal/identity"
	"chimeralink/internal/protocol"
)

const (
	readHeaderTimeout = 10 * time.Second
	// idleTimeout closes kept-alive connections that carry no request. The Client's
	// idleConnTimeout is shorter, so a client never reuses a connection that the
	// server is just closing.
	idleTimeout    = 30 * time.Second
	maxHeaderBytes = 64 << 10
	// requestReadTimeout bounds reading a request whose handler never reads its body
	// (net/http discards up to 256 KiB of it afterwards). Handlers that read a body
	// replace it with their own rolling deadline.
	requestReadTimeout = 30 * time.Second
	// maxTrustedOfferReads and maxUntrustedOfferReads bound how many offer bodies (up
	// to 64 MiB each) from trusted senders and from everyone else are being read and
	// decoded at the same time, which bounds memory use. Each class has its own pool.
	maxTrustedOfferReads   = 4
	maxUntrustedOfferReads = 2
	// maxOfferReadsPerIP bounds the untrusted offer bodies read at the same time from
	// one remote IP address, so that one address cannot take the whole untrusted pool.
	maxOfferReadsPerIP = 1
	// maxOfferWaitersPerIP bounds the untrusted offers from one remote IP address that
	// wait for a read slot; any more are answered "busy" at once. A waiting request
	// cannot notice that its sender went away (net/http only watches a connection once
	// the body has been read), so waiters must be few.
	maxOfferWaitersPerIP = 4
	// busyLogInterval is the least time between two log lines about "busy" answers.
	busyLogInterval = 30 * time.Second
)

// Timings of the offer route. They are variables so tests can shrink them; a Server
// copies them when it is created.
var (
	// offerReadTimeout is the rolling read deadline while a trusted sender's offer
	// body arrives, and offerReadLimit caps the total time spent reading any offer.
	offerReadTimeout = 30 * time.Second
	offerReadLimit   = 3 * time.Minute
	// trustedOfferWait is how long a trusted sender's offer waits for a free slot
	// before it is answered "busy".
	trustedOfferWait = 3 * time.Minute

	// untrustedOfferWait is how long an offer from anyone else waits for a free slot
	// (and for a free slot of its remote IP) before it is answered "busy".
	untrustedOfferWait = 10 * time.Second
	// untrustedOfferIdle is the rolling read deadline of an untrusted offer body. Its
	// total read time is limited to min(offerReadLimit, untrustedOfferBase +
	// Content-Length / untrustedOfferRate).
	untrustedOfferIdle       = 10 * time.Second
	untrustedOfferBase       = 15 * time.Second
	untrustedOfferRate int64 = 256 << 10 // bytes per second

	// drainTimeout bounds how long net/http may go on reading (and discarding) the
	// rest of a request body that a handler did not read to the end.
	drainTimeout = 2 * time.Second

	// offerIPKey maps a remote "ip:port" to the key of the per-IP limits (connections,
	// untrusted offer reads and waits); a variable so tests can tell loopback clients
	// apart.
	offerIPKey = remoteIP
)

// serverTiming is a Server's copy of the timing variables above.
type serverTiming struct {
	offerReadTimeout, offerReadLimit, trustedOfferWait         time.Duration
	untrustedOfferWait, untrustedOfferIdle, untrustedOfferBase time.Duration
	untrustedOfferRate                                         int64
	drainTimeout                                               time.Duration
	ipKey                                                      func(remoteAddr string) string
	conns                                                      connLimitConfig
}

func currentTiming() serverTiming {
	return serverTiming{
		offerReadTimeout: offerReadTimeout, offerReadLimit: offerReadLimit, trustedOfferWait: trustedOfferWait,
		untrustedOfferWait: untrustedOfferWait, untrustedOfferIdle: untrustedOfferIdle, untrustedOfferBase: untrustedOfferBase,
		untrustedOfferRate: untrustedOfferRate, drainTimeout: drainTimeout, ipKey: offerIPKey,
		conns: connLimits,
	}
}

// Server serves the peer API.
type Server struct {
	id     *identity.Identity
	h      Handler
	trust  TrustChecker    // nil: every sender counts as untrusted
	pre    OfferPrechecker // nil: every offer is read
	sas    SASHandler      // nil: no transfer takes a verification nonce
	render RenderHandler   // nil: the render routes answer 404 (guarded by mu)
	logf   func(format string, args ...any)
	timing serverTiming

	trustedOffers   chan struct{} // slots for reading trusted senders' offers
	untrustedOffers chan struct{} // slots for reading everyone else's offers
	offerIPs        ipSlots       // per-IP slots for untrusted offers
	quit            chan struct{} // closed by Close: stops waiting for slots
	lastBusyLog     atomic.Int64  // unix nanoseconds of the last log line about "busy"

	mu     sync.Mutex
	srv    *http.Server
	ln     *limitListener // connection limits; nil before Start
	port   int
	closed bool
}

// NewServer creates a server presenting id's certificate and requiring client certs.
// logf may be nil. When h also implements TrustChecker, trusted senders' offers are
// read under their own limits; when it implements OfferPrechecker, offers it would turn
// down anyway are answered without being read (see Start); when it implements
// SASHandler, senders can reveal their verification nonces.
func NewServer(id *identity.Identity, h Handler, logf func(format string, args ...any)) *Server {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := &Server{
		id: id, h: h, logf: logf, timing: currentTiming(),
		trustedOffers:   make(chan struct{}, maxTrustedOfferReads),
		untrustedOffers: make(chan struct{}, maxUntrustedOfferReads),
		quit:            make(chan struct{}),
	}
	s.trust, _ = h.(TrustChecker)
	s.pre, _ = h.(OfferPrechecker)
	s.sas, _ = h.(SASHandler)
	return s
}

// Start listens on 0.0.0.0:port (TCP). If that port is in use it falls back to an
// OS-assigned port. It serves in a background goroutine and returns the actual port.
// Server settings: ReadHeaderTimeout 10s, IdleTimeout 30s, MaxHeaderBytes 64 KiB,
// ReadTimeout 30s (it only matters for request bodies that no handler reads: the body
// routes set their own rolling deadlines, so uploads may take as long as they need).
// Routes: GET /api/v1/info, POST /api/v1/transfers, PUT /api/v1/transfers/{id}/data,
// GET /api/v1/transfers/{id}, DELETE /api/v1/transfers/{id},
// POST /api/v1/transfers/{id}/sas, and the render routes (SetRenderHandler; 404 without
// a RenderHandler). Anything else → 404.
//
// Connections: at most 32 at a time from one remote IP address (256 for 10 minutes
// after a trusted device identified itself on it) and 1024 in total, counted when they
// are accepted (before the TLS handshake). Once a trusted device (TrustChecker) has
// made a request on a connection, that connection is vouched for: it no longer counts
// toward its IP's limit (it still counts toward the total) and it is never reset to
// make room. A connection that would exceed a limit makes room for itself: the
// listener resets the oldest unvouched connection that has been open for at least 2 s
// or on which a device that isn't trusted has made a request — from the same IP for
// the per-IP limit; for the total, from the IP with the most unvouched connections
// among the IPs that have such a connection. Only when there is none is the new
// connection reset at once. Either is logged at most once per 30 s, with the limit in
// effect.
//
// Offers: the sender is told apart (Handler implementing TrustChecker) before the body
// is read. Bodies are limited to protocol.MaxOfferBytes (else 413). Next, a Handler
// implementing OfferPrechecker may turn the offer down at once: it is answered HTTP
// 200 with the Handler's answer and its body is not read. Bodies are decoded as they
// arrive (see decodeOffer): an offer that is not a JSON object, or one of whose
// "files" elements is not one, is answered 400 "invalid offer: malformed JSON", and
// one whose "files" array goes on past protocol.MaxFiles elements is answered 400
// "invalid offer: more than 200000 files" as soon as the next element starts, without
// reading further. Each class has its own pool of read slots:
//   - trusted senders: 4 bodies at a time, rolling 30 s read deadline, 3 min in total;
//     an offer that finds no free slot within 3 min is answered "busy".
//   - everyone else: 2 bodies at a time, at most 1 of them per remote IP,
//     Content-Length required (else 411), rolling 10 s read deadline and min(3 min,
//     15 s + size at 256 KiB/s) in total. At most 4 offers per remote IP wait for a
//     slot: any more, and an offer that finds no free slot within 10 s, are answered
//     HTTP 200 {"status":"busy"} without their body being read.
//
// Verification nonces (POST …/sas, see SASHandler): the body is read with the
// untrusted offers' rolling deadline (10 s), for at most that long in total, and at
// most protocol.MaxSASRevealBytes of it; one that is not a JSON object within that
// size reaches the Handler as nonce "". A body that could not be read to its end (the
// connection broke or stalled) is answered 400 {"status":"error","reason":"incomplete
// request"} without calling the Handler, so that the sender sends it again
// (ErrIncompleteRequest). The answer is 200
// {"status":"pending","sas_nonce":…} (protocol.SASAnswer) or the Handler's code with
// {"status":"error","reason":…}.
//
// Uploads require Content-Length (else 411), pass it as size and are read with a
// rolling 60 s read deadline (http.ResponseController) so stalled senders are dropped.
// A connection on which a body was not read to the end (or a read failed or was
// aborted) is closed after the answer instead of being kept alive; net/http discards
// at most 256 KiB of an unread rest, for at most 2 s.
func (s *Server) Start(port int) (int, error) {
	if s.id == nil || s.h == nil {
		return 0, errors.New("peer: server needs an identity and a handler")
	}
	if port < 0 || port > 65535 {
		return 0, fmt.Errorf("peer: invalid port %d", port)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return 0, errors.New("peer: server is closed")
	case s.srv != nil:
		return 0, errors.New("peer: server already started")
	}
	ln, err := listen(port)
	if err != nil && port != 0 {
		s.logf("peer: port %d unavailable (%v); using an OS-assigned port", port, err)
		ln, err = listen(0)
	}
	if err != nil {
		return 0, fmt.Errorf("peer: listen: %w", err)
	}
	var protos http.Protocols
	protos.SetHTTP1(true)
	srv := &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       requestReadTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(logWriter(s.logf), "", 0),
		Protocols:         &protos,
		ConnContext:       withLimitedConn,
	}
	s.srv = srv
	s.port = ln.Addr().(*net.TCPAddr).Port
	// The limits apply before the TLS handshake: refused connections cost nothing more.
	s.ln = newLimitListener(ln, s.timing.conns.perIP, s.timing.conns.total, s.timing.ipKey, s.logf)
	s.ln.evictAge = s.timing.conns.evictAge
	tlsLn := tls.NewListener(s.ln, s.tlsConfig())
	go func() {
		if err := srv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logf("peer: server stopped: %v", err)
		}
	}()
	return s.port, nil
}

// Port returns the listening port (0 before Start).
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}

// Close stops the listener and closes active connections.
func (s *Server) Close() error {
	s.mu.Lock()
	srv := s.srv
	already := s.closed
	if !already {
		s.closed = true
		close(s.quit)
	}
	s.mu.Unlock()
	if srv == nil || already {
		return nil
	}
	return srv.Close()
}

func listen(port int) (net.Listener, error) {
	lc := net.ListenConfig{KeepAliveConfig: net.KeepAliveConfig{
		Enable: true, Idle: keepAliveIdle, Interval: keepAliveInterval, Count: keepAliveCount,
	}}
	return lc.Listen(context.Background(), "tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
}

func (s *Server) tlsConfig() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{s.id.Certificate},
		// Any certificate is accepted: callers are identified by the fingerprint of
		// their key (TLS 1.3 makes them prove possession of it), not by a CA.
		ClientAuth:             tls.RequireAnyClientCert,
		MinVersion:             tls.VersionTLS13,
		NextProtos:             []string{"http/1.1"},
		SessionTicketsDisabled: true,
	}
}

// logWriter adapts logf to the io.Writer that log.Logger needs.
type logWriter func(format string, args ...any)

func (l logWriter) Write(p []byte) (int, error) {
	l("peer: %s", strings.TrimRight(string(p), "\r\n"))
	return len(p), nil
}

type authedHandler func(w http.ResponseWriter, r *http.Request, senderID string)

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+protocol.PathInfo, s.authed(s.handleInfo))
	mux.HandleFunc("POST "+protocol.PathTransfers, s.authed(s.handleOffer))
	mux.HandleFunc("PUT "+protocol.PathTransfers+"/{id}/data", s.authed(s.handleUpload))
	mux.HandleFunc("GET "+protocol.PathTransfers+"/{id}", s.authed(s.handleStatus))
	mux.HandleFunc("DELETE "+protocol.PathTransfers+"/{id}", s.authed(s.handleCancel))
	mux.HandleFunc("POST "+protocol.PathTransfers+"/{id}/sas", s.authed(s.handleSAS))
	s.renderRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, errorBody("not found"))
	})
	return mux
}

// authed identifies the caller by the SPKI fingerprint of its client certificate. A
// connection on which a trusted device identified itself is vouched for (it no longer
// counts toward its IP's connection limit and is never reset to make room); one on
// which anyone else made a request may be reset to make room at any age.
func (s *Server) authed(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			writeJSON(w, http.StatusUnauthorized, errorBody("client certificate required"))
			return
		}
		senderID := identity.FingerprintCert(r.TLS.PeerCertificates[0])
		if c, ok := r.Context().Value(limitedConnKey{}).(*limitedConn); ok && !c.vouched.Load() {
			if s.trust != nil && s.trust.IsTrustedSender(senderID) {
				c.vouch()
			} else {
				c.markUntrusted()
			}
		}
		h(w, r, senderID)
	}
}

// limitedConnKey is the request context key of the connection's *limitedConn.
type limitedConnKey struct{}

// withLimitedConn is the http.Server's ConnContext: it makes a connection's
// *limitedConn (under its TLS layer) available to the requests on it.
func withLimitedConn(ctx context.Context, c net.Conn) context.Context {
	if tc, ok := c.(*tls.Conn); ok {
		c = tc.NetConn()
	}
	if lc, ok := c.(*limitedConn); ok {
		return context.WithValue(ctx, limitedConnKey{}, lc)
	}
	return ctx
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request, _ string) {
	writeJSON(w, http.StatusOK, s.h.Info())
}

func (s *Server) handleOffer(w http.ResponseWriter, r *http.Request, senderID string) {
	offer, code, resp := s.readOffer(w, r, senderID)
	if offer != nil {
		code, resp = s.h.HandleOffer(r.Context(), senderID, r.RemoteAddr, offer)
	}
	writeJSON(w, code, resp)
}

// readOffer reads and decodes the offer body under the limits of the sender's class
// (see Start). On failure it returns a nil offer and the answer to send.
func (s *Server) readOffer(w http.ResponseWriter, r *http.Request, senderID string) (*protocol.Offer, int, protocol.OfferResponse) {
	t := &s.timing
	trusted := s.trust != nil && s.trust.IsTrustedSender(senderID)
	limited := http.MaxBytesReader(w, r.Body, protocol.MaxOfferBytes)
	body := newDeadlineBody(limited, http.NewResponseController(w), t.offerReadTimeout, r.ContentLength, t.drainTimeout)
	defer finishBody(w, body) // before the answer is written
	switch {
	case r.ContentLength > protocol.MaxOfferBytes:
		return nil, http.StatusRequestEntityTooLarge, offerError("offer is too large")
	case r.ContentLength < 0 && !trusted:
		return nil, http.StatusLengthRequired, offerError("Content-Length required")
	}
	if s.pre != nil {
		// The Handler can tell now that it would turn this offer down: answer before
		// taking or waiting for a slot, without reading the body (finishBody discards
		// the rest briefly and closes the connection).
		if resp, ok := s.pre.PrecheckOffer(senderID, r.RemoteAddr, r.ContentLength); !ok {
			return nil, http.StatusOK, refusal(resp)
		}
	}
	release := s.offerSlot(r, trusted)
	if release == nil {
		// Not read at all: finishBody gives net/http a short deadline for discarding it.
		s.logBusy(r.RemoteAddr, trusted)
		return nil, http.StatusOK, protocol.OfferResponse{Status: protocol.StatusBusy}
	}
	defer release()
	limit := t.offerReadLimit
	if !trusted {
		body.timeout = t.untrustedOfferIdle
		rate := max(t.untrustedOfferRate, 1)
		limit = min(limit, t.untrustedOfferBase+time.Duration(max(r.ContentLength, 0))*time.Second/time.Duration(rate))
	}
	body.limit = time.Now().Add(limit)
	offer, err := decodeOffer(body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return nil, http.StatusRequestEntityTooLarge, offerError("offer is too large")
		}
		if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
			return nil, http.StatusRequestTimeout, offerError("the offer arrived too slowly")
		}
		if errors.Is(err, errTooManyFiles) {
			return nil, http.StatusBadRequest, offerError(fmt.Sprintf("invalid offer: more than %d files", protocol.MaxFiles))
		}
		return nil, http.StatusBadRequest, offerError("invalid offer: malformed JSON")
	}
	return offer, 0, protocol.OfferResponse{}
}

// logBusy notes, at most once per busyLogInterval, that an offer was answered "busy"
// because too many offers were arriving at once.
func (s *Server) logBusy(remoteAddr string, trusted bool) {
	now := time.Now().UnixNano()
	last := s.lastBusyLog.Load()
	if last != 0 && now-last < int64(busyLogInterval) || !s.lastBusyLog.CompareAndSwap(last, now) {
		return
	}
	who := "an untrusted device"
	if trusted {
		who = "a trusted device"
	}
	s.logf("peer: too many offers are arriving at once; told %s at %s that this device is busy", who, remoteAddr)
}

func offerError(reason string) protocol.OfferResponse {
	return protocol.OfferResponse{Status: protocol.StatusError, Reason: reason}
}

// refusal is the answer to an offer that the Handler's precheck turned down. Nothing
// was admitted, so it never says "accepted" (that, or no status at all, becomes
// "busy") and never carries a token.
func refusal(resp protocol.OfferResponse) protocol.OfferResponse {
	if resp.Status == "" || resp.Status == protocol.StatusAccepted {
		return protocol.OfferResponse{Status: protocol.StatusBusy}
	}
	resp.Token = ""
	return resp
}

// offerSlot waits for a slot to read an offer body: trusted senders have their own
// pool, everyone else shares another one with at most maxOfferReadsPerIP slots per
// remote IP, and at most maxOfferWaitersPerIP of their offers per remote IP may wait
// for slots (any more give up at once). It gives up (returning nil) after the class's
// wait, when the server closes or when the request's context ends. Otherwise the
// caller must call the returned release function once the body has been read.
func (s *Server) offerSlot(r *http.Request, trusted bool) (release func()) {
	gone := r.Context().Done()
	if trusted {
		timer := time.NewTimer(s.timing.trustedOfferWait)
		defer timer.Stop()
		if !s.acquire(s.trustedOffers, timer.C, gone) {
			return nil
		}
		return func() { <-s.trustedOffers }
	}
	key := s.timing.ipKey(r.RemoteAddr)
	ip := s.offerIPs.get(key)
	haveIP := tryAcquire(ip.sem)
	if !haveIP || !tryAcquire(s.untrustedOffers) {
		// No free slot right now: wait for one, unless enough offers from this IP
		// are waiting already.
		if !s.offerIPs.startWait(ip) {
			if haveIP {
				<-ip.sem
			}
			s.offerIPs.put(key, ip)
			return nil
		}
		ok := s.waitUntrusted(ip, haveIP, gone)
		s.offerIPs.endWait(ip)
		if !ok {
			s.offerIPs.put(key, ip)
			return nil
		}
	}
	return func() {
		<-s.untrustedOffers
		<-ip.sem
		s.offerIPs.put(key, ip)
	}
}

// waitUntrusted waits, for at most untrustedOfferWait, for the slots an untrusted offer
// still needs: its IP's (unless haveIP), then one of the pool. When it gives up it
// gives back the IP slot.
func (s *Server) waitUntrusted(ip *ipSem, haveIP bool, gone <-chan struct{}) bool {
	timer := time.NewTimer(s.timing.untrustedOfferWait)
	defer timer.Stop()
	if !haveIP && !s.acquire(ip.sem, timer.C, gone) {
		return false
	}
	if !s.acquire(s.untrustedOffers, timer.C, gone) {
		<-ip.sem
		return false
	}
	return true
}

// tryAcquire takes a slot of sem if one is free right now.
func tryAcquire(sem chan struct{}) bool {
	select {
	case sem <- struct{}{}:
		return true
	default:
		return false
	}
}

// acquire takes a slot of sem, waiting until timeout fires, gone is closed or the
// server closes. It never waits longer than that.
func (s *Server) acquire(sem chan struct{}, timeout <-chan time.Time, gone <-chan struct{}) bool {
	if tryAcquire(sem) {
		return true
	}
	select {
	case sem <- struct{}{}:
		return true
	case <-timeout:
	case <-gone:
	case <-s.quit:
	}
	return false
}

// ipSlots hands out per-IP semaphores, kept only while someone holds or waits for one.
type ipSlots struct {
	mu   sync.Mutex
	sems map[string]*ipSem
}

type ipSem struct {
	sem     chan struct{}
	refs    int // goroutines holding or waiting for a slot
	waiting int // offers from this IP waiting for a slot (theirs or the pool's)
}

// startWait counts an offer from s's IP as waiting for a slot, unless
// maxOfferWaitersPerIP of them are waiting already.
func (p *ipSlots) startWait(s *ipSem) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.waiting >= maxOfferWaitersPerIP {
		return false
	}
	s.waiting++
	return true
}

// endWait ends what startWait counted.
func (p *ipSlots) endWait(s *ipSem) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s.waiting--
}

func (p *ipSlots) get(key string) *ipSem {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sems == nil {
		p.sems = make(map[string]*ipSem)
	}
	s := p.sems[key]
	if s == nil {
		s = &ipSem{sem: make(chan struct{}, maxOfferReadsPerIP)}
		p.sems[key] = s
	}
	s.refs++
	return s
}

func (p *ipSlots) put(key string, s *ipSem) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.refs--; s.refs == 0 {
		delete(p.sems, key)
	}
}

// remoteIP returns the IP address of a remote "ip:port" (IPv4-mapped IPv6 addresses
// unmapped).
func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return host
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request, senderID string) {
	body := newDeadlineBody(r.Body, http.NewResponseController(w), stallTimeout, r.ContentLength, s.timing.drainTimeout)
	defer body.finish() // also when the handler panics
	if r.ContentLength < 0 {
		finishBody(w, body)
		writeJSON(w, http.StatusLengthRequired, protocol.UploadResponse{Status: protocol.StatusError, Reason: "Content-Length required"})
		return
	}
	token := r.URL.Query().Get("token")
	code, resp := s.h.HandleUpload(r.Context(), senderID, r.PathValue("id"), token, body, r.ContentLength)
	finishBody(w, body)
	writeJSON(w, code, resp)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request, senderID string) {
	resp, ok := s.h.HandleStatus(senderID, r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorBody("unknown transfer"))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request, senderID string) {
	if !s.h.HandleCancel(senderID, r.PathValue("id")) {
		writeJSON(w, http.StatusNotFound, errorBody("unknown transfer"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": string(protocol.StatusCancelled)})
}

// handleSAS takes a sender's verification nonce (see Start and SASHandler).
func (s *Server) handleSAS(w http.ResponseWriter, r *http.Request, senderID string) {
	limited := http.MaxBytesReader(w, r.Body, protocol.MaxSASRevealBytes)
	body := newDeadlineBody(limited, http.NewResponseController(w), s.timing.untrustedOfferIdle, r.ContentLength, s.timing.drainTimeout)
	body.limit = time.Now().Add(s.timing.untrustedOfferIdle)
	read := &answerReader{r: body} // remembers why reading failed
	var reveal protocol.SASReveal
	if err := decodeJSON(read, &reveal); err != nil {
		reveal.Nonce = "" // malformed: the Handler refuses it
	}
	finishBody(w, body)
	if _, tooLarge := errors.AsType[*http.MaxBytesError](read.err); read.err != nil && !tooLarge {
		// The request was cut short: it was not delivered, and the sender may send it
		// again (Client.RevealSAS reports this answer as ErrIncompleteRequest).
		writeJSON(w, http.StatusBadRequest, errorBody(reasonIncompleteRequest))
		return
	}
	if s.sas == nil {
		writeJSON(w, http.StatusNotFound, errorBody("unknown transfer"))
		return
	}
	theirs, code, reason := s.sas.HandleSAS(senderID, r.PathValue("id"), reveal.Nonce)
	if code != http.StatusOK {
		writeJSON(w, code, errorBody(reason))
		return
	}
	writeJSON(w, http.StatusOK, protocol.SASAnswer{Status: protocol.StatusPending, SASNonce: theirs})
}

func errorBody(reason string) map[string]string {
	return map[string]string{"status": string(protocol.StatusError), "reason": reason}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		code = http.StatusInternalServerError
		data = []byte(`{"status":"error","reason":"internal error"}`)
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = w.Write(append(data, '\n'))
}

// finishBody ends the handler's use of a request body. Unless the connection can be
// reused, the answer (written afterwards) tells the client that it will be closed.
func finishBody(w http.ResponseWriter, b *deadlineBody) {
	if !b.finish() {
		w.Header().Set("Connection", "close")
	}
}

// errAborted is returned by deadlineBody reads after Abort.
var errAborted = errors.New("peer: upload aborted")

// aLongTimeAgo is a read deadline in the past: it makes a blocked Read return at once.
var aLongTimeAgo = time.Unix(1, 0)

// deadlineBody wraps a request body: every Read first pushes the connection's read
// deadline timeout into the future (capped at limit), so only a stall of that length
// fails, and Abort unblocks a pending Read at once.
//
// As soon as the whole body has been read (and from the start for an empty body),
// net/http runs a background read on the connection to notice a client that goes
// away, and it owns the read deadline: deadlineBody never moves it again (Abort is a
// no-op then). Moving it would make that background read fail, which cancels the
// connection's context and with it every later request on the kept-alive connection.
//
// A read that fails (stall, Abort, broken stream) has the same effect on the
// connection's context, so finish reports such a connection as not reusable; the
// handler then answers with "Connection: close".
type deadlineBody struct {
	r       io.Reader
	rc      *http.ResponseController
	timeout time.Duration
	limit   time.Time     // optional absolute cap for the deadline
	drain   time.Duration // deadline for discarding an unread rest after finish

	mu        sync.Mutex
	remaining int64 // bytes still expected (−1: unknown)
	complete  bool  // the whole body was read: net/http owns the read deadline
	failed    bool  // a Read failed
	aborted   bool
	finished  bool
	reusable  bool // result of finish
}

func newDeadlineBody(r io.Reader, rc *http.ResponseController, timeout time.Duration, size int64, drain time.Duration) *deadlineBody {
	return &deadlineBody{r: r, rc: rc, timeout: timeout, drain: drain, remaining: size, complete: size == 0}
}

// Read implements io.Reader.
func (b *deadlineBody) Read(p []byte) (int, error) {
	if err := b.arm(); err != nil {
		return 0, err
	}
	n, err := b.r.Read(p)
	b.mu.Lock()
	if b.remaining > 0 {
		b.remaining -= min(int64(n), b.remaining)
	}
	switch {
	case err == io.EOF, err == nil && b.remaining == 0:
		b.complete = true
	case err != nil:
		b.failed = true
	}
	aborted := b.aborted
	b.mu.Unlock()
	if aborted && err != nil {
		err = errAborted
	}
	return n, err
}

// arm moves the read deadline before a Read, unless net/http owns it already.
func (b *deadlineBody) arm() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.aborted:
		return errAborted
	case b.complete || b.finished:
		return nil
	}
	dl := time.Now().Add(b.timeout)
	if !b.limit.IsZero() && dl.After(b.limit) {
		dl = b.limit
	}
	_ = b.rc.SetReadDeadline(dl)
	return nil
}

// Abort makes a blocked Read return immediately and all later Reads fail. It is a
// no-op for an empty body, once all expected bytes have been read and after finish.
func (b *deadlineBody) Abort() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.aborted || b.complete || b.finished || b.remaining == 0 {
		return
	}
	b.aborted = true
	_ = b.rc.SetReadDeadline(aLongTimeAgo)
}

// finish ends the handler's use of the body (idempotent) and reports whether the
// connection may be reused for another request. It may not when the body was not
// read to the end or a read failed or was aborted; net/http then goes on to discard
// up to 256 KiB of an unread rest, and finish gives that a short deadline instead of
// none, so a client that stops sending cannot hold the connection.
func (b *deadlineBody) finish() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.finished {
		return b.reusable
	}
	b.finished = true
	b.reusable = b.complete && !b.failed && !b.aborted
	if !b.complete {
		_ = b.rc.SetReadDeadline(time.Now().Add(b.drain))
	}
	return b.reusable
}
