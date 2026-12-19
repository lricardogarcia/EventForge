// Package commands holds the use cases that change state. Every mutation is
// written together with its audit entry in one transaction.
package commands

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
	"github.com/lricardogarcia/EventForge/internal/platform/ids"
)

// ManagementStore persists tenant configuration. Each method is atomic and
// scoped by organization and project.
type ManagementStore interface {
	application.AccessStore
	UserOrganizations(ctx context.Context, userID uuid.UUID) ([]organizations.Organization, error)
	CreateOrganization(ctx context.Context, o organizations.Organization, ownerID uuid.UUID, audit organizations.AuditEntry) (organizations.Organization, error)
	RenameOrganization(ctx context.Context, orgID uuid.UUID, name string, audit organizations.AuditEntry) error
	// SetMemberRole and RemoveMember refuse to leave an organization ownerless.
	SetMemberRole(ctx context.Context, orgID, userID uuid.UUID, role auth.Role, audit organizations.AuditEntry) error
	RemoveMember(ctx context.Context, orgID, userID uuid.UUID, audit organizations.AuditEntry) error

	CreateProject(ctx context.Context, p projects.Project, audit organizations.AuditEntry) (projects.Project, error)
	UpdateProject(ctx context.Context, p projects.Project, audit organizations.AuditEntry) (projects.Project, error)

	Endpoint(ctx context.Context, projectID, endpointID uuid.UUID) (webhooks.Endpoint, error)
	CreateEndpoint(ctx context.Context, e webhooks.Endpoint, secret deliveries.SealedSecret, audit organizations.AuditEntry) (webhooks.Endpoint, error)
	UpdateEndpoint(ctx context.Context, e webhooks.Endpoint, audit organizations.AuditEntry) (webhooks.Endpoint, error)
	DeleteEndpoint(ctx context.Context, projectID, endpointID uuid.UUID, audit organizations.AuditEntry) error
	RotateEndpointSecret(ctx context.Context, projectID, endpointID uuid.UUID, secret deliveries.SealedSecret, overlap time.Duration, audit organizations.AuditEntry) (webhooks.Endpoint, error)

	CreateAPIKey(ctx context.Context, k auth.APIKey, tokenHash []byte, createdBy uuid.UUID, audit organizations.AuditEntry) (auth.APIKey, error)
	RevokeAPIKey(ctx context.Context, projectID, keyID uuid.UUID, audit organizations.AuditEntry) (auth.APIKey, error)
}

// SecretSealer encrypts signing secrets.
type SecretSealer interface {
	Seal(endpointID uuid.UUID, secret string) (deliveries.SealedSecret, error)
}

// Management administers organizations, projects, endpoints and keys.
type Management struct {
	Store           ManagementStore
	Access          application.Access
	Sealer          SecretSealer
	Targets         webhooks.TargetPolicy
	Now             func() time.Time
	RotationOverlap time.Duration
}

// CreateOrganization lets an existing owner open another organization.
func (m Management) CreateOrganization(ctx context.Context, p application.Principal, name string) (organizations.Organization, error) {
	if p.Session == nil {
		return organizations.Organization{}, domain.ErrUnauthenticated
	}
	name, err := organizations.ValidateName("name", name)
	if err != nil {
		return organizations.Organization{}, err
	}
	current, err := m.Store.UserOrganizations(ctx, p.Session.User.ID)
	if err != nil {
		return organizations.Organization{}, err
	}
	if !slices.ContainsFunc(current, func(o organizations.Organization) bool { return o.Role == auth.RoleOwner }) {
		return organizations.Organization{}, domain.ErrForbidden
	}
	o := organizations.Organization{ID: ids.New(), Name: name, Role: auth.RoleOwner}
	return m.Store.CreateOrganization(ctx, o, p.Session.User.ID, p.Audit(o.ID, "organization.created", "organization", o.ID, map[string]any{"name": name}))
}

// RenameOrganization changes the display name.
func (m Management) RenameOrganization(ctx context.Context, p application.Principal, orgID uuid.UUID, name string) error {
	if _, err := m.Access.Organization(ctx, p, orgID, auth.CapManageOrg); err != nil {
		return err
	}
	name, err := organizations.ValidateName("name", name)
	if err != nil {
		return err
	}
	return m.Store.RenameOrganization(ctx, orgID, name, p.Audit(orgID, "organization.updated", "organization", orgID, map[string]any{"name": name}))
}

// SetMemberRole changes a member's role.
func (m Management) SetMemberRole(ctx context.Context, p application.Principal, orgID, userID uuid.UUID, role string) error {
	if _, err := m.Access.Organization(ctx, p, orgID, auth.CapManageOrg); err != nil {
		return err
	}
	r, err := auth.ParseRole(role)
	if err != nil {
		return err
	}
	return m.Store.SetMemberRole(ctx, orgID, userID, r, p.Audit(orgID, "member.role_changed", "user", userID, map[string]any{"role": r}))
}

// RemoveMember ends a membership.
func (m Management) RemoveMember(ctx context.Context, p application.Principal, orgID, userID uuid.UUID) error {
	if _, err := m.Access.Organization(ctx, p, orgID, auth.CapManageOrg); err != nil {
		return err
	}
	return m.Store.RemoveMember(ctx, orgID, userID, p.Audit(orgID, "member.removed", "user", userID, nil))
}

// CreateProject adds a project to an organization.
func (m Management) CreateProject(ctx context.Context, p application.Principal, orgID uuid.UUID, name, slug string) (projects.Project, error) {
	if _, err := m.Access.Organization(ctx, p, orgID, auth.CapManageProject); err != nil {
		return projects.Project{}, err
	}
	name, err := organizations.ValidateName("name", name)
	if err != nil {
		return projects.Project{}, err
	}
	if slug, err = projects.ValidateSlug(slug, name); err != nil {
		return projects.Project{}, err
	}
	pr := projects.Project{ID: ids.New(), OrganizationID: orgID, Name: name, Slug: slug, Status: projects.StatusActive}
	return m.Store.CreateProject(ctx, pr, p.Audit(orgID, "project.created", "project", pr.ID, map[string]any{"name": name, "slug": slug}))
}

// ProjectPatch holds optional project changes.
type ProjectPatch struct{ Name, Status *string }

// UpdateProject renames, archives or reactivates a project.
func (m Management) UpdateProject(ctx context.Context, p application.Principal, projectID uuid.UUID, patch ProjectPatch) (projects.Project, error) {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return projects.Project{}, err
	}
	changes := map[string]any{}
	if patch.Name != nil {
		if pr.Name, err = organizations.ValidateName("name", *patch.Name); err != nil {
			return projects.Project{}, err
		}
		changes["name"] = pr.Name
	}
	if patch.Status != nil {
		if err := projects.ValidateStatus(*patch.Status); err != nil {
			return projects.Project{}, err
		}
		pr.Status = *patch.Status
		changes["status"] = pr.Status
	}
	if len(changes) == 0 {
		return pr, nil
	}
	return m.Store.UpdateProject(ctx, pr, p.Audit(pr.OrganizationID, "project.updated", "project", pr.ID, changes))
}

// EndpointInput describes a new endpoint.
type EndpointInput struct {
	Name, URL   string
	MaxAttempts *int
}

// CreateEndpoint registers a destination and returns its signing secret, which
// is disclosed exactly once.
func (m Management) CreateEndpoint(ctx context.Context, p application.Principal, projectID uuid.UUID, in EndpointInput) (webhooks.Endpoint, string, error) {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return webhooks.Endpoint{}, "", err
	}
	e := webhooks.Endpoint{ID: ids.New(), OrganizationID: pr.OrganizationID, ProjectID: pr.ID, Status: webhooks.StatusActive, MaxAttempts: in.MaxAttempts}
	if e.Name, err = organizations.ValidateName("name", in.Name); err != nil {
		return webhooks.Endpoint{}, "", err
	}
	if e.URL, err = m.checkURL(in.URL); err != nil {
		return webhooks.Endpoint{}, "", err
	}
	if err := webhooks.ValidateMaxAttempts(in.MaxAttempts); err != nil {
		return webhooks.Endpoint{}, "", err
	}
	secret := webhooks.NewSigningSecret()
	sealed, err := m.Sealer.Seal(e.ID, secret)
	if err != nil {
		return webhooks.Endpoint{}, "", err
	}
	e, err = m.Store.CreateEndpoint(ctx, e, sealed, p.Audit(pr.OrganizationID, "endpoint.created", "endpoint", e.ID, map[string]any{"project_id": pr.ID, "name": e.Name, "host": m.host(e.URL)}))
	if err != nil {
		return webhooks.Endpoint{}, "", err
	}
	return e, secret, nil
}

func (m Management) checkURL(raw string) (string, error) {
	t, err := m.Targets.Parse(raw)
	if err != nil {
		return "", err
	}
	return t.URL.String(), nil
}

// host keeps paths and query strings, which often embed credentials, out of the
// audit log.
func (m Management) host(raw string) string {
	t, err := m.Targets.Parse(raw)
	if err != nil {
		return ""
	}
	return t.HostPort()
}

// EndpointPatch holds optional endpoint changes.
type EndpointPatch struct {
	Name, URL, Status *string
	MaxAttempts       *int
}

// UpdateEndpoint changes a destination. Pending deliveries use the new URL.
func (m Management) UpdateEndpoint(ctx context.Context, p application.Principal, projectID, endpointID uuid.UUID, patch EndpointPatch) (webhooks.Endpoint, error) {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return webhooks.Endpoint{}, err
	}
	e, err := m.Store.Endpoint(ctx, pr.ID, endpointID)
	if err != nil {
		return webhooks.Endpoint{}, err
	}
	changes := map[string]any{}
	if patch.Name != nil {
		if e.Name, err = organizations.ValidateName("name", *patch.Name); err != nil {
			return webhooks.Endpoint{}, err
		}
		changes["name"] = e.Name
	}
	if patch.URL != nil {
		if e.URL, err = m.checkURL(*patch.URL); err != nil {
			return webhooks.Endpoint{}, err
		}
		changes["host"] = m.host(e.URL)
	}
	if patch.Status != nil {
		if *patch.Status != webhooks.StatusActive && *patch.Status != webhooks.StatusDisabled {
			return webhooks.Endpoint{}, domain.Invalid("status", "must be active or disabled")
		}
		e.Status = *patch.Status
		changes["status"] = e.Status
	}
	if patch.MaxAttempts != nil {
		if err := webhooks.ValidateMaxAttempts(patch.MaxAttempts); err != nil {
			return webhooks.Endpoint{}, err
		}
		e.MaxAttempts = patch.MaxAttempts
		changes["max_attempts"] = *e.MaxAttempts
	}
	if len(changes) == 0 {
		return e, nil
	}
	return m.Store.UpdateEndpoint(ctx, e, p.Audit(pr.OrganizationID, "endpoint.updated", "endpoint", e.ID, changes))
}

// DeleteEndpoint soft-deletes a destination; its history stays readable.
func (m Management) DeleteEndpoint(ctx context.Context, p application.Principal, projectID, endpointID uuid.UUID) error {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return err
	}
	return m.Store.DeleteEndpoint(ctx, pr.ID, endpointID, p.Audit(pr.OrganizationID, "endpoint.deleted", "endpoint", endpointID, nil))
}

// RotateEndpointSecret issues a new secret. Until the overlap ends, requests
// carry signatures made with both the new and the previous secret.
func (m Management) RotateEndpointSecret(ctx context.Context, p application.Principal, projectID, endpointID uuid.UUID) (webhooks.Endpoint, string, error) {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return webhooks.Endpoint{}, "", err
	}
	secret := webhooks.NewSigningSecret()
	sealed, err := m.Sealer.Seal(endpointID, secret)
	if err != nil {
		return webhooks.Endpoint{}, "", err
	}
	e, err := m.Store.RotateEndpointSecret(ctx, pr.ID, endpointID, sealed, m.RotationOverlap, p.Audit(pr.OrganizationID, "endpoint.secret_rotated", "endpoint", endpointID, nil))
	if err != nil {
		return webhooks.Endpoint{}, "", err
	}
	return e, secret, nil
}

// APIKeyInput describes a new key.
type APIKeyInput struct {
	Name      string
	Scopes    []string
	ExpiresAt *time.Time
}

// CreateAPIKey issues a key and returns the raw token, disclosed exactly once.
func (m Management) CreateAPIKey(ctx context.Context, p application.Principal, projectID uuid.UUID, in APIKeyInput) (auth.APIKey, string, error) {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return auth.APIKey{}, "", err
	}
	k := auth.APIKey{ID: ids.New(), OrganizationID: pr.OrganizationID, ProjectID: pr.ID, ExpiresAt: in.ExpiresAt}
	if k.Name, err = organizations.ValidateName("name", in.Name); err != nil {
		return auth.APIKey{}, "", err
	}
	if k.Scopes, err = auth.ParseScopes(in.Scopes); err != nil {
		return auth.APIKey{}, "", err
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(m.Now()) {
		return auth.APIKey{}, "", domain.Invalid("expires_at", "must be in the future")
	}
	raw, prefix := auth.NewAPIToken()
	k.Prefix = prefix
	k, err = m.Store.CreateAPIKey(ctx, k, auth.HashToken(raw), p.Session.User.ID, p.Audit(pr.OrganizationID, "api_key.created", "api_key", k.ID, map[string]any{"project_id": pr.ID, "name": k.Name, "prefix": prefix, "scopes": k.Scopes}))
	if err != nil {
		return auth.APIKey{}, "", err
	}
	return k, raw, nil
}

// RevokeAPIKey disables a key immediately. Revoking twice is not an error.
func (m Management) RevokeAPIKey(ctx context.Context, p application.Principal, projectID, keyID uuid.UUID) (auth.APIKey, error) {
	pr, err := m.Access.Project(ctx, p, projectID, auth.CapManageProject)
	if err != nil {
		return auth.APIKey{}, err
	}
	return m.Store.RevokeAPIKey(ctx, pr.ID, keyID, p.Audit(pr.OrganizationID, "api_key.revoked", "api_key", keyID, nil))
}
