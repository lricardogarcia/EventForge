// Package auth models identities, roles, scopes and credentials.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
)

// Role is a user's role within one organization.
type Role string

// Supported roles.
const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleViewer Role = "viewer"
)

// ParseRole rejects unknown roles.
func ParseRole(s string) (Role, error) {
	switch r := Role(s); r {
	case RoleOwner, RoleAdmin, RoleViewer:
		return r, nil
	}
	return "", domain.Invalid("role", "must be one of owner, admin, viewer")
}

// Capability is a single permission checked by the application layer.
type Capability string

// Capabilities. The mapping to roles and scopes lives in this file only.
const (
	CapRead          Capability = "read"           // projects, endpoints, metrics
	CapReadEvents    Capability = "read_events"    // events and deliveries
	CapManageProject Capability = "manage_project" // projects, endpoints, API keys, replay
	CapReadAudit     Capability = "read_audit"
	CapManageOrg     Capability = "manage_org" // rename, members and roles
	CapIngest        Capability = "ingest"
)

// Can reports whether the role grants the capability. Event ingestion is
// deliberately not granted to any role: it requires a project API key.
func (r Role) Can(c Capability) bool {
	switch c {
	case CapRead, CapReadEvents:
		return r == RoleViewer || r == RoleAdmin || r == RoleOwner
	case CapManageProject, CapReadAudit:
		return r == RoleAdmin || r == RoleOwner
	case CapManageOrg:
		return r == RoleOwner
	}
	return false
}

// Scope is a permission attached to a project API key.
type Scope string

// Supported scopes.
const (
	ScopeEventsWrite Scope = "events:write"
	ScopeEventsRead  Scope = "events:read"
)

// ParseScopes validates, de-duplicates and orders a scope list.
func ParseScopes(in []string) ([]Scope, error) {
	if len(in) == 0 {
		return nil, domain.Invalid("scopes", "at least one scope is required")
	}
	out := make([]Scope, 0, len(in))
	for _, s := range in {
		sc := Scope(s)
		if sc != ScopeEventsWrite && sc != ScopeEventsRead {
			return nil, domain.Invalid("scopes", "unknown scope %q", s)
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	slices.Sort(out)
	return out, nil
}

// User is a dashboard account.
type User struct {
	ID           uuid.UUID
	Email        string
	PasswordHash string
	Active       bool
}

// Session is an authenticated dashboard session.
type Session struct {
	ID        uuid.UUID
	User      User
	ExpiresAt time.Time
}

// APIKey is a project credential. The raw token is never part of it.
type APIKey struct {
	ID             uuid.UUID
	OrganizationID uuid.UUID
	ProjectID      uuid.UUID
	Name           string
	Prefix         string
	Scopes         []Scope
	CreatedAt      time.Time
	ExpiresAt      *time.Time
	RevokedAt      *time.Time
	LastUsedAt     *time.Time
}

// Usable reports whether the key may authenticate at the given instant.
func (k APIKey) Usable(now time.Time) bool {
	return k.RevokedAt == nil && (k.ExpiresAt == nil || now.Before(*k.ExpiresAt))
}

// Can reports whether the key's scopes grant the capability.
func (k APIKey) Can(c Capability) bool {
	switch c {
	case CapIngest:
		return slices.Contains(k.Scopes, ScopeEventsWrite)
	case CapReadEvents:
		return slices.Contains(k.Scopes, ScopeEventsRead)
	}
	return false
}

const apiKeyScheme = "ef_live_"

// NewAPIToken returns a raw API token carrying 256 bits of entropy, plus the
// non-secret prefix shown in listings. The prefix is generated independently
// and so reveals nothing about the secret part.
func NewAPIToken() (raw, prefix string) {
	id := make([]byte, 4)
	mustRead(id)
	prefix = apiKeyScheme + hex.EncodeToString(id)
	return prefix + "_" + NewOpaqueToken(), prefix
}

// LooksLikeAPIToken cheaply rejects malformed credentials before a DB lookup.
func LooksLikeAPIToken(s string) bool {
	return strings.HasPrefix(s, apiKeyScheme) && len(s) == len(apiKeyScheme)+8+1+43
}

// NewOpaqueToken returns 256 random bits, base64url encoded.
func NewOpaqueToken() string {
	b := make([]byte, 32)
	mustRead(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken derives the value stored at rest. A plain SHA-256 is sufficient
// because tokens carry 256 bits of entropy and cannot be brute forced.
func HashToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

func mustRead(b []byte) {
	if _, err := rand.Read(b); err != nil {
		panic("system randomness unavailable: " + err.Error())
	}
}

// NormalizeEmail validates and lower-cases an address.
func NormalizeEmail(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s || len(s) > 254 {
		return "", domain.Invalid("email", "must be a valid email address")
	}
	return s, nil
}

// MaskEmail keeps just enough of an address to recognise it in an audit log.
func MaskEmail(s string) string {
	at := strings.LastIndexByte(s, '@')
	if at < 1 {
		return "***"
	}
	_, size := utf8.DecodeRuneInString(s)
	return s[:size] + "***" + s[at:]
}

// Password length bounds. The upper bound limits Argon2id input size.
const (
	MinPasswordLength = 12
	MaxPasswordLength = 256
)

// ValidatePassword enforces the length policy.
func ValidatePassword(p string) error {
	if n := utf8.RuneCountInString(p); n < MinPasswordLength || len(p) > MaxPasswordLength {
		return domain.Invalid("password", "must be between %d and %d characters", MinPasswordLength, MaxPasswordLength)
	}
	return nil
}
