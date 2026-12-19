// Package webhooks models destinations, target validation and signatures.
package webhooks

import (
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
)

// Endpoint statuses.
const (
	StatusActive   = "active"
	StatusDisabled = "disabled"
	StatusDeleted  = "deleted"
)

// Endpoint is a webhook destination. It never carries the signing secret.
type Endpoint struct {
	ID                      uuid.UUID
	OrganizationID          uuid.UUID
	ProjectID               uuid.UUID
	Name                    string
	URL                     string
	Status                  string
	MaxAttempts             *int
	SecretVersion           int
	PreviousSecretExpiresAt *time.Time
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// ValidateMaxAttempts bounds the per-endpoint attempt budget.
func ValidateMaxAttempts(n *int) error {
	if n != nil && (*n < 1 || *n > 20) {
		return domain.Invalid("max_attempts", "must be between 1 and 20")
	}
	return nil
}
