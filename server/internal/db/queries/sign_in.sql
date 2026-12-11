-- name: DeleteExpiredSignInAttempts :exec
DELETE FROM sign_in_attempts WHERE expires_at <= sqlc.arg(now);

-- name: CreateSignInAttempt :exec
INSERT INTO sign_in_attempts (binding_hash, state, nonce, pkce_verifier, return_to, expires_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: TakeSignInAttempt :one
-- An attempt is used once: it is deleted as it is read. A state that doesn't match leaves it, so a
-- stale callback from another tab can't spend the attempt this browser is waiting for.
DELETE FROM sign_in_attempts WHERE binding_hash = $1 AND state = $2
RETURNING *;

-- name: CreateSession :exec
INSERT INTO sessions (
    id, token_hash, user_id, user_name, role, csrf_token, refresh_token,
    created_at, expires_at, role_checked_at, refresh_due_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: GetSession :one
-- The session the cookie names, expired or not: the caller compares expires_at with its clock.
SELECT id, user_id, user_name, role, csrf_token, expires_at FROM sessions WHERE token_hash = $1;

-- name: DeleteSession :one
-- Ends the session the cookie names, expired or not, and says which it was.
DELETE FROM sessions WHERE token_hash = $1
RETURNING id, expires_at;

-- The refresh job (SPEC §4.3).

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= sqlc.arg(now);

-- name: DueSessions :many
-- The sessions whose refresh is due, the longest waiting first.
SELECT id, user_id, refresh_token FROM sessions
WHERE refresh_due_at <= sqlc.arg(now) AND expires_at > sqlc.arg(now)
ORDER BY refresh_due_at;

-- name: SetRefreshed :exec
-- A successful refresh: the role and name as the new ID token gives them, the rotated token.
UPDATE sessions SET role = $2, user_name = $3, refresh_token = $4, role_checked_at = $5, refresh_due_at = $6
WHERE id = $1;

-- name: PostponeRefresh :exec
UPDATE sessions SET refresh_due_at = $2 WHERE id = $1;

-- name: EndSession :exec
DELETE FROM sessions WHERE id = $1;
