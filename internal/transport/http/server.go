// Package http exposes the public API. It translates between HTTP and the
// application layer and contains no business rules.
package http

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/lricardogarcia/EventForge/internal/adapters/telemetry"
	"github.com/lricardogarcia/EventForge/internal/application/commands"
	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/platform/health"
)

// Deps are the server's collaborators.
type Deps struct {
	Auth       commands.Auth
	Management commands.Management
	Events     commands.Events
	Queries    queries.Queries
	Ready      func(context.Context) error
	Metrics    *telemetry.Metrics
	Log        *slog.Logger

	AllowedOrigins []string
	TrustedProxies []netip.Prefix
	CookieSecure   bool
	MaxBodyBytes   int64
	RequestTimeout time.Duration
	RateLimit      RateLimit
}

type server struct {
	Deps
	limiter *keyedLimiter
}

// New builds the API handler.
func New(d Deps) http.Handler {
	s := &server{Deps: d, limiter: newKeyedLimiter(d.RateLimit)}
	r := chi.NewRouter()
	r.Use(s.requestContext, s.observe, s.recoverPanics, securityHeaders, s.cors, s.limitRequest)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, http.StatusNotFound, "not_found", "the requested resource does not exist", nil)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "the method is not supported by this resource", nil)
	})

	r.Get("/health/live", func(w http.ResponseWriter, _ *http.Request) { health.Write(w, http.StatusOK, "ok", nil) })
	r.Get("/health/ready", s.ready)

	r.Route("/api/v1", func(r chi.Router) {
		// Login is state-changing and cookie-setting, so it is origin checked too.
		r.With(s.requireTrustedOrigin).Post("/auth/login", s.login)

		r.Group(func(r chi.Router) {
			r.Use(s.authenticate)
			r.Post("/auth/logout", s.logout)
			r.Get("/auth/me", s.me)

			r.Get("/organizations", s.listOrganizations)
			r.Post("/organizations", s.createOrganization)
			r.Route("/organizations/{orgId}", func(r chi.Router) {
				r.Patch("/", s.updateOrganization)
				r.Get("/members", s.listMembers)
				r.Patch("/members/{userId}", s.updateMember)
				r.Delete("/members/{userId}", s.removeMember)
				r.Get("/projects", s.listProjects)
				r.Post("/projects", s.createProject)
				r.Get("/audit-logs", s.listAuditLogs)
			})
			r.Route("/projects/{projectId}", func(r chi.Router) {
				r.Get("/", s.getProject)
				r.Patch("/", s.updateProject)
				r.Get("/metrics", s.projectMetrics)
				r.Get("/endpoints", s.listEndpoints)
				r.Post("/endpoints", s.createEndpoint)
				r.Get("/endpoints/{endpointId}", s.getEndpoint)
				r.Patch("/endpoints/{endpointId}", s.updateEndpoint)
				r.Delete("/endpoints/{endpointId}", s.deleteEndpoint)
				r.Post("/endpoints/{endpointId}/rotate-secret", s.rotateEndpointSecret)
				r.Get("/api-keys", s.listAPIKeys)
				r.Post("/api-keys", s.createAPIKey)
				r.Post("/api-keys/{keyId}/revoke", s.revokeAPIKey)
				r.Post("/events", s.ingestEvent)
				r.Get("/events", s.listEvents)
				r.Get("/events/{eventId}", s.getEvent)
				r.Get("/deliveries", s.listDeliveries)
				r.Get("/deliveries/{deliveryId}", s.getDelivery)
				r.Post("/deliveries/{deliveryId}/replay", s.replayDelivery)
			})
		})
	})
	return r
}

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		health.Write(w, http.StatusServiceUnavailable, "unavailable", map[string]string{"database": "unavailable"})
		return
	}
	health.Write(w, http.StatusOK, "ok", map[string]string{"database": "ok"})
}
