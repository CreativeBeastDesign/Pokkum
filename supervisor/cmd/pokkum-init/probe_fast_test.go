package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Until the first success the loop probes fast, whatever the configured
// interval: an app that turns ready shortly after start must not wait a full
// (here: one hour) interval to be noticed.
func TestReadyLoopProbesFastUntilFirstSuccess(t *testing.T) {
	var up atomic.Bool
	app := newReadyApp(t, 0, func(w http.ResponseWriter, r *http.Request) {
		if up.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	p := NewProbeServer(newFakeState(State{Started: true, Running: true}), 0, app.port(t), nil)
	p.UseReadyPath("/api/ready")
	startReadyLoop(t, p, time.Hour)

	waitReadyz(t, p, http.StatusServiceUnavailable, time.Second)
	time.AfterFunc(50*time.Millisecond, func() { up.Store(true) })
	start := time.Now()
	waitReadyz(t, p, http.StatusOK, 2*time.Second)
	if took := time.Since(start); took > 3*fastReadyInterval {
		t.Errorf("ready took %s after the app came up, want within ~%s", took, 2*fastReadyInterval)
	}
}

// After the first success the loop settles on the configured interval.
func TestReadyLoopSettlesOnNormalIntervalAfterSuccess(t *testing.T) {
	app := newReadyApp(t, http.StatusOK, nil)
	p := NewProbeServer(newFakeState(State{Started: true, Running: true}), 0, app.port(t), nil)
	p.UseReadyPath("/api/ready")
	startReadyLoop(t, p, 400*time.Millisecond)

	waitReadyz(t, p, http.StatusOK, time.Second)
	base := app.hits.Load()
	time.Sleep(time.Second) // ~2 normal ticks; a stuck fast loop would make ~6
	if n := app.hits.Load() - base; n > 4 {
		t.Errorf("%d readiness requests in 1s after success at a 400ms interval, want <= 4 (fast mode must end)", n)
	}
}

// One keep-alive connection serves every tick, and the loop's exit closes it.
func TestReadyClientIsReusedAndClosedOnShutdown(t *testing.T) {
	var opened, closed atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed:
			closed.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	app := &readyApp{srv: srv}
	p := NewProbeServer(newFakeState(State{Started: true, Running: true}), 0, app.port(t), nil)
	p.UseReadyPath("/api/ready")
	p.interval = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.runReadinessLoop(ctx); close(done) }()

	time.Sleep(200 * time.Millisecond) // dozens of ticks
	if n := opened.Load(); n != 1 {
		t.Errorf("%d connections opened over many ticks, want 1 (client must be reused)", n)
	}
	cancel()
	<-done
	deadline := time.Now().Add(time.Second)
	for closed.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if closed.Load() != 1 {
		t.Errorf("idle connection not closed when the loop ended (closed=%d)", closed.Load())
	}
}

// A hung app still cannot wedge a tick when the connection is a reused one.
func TestReadyClientHungAppStillTimesOutOnReusedConn(t *testing.T) {
	var hang atomic.Bool
	release := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer app.Close()
	defer close(release)
	p := NewProbeServer(newFakeState(State{Started: true, Running: true}), 0, app.Listener.Addr().(*net.TCPAddr).Port, nil)
	p.UseReadyPath("/api/ready")
	if ok, d := p.checkReadyPath(context.Background()); !ok {
		t.Fatalf("warmup: %s", d)
	}
	hang.Store(true)
	start := time.Now()
	ok, _ := p.checkReadyPath(context.Background())
	if ok || time.Since(start) > readyRequestTimeout+500*time.Millisecond {
		t.Errorf("hung app on a reused conn: ready=%v after %s", ok, time.Since(start))
	}
}
