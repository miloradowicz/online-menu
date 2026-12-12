-- Users and the history log (SPEC §8, §4.3; reviewed 2026-12-12).
--
-- users: everyone who signed in, with the name the last sign-in or refresh gave, so history can show
-- a user's current name beside the one recorded (SPEC §8.5). Never deleted. Sessions now name their
-- user here instead of holding a copy of the name.
--
-- history: one append-only table for every entity (SPEC §8). No foreign keys to live entities, only
-- id + name snapshots, so entries survive deletion; caused_by refers to the log itself, whose entries
-- are never deleted. A NULL user is the System (the GUI shows it translated).

-- +goose Up
CREATE TABLE users (
    id      uuid        PRIMARY KEY, -- the Entra object ID
    name    text        NOT NULL,
    seen_at timestamptz NOT NULL     -- the last sign-in or refresh
);

INSERT INTO users (id, name, seen_at)
SELECT DISTINCT ON (user_id) user_id, user_name, role_checked_at
FROM sessions
ORDER BY user_id, role_checked_at DESC;

ALTER TABLE sessions ADD CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id);
ALTER TABLE sessions DROP COLUMN user_name;

CREATE TABLE history (
    id              uuid        PRIMARY KEY, -- UUIDv7: also orders entries by time
    at              timestamptz NOT NULL,
    action          text        NOT NULL,    -- SPEC §8.2; the list grows with each milestone, kept in Go
    entity_type     text        NOT NULL CHECK (entity_type IN (
                        'franchise', 'store', 'slot', 'placeholder', 'tv', 'request', 'device', 'app', 'plan')),
    entity_id       uuid        NOT NULL,
    entity_name     text        NOT NULL,    -- the name after the action; for deleted, the last one
    entity_name_key text        NOT NULL,    -- names.Key(entity_name), for name search
    franchise_id    uuid,
    franchise_name  text,
    store_id        uuid,
    store_name      text,
    user_id         uuid,                    -- with user_name, NULL for the System
    user_name       text,
    caused_by       uuid        REFERENCES history (id),
    old_value       jsonb,
    new_value       jsonb,
    details         jsonb,                   -- action-specific data (SPEC §8.3)
    CHECK ((franchise_id IS NULL) = (franchise_name IS NULL)),
    CHECK ((store_id IS NULL) = (store_name IS NULL)),
    CHECK ((user_id IS NULL) = (user_name IS NULL))
);

CREATE INDEX history_at ON history (at);
CREATE INDEX history_entity ON history (entity_id, at);
CREATE INDEX history_franchise ON history (franchise_id, at);
CREATE INDEX history_store ON history (store_id, at);
CREATE INDEX history_user ON history (user_id, at);
CREATE INDEX history_caused_by ON history (caused_by);

-- +goose StatementBegin
CREATE FUNCTION history_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the history log is append-only: % refused', TG_OP;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER history_no_update_delete BEFORE UPDATE OR DELETE ON history
    FOR EACH ROW EXECUTE FUNCTION history_append_only();
CREATE TRIGGER history_no_truncate BEFORE TRUNCATE ON history
    FOR EACH STATEMENT EXECUTE FUNCTION history_append_only();
