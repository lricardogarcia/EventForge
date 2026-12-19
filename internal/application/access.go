// Package application hosts the use cases. This file holds the single place
// where tenant isolation and permissions are decided.
package application

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
)

// Principal is the authenticated caller: a dashboard session or an API key.
type Principal struct {
	Session   *auth.Session
	Key       *auth.APIKey
	RequestID string
}

// Audit builds an audit entry attributed to the principal.
func (p Principal) Audit(orgID uuid.UUID, action, resourceType string, resourceID uuid.UUID, metadata map[string]any) organizations.AuditEntry {
	e := organizations.AuditEntry{
		OrganizationID: orgID, ActorType: "anonymous", Action: action,
		ResourceType: resourceType, ResourceID: resourceID, Metadata: metadata, RequestID: p.RequestID,
	}
	if p.Session != nil {
		e.ActorType, e.ActorID, e.ActorLabel = "user", p.Session.User.ID, p.Session.User.Email
	}
	return e
}

// AccessStore loads the facts needed for authorization.
type AccessStore interface {
	// RoleInOrganization returns domain.ErrNotFound for non-members.
	RoleInOrganization(ctx context.Context, userID, orgID uuid.UUID) (auth.Role, error)
	// ProjectForUser returns domain.ErrNotFound when the project does not
	// exist or belongs to an organization the user is not a member of.
	ProjectForUser(ctx context.Context, projectID, userID uuid.UUID) (projects.Project, auth.Role, error)
	ProjectByID(ctx context.Context, projectID uuid.UUID) (projects.Project, error)
}

// Access answers authorization questions. Resources of other tenants are always
// reported as not found, so identifiers cannot be probed; a forbidden error is
// only ever returned to callers who may already see the resource.
type Access struct{ Store AccessStore }

// Organization authorizes a capability on an organization.
func (a Access) Organization(ctx context.Context, p Principal, orgID uuid.UUID, c auth.Capability) (auth.Role, error) {
	if p.Session == nil {
		if p.Key != nil {
			return "", domain.ErrNotFound // keys have no organization-level access
		}
		return "", domain.ErrUnauthenticated
	}
	role, err := a.Store.RoleInOrganization(ctx, p.Session.User.ID, orgID)
	if err != nil {
		return "", err
	}
	if !role.Can(c) {
		return role, domain.ErrForbidden
	}
	return role, nil
}

// Project authorizes a capability on a project and returns the project. Callers
// must use the returned identifiers, never the ones from the request.
func (a Access) Project(ctx context.Context, p Principal, projectID uuid.UUID, c auth.Capability) (projects.Project, error) {
	switch {
	case p.Key != nil:
		if p.Key.ProjectID != projectID {
			return projects.Project{}, domain.ErrNotFound
		}
		if !p.Key.Can(c) {
			return projects.Project{}, domain.ErrForbidden
		}
		pr, err := a.Store.ProjectByID(ctx, projectID)
		if err == nil && pr.OrganizationID != p.Key.OrganizationID {
			return projects.Project{}, errors.New("api key tenant mismatch")
		}
		return pr, err
	case p.Session != nil:
		pr, role, err := a.Store.ProjectForUser(ctx, projectID, p.Session.User.ID)
		if err != nil {
			return projects.Project{}, err
		}
		if !role.Can(c) {
			return projects.Project{}, domain.ErrForbidden
		}
		return pr, nil
	}
	return projects.Project{}, domain.ErrUnauthenticated
}
