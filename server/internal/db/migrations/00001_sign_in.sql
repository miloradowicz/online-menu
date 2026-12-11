-- Sign-in attempts and sessions (SPEC §4.3, §5.12; reviewed 2026-12-11). Neither table stores a
-- cookie's value, only its SHA-256: a copy of the database gives no working session.

-- +goose Up
CREATE TABLE sign_in_attempts (
    binding_hash  bytea       PRIMARY KEY CHECK (length(binding_hash) = 32),
    state         text        NOT NULL,
    nonce         text        NOT NULL,
    pkce_verifier text        NOT NULL,
    return_to     text        NOT NULL,
    expires_at    timestamptz NOT NULL
);

CREATE TABLE sessions (
    id              uuid        PRIMARY KEY,
    token_hash      bytea       NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    user_id         uuid        NOT NULL,
    user_name       text        NOT NULL,
    role            text        CHECK (role IN ('manager', 'admin')),
    csrf_token      text        NOT NULL,
    refresh_token   bytea       NOT NULL,
    created_at      timestamptz NOT NULL,
    expires_at      timestamptz NOT NULL,
    role_checked_at timestamptz NOT NULL,
    refresh_due_at  timestamptz NOT NULL
);

CREATE INDEX sessions_refresh_due_at ON sessions (refresh_due_at);
