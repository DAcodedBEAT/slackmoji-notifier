package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChecker struct{ connected atomic.Bool }

func (f *fakeChecker) IsConnected() bool { return f.connected.Load() }

// freeAddr reserves a loopback port and releases it, so the health
// server can bind it without hardcoding a port number.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return addr
}

func startTestHealthServer(t *testing.T, checker connectionChecker) string {
	t.Helper()
	addr := freeAddr(t)
	shutdown, err := startHealthServer(addr, checker)
	if err != nil {
		t.Fatalf("startHealthServer: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("shutdown: %v", err)
		}
	})
	return addr
}

func get(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	var lastErr error
	// The server binds synchronously but starts serving in a goroutine.
	for range 50 {
		resp, err := http.Get(fmt.Sprintf("http://%s%s", addr, path))
		if err != nil {
			lastErr = err
			time.Sleep(20 * time.Millisecond)
			continue
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		return resp.StatusCode, string(body)
	}
	t.Fatalf("GET %s never succeeded: %v", path, lastErr)
	return 0, ""
}

// /healthz is liveness: it must stay 200 even while Slack is down, or
// Kubernetes would SIGKILL the pod during any Slack outage and turn a
// transient failure into a crash loop.
func TestHealthzIsIndependentOfSlackConnectivity(t *testing.T) {
	checker := &fakeChecker{} // disconnected
	addr := startTestHealthServer(t, checker)

	code, body := get(t, addr, "/healthz")
	if code != http.StatusOK {
		t.Errorf("GET /healthz while disconnected = %d, want %d", code, http.StatusOK)
	}
	if body != "ok\n" {
		t.Errorf("body = %q, want %q", body, "ok\n")
	}

	checker.connected.Store(true)
	if code, _ := get(t, addr, "/healthz"); code != http.StatusOK {
		t.Errorf("GET /healthz while connected = %d, want %d", code, http.StatusOK)
	}
}

// /readyz is readiness: it tracks the socket so k8s can pull the pod out
// of service without killing it.
func TestReadyzTracksSocketState(t *testing.T) {
	checker := &fakeChecker{}
	addr := startTestHealthServer(t, checker)

	code, body := get(t, addr, "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Errorf("GET /readyz while disconnected = %d, want %d", code, http.StatusServiceUnavailable)
	}
	if body == "" {
		t.Error("readyz body was empty; want a reason")
	}

	checker.connected.Store(true)
	code, body = get(t, addr, "/readyz")
	if code != http.StatusOK {
		t.Errorf("GET /readyz while connected = %d, want %d", code, http.StatusOK)
	}
	if body != "ready\n" {
		t.Errorf("body = %q, want %q", body, "ready\n")
	}

	// And back down again on disconnect.
	checker.connected.Store(false)
	if code, _ := get(t, addr, "/readyz"); code != http.StatusServiceUnavailable {
		t.Errorf("GET /readyz after disconnect = %d, want %d", code, http.StatusServiceUnavailable)
	}
}

// Bind failures must reach the caller rather than being lost in the
// serving goroutine, so a port clash fails startup loudly.
func TestStartHealthServerReportsBindFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	if _, err := startHealthServer(ln.Addr().String(), &fakeChecker{}); err == nil {
		t.Error("startHealthServer on an occupied port: got nil error, want failure")
	}
}

func TestHealthServerShutdownIsGraceful(t *testing.T) {
	addr := freeAddr(t)
	shutdown, err := startHealthServer(addr, &fakeChecker{})
	if err != nil {
		t.Fatalf("startHealthServer: %v", err)
	}
	if code, _ := get(t, addr, "/healthz"); code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want %d", code, http.StatusOK)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	// The port must actually be released.
	if _, err := http.Get(fmt.Sprintf("http://%s/healthz", addr)); err == nil {
		t.Error("server still answering after shutdown")
	}
}
