// Package organizations models tenants, their members and their audit trail.
package organizations

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
)

// Organization is a tenant. Role is the role of the user who asked for it.
type Organization struct {
	ID        uuid.UUID
	Name      string
	Role      auth.Role
	CreatedAt time.Time
}

// Member is a user's membership in an organization.
type Member struct {
	UserID    uuid.UUID
	Email     string
	Role      auth.Role
	CreatedAt time.Time
}

// ValidateName trims and bounds a display name shared by several resources.
func ValidateName(field, name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > 120 {
		return "", domain.Invalid(field, "must be between 1 and 120 characters")
	}
	if !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", domain.Invalid(field, "must not contain control characters")
	}
	return name, nil
}

// AuditEntry records who did what. Metadata must already be free of secrets.
type AuditEntry struct {
	ID             uuid.UUID
	OrganizationID uuid.UUID // uuid.Nil when no tenant can be attributed
	ActorType      string    // user, cli or anonymous
	ActorID        uuid.UUID
	ActorLabel     string
	Action         string
	ResourceType   string
	ResourceID     uuid.UUID
	Metadata       map[string]any
	RawMetadata    json.RawMessage // populated on reads
	RequestID      string
	OccurredAt     time.Time
}
