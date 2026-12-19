// Package health serves liveness and readiness for the background processes.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Check reports whether a dependency is usable.
type Check func(context.Context) error

// Monitor tracks the main loop's heartbeat and the process dependencies.
type Monitor struct {
	lastBeat atomic.Int64
	maxQuiet time.Duration
	checks   map[string]Check
}

// New creates a monitor. The process is considered dead when Beat has not been
// called for maxQuiet.
func New(maxQuiet time.Duration, checks map[string]Check) *Monitor {
	m := &Monitor{maxQuiet: maxQuiet, checks: checks}
	m.Beat()
	return m
}

// Beat records that the main loop is making progress.
func (m *Monitor) Beat() { m.lastBeat.Store(time.Now().UnixNano()) }

// Live fails when the main loop is stuck.
func (m *Monitor) Live() error {
	if time.Since(time.Unix(0, m.lastBeat.Load())) > m.maxQuiet {
		return errors.New("main loop is stalled")
	}
	return nil
}

// Ready runs every dependency check and returns the failing names.
func (m *Monitor) Ready(ctx context.Context) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out := make(map[string]string, len(m.checks))
	for name, check := range m.checks {
		out[name] = "ok"
		if err := check(ctx); err != nil {
			out[name] = "unavailable"
		}
	}
	return out
}

// Handler exposes /health/live and /health/ready.
func (m *Monitor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		if err := m.Live(); err != nil {
			Write(w, http.StatusServiceUnavailable, "stalled", nil)
			return
		}
		Write(w, http.StatusOK, "ok", nil)
	})
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, r *http.Request) {
		checks := m.Ready(r.Context())
		for _, v := range checks {
			if v != "ok" {
				Write(w, http.StatusServiceUnavailable, "unavailable", checks)
				return
			}
		}
		Write(w, http.StatusOK, "ok", checks)
	})
	return mux
}

// Write renders a health response.
func Write(w http.ResponseWriter, code int, status string, checks map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks,omitempty"`
	}{status, checks})
}

// Serve runs the health server until ctx is cancelled.
func Serve(ctx context.Context, addr string, h http.Handler, log *slog.Logger) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server stopped", "error", err)
		}
	}()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	return nil
}
