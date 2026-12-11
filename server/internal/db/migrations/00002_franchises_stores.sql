-- Franchises and stores (SPEC §5.1–§5.3, §14.3; reviewed 2026-12-12). Names are cleaned and their
-- name_key made in Go (internal/names); the checks here are a backstop, counting characters as it
-- does. Created and changed times aren't stored: the history log has them (SPEC §5.1). The
-- franchise's required menu plan is added with the update plans (T5.7).

-- +goose Up
CREATE TABLE franchises (
    id          uuid    PRIMARY KEY,
    name        text    NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    name_key    text    NOT NULL,
    description text    CHECK (char_length(description) BETWEEN 1 AND 2000),
    status      text    NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    revision    integer NOT NULL DEFAULT 1 CHECK (revision >= 1)
);

-- Archived franchises count too (SPEC §5.1).
CREATE UNIQUE INDEX franchises_name_key ON franchises (name_key);

-- No ON DELETE CASCADE: deleting a franchise deletes its stores one by one in code, each with its
-- history entry (SPEC §6.7); the key refuses what the code missed.
CREATE TABLE stores (
    id           uuid    PRIMARY KEY,
    franchise_id uuid    NOT NULL REFERENCES franchises (id),
    name         text    NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    name_key     text    NOT NULL,
    description  text    CHECK (char_length(description) BETWEEN 1 AND 2000),
    status       text    NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    revision     integer NOT NULL DEFAULT 1 CHECK (revision >= 1)
);

-- Unique within the franchise, archived stores included; also serves "the stores of a franchise".
CREATE UNIQUE INDEX stores_name_key ON stores (franchise_id, name_key);
