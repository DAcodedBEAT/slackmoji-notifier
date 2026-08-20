package cmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"
)

// connectionChecker reports whether the underlying dependency (the Slack
// socket) is currently connected. It's satisfied by *slack.Client.
type connectionChecker interface {
	IsConnected() bool
}

// startHealthServer starts an HTTP server exposing /healthz and /readyz.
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
// The server binds synchronously so bind failures propagate to the caller;
// requests are then served in a background goroutine. The returned
// shutdown function performs a graceful http.Server.Shutdown bounded by
// the caller-supplied context.
func startHealthServer(addr string, checker connectionChecker) (shutdown func(context.Context) error, err error) {
	mux := http.NewServeMux()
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
