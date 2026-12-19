// Command receiver is a controllable webhook sink for demos and tests. It has no
// authentication and records request bodies in memory: never deploy it.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

const usage = `usage: receiver [serve]
       receiver inspect requests [delivery-id] | stats | reset
       receiver inspect verify <delivery-id>   (signing secret on stdin)
`

const (
	maxRequests   = 5000
	maxDeliveries = 500000
)

type record struct {
	At         time.Time `json:"at"`
	Path       string    `json:"path"`
	EventID    string    `json:"event_id"`
	DeliveryID string    `json:"delivery_id"`
	Attempt    string    `json:"attempt"`
	Timestamp  string    `json:"timestamp"`
	Signature  string    `json:"signature"`
	Body       string    `json:"body"`
}

type stats struct {
	Requests         int `json:"requests"`
	UniqueDeliveries int `json:"unique_deliveries"`
	InFlight         int `json:"in_flight"`
	MaxInFlight      int `json:"max_in_flight"`
	// Overlapping counts requests that arrived while another request for the
	// same delivery was still open. Leases must keep it at zero.
	Overlapping int `json:"overlapping_same_delivery"`
}

type sink struct {
	mu     sync.Mutex
	recent []record
	seen   map[string]int // requests per delivery
	open   map[string]int // in-flight requests per delivery
	stats  stats
}

func newSink() *sink { return &sink{seen: map[string]int{}, open: map[string]int{}} }

// enter records a request and returns how many times this delivery was seen.
func (s *sink) enter(r record) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.Requests++
	s.stats.InFlight++
	s.stats.MaxInFlight = max(s.stats.MaxInFlight, s.stats.InFlight)
	if s.open[r.DeliveryID] > 0 {
		s.stats.Overlapping++
	}
	s.open[r.DeliveryID]++
	if _, known := s.seen[r.DeliveryID]; known || len(s.seen) < maxDeliveries {
		s.seen[r.DeliveryID]++
	}
	if len(s.recent) == maxRequests {
		s.recent = append(s.recent[:0], s.recent[maxRequests/2:]...)
	}
	s.recent = append(s.recent, r)
	return s.seen[r.DeliveryID]
}

func (s *sink) leave(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.InFlight--
	if s.open[id]--; s.open[id] <= 0 {
		delete(s.open, id)
	}
}

func (s *sink) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	id := r.Header.Get(webhooks.HeaderDeliveryID)
	seen := s.enter(record{
		At: time.Now().UTC(), Path: r.URL.Path, DeliveryID: id, EventID: r.Header.Get(webhooks.HeaderEventID),
		Attempt: r.Header.Get(webhooks.HeaderAttempt), Timestamp: r.Header.Get(webhooks.HeaderTimestamp),
		Signature: r.Header.Get(webhooks.HeaderSignature), Body: string(body),
	})
	defer s.leave(id)

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	arg := func(i, def int) int {
		if i < len(parts) {
			if n, err := strconv.Atoi(parts[i]); err == nil {
				return n
			}
		}
		return def
	}
	wait := func(d time.Duration) {
		select {
		case <-time.After(d):
		case <-r.Context().Done():
		}
	}
	switch parts[0] {
	case "status": // /status/{code}
		w.WriteHeader(min(max(arg(1, 200), 200), 599))
	case "fail": // /fail/{n}: 503 for the first n attempts, then 200
		if seen <= arg(1, 1) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	case "retry-after": // /retry-after/{seconds}/{n}: 429 for the first n attempts
		if seen <= arg(2, 1) {
			w.Header().Set("Retry-After", strconv.Itoa(arg(1, 1)))
			w.WriteHeader(http.StatusTooManyRequests)
		}
	case "slow": // /slow/{ms}
		wait(time.Duration(arg(1, 1000)) * time.Millisecond)
	case "timeout":
		wait(10 * time.Minute)
	case "redirect":
		w.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
		w.WriteHeader(http.StatusFound)
	default: // anything else succeeds
		w.WriteHeader(http.StatusOK)
	}
}

func (s *sink) requests(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("delivery_id")
	s.mu.Lock()
	out := make([]record, 0, 16)
	for _, rec := range s.recent {
		if id == "" || rec.DeliveryID == id {
			out = append(out, rec)
		}
	}
	s.mu.Unlock()
	writeJSON(w, out)
}

func (s *sink) showStats(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	st := s.stats
	st.UniqueDeliveries = len(s.seen)
	s.mu.Unlock()
	writeJSON(w, st)
}

func (s *sink) reset(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.recent, s.seen = nil, map[string]int{}
	s.stats = stats{InFlight: s.stats.InFlight}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 0 || args[0] == "serve":
		err = serve()
	case args[0] == "inspect" && len(args) > 1:
		err = inspect(args[1:])
	default:
		err = errors.New(usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve() error {
	s := newSink()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_requests", s.requests)
	mux.HandleFunc("GET /_stats", s.showStats)
	mux.HandleFunc("DELETE /_requests", s.reset)
	mux.HandleFunc("POST /", s.webhook)
	srv := &http.Server{Addr: ":8090", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Println("demo receiver listening on :8090")
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// inspect queries the running receiver from inside its container, so that its
// control interface never needs a published port.
func inspect(args []string) error {
	const base = "http://127.0.0.1:8090"
	method, url := http.MethodGet, base+"/_stats"
	switch args[0] {
	case "stats":
	case "reset":
		method, url = http.MethodDelete, base+"/_requests"
	case "requests", "verify":
		url = base + "/_requests"
		if len(args) > 1 {
			url += "?delivery_id=" + args[1]
		}
	default:
		return errors.New(usage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, nil) //nolint:gosec // always this process
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // see above
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if args[0] != "verify" {
		_, err = io.Copy(os.Stdout, resp.Body)
		return err
	}
	var recs []record
	if err := json.NewDecoder(resp.Body).Decode(&recs); err != nil {
		return err
	}
	if len(args) < 2 || len(recs) == 0 {
		return errors.New("no recorded request for this delivery")
	}
	secret, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	secret = strings.TrimSpace(strings.TrimPrefix(secret, "\ufeff"))
	for _, r := range recs {
		// Freshness is judged at arrival, as a real receiver would.
		if err := webhooks.Verify(secret, r.Timestamp, r.Signature, []byte(r.Body), r.At, 5*time.Minute); err != nil {
			return fmt.Errorf("attempt %s: %w", r.Attempt, err)
		}
		fmt.Printf("attempt %s: signature valid\n", r.Attempt)
	}
	return nil
}
