package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
)

// ErrLeaseLost means another process took over the row. The caller's outcome
// must be discarded: newer state is already recorded.
var ErrLeaseLost = errors.New("lease lost")

// OutboxMessage is a claimed dispatch intent.
type OutboxMessage struct {
	ID          uuid.UUID
	Payload     json.RawMessage
	Traceparent string
}

// ClaimOutbox leases a batch of unpublished messages, including those whose
// previous publisher died.
func (s *Store) ClaimOutbox(ctx context.Context, token uuid.UUID, lease time.Duration, limit int) ([]OutboxMessage, error) {
	return many(ctx, s.pool, func(r pgx.CollectableRow) (m OutboxMessage, err error) {
		return m, r.Scan(&m.ID, &m.Payload, &m.Traceparent)
	}, `
		UPDATE outbox_messages o
		SET state = 'publishing', lease_token = $1, lease_until = now() + make_interval(secs => $2), publish_attempts = publish_attempts + 1
		FROM (
			SELECT id FROM outbox_messages
			WHERE state <> 'published' AND (state = 'pending' OR lease_until < now())
			ORDER BY created_at, id LIMIT $3 FOR UPDATE SKIP LOCKED
		) c
		WHERE o.id = c.id
		RETURNING o.id, o.payload, o.traceparent`, token, lease.Seconds(), limit)
}

// MarkPublished records broker confirmations for rows still leased by token and
// returns the commit-to-confirmation lag of each.
func (s *Store) MarkPublished(ctx context.Context, token uuid.UUID, ids []uuid.UUID, sequences []int64) ([]time.Duration, error) {
	return many(ctx, s.pool, func(r pgx.CollectableRow) (time.Duration, error) {
		var f float64
		err := r.Scan(&f)
		return seconds(f), err
	}, `
		UPDATE outbox_messages o
		SET state = 'published', published_at = now(), stream_sequence = p.seq, lease_token = NULL, lease_until = NULL
		FROM unnest($2::uuid[], $3::bigint[]) AS p(id, seq)
		WHERE o.id = p.id AND o.lease_token = $1 AND o.state = 'publishing'
		RETURNING extract(epoch FROM now() - o.created_at)::float8`, token, ids, sequences)
}

// ReleaseOutbox returns unconfirmed rows to the queue. Publishing them again is
// safe: duplicates are resolved by the delivery claim.
func (s *Store) ReleaseOutbox(ctx context.Context, token uuid.UUID, ids []uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE outbox_messages SET state = 'pending', lease_token = NULL, lease_until = NULL
		WHERE id = ANY($2) AND lease_token = $1 AND state = 'publishing'`, token, ids)
	return mapErr(err)
}

// ClaimDelivery gives the caller the exclusive right to perform one attempt and
// records that attempt before any HTTP traffic. ok is false when the
// notification is stale, duplicated or already being processed.
func (s *Store) ClaimDelivery(ctx context.Context, n deliveries.Notification, lease time.Duration, workerID string) (c deliveries.Claim, ok bool, err error) {
	c = deliveries.Claim{DeliveryID: n.DeliveryID, LeaseToken: uuid.New()}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		ok = false
		var (
			status      deliveries.Status
			attempts    int
			age, waited float64
			prevCipher  []byte
			prevVersion *int
		)
		err := tx.QueryRow(ctx, `
			SELECT d.status, d.dispatch_version, d.attempt_count, d.max_attempts, d.organization_id, d.project_id,
			       extract(epoch FROM now() - d.created_at)::float8, extract(epoch FROM now() - d.queued_at)::float8,
			       ev.id, ev.type, ev.payload, ev.occurred_at, ev.received_at,
			       ep.id, ep.url, ep.status = 'active', ep.signing_secret_ciphertext, ep.secret_key_version,
			       CASE WHEN ep.previous_secret_expires_at > now() THEN ep.previous_secret_ciphertext END,
			       CASE WHEN ep.previous_secret_expires_at > now() THEN ep.previous_secret_key_version END
			FROM deliveries d
			JOIN events ev ON ev.id = d.event_id
			JOIN webhook_endpoints ep ON ep.id = d.endpoint_id
			WHERE d.id = $1
			FOR UPDATE OF d`, n.DeliveryID).Scan(
			&status, &c.DispatchVersion, &attempts, &c.MaxAttempts, &c.OrganizationID, &c.ProjectID, &age, &waited,
			&c.EventID, &c.EventType, &c.Payload, &c.OccurredAt, &c.ReceivedAt,
			&c.EndpointID, &c.EndpointURL, &c.EndpointActive, &c.Secret.Ciphertext, &c.Secret.KeyVersion, &prevCipher, &prevVersion)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // nothing to deliver
		}
		if err != nil {
			return err
		}
		if c.DispatchVersion != n.DispatchVersion || deliveries.Transition(status, deliveries.StatusProcessing) != nil {
			return nil //nolint:nilerr // a stale notification is an answer, not a failure
		}
		if prevVersion != nil {
			c.PreviousSecret = &deliveries.SealedSecret{Ciphertext: prevCipher, KeyVersion: *prevVersion}
		}
		c.AttemptNumber, c.Age, c.QueueWait = attempts+1, seconds(age), seconds(waited)

		batch := &pgx.Batch{}
		batch.Queue(`
			UPDATE deliveries SET status = 'processing', attempt_count = $2, lease_token = $3,
			       lease_until = now() + make_interval(secs => $4), updated_at = now()
			WHERE id = $1`, c.DeliveryID, c.AttemptNumber, c.LeaseToken, lease.Seconds())
		batch.Queue(`
			INSERT INTO delivery_attempts (organization_id, project_id, delivery_id, attempt_number, dispatch_version, lease_token, worker_id, target_url)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			c.OrganizationID, c.ProjectID, c.DeliveryID, c.AttemptNumber, c.DispatchVersion, c.LeaseToken, workerID, c.EndpointURL)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return c, ok && err == nil, err
}

// FinishAttempt records an outcome if, and only if, the claim's lease token is
// still current. It returns ErrLeaseLost otherwise.
func (s *Store) FinishAttempt(ctx context.Context, c deliveries.Claim, r deliveries.Result, d deliveries.Decision) error {
	if err := deliveries.Transition(deliveries.StatusProcessing, d.Status); err != nil {
		return err
	}
	attemptStatus := "failed"
	if r.Succeeded() {
		attemptStatus = "succeeded"
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE deliveries SET status = $3, lease_token = NULL, lease_until = NULL, updated_at = now(),
			       last_error_class = $4, last_http_status = $5,
			       next_attempt_at = CASE WHEN $3 = 'retry_scheduled' THEN now() + make_interval(secs => $6) END,
			       completed_at = CASE WHEN $3 <> 'retry_scheduled' THEN now() END
			WHERE id = $1 AND lease_token = $2 AND status = 'processing'`,
			c.DeliveryID, c.LeaseToken, d.Status, nullString(string(r.ErrorClass)), nullInt(r.HTTPStatus), d.Delay.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}
		tag, err = tx.Exec(ctx, `
			UPDATE delivery_attempts SET status = $4, finished_at = now(), duration_ms = $5, http_status = $6, error_class = $7,
			       error_message = $8, response_content_type = $9, response_bytes = $10, retry_after_ms = $11
			WHERE delivery_id = $1 AND attempt_number = $2 AND lease_token = $3 AND status = 'started'`,
			c.DeliveryID, c.AttemptNumber, c.LeaseToken, attemptStatus, r.Duration.Milliseconds(), nullInt(r.HTTPStatus), nullString(string(r.ErrorClass)),
			nullString(r.ErrorMessage), nullString(r.ResponseContentType), nullInt64(r.ResponseBytes, r.HTTPStatus != 0), nullInt64(r.RetryAfter.Milliseconds(), r.RetryAfter > 0))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// DispatchDueRetries moves due retries back to the queue. The state change, the
// version bump and the new outbox intent are one atomic statement.
func (s *Store) DispatchDueRetries(ctx context.Context, limit int) (n int, err error) {
	err = s.pool.QueryRow(ctx, `
		WITH due AS (
			SELECT id FROM deliveries WHERE status = 'retry_scheduled' AND next_attempt_at <= now()
			ORDER BY next_attempt_at LIMIT $1 FOR UPDATE SKIP LOCKED
		), d AS (
			UPDATE deliveries u SET status = 'queued', dispatch_version = u.dispatch_version + 1, next_attempt_at = NULL, queued_at = now(), updated_at = now()
			FROM due WHERE u.id = due.id
			RETURNING u.id, u.organization_id, u.endpoint_id, u.dispatch_version, u.traceparent
		), o AS (
			INSERT INTO outbox_messages (organization_id, aggregate_id, subject, payload, traceparent)
			SELECT d.organization_id, d.id, $2, `+notificationJSON+`, d.traceparent FROM d
		)
		SELECT count(*) FROM d`, limit, s.subject).Scan(&n)
	return n, mapErr(err)
}

// Recovered describes one repaired lease.
type Recovered struct {
	DeliveryID uuid.UUID
	Status     deliveries.Status
}

// RecoverExpiredLeases repairs deliveries whose worker disappeared. The open
// attempt becomes 'unknown', because the receiver may have processed it, and
// decide chooses between another attempt and dead-lettering.
func (s *Store) RecoverExpiredLeases(ctx context.Context, limit int, decide func(attempt, maxAttempts int, age time.Duration) deliveries.Decision) (out []Recovered, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		type row struct {
			id                uuid.UUID
			attempts, maximum int
			age               float64
		}
		rows, err := many(ctx, tx, func(r pgx.CollectableRow) (v row, err error) {
			return v, r.Scan(&v.id, &v.attempts, &v.maximum, &v.age)
		}, `SELECT id, attempt_count, max_attempts, extract(epoch FROM now() - created_at)::float8
			FROM deliveries WHERE status = 'processing' AND lease_until < now()
			ORDER BY lease_until LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
		if err != nil {
			return err
		}
		out = out[:0]
		batch := &pgx.Batch{}
		for _, r := range rows {
			d := decide(r.attempts, r.maximum, seconds(r.age))
			if err := deliveries.Transition(deliveries.StatusProcessing, d.Status); err != nil {
				return err
			}
			batch.Queue(`
				UPDATE deliveries SET status = $2, lease_token = NULL, lease_until = NULL, updated_at = now(),
				       last_error_class = $3, last_http_status = NULL,
				       next_attempt_at = CASE WHEN $2 = 'retry_scheduled' THEN now() + make_interval(secs => $4) END,
				       completed_at = CASE WHEN $2 <> 'retry_scheduled' THEN now() END
				WHERE id = $1`, r.id, d.Status, string(deliveries.ErrorLeaseExpired), d.Delay.Seconds())
			batch.Queue(`
				UPDATE delivery_attempts SET status = 'unknown', finished_at = now(), error_class = $2,
				       error_message = 'the worker stopped before recording an outcome; the receiver may have processed this request'
				WHERE delivery_id = $1 AND status = 'started'`, r.id, string(deliveries.ErrorLeaseExpired))
			out = append(out, Recovered{r.id, d.Status})
		}
		if batch.Len() == 0 {
			return nil
		}
		return tx.SendBatch(ctx, batch).Close()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RedispatchStale re-sends notifications for deliveries that have been queued
// for a long time although the broker confirmed their message, which happens
// when the stream is lost or restored from an old backup. The dispatch version
// is kept: whichever copy arrives first wins and the others are stale.
func (s *Store) RedispatchStale(ctx context.Context, staleAfter time.Duration, limit int) (n int, err error) {
	err = s.pool.QueryRow(ctx, `
		WITH d AS (
			SELECT q.id, q.organization_id, q.endpoint_id, q.dispatch_version, q.traceparent FROM deliveries q
			WHERE q.status = 'queued' AND q.queued_at < now() - make_interval(secs => $1)
			  AND NOT EXISTS (
				SELECT 1 FROM outbox_messages m WHERE m.aggregate_id = q.id
				AND (m.state <> 'published' OR m.published_at > now() - make_interval(secs => $1)))
			ORDER BY q.queued_at LIMIT $2 FOR UPDATE OF q SKIP LOCKED
		), o AS (
			INSERT INTO outbox_messages (organization_id, aggregate_id, subject, payload, traceparent)
			SELECT d.organization_id, d.id, $3, `+notificationJSON+`, d.traceparent FROM d
		)
		SELECT count(*) FROM d`, staleAfter.Seconds(), limit, s.subject).Scan(&n)
	return n, mapErr(err)
}

// Retention configures Cleanup.
type Retention struct {
	Outbox, Sessions, Throttles time.Duration
}

// Cleanup deletes rows with no remaining purpose. Events, deliveries, attempts
// and audit logs are never touched.
func (s *Store) Cleanup(ctx context.Context, r Retention) (int64, error) {
	var total int64
	for _, q := range []struct {
		sql string
		age time.Duration
	}{
		{`DELETE FROM outbox_messages WHERE id IN (SELECT id FROM outbox_messages WHERE state = 'published' AND published_at < now() - make_interval(secs => $1) LIMIT 10000)`, r.Outbox},
		{`DELETE FROM idempotency_records WHERE (project_id, key) IN (SELECT project_id, key FROM idempotency_records WHERE expires_at < now() - make_interval(secs => $1) LIMIT 10000)`, 0},
		{`DELETE FROM sessions WHERE expires_at < now() - make_interval(secs => $1)`, r.Sessions},
		{`DELETE FROM login_throttles WHERE window_started_at < now() - make_interval(secs => $1)`, r.Throttles},
	} {
		tag, err := s.pool.Exec(ctx, q.sql, q.age.Seconds())
		if err != nil {
			return total, mapErr(err)
		}
		total += tag.RowsAffected()
	}
	return total, nil
}

// PipelineStats is a snapshot of the whole pipeline.
type PipelineStats struct {
	ByStatus     map[deliveries.Status]int64 // non-terminal states only
	Outbox       int64
	OutboxOldest time.Duration
}

// PipelineStats reads backlog gauges from partial indexes.
func (s *Store) PipelineStats(ctx context.Context) (PipelineStats, error) {
	var (
		queued, processing, retry, dead int64
		oldest                          float64
		st                              PipelineStats
	)
	err := s.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM deliveries WHERE status = 'queued'),
		       (SELECT count(*) FROM deliveries WHERE status = 'processing'),
		       (SELECT count(*) FROM deliveries WHERE status = 'retry_scheduled'),
		       (SELECT count(*) FROM deliveries WHERE status = 'dead_lettered'),
		       count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8
		FROM outbox_messages WHERE state <> 'published'`).Scan(&queued, &processing, &retry, &dead, &st.Outbox, &oldest)
	st.OutboxOldest = seconds(oldest)
	st.ByStatus = map[deliveries.Status]int64{
		deliveries.StatusQueued: queued, deliveries.StatusProcessing: processing, deliveries.StatusRetryScheduled: retry,
		deliveries.StatusDeadLettered: dead,
	}
	return st, mapErr(err)
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullInt(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

func nullInt64(n int64, present bool) *int64 {
	if !present {
		return nil
	}
	return &n
}
