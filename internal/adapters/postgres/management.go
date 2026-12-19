package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/domain/projects"
	"github.com/lricardogarcia/EventForge/internal/domain/webhooks"
)

const (
	projectColumns  = `id, organization_id, name, slug, status, created_at, updated_at`
	apiKeyColumns   = `id, organization_id, project_id, name, prefix, scopes, created_at, expires_at, revoked_at, last_used_at`
	endpointColumns = `id, organization_id, project_id, name, url, status, max_attempts, secret_version,
		CASE WHEN previous_secret_expires_at > now() THEN previous_secret_expires_at END, created_at, updated_at`
)

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func scanProject(r pgx.CollectableRow) (p projects.Project, err error) {
	return p, r.Scan(&p.ID, &p.OrganizationID, &p.Name, &p.Slug, &p.Status, &p.CreatedAt, &p.UpdatedAt)
}

func scanAPIKey(r pgx.CollectableRow) (k auth.APIKey, err error) {
	return k, r.Scan(&k.ID, &k.OrganizationID, &k.ProjectID, &k.Name, &k.Prefix, &k.Scopes, &k.CreatedAt, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt)
}

func scanEndpoint(r pgx.CollectableRow) (e webhooks.Endpoint, err error) {
	return e, r.Scan(&e.ID, &e.OrganizationID, &e.ProjectID, &e.Name, &e.URL, &e.Status, &e.MaxAttempts, &e.SecretVersion, &e.PreviousSecretExpiresAt, &e.CreatedAt, &e.UpdatedAt)
}

func (s *Store) oneProject(ctx context.Context, q querier, sql string, args ...any) (projects.Project, error) {
	return one(ctx, q, scanProject, sql, args...)
}

func one[T any](ctx context.Context, q querier, scan pgx.RowToFunc[T], sql string, args ...any) (T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, mapErr(err)
	}
	v, err := pgx.CollectExactlyOneRow(rows, scan)
	return v, mapErr(err)
}

func many[T any](ctx context.Context, q querier, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	v, err := pgx.CollectRows(rows, scan)
	return v, mapErr(err)
}

// mutate runs a single-row statement and records its audit entry atomically.
func mutate[T any](ctx context.Context, s *Store, scan pgx.RowToFunc[T], audit organizations.AuditEntry, sql string, args ...any) (out T, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if out, err = one(ctx, tx, scan, sql, args...); err != nil {
			return err
		}
		return insertAudit(ctx, tx, audit)
	})
	return out, err
}

// Projects lists an organization's projects.
func (s *Store) Projects(ctx context.Context, orgID uuid.UUID) ([]projects.Project, error) {
	return many(ctx, s.pool, scanProject, `SELECT `+projectColumns+` FROM projects WHERE organization_id = $1 ORDER BY created_at, id`, orgID)
}

// CreateProject inserts a project.
func (s *Store) CreateProject(ctx context.Context, p projects.Project, audit organizations.AuditEntry) (projects.Project, error) {
	return mutate(ctx, s, scanProject, audit, `
		INSERT INTO projects (id, organization_id, name, slug, status) VALUES ($1, $2, $3, $4, $5)
		RETURNING `+projectColumns, p.ID, p.OrganizationID, p.Name, p.Slug, p.Status)
}

// UpdateProject stores the mutable fields.
func (s *Store) UpdateProject(ctx context.Context, p projects.Project, audit organizations.AuditEntry) (projects.Project, error) {
	return mutate(ctx, s, scanProject, audit, `
		UPDATE projects SET name = $3, status = $4, updated_at = now() WHERE id = $1 AND organization_id = $2
		RETURNING `+projectColumns, p.ID, p.OrganizationID, p.Name, p.Status)
}

// Endpoints lists a project's endpoints, newest first.
func (s *Store) Endpoints(ctx context.Context, projectID uuid.UUID) ([]webhooks.Endpoint, error) {
	return many(ctx, s.pool, scanEndpoint, `
		SELECT `+endpointColumns+` FROM webhook_endpoints
		WHERE project_id = $1 AND status <> 'deleted' ORDER BY created_at DESC, id DESC`, projectID)
}

// Endpoint loads one endpoint.
func (s *Store) Endpoint(ctx context.Context, projectID, endpointID uuid.UUID) (webhooks.Endpoint, error) {
	return one(ctx, s.pool, scanEndpoint, `
		SELECT `+endpointColumns+` FROM webhook_endpoints
		WHERE project_id = $1 AND id = $2 AND status <> 'deleted'`, projectID, endpointID)
}

// CreateEndpoint inserts an endpoint with its encrypted secret.
func (s *Store) CreateEndpoint(ctx context.Context, e webhooks.Endpoint, secret deliveries.SealedSecret, audit organizations.AuditEntry) (webhooks.Endpoint, error) {
	return mutate(ctx, s, scanEndpoint, audit, `
		INSERT INTO webhook_endpoints (id, organization_id, project_id, name, url, status, max_attempts, signing_secret_ciphertext, secret_key_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+endpointColumns,
		e.ID, e.OrganizationID, e.ProjectID, e.Name, e.URL, e.Status, e.MaxAttempts, secret.Ciphertext, secret.KeyVersion)
}

// UpdateEndpoint stores the mutable fields.
func (s *Store) UpdateEndpoint(ctx context.Context, e webhooks.Endpoint, audit organizations.AuditEntry) (webhooks.Endpoint, error) {
	return mutate(ctx, s, scanEndpoint, audit, `
		UPDATE webhook_endpoints SET name = $3, url = $4, status = $5, max_attempts = $6, updated_at = now()
		WHERE id = $1 AND project_id = $2 AND status <> 'deleted' RETURNING `+endpointColumns,
		e.ID, e.ProjectID, e.Name, e.URL, e.Status, e.MaxAttempts)
}

// DeleteEndpoint marks an endpoint deleted.
func (s *Store) DeleteEndpoint(ctx context.Context, projectID, endpointID uuid.UUID, audit organizations.AuditEntry) error {
	_, err := mutate(ctx, s, scanEndpoint, audit, `
		UPDATE webhook_endpoints SET status = 'deleted', updated_at = now()
		WHERE id = $1 AND project_id = $2 AND status <> 'deleted' RETURNING `+endpointColumns, endpointID, projectID)
	return err
}

// RotateEndpointSecret installs a new secret and keeps the old one valid for
// the overlap period.
func (s *Store) RotateEndpointSecret(ctx context.Context, projectID, endpointID uuid.UUID, secret deliveries.SealedSecret, overlap time.Duration, audit organizations.AuditEntry) (webhooks.Endpoint, error) {
	return mutate(ctx, s, scanEndpoint, audit, `
		UPDATE webhook_endpoints SET
			previous_secret_ciphertext = signing_secret_ciphertext,
			previous_secret_key_version = secret_key_version,
			previous_secret_expires_at = now() + make_interval(secs => $5),
			signing_secret_ciphertext = $3, secret_key_version = $4,
			secret_version = secret_version + 1, updated_at = now()
		WHERE id = $1 AND project_id = $2 AND status <> 'deleted' RETURNING `+endpointColumns,
		endpointID, projectID, secret.Ciphertext, secret.KeyVersion, overlap.Seconds())
}

// SealFunc re-encrypts a secret with the active master key.
type SealFunc func(endpointID uuid.UUID, s deliveries.SealedSecret) (deliveries.SealedSecret, error)

// ReencryptSecrets moves every secret sealed with an older master key to the
// active one, so the old key can be retired. It is safe to interrupt.
func (s *Store) ReencryptSecrets(ctx context.Context, active int, reseal SealFunc) (int, error) {
	total := 0
	for {
		var n int
		err := s.tx(ctx, func(tx pgx.Tx) error {
			type row struct {
				id        uuid.UUID
				cur       deliveries.SealedSecret
				prev      []byte
				prevKeyV  *int
				prevAlive bool
			}
			rows, err := many(ctx, tx, func(r pgx.CollectableRow) (v row, err error) {
				return v, r.Scan(&v.id, &v.cur.Ciphertext, &v.cur.KeyVersion, &v.prev, &v.prevKeyV, &v.prevAlive)
			}, `SELECT id, signing_secret_ciphertext, secret_key_version, previous_secret_ciphertext, previous_secret_key_version,
					coalesce(previous_secret_expires_at > now(), false)
				FROM webhook_endpoints WHERE secret_key_version <> $1 OR previous_secret_key_version <> $1
				ORDER BY id LIMIT 100 FOR UPDATE`, active)
			if err != nil {
				return err
			}
			n = len(rows)
			for _, r := range rows {
				cur, err := reseal(r.id, r.cur)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET signing_secret_ciphertext = $2, secret_key_version = $3 WHERE id = $1`, r.id, cur.Ciphertext, cur.KeyVersion); err != nil {
					return err
				}
				if r.prevKeyV == nil {
					continue
				}
				if !r.prevAlive { // expired overlap: drop it instead of re-encrypting
					if _, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET previous_secret_ciphertext = NULL, previous_secret_key_version = NULL, previous_secret_expires_at = NULL WHERE id = $1`, r.id); err != nil {
						return err
					}
					continue
				}
				prev, err := reseal(r.id, deliveries.SealedSecret{Ciphertext: r.prev, KeyVersion: *r.prevKeyV})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE webhook_endpoints SET previous_secret_ciphertext = $2, previous_secret_key_version = $3 WHERE id = $1`, r.id, prev.Ciphertext, prev.KeyVersion); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || n == 0 {
			return total, err
		}
		total += n
	}
}

// APIKeys lists key metadata, newest first.
func (s *Store) APIKeys(ctx context.Context, projectID uuid.UUID) ([]auth.APIKey, error) {
	return many(ctx, s.pool, scanAPIKey, `SELECT `+apiKeyColumns+` FROM api_keys WHERE project_id = $1 ORDER BY created_at DESC, id DESC`, projectID)
}

// CreateAPIKey stores a key under its token hash.
func (s *Store) CreateAPIKey(ctx context.Context, k auth.APIKey, tokenHash []byte, createdBy uuid.UUID, audit organizations.AuditEntry) (auth.APIKey, error) {
	return mutate(ctx, s, scanAPIKey, audit, `
		INSERT INTO api_keys (id, organization_id, project_id, name, prefix, token_hash, scopes, expires_at, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+apiKeyColumns,
		k.ID, k.OrganizationID, k.ProjectID, k.Name, k.Prefix, tokenHash, k.Scopes, k.ExpiresAt, createdBy)
}

// RevokeAPIKey disables a key. The audit entry is written only once.
func (s *Store) RevokeAPIKey(ctx context.Context, projectID, keyID uuid.UUID, audit organizations.AuditEntry) (k auth.APIKey, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if k, err = one(ctx, tx, scanAPIKey, `SELECT `+apiKeyColumns+` FROM api_keys WHERE id = $1 AND project_id = $2 FOR UPDATE`, keyID, projectID); err != nil {
			return err
		}
		if k.RevokedAt != nil {
			return nil
		}
		if k, err = one(ctx, tx, scanAPIKey, `UPDATE api_keys SET revoked_at = now() WHERE id = $1 RETURNING `+apiKeyColumns, keyID); err != nil {
			return err
		}
		return insertAudit(ctx, tx, audit)
	})
	if err != nil {
		return auth.APIKey{}, err
	}
	return k, nil
}
