package http

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/lricardogarcia/EventForge/internal/application/commands"
	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/platform/logger"
)

// cookieName uses the __Host- prefix over HTTPS, which browsers only accept for
// secure, host-locked cookies.
func (s *server) cookieName() string {
	if s.CookieSecure {
		return "__Host-ef_session"
	}
	return "ef_session"
}

func (s *server) sessionToken(r *http.Request) string {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *server) setCookie(w http.ResponseWriter, value string, expires time.Time) {
	c := &http.Cookie{Name: s.cookieName(), Value: value, Path: "/", Expires: expires, HttpOnly: true, Secure: s.CookieSecure, SameSite: http.SameSiteLaxMode} //nolint:gosec // configuration refuses COOKIE_SECURE=false in production
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// ---- Authentication

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	token, session, err := s.Auth.Login(r.Context(), commands.LoginInput{
		Email: in.Email, Password: in.Password, ClientIP: s.clientIP(r), PreviousToken: s.sessionToken(r), RequestID: logger.RequestID(r.Context()),
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.setCookie(w, token, session.ExpiresAt)
	s.writeJSON(w, r, http.StatusOK, toSession(session))
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.Auth.Logout(r.Context(), principal(r), s.sessionToken(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.setCookie(w, "", time.Unix(0, 0))
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.Session == nil {
		s.fail(w, r, domain.ErrForbidden)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toSession(*p.Session))
}

// ---- Organizations and members

func (s *server) listOrganizations(w http.ResponseWriter, r *http.Request) {
	orgs, err := s.Queries.Organizations(r.Context(), principal(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(orgs, toOrganization))
}

type nameInput struct {
	Name string `json:"name"`
}

func (s *server) createOrganization(w http.ResponseWriter, r *http.Request) {
	var in nameInput
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	o, err := s.Management.CreateOrganization(r.Context(), principal(r), in.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusCreated, toOrganization(o))
}

func (s *server) updateOrganization(w http.ResponseWriter, r *http.Request) {
	var in nameInput
	id, err := pathID(r, "orgId")
	if err == nil {
		err = decode(r, &in)
	}
	if err == nil {
		err = s.Management.RenameOrganization(r.Context(), principal(r), id, in.Name)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listMembers(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "orgId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	members, err := s.Queries.Members(r.Context(), principal(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(members, toMember))
}

func (s *server) updateMember(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Role string `json:"role"`
	}
	org, user, err := pathIDs(r, "orgId", "userId")
	if err == nil {
		err = decode(r, &in)
	}
	if err == nil {
		err = s.Management.SetMemberRole(r.Context(), principal(r), org, user, in.Role)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) removeMember(w http.ResponseWriter, r *http.Request) {
	org, user, err := pathIDs(r, "orgId", "userId")
	if err == nil {
		err = s.Management.RemoveMember(r.Context(), principal(r), org, user)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listAuditLogs(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "orgId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, err := pageOf(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, next, err := s.Queries.AuditLogs(r.Context(), principal(r), id, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(rows, toAudit).withCursor(next))
}

// ---- Projects

func (s *server) listProjects(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "orgId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.Queries.Projects(r.Context(), principal(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(rows, toProject))
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	id, err := pathID(r, "orgId")
	if err == nil {
		err = decode(r, &in)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.Management.CreateProject(r.Context(), principal(r), id, in.Name, in.Slug)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusCreated, toProject(p))
}

func (s *server) getProject(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.Queries.Project(r.Context(), principal(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toProject(p))
}

func (s *server) updateProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   *string `json:"name"`
		Status *string `json:"status"`
	}
	id, err := pathID(r, "projectId")
	if err == nil {
		err = decode(r, &in)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.Management.UpdateProject(r.Context(), principal(r), id, commands.ProjectPatch{Name: in.Name, Status: in.Status})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toProject(p))
}

func (s *server) projectMetrics(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	m, err := s.Queries.Metrics(r.Context(), principal(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toMetrics(m))
}

// ---- Endpoints

func (s *server) listEndpoints(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.Queries.Endpoints(r.Context(), principal(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(rows, toEndpoint))
}

func (s *server) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string `json:"name"`
		URL         string `json:"url"`
		MaxAttempts *int   `json:"max_attempts"`
	}
	id, err := pathID(r, "projectId")
	if err == nil {
		err = decode(r, &in)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, secret, err := s.Management.CreateEndpoint(r.Context(), principal(r), id, commands.EndpointInput{Name: in.Name, URL: in.URL, MaxAttempts: in.MaxAttempts})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusCreated, endpointWithSecretDTO{toEndpoint(e), secret})
}

func (s *server) getEndpoint(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "endpointId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, err := s.Queries.Endpoint(r.Context(), principal(r), project, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toEndpoint(e))
}

func (s *server) updateEndpoint(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        *string `json:"name"`
		URL         *string `json:"url"`
		Status      *string `json:"status"`
		MaxAttempts *int    `json:"max_attempts"`
	}
	project, id, err := pathIDs(r, "projectId", "endpointId")
	if err == nil {
		err = decode(r, &in)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, err := s.Management.UpdateEndpoint(r.Context(), principal(r), project, id, commands.EndpointPatch{Name: in.Name, URL: in.URL, Status: in.Status, MaxAttempts: in.MaxAttempts})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toEndpoint(e))
}

func (s *server) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "endpointId")
	if err == nil {
		err = s.Management.DeleteEndpoint(r.Context(), principal(r), project, id)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) rotateEndpointSecret(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "endpointId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, secret, err := s.Management.RotateEndpointSecret(r.Context(), principal(r), project, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, endpointWithSecretDTO{toEndpoint(e), secret})
}

// ---- API keys

func (s *server) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.Queries.APIKeys(r.Context(), principal(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(rows, toAPIKey))
}

func (s *server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string     `json:"name"`
		Scopes    []string   `json:"scopes"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	id, err := pathID(r, "projectId")
	if err == nil {
		err = decode(r, &in)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	k, token, err := s.Management.CreateAPIKey(r.Context(), principal(r), id, commands.APIKeyInput{Name: in.Name, Scopes: in.Scopes, ExpiresAt: in.ExpiresAt})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusCreated, apiKeyWithTokenDTO{toAPIKey(k), token})
}

func (s *server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "keyId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	k, err := s.Management.RevokeAPIKey(r.Context(), principal(r), project, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, toAPIKey(k))
}

// ---- Events

func (s *server) ingestEvent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := principal(r)
	// Authorize before reading up to 256 KiB from the caller.
	if _, err := s.Events.Access.Project(r.Context(), p, id, auth.CapIngest); err != nil {
		s.fail(w, r, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		s.fail(w, r, &malformedError{"idempotency_key_required", "the Idempotency-Key header is required"})
		return
	}
	var in struct {
		Type       string          `json:"type"`
		Payload    json.RawMessage `json:"payload"`
		ExternalID *string         `json:"external_id"`
		OccurredAt *time.Time      `json:"occurred_at"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.Events.Ingest(r.Context(), p, id, commands.EventInput{
		IdempotencyKey: key, Type: in.Type, Payload: in.Payload, ExternalID: in.ExternalID, OccurredAt: in.OccurredAt,
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if res.Duplicate {
		s.Metrics.EventsDuplicate.Add(r.Context(), 1)
	} else {
		s.Metrics.EventsAccepted.Add(r.Context(), 1)
	}
	s.Log.InfoContext(r.Context(), "event accepted", "event_id", res.EventID, "project_id", id, "deliveries", res.DeliveryCount, "duplicate", res.Duplicate)
	s.writeJSON(w, r, http.StatusAccepted, acceptedDTO{res.EventID, res.DeliveryCount, res.ReceivedAt.UTC(), res.Duplicate, p.RequestID})
}

func (s *server) listEvents(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := queries.EventFilter{Type: r.URL.Query().Get("type")}
	page, err := pageOf(r)
	if err == nil {
		f.From, err = queryTime(r, "from")
	}
	if err == nil {
		f.To, err = queryTime(r, "to")
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, next, err := s.Queries.Events(r.Context(), principal(r), id, f, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(rows, toEventSummary).withCursor(next))
}

func (s *server) getEvent(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "eventId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, ds, err := s.Queries.Event(r.Context(), principal(r), project, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, eventDTO{toEventSummary(e), e.Payload, listOf(ds, toDelivery).Data})
}

// ---- Deliveries

func (s *server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "projectId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var f queries.DeliveryFilter
	page, err := pageOf(r)
	if v := r.URL.Query().Get("status"); err == nil && v != "" {
		f.Status, err = deliveries.ParseStatus(v)
	}
	if err == nil {
		f.EventID, err = queryID(r, "event_id")
	}
	if err == nil {
		f.EndpointID, err = queryID(r, "endpoint_id")
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, next, err := s.Queries.Deliveries(r.Context(), principal(r), id, f, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, listOf(rows, toDelivery).withCursor(next))
}

func (s *server) getDelivery(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "deliveryId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d, attempts, err := s.Queries.Delivery(r.Context(), principal(r), project, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, deliveryDetailDTO{toDelivery(d), append(d.ReplayIDs[:0:0], d.ReplayIDs...), listOf(attempts, toAttempt).Data})
}

func (s *server) replayDelivery(w http.ResponseWriter, r *http.Request) {
	project, id, err := pathIDs(r, "projectId", "deliveryId")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		s.fail(w, r, &malformedError{"idempotency_key_required", "the Idempotency-Key header is required"})
		return
	}
	p := principal(r)
	newID, created, err := s.Events.Replay(r.Context(), p, project, id, key)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusAccepted, replayDTO{newID, id, !created, p.RequestID})
}
