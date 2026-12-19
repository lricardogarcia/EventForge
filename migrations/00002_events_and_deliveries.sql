-- +goose Up

CREATE TABLE webhook_endpoints (
    id                          uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id             uuid        NOT NULL,
    project_id                  uuid        NOT NULL,
    name                        text        NOT NULL CONSTRAINT webhook_endpoints_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    url                         text        NOT NULL CONSTRAINT webhook_endpoints_url_length CHECK (char_length(url) BETWEEN 1 AND 2048),
    -- 'deleted' is a soft delete: delivery history keeps referring to the row.
    status                      text        NOT NULL DEFAULT 'active' CONSTRAINT webhook_endpoints_status_valid CHECK (status IN ('active', 'disabled', 'deleted')),
    max_attempts                integer     CONSTRAINT webhook_endpoints_max_attempts_range CHECK (max_attempts BETWEEN 1 AND 20),
    -- AES-256-GCM ciphertexts. The *_key_version columns name the master key used.
    signing_secret_ciphertext   bytea       NOT NULL,
    secret_key_version          integer     NOT NULL,
    secret_version              integer     NOT NULL DEFAULT 1 CONSTRAINT webhook_endpoints_secret_version_positive CHECK (secret_version > 0),
    previous_secret_ciphertext  bytea,
    previous_secret_key_version integer,
    previous_secret_expires_at  timestamptz,
    created_at                  timestamptz NOT NULL DEFAULT now(),
    updated_at                  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT webhook_endpoints_project_fk FOREIGN KEY (project_id, organization_id) REFERENCES projects (id, organization_id),
    CONSTRAINT webhook_endpoints_tenant_key UNIQUE (id, project_id, organization_id),
    CONSTRAINT webhook_endpoints_previous_secret_complete CHECK (
        num_nonnulls(previous_secret_ciphertext, previous_secret_key_version, previous_secret_expires_at) IN (0, 3)
    )
);
CREATE INDEX webhook_endpoints_project_idx ON webhook_endpoints (project_id, created_at DESC, id DESC) WHERE status <> 'deleted';

CREATE TABLE events (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id uuid        NOT NULL,
    project_id      uuid        NOT NULL,
    type            text        NOT NULL CONSTRAINT events_type_format CHECK (type ~ '^[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)*$' AND char_length(type) <= 128),
    payload         jsonb       NOT NULL CONSTRAINT events_payload_is_object CHECK (jsonb_typeof(payload) = 'object'),
    external_id     text        CONSTRAINT events_external_id_length CHECK (char_length(external_id) BETWEEN 1 AND 255),
    occurred_at     timestamptz NOT NULL,
    received_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT events_project_fk FOREIGN KEY (project_id, organization_id) REFERENCES projects (id, organization_id),
    CONSTRAINT events_tenant_key UNIQUE (id, project_id, organization_id)
);
CREATE INDEX events_project_received_idx ON events (project_id, received_at DESC, id DESC);
CREATE INDEX events_project_type_idx ON events (project_id, type, received_at DESC, id DESC);

CREATE TABLE idempotency_records (
    organization_id uuid        NOT NULL,
    project_id      uuid        NOT NULL,
    key             text        NOT NULL CONSTRAINT idempotency_records_key_length CHECK (char_length(key) BETWEEN 1 AND 255),
    request_hash    bytea       NOT NULL CONSTRAINT idempotency_records_hash_is_sha256 CHECK (octet_length(request_hash) = 32),
    event_id        uuid        NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,
    PRIMARY KEY (project_id, key),
    -- Deferred: the record is inserted before its event so that concurrent
    -- requests serialise on the primary key before doing any other work.
    CONSTRAINT idempotency_records_event_fk FOREIGN KEY (event_id, project_id, organization_id)
        REFERENCES events (id, project_id, organization_id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX idempotency_records_expires_idx ON idempotency_records (expires_at);

CREATE TABLE deliveries (
    id                    uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id       uuid        NOT NULL,
    project_id            uuid        NOT NULL,
    event_id              uuid        NOT NULL,
    endpoint_id           uuid        NOT NULL,
    status                text        NOT NULL DEFAULT 'queued',
    dispatch_version      integer     NOT NULL DEFAULT 1 CONSTRAINT deliveries_dispatch_version_positive CHECK (dispatch_version > 0),
    attempt_count         integer     NOT NULL DEFAULT 0,
    max_attempts          integer     NOT NULL CONSTRAINT deliveries_max_attempts_range CHECK (max_attempts BETWEEN 1 AND 20),
    next_attempt_at       timestamptz,
    lease_token           uuid,
    lease_until           timestamptz,
    last_error_class      text,
    last_http_status      integer,
    replay_of_delivery_id uuid,
    replay_key            text        CONSTRAINT deliveries_replay_key_length CHECK (char_length(replay_key) BETWEEN 1 AND 255),
    traceparent           text        NOT NULL DEFAULT '',
    created_at            timestamptz NOT NULL DEFAULT now(),
    queued_at             timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    completed_at          timestamptz,
    CONSTRAINT deliveries_event_fk FOREIGN KEY (event_id, project_id, organization_id) REFERENCES events (id, project_id, organization_id),
    CONSTRAINT deliveries_endpoint_fk FOREIGN KEY (endpoint_id, project_id, organization_id) REFERENCES webhook_endpoints (id, project_id, organization_id),
    CONSTRAINT deliveries_tenant_key UNIQUE (id, project_id, organization_id),
    CONSTRAINT deliveries_replay_fk FOREIGN KEY (replay_of_delivery_id, project_id, organization_id) REFERENCES deliveries (id, project_id, organization_id),
    CONSTRAINT deliveries_replay_not_self CHECK (replay_of_delivery_id <> id),
    CONSTRAINT deliveries_replay_key_present CHECK ((replay_of_delivery_id IS NULL) = (replay_key IS NULL)),
    CONSTRAINT deliveries_replay_key_unique UNIQUE (replay_of_delivery_id, replay_key),
    CONSTRAINT deliveries_status_valid CHECK (status IN ('queued', 'processing', 'retry_scheduled', 'succeeded', 'failed_terminal', 'dead_lettered')),
    CONSTRAINT deliveries_attempts_within_budget CHECK (attempt_count BETWEEN 0 AND max_attempts),
    CONSTRAINT deliveries_lease_iff_processing CHECK (
        (status = 'processing') = (lease_token IS NOT NULL) AND (lease_token IS NULL) = (lease_until IS NULL)
    ),
    CONSTRAINT deliveries_due_iff_retry CHECK ((status = 'retry_scheduled') = (next_attempt_at IS NOT NULL)),
    CONSTRAINT deliveries_completed_iff_terminal CHECK (
        (status IN ('succeeded', 'failed_terminal', 'dead_lettered')) = (completed_at IS NOT NULL)
    )
);
-- One original delivery per event and endpoint; replays are exempt.
CREATE UNIQUE INDEX deliveries_original_unique ON deliveries (event_id, endpoint_id) WHERE replay_of_delivery_id IS NULL;
CREATE INDEX deliveries_due_idx ON deliveries (status, next_attempt_at) WHERE status = 'retry_scheduled';
CREATE INDEX deliveries_lease_idx ON deliveries (status, lease_until) WHERE status = 'processing';
CREATE INDEX deliveries_queued_idx ON deliveries (status, queued_at) WHERE status = 'queued';
CREATE INDEX deliveries_project_created_idx ON deliveries (project_id, created_at DESC, id DESC);
CREATE INDEX deliveries_project_status_idx ON deliveries (project_id, status, created_at DESC, id DESC);
CREATE INDEX deliveries_event_idx ON deliveries (event_id);

-- +goose StatementBegin
CREATE FUNCTION deliveries_enforce_state_machine() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status IN ('succeeded', 'failed_terminal', 'dead_lettered') THEN
        RAISE EXCEPTION 'delivery % is terminal (%) and immutable', OLD.id, OLD.status
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.status <> OLD.status AND NOT (
        (OLD.status = 'queued' AND NEW.status = 'processing') OR
        (OLD.status = 'processing' AND NEW.status IN ('succeeded', 'retry_scheduled', 'failed_terminal', 'dead_lettered')) OR
        (OLD.status = 'retry_scheduled' AND NEW.status = 'queued')
    ) THEN
        RAISE EXCEPTION 'invalid delivery transition % -> %', OLD.status, NEW.status
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.attempt_count < OLD.attempt_count OR NEW.dispatch_version < OLD.dispatch_version THEN
        RAISE EXCEPTION 'delivery counters are monotonic' USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER deliveries_state_machine BEFORE UPDATE ON deliveries
    FOR EACH ROW EXECUTE FUNCTION deliveries_enforce_state_machine();

CREATE TABLE delivery_attempts (
    id                    uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id       uuid        NOT NULL,
    project_id            uuid        NOT NULL,
    delivery_id           uuid        NOT NULL,
    attempt_number        integer     NOT NULL CONSTRAINT delivery_attempts_number_positive CHECK (attempt_number > 0),
    dispatch_version      integer     NOT NULL,
    lease_token           uuid        NOT NULL,
    worker_id             text        NOT NULL,
    target_url            text        NOT NULL,
    status                text        NOT NULL DEFAULT 'started' CONSTRAINT delivery_attempts_status_valid CHECK (status IN ('started', 'succeeded', 'failed', 'unknown')),
    started_at            timestamptz NOT NULL DEFAULT now(),
    finished_at           timestamptz,
    duration_ms           integer     CONSTRAINT delivery_attempts_duration_positive CHECK (duration_ms >= 0),
    http_status           integer     CONSTRAINT delivery_attempts_http_status_range CHECK (http_status BETWEEN 100 AND 999),
    error_class           text,
    error_message         text        CONSTRAINT delivery_attempts_error_bounded CHECK (char_length(error_message) <= 500),
    response_content_type text        CONSTRAINT delivery_attempts_content_type_bounded CHECK (char_length(response_content_type) <= 200),
    response_bytes        bigint,
    retry_after_ms        bigint,
    CONSTRAINT delivery_attempts_delivery_fk FOREIGN KEY (delivery_id, project_id, organization_id) REFERENCES deliveries (id, project_id, organization_id),
    CONSTRAINT delivery_attempts_number_unique UNIQUE (delivery_id, attempt_number),
    CONSTRAINT delivery_attempts_finished_iff_closed CHECK ((status = 'started') = (finished_at IS NULL))
);
CREATE INDEX delivery_attempts_project_idx ON delivery_attempts (project_id, started_at DESC);

-- +goose StatementBegin
CREATE FUNCTION delivery_attempts_close_once() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR OLD.status <> 'started' THEN
        RAISE EXCEPTION 'delivery attempt history is append-only' USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER delivery_attempts_append_only BEFORE UPDATE OR DELETE ON delivery_attempts
    FOR EACH ROW EXECUTE FUNCTION delivery_attempts_close_once();

CREATE TABLE outbox_messages (
    id               uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id  uuid        NOT NULL CONSTRAINT outbox_messages_organization_fk REFERENCES organizations (id),
    aggregate_type   text        NOT NULL DEFAULT 'delivery' CONSTRAINT outbox_messages_aggregate_valid CHECK (aggregate_type = 'delivery'),
    aggregate_id     uuid        NOT NULL CONSTRAINT outbox_messages_delivery_fk REFERENCES deliveries (id),
    subject          text        NOT NULL,
    payload          jsonb       NOT NULL,
    traceparent      text        NOT NULL DEFAULT '',
    state            text        NOT NULL DEFAULT 'pending' CONSTRAINT outbox_messages_state_valid CHECK (state IN ('pending', 'publishing', 'published')),
    lease_token      uuid,
    lease_until      timestamptz,
    publish_attempts integer     NOT NULL DEFAULT 0,
    stream_sequence  bigint,
    published_at     timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT outbox_messages_lease_iff_publishing CHECK (
        (state = 'publishing') = (lease_token IS NOT NULL) AND (lease_token IS NULL) = (lease_until IS NULL)
    ),
    CONSTRAINT outbox_messages_published_complete CHECK ((state = 'published') = (published_at IS NOT NULL))
);
CREATE INDEX outbox_messages_state_idx ON outbox_messages (state, lease_until, created_at);
CREATE INDEX outbox_messages_backlog_idx ON outbox_messages (created_at, id) WHERE state <> 'published';
CREATE INDEX outbox_messages_aggregate_idx ON outbox_messages (aggregate_id);

-- +goose Down
DROP TABLE outbox_messages;
DROP TABLE delivery_attempts;
DROP FUNCTION delivery_attempts_close_once();
DROP TABLE deliveries;
DROP FUNCTION deliveries_enforce_state_machine();
DROP TABLE idempotency_records;
DROP TABLE events;
DROP TABLE webhook_endpoints;
