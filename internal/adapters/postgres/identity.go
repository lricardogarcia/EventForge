package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
)

// UserByEmail loads an account including its password hash.
func (s *Store) UserByEmail(ctx context.Context, email string) (auth.User, error) {
	var u auth.User
	err := s.pool.QueryRow(ctx, `SELECT id, email, password_hash, status = 'active' FROM users WHERE email = $1`, email).
		Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Active)
	return u, mapErr(err)
}

// CreateSession stores a session under its token hash.
func (s *Store) CreateSession(ctx context.Context, ses auth.Session, tokenHash []byte, audit []organizations.AuditEntry) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO sessions (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`, ses.User.ID, tokenHash, ses.ExpiresAt); err != nil {
			return err
		}
		for _, e := range audit {
			if err := insertAudit(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// SessionByToken returns a live session. The idle timer is written at most once
// a minute so that reads stay cheap.
func (s *Store) SessionByToken(ctx context.Context, tokenHash []byte, idle time.Duration) (auth.Session, error) {
	var (
		ses   auth.Session
		touch bool
	)
	err := s.pool.QueryRow(ctx, `
		SELECT s.id, s.expires_at, u.id, u.email, s.last_used_at < now() - interval '1 minute'
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now()
		  AND s.last_used_at > now() - make_interval(secs => $2) AND u.status = 'active'`,
		tokenHash, idle.Seconds()).Scan(&ses.ID, &ses.ExpiresAt, &ses.User.ID, &ses.User.Email, &touch)
	if err != nil {
		return auth.Session{}, mapErr(err)
	}
	ses.User.Active = true
	if touch {
		if _, err := s.pool.Exec(ctx, `UPDATE sessions SET last_used_at = now() WHERE id = $1`, ses.ID); err != nil {
			return auth.Session{}, mapErr(err)
		}
	}
	return ses, nil
}

// RevokeSession ends a session.
func (s *Store) RevokeSession(ctx context.Context, tokenHash []byte, audit []organizations.AuditEntry) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		for _, e := range audit {
			if err := insertAudit(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// CountLoginAttempt atomically increments a fixed-window counter.
func (s *Store) CountLoginAttempt(ctx context.Context, bucket string, window time.Duration) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		INSERT INTO login_throttles AS t (bucket, failures) VALUES ($1, 1)
		ON CONFLICT (bucket) DO UPDATE SET
			failures = CASE WHEN t.window_started_at < now() - make_interval(secs => $2) THEN 1 ELSE t.failures + 1 END,
			window_started_at = CASE WHEN t.window_started_at < now() - make_interval(secs => $2) THEN now() ELSE t.window_started_at END
		RETURNING failures`, bucket, window.Seconds()).Scan(&n)
	return n, mapErr(err)
}

// ForgiveLoginAttempt undoes the attempt counted for a successful login.
func (s *Store) ForgiveLoginAttempt(ctx context.Context, bucket string, reset bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE login_throttles SET failures = failures - 1 WHERE bucket = $1 AND failures > 1 AND NOT $2`, bucket, reset); err != nil {
			return err
		}
		if !reset {
			return nil
		}
		_, err := tx.Exec(ctx, `DELETE FROM login_throttles WHERE bucket = $1`, bucket)
		return err
	})
}

// APIKeyByHash loads a key and records its use at most once a minute.
func (s *Store) APIKeyByHash(ctx context.Context, hash []byte) (auth.APIKey, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+apiKeyColumns+` FROM api_keys WHERE token_hash = $1`, hash)
	if err != nil {
		return auth.APIKey{}, mapErr(err)
	}
	k, err := pgx.CollectExactlyOneRow(rows, scanAPIKey)
	if err != nil {
		return auth.APIKey{}, mapErr(err)
	}
	if k.LastUsedAt == nil || time.Since(*k.LastUsedAt) > time.Minute {
		if _, err := s.pool.Exec(ctx, `
			UPDATE api_keys SET last_used_at = now()
			WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')
			  AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, k.ID); err != nil {
			return auth.APIKey{}, mapErr(err)
		}
	}
	return k, nil
}

// RoleInOrganization implements application.AccessStore.
func (s *Store) RoleInOrganization(ctx context.Context, userID, orgID uuid.UUID) (auth.Role, error) {
	var r auth.Role
	err := s.pool.QueryRow(ctx, `SELECT role FROM memberships WHERE user_id = $1 AND organization_id = $2`, userID, orgID).Scan(&r)
	return r, mapErr(err)
}

// ProjectForUser implements application.AccessStore.
func (s *Store) ProjectForUser(ctx context.Context, projectID, userID uuid.UUID) (projects.Project, auth.Role, error) {
	var (
		p projects.Project
		r auth.Role
	)
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, p.organization_id, p.name, p.slug, p.status, p.created_at, p.updated_at, m.role
		FROM projects p JOIN memberships m ON m.organization_id = p.organization_id AND m.user_id = $2
		WHERE p.id = $1`, projectID, userID).
		Scan(&p.ID, &p.OrganizationID, &p.Name, &p.Slug, &p.Status, &p.CreatedAt, &p.UpdatedAt, &r)
	return p, r, mapErr(err)
}

// ProjectByID implements application.AccessStore.
func (s *Store) ProjectByID(ctx context.Context, projectID uuid.UUID) (projects.Project, error) {
	return s.oneProject(ctx, s.pool, `SELECT `+projectColumns+` FROM projects WHERE id = $1`, projectID)
}

// UserOrganizations lists the organizations a user belongs to.
func (s *Store) UserOrganizations(ctx context.Context, userID uuid.UUID) ([]organizations.Organization, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.name, m.role, o.created_at
		FROM memberships m JOIN organizations o ON o.id = m.organization_id
		WHERE m.user_id = $1 ORDER BY o.created_at, o.id`, userID)
	if err != nil {
		return nil, mapErr(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (o organizations.Organization, err error) {
		return o, r.Scan(&o.ID, &o.Name, &o.Role, &o.CreatedAt)
	})
	return out, mapErr(err)
}

// CreateOrganization creates a tenant and its first owner.
func (s *Store) CreateOrganization(ctx context.Context, o organizations.Organization, ownerID uuid.UUID, audit organizations.AuditEntry) (organizations.Organization, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error { return createOrganization(ctx, tx, &o, ownerID, audit) })
	return o, err
}

func createOrganization(ctx context.Context, tx pgx.Tx, o *organizations.Organization, ownerID uuid.UUID, audit organizations.AuditEntry) error {
	if err := tx.QueryRow(ctx, `INSERT INTO organizations (id, name) VALUES ($1, $2) RETURNING created_at`, o.ID, o.Name).Scan(&o.CreatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO memberships (organization_id, user_id, role) VALUES ($1, $2, 'owner')`, o.ID, ownerID); err != nil {
		return err
	}
	return insertAudit(ctx, tx, audit)
}

// RenameOrganization changes the display name.
func (s *Store) RenameOrganization(ctx context.Context, orgID uuid.UUID, name string, audit organizations.AuditEntry) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE organizations SET name = $2, updated_at = now() WHERE id = $1`, orgID, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return insertAudit(ctx, tx, audit)
	})
}

// Members lists an organization's members.
func (s *Store) Members(ctx context.Context, orgID uuid.UUID) ([]organizations.Member, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.email, m.role, m.created_at
		FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1 ORDER BY m.created_at, u.id`, orgID)
	if err != nil {
		return nil, mapErr(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (m organizations.Member, err error) {
		return m, r.Scan(&m.UserID, &m.Email, &m.Role, &m.CreatedAt)
	})
	return out, mapErr(err)
}

// changeMembership locks the organization row so that two owners cannot demote
// each other concurrently and leave nobody in charge.
func (s *Store) changeMembership(ctx context.Context, orgID uuid.UUID, audit organizations.AuditEntry, change func(pgx.Tx) (int64, error)) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM organizations WHERE id = $1 FOR UPDATE`, orgID); err != nil {
			return err
		}
		n, err := change(tx)
		if err != nil {
			return err
		}
		if n == 0 {
			return domain.ErrNotFound
		}
		var owners int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM memberships WHERE organization_id = $1 AND role = 'owner'`, orgID).Scan(&owners); err != nil {
			return err
		}
		if owners == 0 {
			return domain.Conflict("last_owner", "an organization must keep at least one owner")
		}
		return insertAudit(ctx, tx, audit)
	})
}

// SetMemberRole changes a role.
func (s *Store) SetMemberRole(ctx context.Context, orgID, userID uuid.UUID, role auth.Role, audit organizations.AuditEntry) error {
	return s.changeMembership(ctx, orgID, audit, func(tx pgx.Tx) (int64, error) {
		tag, err := tx.Exec(ctx, `UPDATE memberships SET role = $3 WHERE organization_id = $1 AND user_id = $2`, orgID, userID, role)
		return tag.RowsAffected(), err
	})
}

// RemoveMember ends a membership.
func (s *Store) RemoveMember(ctx context.Context, orgID, userID uuid.UUID, audit organizations.AuditEntry) error {
	return s.changeMembership(ctx, orgID, audit, func(tx pgx.Tx) (int64, error) {
		tag, err := tx.Exec(ctx, `DELETE FROM memberships WHERE organization_id = $1 AND user_id = $2`, orgID, userID)
		return tag.RowsAffected(), err
	})
}

// Bootstrap creates the first account and organization. It refuses to run once
// any user exists, which makes it safe to leave documented.
func (s *Store) Bootstrap(ctx context.Context, email, passwordHash string, o organizations.Organization) (uuid.UUID, error) {
	var userID uuid.UUID
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE users IN EXCLUSIVE MODE`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return domain.Conflict("already_bootstrapped", "an account already exists; use the member command to add more")
		}
		if err := tx.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id`, email, passwordHash).Scan(&userID); err != nil {
			return err
		}
		return createOrganization(ctx, tx, &o, userID, organizations.AuditEntry{
			OrganizationID: o.ID, ActorType: "cli", Action: "organization.bootstrapped", ResourceType: "organization", ResourceID: o.ID,
		})
	})
	return userID, err
}

// AddMember adds an account to an organization, creating it when needed. The
// password of an existing account is never changed here.
func (s *Store) AddMember(ctx context.Context, orgID uuid.UUID, email, passwordHash string, role auth.Role) (created bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var userID uuid.UUID
		if err := tx.QueryRow(ctx, `
			WITH new AS (INSERT INTO users (email, password_hash) VALUES ($1, $2) ON CONFLICT (email) DO NOTHING RETURNING id)
			SELECT id, true FROM new UNION ALL SELECT id, false FROM users WHERE email = $1 LIMIT 1`, email, passwordHash).Scan(&userID, &created); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (organization_id, user_id, role) VALUES ($1, $2, $3)`, orgID, userID, role); err != nil {
			return err
		}
		return insertAudit(ctx, tx, organizations.AuditEntry{
			OrganizationID: orgID, ActorType: "cli", Action: "member.added", ResourceType: "user", ResourceID: userID, Metadata: map[string]any{"role": role},
		})
	})
	return created, err
}

// ResetPassword replaces a password and ends every session of the account.
func (s *Store) ResetPassword(ctx context.Context, email, passwordHash string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var userID uuid.UUID
		if err := tx.QueryRow(ctx, `UPDATE users SET password_hash = $2, updated_at = now() WHERE email = $1 RETURNING id`, email, passwordHash).Scan(&userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO audit_logs (organization_id, actor_type, action, resource_type, resource_id)
			SELECT organization_id, 'cli', 'user.password_reset', 'user', user_id FROM memberships WHERE user_id = $1`, userID)
		return err
	})
}
