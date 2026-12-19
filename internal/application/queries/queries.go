// Package queries holds the read-only use cases.
package queries

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/events"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

// Page size bounds.
const (
	DefaultLimit = 25
	MaxLimit     = 100
)

// Cursor points at the last row of the previous page.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

// Encode renders an opaque token.
func (c Cursor) Encode() string {
	b := binary.BigEndian.AppendUint64(nil, uint64(c.At.UnixMicro())) //nolint:gosec // round-trips
	return base64.RawURLEncoding.EncodeToString(append(b, c.ID[:]...))
}

// DecodeCursor parses a token produced by Encode.
func DecodeCursor(s string) (*Cursor, error) {
	if s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) != 24 {
		return nil, domain.Invalid("cursor", "is not a valid pagination cursor")
	}
	at := time.UnixMicro(int64(binary.BigEndian.Uint64(b))).UTC() //nolint:gosec // round-trips
	if at.Year() < 1970 || at.Year() > 9999 {
		return nil, domain.Invalid("cursor", "is not a valid pagination cursor")
	}
	return &Cursor{At: at, ID: uuid.UUID(b[8:])}, nil
}

// Page requests one page, newest first.
type Page struct {
	Limit int
	After *Cursor
}

// EventFilter narrows an event listing.
type EventFilter struct {
	Type     string
	From, To *time.Time
}

// DeliveryFilter narrows a delivery listing.
type DeliveryFilter struct {
	Status     deliveries.Status
	EventID    *uuid.UUID
	EndpointID *uuid.UUID
}

// Latency summarises a duration distribution in milliseconds. Fields are nil
// when there are no samples.
type Latency struct {
	Count         int64
	Avg, P50, P95 *float64
}

// HourBucket is one hour of activity.
type HourBucket struct {
	Hour              time.Time
	Events            int64
	Succeeded, Failed int64
}

// Metrics is computed from persisted rows at request time.
type Metrics struct {
	Since          time.Time
	GeneratedAt    time.Time
	EventsAccepted int64
	ByStatus       map[deliveries.Status]int64 // deliveries created in the window
	Queued         int64                       // current backlog, any age
	Processing     int64
	RetryScheduled int64
	Attempt        Latency // outbound HTTP request duration
	EndToEnd       Latency // event received to delivery succeeded
	Hourly         []HourBucket
}

// Store runs read queries. All methods are scoped to one project or organization.
type Store interface {
	application.AccessStore
	UserOrganizations(ctx context.Context, userID uuid.UUID) ([]organizations.Organization, error)
	Members(ctx context.Context, orgID uuid.UUID) ([]organizations.Member, error)
	Projects(ctx context.Context, orgID uuid.UUID) ([]projects.Project, error)
	Endpoints(ctx context.Context, projectID uuid.UUID) ([]webhooks.Endpoint, error)
	Endpoint(ctx context.Context, projectID, endpointID uuid.UUID) (webhooks.Endpoint, error)
	APIKeys(ctx context.Context, projectID uuid.UUID) ([]auth.APIKey, error)
	Events(ctx context.Context, projectID uuid.UUID, f EventFilter, p Page) ([]events.Event, error)
	Event(ctx context.Context, projectID, eventID uuid.UUID) (events.Event, error)
	Deliveries(ctx context.Context, projectID uuid.UUID, f DeliveryFilter, p Page) ([]deliveries.Delivery, error)
	Delivery(ctx context.Context, projectID, deliveryID uuid.UUID) (deliveries.Delivery, []deliveries.Attempt, error)
	ProjectMetrics(ctx context.Context, projectID uuid.UUID, window time.Duration) (Metrics, error)
	AuditLogs(ctx context.Context, orgID uuid.UUID, p Page) ([]organizations.AuditEntry, error)
}

// Queries authorizes and runs reads.
type Queries struct {
	Store  Store
	Access application.Access
}

// paginate trims the extra row fetched to detect a following page.
func paginate[T any](rows []T, limit int, key func(T) Cursor) ([]T, string) {
	if len(rows) <= limit {
		return rows, ""
	}
	rows = rows[:limit]
	return rows, key(rows[limit-1]).Encode()
}

func (p Page) plusOne() Page { p.Limit++; return p }

// Organizations lists the caller's organizations.
func (q Queries) Organizations(ctx context.Context, p application.Principal) ([]organizations.Organization, error) {
	if p.Session == nil {
		return nil, domain.ErrUnauthenticated
	}
	return q.Store.UserOrganizations(ctx, p.Session.User.ID)
}

// Members lists an organization's members.
func (q Queries) Members(ctx context.Context, p application.Principal, orgID uuid.UUID) ([]organizations.Member, error) {
	if _, err := q.Access.Organization(ctx, p, orgID, auth.CapRead); err != nil {
		return nil, err
	}
	return q.Store.Members(ctx, orgID)
}

// Projects lists an organization's projects.
func (q Queries) Projects(ctx context.Context, p application.Principal, orgID uuid.UUID) ([]projects.Project, error) {
	if _, err := q.Access.Organization(ctx, p, orgID, auth.CapRead); err != nil {
		return nil, err
	}
	return q.Store.Projects(ctx, orgID)
}

// Project returns one project.
func (q Queries) Project(ctx context.Context, p application.Principal, projectID uuid.UUID) (projects.Project, error) {
	return q.Access.Project(ctx, p, projectID, auth.CapRead)
}

// Endpoints lists a project's endpoints.
func (q Queries) Endpoints(ctx context.Context, p application.Principal, projectID uuid.UUID) ([]webhooks.Endpoint, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapRead)
	if err != nil {
		return nil, err
	}
	return q.Store.Endpoints(ctx, pr.ID)
}

// Endpoint returns one endpoint.
func (q Queries) Endpoint(ctx context.Context, p application.Principal, projectID, endpointID uuid.UUID) (webhooks.Endpoint, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapRead)
	if err != nil {
		return webhooks.Endpoint{}, err
	}
	return q.Store.Endpoint(ctx, pr.ID, endpointID)
}

// APIKeys lists key metadata. Tokens cannot be recovered.
func (q Queries) APIKeys(ctx context.Context, p application.Principal, projectID uuid.UUID) ([]auth.APIKey, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return nil, err
	}
	return q.Store.APIKeys(ctx, pr.ID)
}

// Events lists events, newest first.
func (q Queries) Events(ctx context.Context, p application.Principal, projectID uuid.UUID, f EventFilter, page Page) ([]events.Event, string, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapReadEvents)
	if err != nil {
		return nil, "", err
	}
	rows, err := q.Store.Events(ctx, pr.ID, f, page.plusOne())
	if err != nil {
		return nil, "", err
	}
	rows, next := paginate(rows, page.Limit, func(e events.Event) Cursor { return Cursor{e.ReceivedAt, e.ID} })
	return rows, next, nil
}

// Event returns one event with its payload and deliveries.
func (q Queries) Event(ctx context.Context, p application.Principal, projectID, eventID uuid.UUID) (events.Event, []deliveries.Delivery, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapReadEvents)
	if err != nil {
		return events.Event{}, nil, err
	}
	e, err := q.Store.Event(ctx, pr.ID, eventID)
	if err != nil {
		return events.Event{}, nil, err
	}
	ds, err := q.Store.Deliveries(ctx, pr.ID, DeliveryFilter{EventID: &eventID}, Page{Limit: MaxLimit})
	return e, ds, err
}

// Deliveries lists deliveries, newest first.
func (q Queries) Deliveries(ctx context.Context, p application.Principal, projectID uuid.UUID, f DeliveryFilter, page Page) ([]deliveries.Delivery, string, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapReadEvents)
	if err != nil {
		return nil, "", err
	}
	rows, err := q.Store.Deliveries(ctx, pr.ID, f, page.plusOne())
	if err != nil {
		return nil, "", err
	}
	rows, next := paginate(rows, page.Limit, func(d deliveries.Delivery) Cursor { return Cursor{d.CreatedAt, d.ID} })
	return rows, next, nil
}

// Delivery returns one delivery with its attempt history.
func (q Queries) Delivery(ctx context.Context, p application.Principal, projectID, deliveryID uuid.UUID) (deliveries.Delivery, []deliveries.Attempt, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapReadEvents)
	if err != nil {
		return deliveries.Delivery{}, nil, err
	}
	return q.Store.Delivery(ctx, pr.ID, deliveryID)
}

// Metrics summarises the last 24 hours.
func (q Queries) Metrics(ctx context.Context, p application.Principal, projectID uuid.UUID) (Metrics, error) {
	pr, err := q.Access.Project(ctx, p, projectID, auth.CapRead)
	if err != nil {
		return Metrics{}, err
	}
	return q.Store.ProjectMetrics(ctx, pr.ID, 24*time.Hour)
}

// AuditLogs lists an organization's audit trail, newest first.
func (q Queries) AuditLogs(ctx context.Context, p application.Principal, orgID uuid.UUID, page Page) ([]organizations.AuditEntry, string, error) {
	if _, err := q.Access.Organization(ctx, p, orgID, auth.CapReadAudit); err != nil {
		return nil, "", err
	}
	rows, err := q.Store.AuditLogs(ctx, orgID, page.plusOne())
	if err != nil {
		return nil, "", err
	}
	rows, next := paginate(rows, page.Limit, func(e organizations.AuditEntry) Cursor { return Cursor{e.OccurredAt, e.ID} })
	return rows, next, nil
}
