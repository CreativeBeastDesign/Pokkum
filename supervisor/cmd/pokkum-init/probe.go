package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Timeouts and intervals for the probe server. These are small on purpose: a
// probe endpoint that itself hangs defeats the point of having one, and a
// kubelet's default probe timeout is one second.
const (
	// probeHeaderTimeout bounds how long the probe server waits for a client to
	// finish sending request headers. gosec flags a bare http.Server with no
	// ReadHeaderTimeout as a slow-loris exposure; a probe port that only ever
	// answers /healthz and /readyz has no reason to hold a connection open
	// longer than this.
	probeHeaderTimeout = 3 * time.Second

	// probeShutdownTimeout bounds how long Shutdown waits for in-flight probe
	// requests to finish. The probe server is not the thing anyone is waiting
	// on when the container exits, so this stays short rather than sharing the
	// child's much longer graceful-shutdown window.
	probeShutdownTimeout = 2 * time.Second

	// defaultReadyInterval is how often /readyz re-dials the application port
	// in production. Tests override it directly (this file's tests live in
	// package main) so they never sleep for a second to observe a tick.
	defaultReadyInterval = 1 * time.Second

	// dialTimeout bounds a single readiness dial. It must be well under
	// defaultReadyInterval so a wedged dial cannot delay the next tick
	// indefinitely.
	dialTimeout = 500 * time.Millisecond

	// readyRequestTimeout bounds one GET to the application's readiness path,
	// connect included. Longer than dialTimeout because it covers a whole
	// HTTP exchange, still under defaultReadyInterval so a slow endpoint
	// cannot stack requests: a check that has not answered in time is a
	// "not ready", which is what a slow dependency check should produce.
	readyRequestTimeout = 800 * time.Millisecond

	// readyBodyLimit caps how much of the readiness response is read. Only
	// the status code matters; the body is drained so the connection closes
	// cleanly, and the first bytes are kept for the log line on a failure.
	readyBodyLimit = 4 << 10

	// fastReadyInterval is the re-check period used until the first
	// successful check. An application that is still booting is probed several
	// times a second so a rollout turns ready within ~150 ms of the app
	// becoming ready, instead of lagging by up to defaultReadyInterval. Once a
	// check succeeds the loop drops to p.interval for good. The effective fast
	// period never exceeds p.interval.
	fastReadyInterval = 150 * time.Millisecond

	// readyBodyDrainLimit bounds how much of an oversized readiness body is
	// discarded after the logged head, so the keep-alive connection can be
	// reused without letting a misbehaving endpoint stream unbounded data.
	readyBodyDrainLimit = 64 << 10

	// readyIdleConnTimeout closes the readiness client's idle keep-alive
	// connection if no tick uses it (the loop ticks every p.interval, so this
	// only matters for a stalled loop).
	readyIdleConnTimeout = 30 * time.Second
)

// ProbeServer serves the liveness and readiness endpoints a container runtime
// polls. It depends on ProcessState rather than *Supervisor - see the seam
// comment on that interface in supervisor.go and on TestStateSeamForProbeServer
// in supervisor_test.go, which pins the contract this file builds against.
//
// A ProbeServer must not be able to take the child or the supervisor down: a
// failure to bind its port, or any error out of ListenAndServe, is logged and
// swallowed. The application's own liveness has nothing to do with whether
// this diagnostic endpoint happens to be reachable.
type ProbeServer struct {
	state   ProcessState
	appPort int
	log     *slog.Logger

	// interval is the readiness re-check period. A struct field rather than a
	// package constant so tests can inject a short one instead of sleeping for
	// real ticker intervals.
	interval time.Duration

	// dialer is how /readyz proves the application is accepting connections.
	// Injected so tests can exercise the anti-latch behaviour without needing
	// dialTimeout to actually elapse against a firewalled port.
	dialer func(ctx context.Context, network, address string) (net.Conn, error)

	// ready is the cached outcome of the last dial, read by every /readyz
	// request and written only by the readiness loop. Probe traffic can never
	// be used to hammer the application because a request never triggers a
	// dial of its own.
	ready atomic.Bool

	// attestationPending, while set, forces /readyz to answer 503 regardless
	// of the dial result. It exists because the probe listener now binds
	// BEFORE startup attestation runs (see main.go): the container answers
	// /healthz with a real HTTP status while /app is being hashed instead of
	// refusing the connection, and this flag is what keeps the earlier bind
	// from also meaning "ready".
	//
	// The zero value is deliberately "not pending": readiness is gated only
	// when a caller explicitly declares an attestation in flight
	// (BeginAttestation). A ProbeServer nobody tells about attestation — every
	// test that constructs one directly, and any future embedder — behaves
	// exactly as it did before this field existed.
	//
	// This is defence in depth, NOT the fail-closed gate. The gate is
	// unchanged and lives in main: verifyAttestation's error exits the process
	// with exitAttestationMismatch before Supervisor.Run is ever entered, so
	// the child is never exec'd on a mismatch. Nothing here can let a
	// mismatched tree start an application; the flag only stops a load
	// balancer from being told "ready" during the window where the answer is
	// still unknown.
	attestationPending atomic.Bool

	// readyPath, when non-empty, switches the readiness check from a TCP
	// connect to an HTTP GET of this path on the application (UseReadyPath).
	// Written once before Serve starts the loop and read only by the loop.
	readyPath string

	// client is the readiness HTTP client, built on first use and reused for
	// every tick: one Transport (with a keep-alive connection to the loopback
	// app) instead of a fresh Client+Transport per tick. Per-probe timeouts
	// still come from the request context (readyRequestTimeout), so a hung
	// app cannot wedge the loop whatever the connection state. Built lazily,
	// not in NewProbeServer, so a test that swaps p.dialer after construction
	// is honoured.
	client     *http.Client
	clientOnce sync.Once

	// lastReadyDetail is the outcome the loop last logged, so a failing
	// readiness endpoint produces one log line per change instead of one per
	// second. Touched only by the readiness loop goroutine.
	lastReadyDetail string

	srv *http.Server
}

// NewProbeServer builds a ProbeServer listening on probePort that answers
// liveness from state and readiness by dialing appPort.
//
// A nil logger discards output, matching New in supervisor.go.
func NewProbeServer(state ProcessState, probePort, appPort int, log *slog.Logger) *ProbeServer {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	p := &ProbeServer{
		state:    state,
		appPort:  appPort,
		log:      log,
		interval: defaultReadyInterval,
		dialer:   (&net.Dialer{}).DialContext,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", p.handleHealthz)
	mux.HandleFunc("/readyz", p.handleReadyz)

	p.srv = &http.Server{
		Addr:              net.JoinHostPort("", strconv.Itoa(probePort)),
		Handler:           mux,
		ReadHeaderTimeout: probeHeaderTimeout,
		ReadTimeout:       probeHeaderTimeout,
		WriteTimeout:      probeHeaderTimeout,
		IdleTimeout:       probeHeaderTimeout,
	}

	return p
}

// BeginAttestation marks startup attestation as in flight, which makes
// /readyz answer 503 until AttestationPassed is called. Call it before
// starting Serve so no readiness answer can be given for the window between
// the bind and the verdict.
func (p *ProbeServer) BeginAttestation() { p.attestationPending.Store(true) }

// UseReadyPath makes readiness ask the application itself: each tick sends
// GET <path> to the app port, and /readyz is 200 only while that answers 2xx.
// An empty path keeps the plain TCP-connect check, which is the behaviour of
// every image built without a readiness path. Call it before Serve.
func (p *ProbeServer) UseReadyPath(path string) { p.readyPath = path }

// AttestationPassed clears the readiness gate BeginAttestation set. It is only
// ever called on the success path — a failed attestation exits the process, so
// the flag is never cleared by a failure.
func (p *ProbeServer) AttestationPassed() { p.attestationPending.Store(false) }

// Serve binds the probe port and serves until Shutdown is called or ctx is
// cancelled. It is meant to be run on its own goroutine:
//
//	probeSrv := NewProbeServer(sup, sup.ProbePort(), sup.AppPort(), log)
//	go probeSrv.Serve(context.Background())
//	defer probeSrv.Shutdown()
//
// A failure to bind the probe port is logged and Serve simply returns. It
// must never be treated as fatal: an operator who cannot curl /healthz still
// wants the application itself to keep running.
func (p *ProbeServer) Serve(ctx context.Context) {
	ln, err := net.Listen("tcp", p.srv.Addr)
	if err != nil {
		p.log.Error("probe server failed to bind; liveness and readiness checks are unavailable",
			"addr", p.srv.Addr, "error", err)
		return
	}
	p.serve(ctx, ln)
}

// serve runs the readiness loop and the HTTP server against an
// already-created listener. Split out from Serve so tests can supply a
// listener bound to an OS-chosen ephemeral port and read back its address,
// rather than guessing at a free port to configure the server with up front.
func (p *ProbeServer) serve(ctx context.Context, ln net.Listener) {
	loopCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go p.runReadinessLoop(loopCtx)

	p.log.Info("probe server listening", "addr", ln.Addr().String())
	if err := p.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		p.log.Error("probe server stopped unexpectedly", "error", err)
	}
}

// Shutdown stops the probe server, closing its listener and ending the
// readiness loop (which exits when serve's Serve call returns and cancels
// loopCtx). It is safe to call even if Serve was never started or failed to
// bind.
func (p *ProbeServer) Shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), probeShutdownTimeout)
	defer cancel()
	p.closeReadyClient()
	if err := p.srv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		p.log.Warn("probe server did not shut down cleanly", "error", err)
	}
}

// handleHealthz answers liveness purely from the supervisor's own bookkeeping
// of the child - never by touching the application's HTTP port. This is the
// entire point of a liveness probe: it must cost nothing and must never
// trigger application work (an SSR render, a DB ping) just because a kubelet
// asked if the process is alive.
//
// This mirrors the seam contract documented on State in supervisor.go: a
// liveness handler answers from Started && Running.
func (p *ProbeServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	st := p.state.State()
	// Restarting is the one case where "no child is running" is not a
	// liveness failure: a dev-mode restart has deliberately stopped the old
	// process and is about to start its replacement. Answering 503 through
	// that window would let the kubelet kill the container on the very
	// rebuild the developer is waiting on. Readiness still drops (see
	// handleReadyz, which requires Running), so nothing is routed to a pod
	// that is not serving.
	if !st.Started || (!st.Running && !st.Restarting) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handleReadyz answers readiness from the cached result of the readiness
// loop, plus an immediate check of attestationPending and of ShuttingDown. ShuttingDown is read fresh on
// every request rather than folded into the cached ready flag so that a pod
// leaves the load balancer the instant a termination signal lands, without
// waiting for the next dial tick.
func (p *ProbeServer) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	st := p.state.State()
	if p.attestationPending.Load() || st.ShuttingDown || !st.Running || !p.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// runReadinessLoop re-dials the application port on a ticker for as long as
// ctx is live, keeping p.ready current.
//
// The ticker, not a one-shot check, is the whole point: a readiness probe
// that only ever proves true and never re-verifies is worse than none,
// because it lets a load balancer keep sending traffic to an application that
// has since stopped accepting connections.
func (p *ProbeServer) runReadinessLoop(ctx context.Context) {
	// The keep-alive connection must not outlive the loop.
	defer p.closeReadyClient()

	// Check once immediately rather than waiting for the first tick, so
	// readiness converges promptly after the application starts listening
	// instead of lagging by up to a full interval.
	p.checkReady(ctx)

	// Probe fast until the first success, then settle on p.interval. Only the
	// FIRST success switches: a later failure keeps the normal cadence, since
	// a flapping app does not need to be polled harder.
	period := p.interval
	if !p.ready.Load() && fastReadyInterval < period {
		period = fastReadyInterval
	}
	timer := time.NewTimer(period)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			p.checkReady(ctx)
			if period != p.interval && p.ready.Load() {
				period = p.interval
			}
			timer.Reset(period)
		}
	}
}

// checkReady performs one readiness check and updates the cached flag.
//
// Without a ready path it is a TCP connect: a successful connect is proof
// enough that the application is accepting connections, and skipping an HTTP
// round trip keeps the check cheap enough to run every tick indefinitely.
//
// With a ready path the application decides: one GET per tick, 2xx is ready,
// anything else (another status, a redirect, a timeout, a refused
// connection) is not. The request is still issued by this loop and never by
// a probe request, so kubelet traffic cannot multiply load on the app or on
// whatever dependency its endpoint checks.
func (p *ProbeServer) checkReady(ctx context.Context) {
	if p.readyPath != "" {
		p.recordReady(p.checkReadyPath(ctx))
		return
	}

	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.appPort))
	conn, err := p.dialer(dialCtx, "tcp", addr)
	if err != nil {
		p.ready.Store(false)
		return
	}
	_ = conn.Close()
	p.ready.Store(true)
}

// checkReadyPath sends one GET to the application's readiness path and
// returns whether it answered 2xx, with a short description of the outcome.
func (p *ProbeServer) checkReadyPath(ctx context.Context) (bool, string) {
	reqCtx, cancel := context.WithTimeout(ctx, readyRequestTimeout)
	defer cancel()

	// The host is fixed to the loopback app port; only the path comes from the
	// environment, and validReadyPath has already rejected anything that could
	// name another host ("//host", a scheme, a backslash). gosec's G704 taint
	// analysis sees an env-derived string reach a request and cannot see that,
	// so it is excluded at these two sites rather than repo-wide.
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p.appPort)) + p.readyPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil) //nolint:gosec // G704: loopback host, validated path (see above)
	if err != nil {
		return false, "invalid readiness request: " + err.Error()
	}
	req.Header.Set("User-Agent", "pokkum-init/"+version+" (readiness)")

	resp, err := p.readyClient().Do(req) //nolint:gosec // G704: loopback host, validated path (see above)
	if err != nil {
		return false, "readiness endpoint unreachable: " + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	head, _ := io.ReadAll(io.LimitReader(resp.Body, readyBodyLimit))
	// Drain a bounded remainder so the connection returns to the idle pool.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, readyBodyDrainLimit))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, "ready"
	}
	detail := fmt.Sprintf("readiness endpoint answered %d", resp.StatusCode)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		detail += " (is the route deployed at this path? a SvelteKit paths.base must be included)"
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		detail += " (a redirect, often an auth hook; exclude the readiness route from it)"
	}
	if body := strings.TrimSpace(string(head)); body != "" {
		if len(body) > 200 {
			body = body[:200] + "..."
		}
		detail += ": " + body
	}
	return false, detail
}

// readyClient returns the shared readiness client, building it on first use.
func (p *ProbeServer) readyClient() *http.Client {
	p.clientOnce.Do(func() {
		p.client = &http.Client{
			// The injected dialer, so tests can drive this path exactly like
			// the TCP check. Keep-alive on: the app is on loopback, one idle
			// connection is cheap, and reusing it saves a connect per tick. A
			// connection the app closed meanwhile is retried on a fresh one by
			// the transport (GET is idempotent).
			Transport: &http.Transport{
				DialContext:         p.dialer,
				MaxIdleConns:        1,
				MaxIdleConnsPerHost: 1,
				IdleConnTimeout:     readyIdleConnTimeout,
				// Belt and braces beside the per-request context deadline.
				ResponseHeaderTimeout: readyRequestTimeout,
			},
			// A redirect is an answer, not a detour to follow: an auth hook
			// bouncing /api/ready to /login means the endpoint is not
			// reachable as configured, and following it would report the
			// login page's 200.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
	return p.client
}

// closeReadyClient drops the idle keep-alive connection, if a client exists.
func (p *ProbeServer) closeReadyClient() {
	if p.readyPath == "" {
		return
	}
	p.readyClient().CloseIdleConnections()
}

// recordReady stores the result and logs only when the outcome changes.
func (p *ProbeServer) recordReady(ok bool, detail string) {
	p.ready.Store(ok)
	if detail == p.lastReadyDetail {
		return
	}
	p.lastReadyDetail = detail
	if ok {
		p.log.Info("application readiness endpoint reports ready", "path", p.readyPath)
		return
	}
	p.log.Warn("application not ready", "path", p.readyPath, "reason", detail)
}
