// Package projects models the unit that owns endpoints, keys and events.
package projects

import (
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
)

// Project statuses.
const (
	StatusActive   = "active"
	StatusArchived = "archived" // refuses new events; history stays readable
)

// Project belongs to exactly one organization.
type Project struct {
	ID             uuid.UUID
	OrganizationID uuid.UUID
	Name           string
	Slug           string
	Status         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

var (
	slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	nonSlug     = regexp.MustCompile(`[^a-z0-9]+`)
)

// ValidateSlug checks an explicit slug, or derives one from name when empty.
func ValidateSlug(slug, name string) (string, error) {
	if slug == "" {
		slug = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
		if len(slug) > 63 {
			slug = strings.Trim(slug[:63], "-")
		}
	}
	if !slugPattern.MatchString(slug) {
		return "", domain.Invalid("slug", "must be 1-63 lowercase letters, digits or inner hyphens")
	}
	return slug, nil
}

// ValidateStatus rejects unknown statuses.
func ValidateStatus(s string) error {
	if s != StatusActive && s != StatusArchived {
		return domain.Invalid("status", "must be active or archived")
	}
	return nil
}
