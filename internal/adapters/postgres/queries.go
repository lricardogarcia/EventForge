package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/events"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
)

func cursorArgs(c *queries.Cursor) (*time.Time, *uuid.UUID) {
	if c == nil {
		return nil, nil
	}
	return &c.At, &c.ID
}

const eventColumns = `e.id, e.organization_id, e.project_id, e.type, e.payload, e.external_id, e.occurred_at, e.received_at,
	(SELECT count(*) FROM deliveries d WHERE d.event_id = e.id)`

func scanEvent(r pgx.CollectableRow) (e events.Event, err error) {
	return e, r.Scan(&e.ID, &e.OrganizationID, &e.ProjectID, &e.Type, &e.Payload, &e.ExternalID, &e.OccurredAt, &e.ReceivedAt, &e.DeliveryCount)
}

// Events lists events, newest first.
func (s *Store) Events(ctx context.Context, projectID uuid.UUID, f queries.EventFilter, p queries.Page) ([]events.Event, error) {
	at, id := cursorArgs(p.After)
	return many(ctx, s.pool, scanEvent, `
		SELECT `+eventColumns+` FROM events e
		WHERE e.project_id = $1
		  AND ($2::text IS NULL OR e.type = $2)
		  AND ($3::timestamptz IS NULL OR e.received_at >= $3)
		  AND ($4::timestamptz IS NULL OR e.received_at < $4)
		  AND ($5::timestamptz IS NULL OR (e.received_at, e.id) < ($5, $6::uuid))
		ORDER BY e.received_at DESC, e.id DESC LIMIT $7`,
		projectID, nullString(f.Type), f.From, f.To, at, id, p.Limit)
}

// Event loads one event.
func (s *Store) Event(ctx context.Context, projectID, eventID uuid.UUID) (events.Event, error) {
	return one(ctx, s.pool, scanEvent, `SELECT `+eventColumns+` FROM events e WHERE e.project_id = $1 AND e.id = $2`, projectID, eventID)
}

const deliverySelect = `
	SELECT d.id, d.organization_id, d.project_id, d.event_id, ev.type, d.endpoint_id, ep.name, ep.url, d.status,
	       d.dispatch_version, d.attempt_count, d.max_attempts, d.next_attempt_at, d.last_error_class, d.last_http_status,
	       d.replay_of_delivery_id, d.created_at, d.completed_at
	FROM deliveries d JOIN events ev ON ev.id = d.event_id JOIN webhook_endpoints ep ON ep.id = d.endpoint_id`

func scanDelivery(r pgx.CollectableRow) (d deliveries.Delivery, err error) {
	return d, r.Scan(&d.ID, &d.OrganizationID, &d.ProjectID, &d.EventID, &d.EventType, &d.EndpointID, &d.EndpointName, &d.EndpointURL, &d.Status,
		&d.DispatchVersion, &d.AttemptCount, &d.MaxAttempts, &d.NextAttemptAt, &d.LastErrorClass, &d.LastHTTPStatus,
		&d.ReplayOfDeliveryID, &d.CreatedAt, &d.CompletedAt)
}

// Deliveries lists deliveries, newest first.
func (s *Store) Deliveries(ctx context.Context, projectID uuid.UUID, f queries.DeliveryFilter, p queries.Page) ([]deliveries.Delivery, error) {
	at, id := cursorArgs(p.After)
	return many(ctx, s.pool, scanDelivery, deliverySelect+`
		WHERE d.project_id = $1
		  AND ($2::text IS NULL OR d.status = $2)
		  AND ($3::uuid IS NULL OR d.event_id = $3)
		  AND ($4::uuid IS NULL OR d.endpoint_id = $4)
		  AND ($5::timestamptz IS NULL OR (d.created_at, d.id) < ($5, $6::uuid))
		ORDER BY d.created_at DESC, d.id DESC LIMIT $7`,
		projectID, nullString(string(f.Status)), f.EventID, f.EndpointID, at, id, p.Limit)
}

// Delivery loads one delivery, its replays and its attempt history from one
// consistent snapshot.
func (s *Store) Delivery(ctx context.Context, projectID, deliveryID uuid.UUID) (d deliveries.Delivery, attempts []deliveries.Attempt, err error) {
	err = mapErr(pgx.BeginTxFunc(ctx, s.pool, snapshotRead, func(tx pgx.Tx) error {
		if d, err = one(ctx, tx, scanDelivery, deliverySelect+` WHERE d.project_id = $1 AND d.id = $2`, projectID, deliveryID); err != nil {
			return err
		}
		if d.ReplayIDs, err = many(ctx, tx, pgx.RowTo[uuid.UUID], `SELECT id FROM deliveries WHERE replay_of_delivery_id = $1 ORDER BY created_at, id`, deliveryID); err != nil {
			return err
		}
		attempts, err = many(ctx, tx, func(r pgx.CollectableRow) (a deliveries.Attempt, err error) {
			return a, r.Scan(&a.Number, &a.Status, &a.StartedAt, &a.FinishedAt, &a.DurationMS, &a.HTTPStatus, &a.ErrorClass, &a.ErrorMessage,
				&a.TargetURL, &a.ResponseContentType, &a.ResponseBytes, &a.RetryAfterMS)
		}, `SELECT attempt_number, status, started_at, finished_at, duration_ms, http_status, error_class, error_message,
		           target_url, response_content_type, response_bytes, retry_after_ms
			FROM delivery_attempts WHERE delivery_id = $1 ORDER BY attempt_number`, deliveryID)
		return err
	}))
	return d, attempts, err
}

var snapshotRead = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// ProjectMetrics aggregates persisted rows; nothing is sampled or cached.
func (s *Store) ProjectMetrics(ctx context.Context, projectID uuid.UUID, window time.Duration) (queries.Metrics, error) {
	m := queries.Metrics{ByStatus: make(map[deliveries.Status]int64, len(deliveries.Statuses))}
	for _, st := range deliveries.Statuses {
		m.ByStatus[st] = 0
	}
	err := pgx.BeginTxFunc(ctx, s.pool, snapshotRead, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT now(), now() - make_interval(secs => $2),
			       (SELECT count(*) FROM events WHERE project_id = $1 AND received_at > now() - make_interval(secs => $2)),
			       count(*) FILTER (WHERE status = 'queued'),
			       count(*) FILTER (WHERE status = 'processing'),
			       count(*) FILTER (WHERE status = 'retry_scheduled')
			FROM deliveries WHERE project_id = $1 AND status IN ('queued', 'processing', 'retry_scheduled')`, projectID, window.Seconds()).
			Scan(&m.GeneratedAt, &m.Since, &m.EventsAccepted, &m.Queued, &m.Processing, &m.RetryScheduled); err != nil {
			return err
		}
		type statusCount struct {
			Status deliveries.Status
			Count  int64
		}
		counts, err := many(ctx, tx, pgx.RowToStructByPos[statusCount], `
			SELECT status, count(*) FROM deliveries WHERE project_id = $1 AND created_at > $2 GROUP BY status`, projectID, m.Since)
		if err != nil {
			return err
		}
		for _, c := range counts {
			m.ByStatus[c.Status] = c.Count
		}
		if err := tx.QueryRow(ctx, `
			SELECT count(*), avg(duration_ms)::float8,
			       percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms), percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms)
			FROM delivery_attempts WHERE project_id = $1 AND started_at > $2 AND http_status IS NOT NULL`, projectID, m.Since).
			Scan(&m.Attempt.Count, &m.Attempt.Avg, &m.Attempt.P50, &m.Attempt.P95); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			WITH l AS (
				SELECT extract(epoch FROM d.completed_at - e.received_at)::float8 * 1000 AS ms
				FROM deliveries d JOIN events e ON e.id = d.event_id
				WHERE d.project_id = $1 AND d.created_at > $2 AND d.status = 'succeeded' AND d.replay_of_delivery_id IS NULL)
			SELECT count(*), avg(ms), percentile_cont(0.5) WITHIN GROUP (ORDER BY ms), percentile_cont(0.95) WITHIN GROUP (ORDER BY ms) FROM l`, projectID, m.Since).
			Scan(&m.EndToEnd.Count, &m.EndToEnd.Avg, &m.EndToEnd.P50, &m.EndToEnd.P95); err != nil {
			return err
		}
		m.Hourly, err = many(ctx, tx, pgx.RowToStructByPos[queries.HourBucket], `
			WITH hours AS (SELECT generate_series(date_trunc('hour', $2::timestamptz) + interval '1 hour', date_trunc('hour', now()), interval '1 hour') AS h),
			ev AS (SELECT date_trunc('hour', received_at) AS h, count(*) AS n FROM events WHERE project_id = $1 AND received_at > $2 GROUP BY 1),
			de AS (SELECT date_trunc('hour', completed_at) AS h,
			              count(*) FILTER (WHERE status = 'succeeded') AS ok, count(*) FILTER (WHERE status <> 'succeeded') AS bad
			       FROM deliveries WHERE project_id = $1 AND completed_at > $2 GROUP BY 1)
			SELECT hours.h, coalesce(ev.n, 0), coalesce(de.ok, 0), coalesce(de.bad, 0)
			FROM hours LEFT JOIN ev USING (h) LEFT JOIN de USING (h) ORDER BY 1`, projectID, m.Since)
		return err
	})
	return m, mapErr(err)
}

// AuditLogs lists an organization's audit trail, newest first.
func (s *Store) AuditLogs(ctx context.Context, orgID uuid.UUID, p queries.Page) ([]organizations.AuditEntry, error) {
	at, id := cursorArgs(p.After)
	return many(ctx, s.pool, func(r pgx.CollectableRow) (e organizations.AuditEntry, err error) {
		var actor, resource *uuid.UUID
		if err := r.Scan(&e.ID, &e.OrganizationID, &e.ActorType, &actor, &e.ActorLabel, &e.Action, &e.ResourceType, &resource, &e.RawMetadata, &e.RequestID, &e.OccurredAt); err != nil {
			return e, err
		}
		if actor != nil {
			e.ActorID = *actor
		}
		if resource != nil {
			e.ResourceID = *resource
		}
		return e, nil
	}, `SELECT id, organization_id, actor_type, actor_id, actor_label, action, resource_type, resource_id, metadata, request_id, occurred_at
		FROM audit_logs WHERE organization_id = $1 AND ($2::timestamptz IS NULL OR (occurred_at, id) < ($2, $3::uuid))
		ORDER BY occurred_at DESC, id DESC LIMIT $4`, orgID, at, id, p.Limit)
}
