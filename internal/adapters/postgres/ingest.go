package postgres

import (
	"bytes"
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lricardogarcia/EventForge/internal/application/commands"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/platform/ids"
)

// notificationJSON builds the broker payload from a deliveries row aliased d.
const notificationJSON = `jsonb_build_object('delivery_id', d.id, 'dispatch_version', d.dispatch_version, 'organization_id', d.organization_id, 'endpoint_id', d.endpoint_id)`

// Ingest writes the idempotency record, the event, one delivery per active
// endpoint and one outbox intent per delivery in a single transaction.
//
// Concurrent requests with the same key serialise on the idempotency primary
// key: the loser blocks until the winner commits or rolls back, and then either
// reads the winner's event or takes its place.
func (s *Store) Ingest(ctx context.Context, in commands.IngestInput) (commands.IngestResult, error) {
	var res commands.IngestResult
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var won uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO idempotency_records AS r (organization_id, project_id, key, request_hash, event_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + make_interval(secs => $6))
			ON CONFLICT (project_id, key) DO UPDATE
				SET request_hash = excluded.request_hash, event_id = excluded.event_id,
				    created_at = excluded.created_at, expires_at = excluded.expires_at
				WHERE r.expires_at <= now()
			RETURNING event_id`,
			in.OrganizationID, in.ProjectID, in.Draft.IdempotencyKey, in.Draft.RequestHash, in.EventID, in.IdempotencyTTL.Seconds()).Scan(&won)
		if errors.Is(err, pgx.ErrNoRows) {
			return s.existingEvent(ctx, tx, in, &res)
		}
		if err != nil {
			return err
		}
		res.EventID = in.EventID
		if err := tx.QueryRow(ctx, `
			INSERT INTO events (id, organization_id, project_id, type, payload, external_id, occurred_at)
			VALUES ($1, $2, $3, $4, $5, $6, coalesce($7, now())) RETURNING received_at`,
			in.EventID, in.OrganizationID, in.ProjectID, in.Draft.Type, in.Draft.Payload, in.Draft.ExternalID, in.Draft.OccurredAt).Scan(&res.ReceivedAt); err != nil {
			if isDataException(err) { // for example a number outside numeric's range
				return domain.Invalid("payload", "contains a value that cannot be stored")
			}
			return err
		}
		return tx.QueryRow(ctx, `
			WITH d AS (
				INSERT INTO deliveries (organization_id, project_id, event_id, endpoint_id, max_attempts, traceparent)
				SELECT e.organization_id, e.project_id, $1, e.id, coalesce(e.max_attempts, $3), $4
				FROM webhook_endpoints e WHERE e.project_id = $2 AND e.status = 'active'
				RETURNING id, organization_id, endpoint_id, dispatch_version, traceparent
			), o AS (
				INSERT INTO outbox_messages (organization_id, aggregate_id, subject, payload, traceparent)
				SELECT d.organization_id, d.id, $5, `+notificationJSON+`, d.traceparent FROM d
			)
			SELECT count(*) FROM d`,
			in.EventID, in.ProjectID, in.MaxAttempts, in.Traceparent, s.subject).Scan(&res.DeliveryCount)
	})
	if err != nil {
		return commands.IngestResult{}, err
	}
	return res, nil
}

func (s *Store) existingEvent(ctx context.Context, tx pgx.Tx, in commands.IngestInput, res *commands.IngestResult) error {
	var hash []byte
	if err := tx.QueryRow(ctx, `
		SELECT r.request_hash, r.event_id, e.received_at,
		       (SELECT count(*) FROM deliveries d WHERE d.event_id = e.id AND d.replay_of_delivery_id IS NULL)
		FROM idempotency_records r JOIN events e ON e.id = r.event_id
		WHERE r.project_id = $1 AND r.key = $2`, in.ProjectID, in.Draft.IdempotencyKey).
		Scan(&hash, &res.EventID, &res.ReceivedAt, &res.DeliveryCount); err != nil {
		return err
	}
	if !bytes.Equal(hash, in.Draft.RequestHash) {
		return domain.Conflict("idempotency_conflict", "this Idempotency-Key was already used with a different request")
	}
	res.Duplicate = true
	return nil
}

// Replay creates a new delivery linked to a failed one. The original row is
// only read. Repeating the same key returns the replay created the first time.
func (s *Store) Replay(ctx context.Context, in commands.ReplayInput, audit organizations.AuditEntry) (uuid.UUID, bool, error) {
	id, created := ids.New(), false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var (
			status         deliveries.Status
			endpointStatus string
		)
		if err := tx.QueryRow(ctx, `
			SELECT d.status, e.status FROM deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id
			WHERE d.id = $1 AND d.project_id = $2 AND d.organization_id = $3`, in.DeliveryID, in.ProjectID, in.OrganizationID).
			Scan(&status, &endpointStatus); err != nil {
			return err
		}
		existing := func() error {
			return tx.QueryRow(ctx, `SELECT id FROM deliveries WHERE replay_of_delivery_id = $1 AND replay_key = $2`, in.DeliveryID, in.Key).Scan(&id)
		}
		if err := existing(); !errors.Is(err, pgx.ErrNoRows) {
			return err // found, or a real failure
		}
		if err := commands.CheckReplayable(status, endpointStatus); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `
			WITH d AS (
				INSERT INTO deliveries (id, organization_id, project_id, event_id, endpoint_id, max_attempts, replay_of_delivery_id, replay_key, traceparent)
				SELECT $1, o.organization_id, o.project_id, o.event_id, o.endpoint_id, coalesce(e.max_attempts, $4), o.id, $3, $5
				FROM deliveries o JOIN webhook_endpoints e ON e.id = o.endpoint_id WHERE o.id = $2
				ON CONFLICT (replay_of_delivery_id, replay_key) DO NOTHING
				RETURNING id, organization_id, endpoint_id, dispatch_version, traceparent
			), o AS (
				INSERT INTO outbox_messages (organization_id, aggregate_id, subject, payload, traceparent)
				SELECT d.organization_id, d.id, $6, `+notificationJSON+`, d.traceparent FROM d
			)
			SELECT count(*) FROM d`, id, in.DeliveryID, in.Key, in.MaxAttempts, in.Traceparent, s.subject).Scan(&n); err != nil {
			return err
		}
		if n == 0 { // a concurrent request with the same key won
			return existing()
		}
		created = true
		audit.Metadata["replay_delivery_id"] = id
		return insertAudit(ctx, tx, audit)
	})
	return id, created, err
}
