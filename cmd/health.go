package cmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/particledecay/slackmoji-notifier/pkg/metrics"
)

// connectionChecker reports whether the underlying dependency (the Slack
// socket) is currently connected. It's satisfied by *slack.Client.
type connectionChecker interface {
	IsConnected() bool
}

// startHealthServer starts an HTTP server exposing /healthz, /readyz and,
// when enableMetrics is set, /metrics.
//
// /healthz always returns 200 as long as the process is serving: it is a
// liveness signal, decoupled from any external dependency. Gating it on
// Slack connectivity would cause k8s to SIGKILL the pod during any Slack
// outage or initial-connect delay, turning transient failures into crash
// loops.
//
// /readyz returns 200 when checker.IsConnected() is true and 503
// otherwise, so k8s can pull the pod out of service (or delay initial
// admission) while the socket is down without terminating the process.
//
// /metrics serves Prometheus text exposition. It shares this listener
// rather than opening a second one: there is nothing sensitive in the
// metric set (no emoji names, no tokens, no channel contents), and one
// port is one thing to configure, probe and firewall. Set
// METRICS_ENABLED=false to withhold it.
//
// The server binds synchronously so bind failures propagate to the caller;
// requests are then served in a background goroutine. The returned
// shutdown function performs a graceful http.Server.Shutdown bounded by
// the caller-supplied context.
func startHealthServer(addr string, checker connectionChecker, enableMetrics bool) (shutdown func(context.Context) error, err error) {
	mux := http.NewServeMux()
	if enableMetrics {
		mux.Handle("/metrics", metrics.Handler())
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if checker.IsConnected() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ready\n"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not ready: slack socket disconnected\n"))
	})

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}

	go func() {
		log.Info().Str("addr", addr).Msg("health server listening")
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("health server exited with error")
		}
	}()

	return srv.Shutdown, nil
}
