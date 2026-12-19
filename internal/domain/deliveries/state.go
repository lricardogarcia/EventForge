// Package deliveries holds the delivery state machine and retry policy. It is
// pure: time and randomness are always injected.
package deliveries

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
)

// Status is the lifecycle state of a delivery.
type Status string

// Delivery states.
const (
	StatusQueued         Status = "queued"
	StatusProcessing     Status = "processing"
	StatusRetryScheduled Status = "retry_scheduled"
	StatusSucceeded      Status = "succeeded"
	StatusFailedTerminal Status = "failed_terminal"
	StatusDeadLettered   Status = "dead_lettered"
)

// Statuses lists every state in display order.
var Statuses = []Status{StatusQueued, StatusProcessing, StatusRetryScheduled, StatusSucceeded, StatusFailedTerminal, StatusDeadLettered}

var transitions = map[Status][]Status{
	StatusQueued:         {StatusProcessing},
	StatusProcessing:     {StatusSucceeded, StatusRetryScheduled, StatusFailedTerminal, StatusDeadLettered},
	StatusRetryScheduled: {StatusQueued},
}

// TransitionError reports a move the state machine does not allow.
type TransitionError struct{ From, To Status }

func (e *TransitionError) Error() string {
	return fmt.Sprintf("invalid delivery transition %s -> %s", e.From, e.To)
}

// Transition validates a state change.
func Transition(from, to Status) error {
	if slices.Contains(transitions[from], to) {
		return nil
	}
	return &TransitionError{From: from, To: to}
}

// Terminal reports whether the state can never change again.
func (s Status) Terminal() bool { return s.Valid() && len(transitions[s]) == 0 }

// Valid reports whether s is a known state.
func (s Status) Valid() bool { return slices.Contains(Statuses, s) }

// Replayable reports whether a manual replay may be created from this state.
func (s Status) Replayable() bool { return s == StatusFailedTerminal || s == StatusDeadLettered }

// ParseStatus rejects unknown states.
func ParseStatus(v string) (Status, error) {
	if s := Status(v); s.Valid() {
		return s, nil
	}
	return "", domain.Invalid("status", "unknown delivery status %q", v)
}

// Delivery is the read model of one event sent to one endpoint.
type Delivery struct {
	ID                 uuid.UUID
	OrganizationID     uuid.UUID
	ProjectID          uuid.UUID
	EventID            uuid.UUID
	EventType          string
	EndpointID         uuid.UUID
	EndpointName       string
	EndpointURL        string
	Status             Status
	DispatchVersion    int
	AttemptCount       int
	MaxAttempts        int
	NextAttemptAt      *time.Time
	LastErrorClass     *string
	LastHTTPStatus     *int
	ReplayOfDeliveryID *uuid.UUID
	ReplayIDs          []uuid.UUID
	CreatedAt          time.Time
	CompletedAt        *time.Time
}

// Attempt is one entry of the append-only attempt history.
type Attempt struct {
	Number              int
	Status              string // started, succeeded, failed, unknown
	StartedAt           time.Time
	FinishedAt          *time.Time
	DurationMS          *int
	HTTPStatus          *int
	ErrorClass          *string
	ErrorMessage        *string
	TargetURL           string
	ResponseContentType *string
	ResponseBytes       *int64
	RetryAfterMS        *int64
}

// Notification is the message carried by the broker. It is a hint to look at
// the database and is never authoritative.
type Notification struct {
	DeliveryID      uuid.UUID `json:"delivery_id"`
	DispatchVersion int       `json:"dispatch_version"`
	OrganizationID  uuid.UUID `json:"organization_id"`
	EndpointID      uuid.UUID `json:"endpoint_id"`
}

// SealedSecret is an encrypted signing secret and the master key version used.
type SealedSecret struct {
	Ciphertext []byte
	KeyVersion int
}

// Claim is the exclusive, time-limited right to perform one attempt.
type Claim struct {
	DeliveryID      uuid.UUID
	OrganizationID  uuid.UUID
	ProjectID       uuid.UUID
	DispatchVersion int
	LeaseToken      uuid.UUID // fencing token: required to record the outcome
	AttemptNumber   int
	MaxAttempts     int
	Age             time.Duration // since creation, measured by the database clock
	QueueWait       time.Duration // since the delivery last became queued
	EventID         uuid.UUID
	EventType       string
	Payload         json.RawMessage
	OccurredAt      time.Time
	ReceivedAt      time.Time
	EndpointID      uuid.UUID
	EndpointURL     string
	EndpointActive  bool
	Secret          SealedSecret
	PreviousSecret  *SealedSecret // set while a rotation overlap is in effect
}

// WebhookBody is the JSON document POSTed to receivers. It is identical for
// every attempt of a delivery.
type WebhookBody struct {
	EventID    uuid.UUID       `json:"event_id"`
	DeliveryID uuid.UUID       `json:"delivery_id"`
	Type       string          `json:"type"`
	OccurredAt time.Time       `json:"occurred_at"`
	ReceivedAt time.Time       `json:"received_at"`
	Payload    json.RawMessage `json:"payload"`
}

// Body renders the request body for the claim.
func (c Claim) Body() ([]byte, error) {
	return json.Marshal(WebhookBody{
		EventID: c.EventID, DeliveryID: c.DeliveryID, Type: c.EventType,
		OccurredAt: c.OccurredAt.UTC(), ReceivedAt: c.ReceivedAt.UTC(), Payload: c.Payload,
	})
}
