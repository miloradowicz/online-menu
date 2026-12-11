-- name: CreateFranchise :one
-- A new franchise: active, revision 1.
INSERT INTO franchises (id, name, name_key, description)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetFranchise :one
SELECT * FROM franchises WHERE id = $1;

-- name: LockFranchise :one
-- The franchise, locked until the transaction ends, for a check that depends on it (SPEC §14.3).
SELECT * FROM franchises WHERE id = $1 FOR UPDATE;

-- name: CreateStore :one
-- A new store: active, revision 1.
INSERT INTO stores (id, franchise_id, name, name_key, description)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetStore :one
SELECT * FROM stores WHERE id = $1;

-- name: LockStore :one
-- The store, locked until the transaction ends, for a check that depends on it (SPEC §14.3).
SELECT * FROM stores WHERE id = $1 FOR UPDATE;
