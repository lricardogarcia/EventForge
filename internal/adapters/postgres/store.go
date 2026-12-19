// Package postgres implements every persistence port with explicit SQL.
//
// Lock order, to rule out deadlocks: idempotency_records, events, deliveries,
// delivery_attempts, outbox_messages. Batch claims use SKIP LOCKED and so never
// wait for each other.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
)

// Store is the PostgreSQL adapter.
type Store struct {
	pool    *pgxpool.Pool
	subject string // broker subject recorded on outbox rows
}

// Open creates a lazily connected pool, so a process can start while the
// database is still unavailable and recover on its own.
func Open(ctx context.Context, url string, maxConns int, subject string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("DATABASE_URL is not a valid PostgreSQL connection string") // err may embed the password
	}
	cfg.MaxConns = int32(maxConns) //nolint:gosec // bounded by configuration
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 15 * time.Second
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	rp := cfg.ConnConfig.RuntimeParams
	rp["timezone"] = "UTC"
	rp["statement_timeout"] = "15000"
	rp["lock_timeout"] = "5000"
	rp["idle_in_transaction_session_timeout"] = "30000"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create connection pool: %w", err)
	}
	return &Store{pool: pool, subject: subject}, nil
}

// Close releases all connections.
func (s *Store) Close() { s.pool.Close() }

// Pool exposes the pool to tests and the CLI.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Ping implements a readiness probe.
func (s *Store) Ping(ctx context.Context) error { return mapErr(s.pool.Ping(ctx)) }

// tx runs fn in a READ COMMITTED transaction. Success is reported only after a
// confirmed COMMIT.
func (s *Store) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return mapErr(pgx.BeginFunc(ctx, s.pool, fn))
}

// uniqueViolations translates constraint names into API conflicts.
var uniqueViolations = map[string]error{
	"projects_organization_slug_unique": domain.Conflict("slug_taken", "another project in this organization already uses this slug"),
	"users_email_unique":                domain.Conflict("email_taken", "an account with this email already exists"),
	"memberships_pkey":                  domain.Conflict("already_member", "the user is already a member of this organization"),
}

// mapErr converts driver errors into domain errors. Anything that prevented a
// confirmed result becomes ErrUnavailable; unexpected SQL errors pass through
// and surface as internal errors.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	var (
		pg         *pgconn.PgError
		validation *domain.ValidationError
	)
	if errors.As(err, &validation) {
		return err
	}
	for _, known := range []error{domain.ErrNotFound, domain.ErrConflict, domain.ErrForbidden, domain.ErrUnavailable, ErrLeaseLost} {
		if errors.Is(err, known) {
			return err
		}
	}
	if !errors.As(err, &pg) { // network failure, pool exhaustion, timeout
		return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
	}
	switch pg.Code[:2] {
	case "08", "53", "57", "55", "40": // connection, resources, shutdown or timeout, lock, rollback
		return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
	case "23":
		if c, ok := uniqueViolations[pg.ConstraintName]; ok {
			return c
		}
	}
	return err
}

func isDataException(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code[:2] == "22"
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func insertAudit(ctx context.Context, db execer, e organizations.AuditEntry) error {
	meta := e.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `
		INSERT INTO audit_logs (organization_id, actor_type, actor_id, actor_label, action, resource_type, resource_id, metadata, request_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		nullUUID(e.OrganizationID), e.ActorType, nullUUID(e.ActorID), e.ActorLabel, e.Action, e.ResourceType, nullUUID(e.ResourceID), raw, e.RequestID)
	return err
}

// AppendAudit writes entries that accompany no other change.
func (s *Store) AppendAudit(ctx context.Context, entries ...organizations.AuditEntry) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for _, e := range entries {
			if err := insertAudit(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
