-- name: InsertHistory :exec
-- One history entry (SPEC §8.3), written in the transaction of the change it records.
INSERT INTO history (
    id, at, action, entity_type, entity_id, entity_name, entity_name_key,
    franchise_id, franchise_name, store_id, store_name, user_id, user_name,
    caused_by, old_value, new_value, details
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17);

-- Current names, to resolve the ids entries name (SPEC §8.5): an id missing from the answer was
-- deleted.

-- name: FranchiseNames :many
SELECT id, name FROM franchises WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: StoreNames :many
SELECT id, name FROM stores WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: UserNames :many
SELECT id, name FROM users WHERE id = ANY(sqlc.arg(ids)::uuid[]);
