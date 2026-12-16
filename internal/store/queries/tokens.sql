-- name: AddToken :exec
INSERT INTO tokens (hash, created_at) VALUES (?, ?);

-- name: HasToken :one
SELECT EXISTS (SELECT 1 FROM tokens WHERE hash = ?);

-- name: TokenCount :one
SELECT count(*) FROM tokens;
