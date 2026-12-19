package commands

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/events"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
	"github.com/lricardogarcia/EventForge/internal/platform/ids"
)

// IngestInput is everything written by one ingestion transaction.
type IngestInput struct {
	EventID        uuid.UUID
	OrganizationID uuid.UUID
	ProjectID      uuid.UUID
	Draft          events.Draft
	IdempotencyTTL time.Duration
	MaxAttempts    int // default when the endpoint sets none
	Traceparent    string
}

// IngestResult describes the logical event, whether new or repeated.
type IngestResult struct {
	EventID       uuid.UUID
	DeliveryCount int
	ReceivedAt    time.Time
	Duplicate     bool
}

// ReplayInput creates a new delivery from a failed one.
type ReplayInput struct {
	OrganizationID uuid.UUID
	ProjectID      uuid.UUID
	DeliveryID     uuid.UUID
	Key            string
	MaxAttempts    int
	Traceparent    string
}

// EventStore persists events and replays. Both methods commit before returning
// success; any error means the caller must not report acceptance.
type EventStore interface {
	Ingest(ctx context.Context, in IngestInput) (IngestResult, error)
	Replay(ctx context.Context, in ReplayInput, audit organizations.AuditEntry) (id uuid.UUID, created bool, err error)
}

// Events ingests events and replays deliveries.
type Events struct {
	Store          EventStore
	Access         application.Access
	IdempotencyTTL time.Duration
	MaxAttempts    int
	Traceparent    func(context.Context) string
}

// EventInput is a decoded ingestion request.
type EventInput struct {
	IdempotencyKey string
	Type           string
	Payload        []byte
	ExternalID     *string
	OccurredAt     *time.Time
}

// Ingest durably accepts an event.
func (s Events) Ingest(ctx context.Context, p application.Principal, projectID uuid.UUID, in EventInput) (IngestResult, error) {
	pr, err := s.Access.Project(ctx, p, projectID, auth.CapIngest)
	if err != nil {
		return IngestResult{}, err
	}
	if pr.Status != projects.StatusActive {
		return IngestResult{}, domain.Conflict("project_archived", "the project is archived and does not accept events")
	}
	draft, err := events.NewDraft(in.IdempotencyKey, in.Type, in.Payload, in.ExternalID, in.OccurredAt)
	if err != nil {
		return IngestResult{}, err
	}
	return s.Store.Ingest(ctx, IngestInput{
		EventID: ids.New(), OrganizationID: pr.OrganizationID, ProjectID: pr.ID, Draft: draft,
		IdempotencyTTL: s.IdempotencyTTL, MaxAttempts: s.MaxAttempts, Traceparent: s.Traceparent(ctx),
	})
}

// Replay creates a new delivery linked to a failed one, which stays untouched.
func (s Events) Replay(ctx context.Context, p application.Principal, projectID, deliveryID uuid.UUID, key string) (uuid.UUID, bool, error) {
	pr, err := s.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return uuid.Nil, false, err
	}
	if err := events.ValidateIdempotencyKey(key); err != nil {
		return uuid.Nil, false, err
	}
	return s.Store.Replay(ctx, ReplayInput{
		OrganizationID: pr.OrganizationID, ProjectID: pr.ID, DeliveryID: deliveryID, Key: key,
		MaxAttempts: s.MaxAttempts, Traceparent: s.Traceparent(ctx),
	}, p.Audit(pr.OrganizationID, "delivery.replayed", "delivery", deliveryID, map[string]any{"project_id": pr.ID}))
}

// CheckReplayable explains why a delivery cannot be replayed.
func CheckReplayable(s deliveries.Status, endpointStatus string) error {
	if !s.Replayable() {
		return domain.Conflict("delivery_not_replayable", "only failed_terminal and dead_lettered deliveries can be replayed")
	}
	if endpointStatus != "active" {
		return domain.Conflict("endpoint_inactive", "the endpoint is "+endpointStatus+"; enable it before replaying")
	}
	return nil
}
