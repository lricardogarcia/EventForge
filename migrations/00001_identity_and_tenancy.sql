-- +goose Up

CREATE TABLE organizations (
    id         uuid        PRIMARY KEY DEFAULT uuidv7(),
    name       text        NOT NULL CONSTRAINT organizations_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id            uuid        PRIMARY KEY DEFAULT uuidv7(),
    email         text        NOT NULL,
    password_hash text        NOT NULL,
    status        text        NOT NULL DEFAULT 'active',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT users_email_unique UNIQUE (email),
    CONSTRAINT users_email_normalized CHECK (email = lower(btrim(email)) AND char_length(email) BETWEEN 3 AND 254),
    CONSTRAINT users_password_is_argon2id CHECK (password_hash LIKE '$argon2id$%'),
    CONSTRAINT users_status_valid CHECK (status IN ('active', 'disabled'))
);

CREATE TABLE memberships (
    organization_id uuid        NOT NULL CONSTRAINT memberships_organization_fk REFERENCES organizations (id) ON DELETE CASCADE,
    user_id         uuid        NOT NULL CONSTRAINT memberships_user_fk REFERENCES users (id) ON DELETE CASCADE,
    role            text        NOT NULL CONSTRAINT memberships_role_valid CHECK (role IN ('owner', 'admin', 'viewer')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (organization_id, user_id)
);
CREATE INDEX memberships_user_idx ON memberships (user_id);

CREATE TABLE sessions (
    id           uuid        PRIMARY KEY DEFAULT uuidv7(),
    user_id      uuid        NOT NULL CONSTRAINT sessions_user_fk REFERENCES users (id) ON DELETE CASCADE,
    token_hash   bytea       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz,
    CONSTRAINT sessions_token_hash_unique UNIQUE (token_hash),
    CONSTRAINT sessions_token_hash_is_sha256 CHECK (octet_length(token_hash) = 32),
    CONSTRAINT sessions_expiry_after_creation CHECK (expires_at > created_at)
);
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expires_idx ON sessions (expires_at);

-- Shared across API replicas, so throttling cannot be bypassed by hitting another one.
CREATE TABLE login_throttles (
    bucket            text        PRIMARY KEY,
    failures          integer     NOT NULL CONSTRAINT login_throttles_failures_positive CHECK (failures > 0),
    window_started_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE projects (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id uuid        NOT NULL CONSTRAINT projects_organization_fk REFERENCES organizations (id),
    name            text        NOT NULL CONSTRAINT projects_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    slug            text        NOT NULL CONSTRAINT projects_slug_format CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'),
    status          text        NOT NULL DEFAULT 'active' CONSTRAINT projects_status_valid CHECK (status IN ('active', 'archived')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT projects_organization_slug_unique UNIQUE (organization_id, slug),
    -- Target of every composite foreign key below: a child row cannot name a
    -- project together with an organization that does not own it.
    CONSTRAINT projects_tenant_key UNIQUE (id, organization_id)
);

CREATE TABLE api_keys (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    organization_id uuid        NOT NULL,
    project_id      uuid        NOT NULL,
    name            text        NOT NULL CONSTRAINT api_keys_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    prefix          text        NOT NULL,
    token_hash      bytea       NOT NULL,
    scopes          text[]      NOT NULL,
    created_by      uuid        CONSTRAINT api_keys_created_by_fk REFERENCES users (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz,
    revoked_at      timestamptz,
    last_used_at    timestamptz,
    CONSTRAINT api_keys_project_fk FOREIGN KEY (project_id, organization_id) REFERENCES projects (id, organization_id),
    CONSTRAINT api_keys_token_hash_unique UNIQUE (token_hash),
    CONSTRAINT api_keys_token_hash_is_sha256 CHECK (octet_length(token_hash) = 32),
    CONSTRAINT api_keys_scopes_valid CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['events:write', 'events:read'])
);
CREATE INDEX api_keys_project_idx ON api_keys (project_id, created_at DESC, id DESC);

CREATE TABLE audit_logs (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    -- NULL only for events that cannot be attributed to a tenant, such as a
    -- failed login for an unknown address.
    organization_id uuid        CONSTRAINT audit_logs_organization_fk REFERENCES organizations (id),
    actor_type      text        NOT NULL CONSTRAINT audit_logs_actor_type_valid CHECK (actor_type IN ('user', 'cli', 'anonymous')),
    actor_id        uuid,
    actor_label     text        NOT NULL DEFAULT '',
    action          text        NOT NULL,
    resource_type   text        NOT NULL,
    resource_id     uuid,
    metadata        jsonb       NOT NULL DEFAULT '{}'::jsonb,
    request_id      text        NOT NULL DEFAULT '',
    occurred_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_logs_organization_idx ON audit_logs (organization_id, occurred_at DESC, id DESC);

-- +goose StatementBegin
CREATE FUNCTION audit_logs_are_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_logs is append-only' USING ERRCODE = 'integrity_constraint_violation';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER audit_logs_append_only BEFORE UPDATE OR DELETE ON audit_logs
    FOR EACH ROW EXECUTE FUNCTION audit_logs_are_append_only();

-- +goose Down
DROP TABLE audit_logs;
DROP FUNCTION audit_logs_are_append_only();
DROP TABLE api_keys;
DROP TABLE projects;
DROP TABLE login_throttles;
DROP TABLE sessions;
DROP TABLE memberships;
DROP TABLE users;
DROP TABLE organizations;
