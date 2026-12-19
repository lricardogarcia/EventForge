package http

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/events"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

// The types below are the wire contract described by openapi/eventforge.yaml.

type list[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"next_cursor,omitempty"`
}

func listOf[A, B any](in []A, f func(A) B) list[B] {
	out := make([]B, len(in))
	for i, v := range in {
		out[i] = f(v)
	}
	return list[B]{Data: out}
}

func (l list[T]) withCursor(next string) list[T] {
	if next != "" {
		l.NextCursor = &next
	}
	return l
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

type userDTO struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
}

type sessionDTO struct {
	User      userDTO   `json:"user"`
	ExpiresAt time.Time `json:"expires_at"`
}

func toSession(s auth.Session) sessionDTO {
	return sessionDTO{User: userDTO{s.User.ID, s.User.Email}, ExpiresAt: s.ExpiresAt.UTC()}
}

type organizationDTO struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Role      auth.Role `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

func toOrganization(o organizations.Organization) organizationDTO {
	return organizationDTO{o.ID, o.Name, o.Role, o.CreatedAt.UTC()}
}

type memberDTO struct {
	UserID    uuid.UUID `json:"user_id"`
	Email     string    `json:"email"`
	Role      auth.Role `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

func toMember(m organizations.Member) memberDTO {
	return memberDTO{m.UserID, m.Email, m.Role, m.CreatedAt.UTC()}
}

type projectDTO struct {
	ID             uuid.UUID `json:"id"`
	OrganizationID uuid.UUID `json:"organization_id"`
	Name           string    `json:"name"`
	Slug           string    `json:"slug"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func toProject(p projects.Project) projectDTO {
	return projectDTO{p.ID, p.OrganizationID, p.Name, p.Slug, p.Status, p.CreatedAt.UTC(), p.UpdatedAt.UTC()}
}

type endpointDTO struct {
	ID                      uuid.UUID  `json:"id"`
	ProjectID               uuid.UUID  `json:"project_id"`
	Name                    string     `json:"name"`
	URL                     string     `json:"url"`
	Status                  string     `json:"status"`
	MaxAttempts             *int       `json:"max_attempts"`
	SecretVersion           int        `json:"secret_version"`
	PreviousSecretExpiresAt *time.Time `json:"previous_secret_expires_at"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

func toEndpoint(e webhooks.Endpoint) endpointDTO {
	return endpointDTO{e.ID, e.ProjectID, e.Name, e.URL, e.Status, e.MaxAttempts, e.SecretVersion, utc(e.PreviousSecretExpiresAt), e.CreatedAt.UTC(), e.UpdatedAt.UTC()}
}

type endpointWithSecretDTO struct {
	Endpoint      endpointDTO `json:"endpoint"`
	SigningSecret string      `json:"signing_secret"`
}

type apiKeyDTO struct {
	ID         uuid.UUID    `json:"id"`
	ProjectID  uuid.UUID    `json:"project_id"`
	Name       string       `json:"name"`
	Prefix     string       `json:"prefix"`
	Scopes     []auth.Scope `json:"scopes"`
	CreatedAt  time.Time    `json:"created_at"`
	ExpiresAt  *time.Time   `json:"expires_at"`
	RevokedAt  *time.Time   `json:"revoked_at"`
	LastUsedAt *time.Time   `json:"last_used_at"`
}

func toAPIKey(k auth.APIKey) apiKeyDTO {
	return apiKeyDTO{k.ID, k.ProjectID, k.Name, k.Prefix, k.Scopes, k.CreatedAt.UTC(), utc(k.ExpiresAt), utc(k.RevokedAt), utc(k.LastUsedAt)}
}

type apiKeyWithTokenDTO struct {
	APIKey apiKeyDTO `json:"api_key"`
	Token  string    `json:"token"`
}

type eventSummaryDTO struct {
	ID            uuid.UUID `json:"id"`
	Type          string    `json:"type"`
	ExternalID    *string   `json:"external_id"`
	OccurredAt    time.Time `json:"occurred_at"`
	ReceivedAt    time.Time `json:"received_at"`
	DeliveryCount int       `json:"delivery_count"`
}

func toEventSummary(e events.Event) eventSummaryDTO {
	return eventSummaryDTO{e.ID, e.Type, e.ExternalID, e.OccurredAt.UTC(), e.ReceivedAt.UTC(), e.DeliveryCount}
}

type eventDTO struct {
	eventSummaryDTO
	Payload    json.RawMessage `json:"payload"`
	Deliveries []deliveryDTO   `json:"deliveries"`
}

type deliveryDTO struct {
	ID                 uuid.UUID         `json:"id"`
	EventID            uuid.UUID         `json:"event_id"`
	EventType          string            `json:"event_type"`
	EndpointID         uuid.UUID         `json:"endpoint_id"`
	EndpointName       string            `json:"endpoint_name"`
	EndpointURL        string            `json:"endpoint_url"`
	Status             deliveries.Status `json:"status"`
	AttemptCount       int               `json:"attempt_count"`
	MaxAttempts        int               `json:"max_attempts"`
	NextAttemptAt      *time.Time        `json:"next_attempt_at"`
	LastErrorClass     *string           `json:"last_error_class"`
	LastHTTPStatus     *int              `json:"last_http_status"`
	ReplayOfDeliveryID *uuid.UUID        `json:"replay_of_delivery_id"`
	CreatedAt          time.Time         `json:"created_at"`
	CompletedAt        *time.Time        `json:"completed_at"`
}

func toDelivery(d deliveries.Delivery) deliveryDTO {
	return deliveryDTO{d.ID, d.EventID, d.EventType, d.EndpointID, d.EndpointName, d.EndpointURL, d.Status, d.AttemptCount, d.MaxAttempts,
		utc(d.NextAttemptAt), d.LastErrorClass, d.LastHTTPStatus, d.ReplayOfDeliveryID, d.CreatedAt.UTC(), utc(d.CompletedAt)}
}

type deliveryDetailDTO struct {
	deliveryDTO
	ReplayDeliveryIDs []uuid.UUID  `json:"replay_delivery_ids"`
	Attempts          []attemptDTO `json:"attempts"`
}

type attemptDTO struct {
	Number              int        `json:"number"`
	Status              string     `json:"status"`
	TargetURL           string     `json:"target_url"`
	StartedAt           time.Time  `json:"started_at"`
	FinishedAt          *time.Time `json:"finished_at"`
	DurationMS          *int       `json:"duration_ms"`
	HTTPStatus          *int       `json:"http_status"`
	ErrorClass          *string    `json:"error_class"`
	ErrorMessage        *string    `json:"error_message"`
	ResponseContentType *string    `json:"response_content_type"`
	ResponseBytes       *int64     `json:"response_bytes"`
	RetryAfterMS        *int64     `json:"retry_after_ms"`
}

func toAttempt(a deliveries.Attempt) attemptDTO {
	return attemptDTO{a.Number, a.Status, a.TargetURL, a.StartedAt.UTC(), utc(a.FinishedAt), a.DurationMS, a.HTTPStatus, a.ErrorClass, a.ErrorMessage,
		a.ResponseContentType, a.ResponseBytes, a.RetryAfterMS}
}

type acceptedDTO struct {
	EventID       uuid.UUID `json:"event_id"`
	DeliveryCount int       `json:"delivery_count"`
	ReceivedAt    time.Time `json:"received_at"`
	Duplicate     bool      `json:"duplicate"`
	RequestID     string    `json:"request_id"`
}

type replayDTO struct {
	DeliveryID         uuid.UUID `json:"delivery_id"`
	ReplayOfDeliveryID uuid.UUID `json:"replay_of_delivery_id"`
	Duplicate          bool      `json:"duplicate"`
	RequestID          string    `json:"request_id"`
}

type latencyDTO struct {
	Count int64    `json:"count"`
	AvgMS *float64 `json:"avg_ms"`
	P50MS *float64 `json:"p50_ms"`
	P95MS *float64 `json:"p95_ms"`
}

type backlogDTO struct {
	Queued         int64 `json:"queued"`
	Processing     int64 `json:"processing"`
	RetryScheduled int64 `json:"retry_scheduled"`
}

type hourDTO struct {
	Hour      time.Time `json:"hour"`
	Events    int64     `json:"events"`
	Succeeded int64     `json:"succeeded"`
	Failed    int64     `json:"failed"`
}

type metricsDTO struct {
	Since              time.Time                   `json:"since"`
	GeneratedAt        time.Time                   `json:"generated_at"`
	EventsAccepted     int64                       `json:"events_accepted"`
	DeliveriesByStatus map[deliveries.Status]int64 `json:"deliveries_by_status"`
	Backlog            backlogDTO                  `json:"backlog"`
	AttemptLatency     latencyDTO                  `json:"attempt_latency"`
	DeliveryLatency    latencyDTO                  `json:"delivery_latency"`
	Hourly             []hourDTO                   `json:"hourly"`
}

func toMetrics(m queries.Metrics) metricsDTO {
	lat := func(l queries.Latency) latencyDTO { return latencyDTO{l.Count, l.Avg, l.P50, l.P95} }
	hours := make([]hourDTO, len(m.Hourly))
	for i, h := range m.Hourly {
		hours[i] = hourDTO{h.Hour.UTC(), h.Events, h.Succeeded, h.Failed}
	}
	return metricsDTO{m.Since.UTC(), m.GeneratedAt.UTC(), m.EventsAccepted, m.ByStatus, backlogDTO{m.Queued, m.Processing, m.RetryScheduled},
		lat(m.Attempt), lat(m.EndToEnd), hours}
}

type auditDTO struct {
	ID           uuid.UUID       `json:"id"`
	ActorType    string          `json:"actor_type"`
	ActorID      *uuid.UUID      `json:"actor_id"`
	ActorLabel   string          `json:"actor_label"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   *uuid.UUID      `json:"resource_id"`
	Metadata     json.RawMessage `json:"metadata"`
	RequestID    string          `json:"request_id"`
	OccurredAt   time.Time       `json:"occurred_at"`
}

func toAudit(e organizations.AuditEntry) auditDTO {
	opt := func(id uuid.UUID) *uuid.UUID {
		if id == uuid.Nil {
			return nil
		}
		return &id
	}
	return auditDTO{e.ID, e.ActorType, opt(e.ActorID), e.ActorLabel, e.Action, e.ResourceType, opt(e.ResourceID), e.RawMetadata, e.RequestID, e.OccurredAt.UTC()}
}
